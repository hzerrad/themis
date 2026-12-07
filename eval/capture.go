package eval

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"
	"sigs.k8s.io/yaml"

	"github.com/hzerrad/themis/internal/catalog"
	"github.com/hzerrad/themis/internal/catalog/evidence"
	"github.com/hzerrad/themis/internal/catalog/evidence/metrics"
	"github.com/hzerrad/themis/internal/config"
	"github.com/hzerrad/themis/internal/incident"
	"github.com/hzerrad/themis/internal/platform/redact"
)

// SourceCaptured is the source of a case captured from a live cluster.
const SourceCaptured = "captured"

// Live is a running cluster as Capture reads it: its objects, its pods' logs
// and its metrics source, each read as Themis reads them.
type Live struct {
	Objects client.Reader
	Logs    evidence.LogReader
	// Metrics is the install's metrics source. Without it, the case has no
	// metrics.yaml.
	Metrics metrics.Source
	// Alerts are the alerts firing in the namespace.
	Alerts []Alert
}

// Alert is a firing alert, by its name and labels.
type Alert struct {
	Name   string
	Labels map[string]string
}

// Capturing says what Capture writes: the case Name of the pack Pack, under
// root, about Target, as of Now.
type Capturing struct {
	Root   string
	Pack   string
	Name   string
	Target Target
	Now    time.Time
	// Dir is the folder the case's folder is written in; root/pack/eval
	// when empty.
	Dir string
}

// Captured is what Capture wrote.
type Captured struct {
	Dir        string
	Objects    int
	Pods       int
	Logs       int
	Metrics    bool
	Redactions int
	// Alert is the case's alert: a firing alert about the target that the
	// pack's profile answers.
	Alert string
	// Firing are the alerts firing about the target.
	Firing []string
	// Skipped says what the case couldn't hold, and why.
	Skipped []string
}

// capturedKinds are the kinds a case holds, in the order cluster.yaml lists
// them. Secrets are never read. Services and EndpointSlices say which
// Services the target's failures name, and since when each had ready pods.
func capturedKinds() []client.ObjectList {
	return []client.ObjectList{
		&appsv1.DeploymentList{}, &appsv1.StatefulSetList{}, &appsv1.ReplicaSetList{}, &corev1.PodList{},
		&corev1.ConfigMapList{}, &corev1.PersistentVolumeClaimList{}, &corev1.ServiceList{}, &discoveryv1.EndpointSliceList{},
		&corev1.EventList{},
	}
}

// Capture writes a case of the cluster live as it is now: cluster.yaml with
// the namespace's objects of the kinds a case holds, each container's logs,
// of its current run and the one that last ended, metrics.yaml from the metrics
// source, with the history of every ReplicaSet in the namespace, so the
// target's neighbours carry theirs too, and a case.yaml for the author to finish, its truth left to fill
// in. Everything goes through Themis's redaction first, and ConfigMaps keep
// their names and history, not their data, as Themis reads them.
func Capture(ctx context.Context, live Live, c Capturing) (Captured, error) {
	if c.Target.Kind != "Deployment" || c.Target.Namespace == "" || c.Target.Name == "" {
		return Captured{}, errors.New("the target must name a Deployment and its namespace")
	}
	cat, err := catalog.Build(nil, nil, os.DirFS(c.Root), nil)
	if err != nil {
		return Captured{}, err
	}
	profile, ok := cat.Profile(c.Pack)
	if !ok {
		return Captured{}, fmt.Errorf("no scenario pack is named %s", c.Pack)
	}
	parent := c.Dir
	if parent == "" {
		parent = filepath.Join(c.Root, c.Pack, "eval")
	}
	out := Captured{Dir: filepath.Join(parent, c.Name)}
	if _, err := os.Stat(out.Dir); !errors.Is(err, fs.ErrNotExist) {
		return Captured{}, fmt.Errorf("%s already exists", out.Dir)
	}

	objects, pods, err := c.objects(ctx, live.Objects, &out)
	if err != nil {
		return Captured{}, err
	}
	if !slices.ContainsFunc(objects, func(u *unstructured.Unstructured) bool {
		return u.GetKind() == c.Target.Kind && u.GetName() == c.Target.Name
	}) {
		return Captured{}, fmt.Errorf("namespace %s has no Deployment %s", c.Target.Namespace, c.Target.Name)
	}
	replicaSets := c.replicaSets(objects)
	logs, err := c.logs(ctx, live.Logs, pods, &out)
	if err != nil {
		return Captured{}, err
	}
	var figures *caseMetrics
	if live.Metrics != nil {
		if figures, err = c.metrics(ctx, live.Metrics, pods, replicaSets, c.neighbourReplicaSets(objects, replicaSets)); err != nil {
			return Captured{}, err
		}
	}
	matched := c.alerts(cat, profile, live.Alerts, replicaSets, &out)

	if err := os.MkdirAll(out.Dir, 0o755); err != nil { //nolint:gosec // a case folder
		return Captured{}, err
	}
	cluster, err := clusterYAML(c, objects, out.Skipped)
	if err != nil {
		return Captured{}, err
	}
	if err := write(filepath.Join(out.Dir, "cluster.yaml"), cluster); err != nil {
		return Captured{}, err
	}
	for _, file := range slices.Sorted(maps.Keys(logs)) {
		path := filepath.Join(out.Dir, "logs", filepath.FromSlash(file))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:gosec // a case folder
			return Captured{}, err
		}
		if err := write(path, logs[file]); err != nil {
			return Captured{}, err
		}
	}
	if figures != nil {
		data, err := yaml.Marshal(figures)
		if err != nil {
			return Captured{}, err
		}
		if err := write(filepath.Join(out.Dir, "metrics.yaml"), data); err != nil {
			return Captured{}, err
		}
	}
	out.Objects, out.Pods, out.Logs, out.Metrics = len(objects), len(pods), len(logs), figures != nil
	return out, write(filepath.Join(out.Dir, "case.yaml"), caseYAML(c, matched, out))
}

// objects lists the namespace's objects of the kinds a case holds, as
// loadCluster reads them: no IDs, owners and events linked by kind and name,
// redacted.
func (c Capturing) objects(ctx context.Context, r client.Reader, out *Captured) ([]*unstructured.Unstructured, []*corev1.Pod, error) {
	scheme := clientgoscheme.Scheme
	var objects []*unstructured.Unstructured
	var pods []*corev1.Pod
	for _, list := range capturedKinds() {
		if err := r.List(ctx, list, client.InNamespace(c.Target.Namespace)); err != nil {
			return nil, nil, err
		}
		items, err := meta.ExtractList(list)
		if err != nil {
			return nil, nil, err
		}
		slices.SortFunc(items, func(a, b runtime.Object) int { return cmp.Compare(name(a), name(b)) })
		for _, item := range items {
			obj, ok := item.(client.Object)
			if !ok {
				continue
			}
			gvk, err := apiutil.GVKForObject(obj, scheme)
			if err != nil {
				return nil, nil, err
			}
			// A fake client, as loadCluster builds, refuses an object being
			// deleted with nothing holding it.
			if obj.GetDeletionTimestamp() != nil && len(obj.GetFinalizers()) == 0 {
				out.Skipped = append(out.Skipped, fmt.Sprintf("%s %s: being deleted, which a case can't hold", gvk.Kind, obj.GetName()))
				continue
			}
			if p, ok := obj.(*corev1.Pod); ok {
				pods = append(pods, p)
			}
			m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
			if err != nil {
				return nil, nil, err
			}
			u := &unstructured.Unstructured{Object: m}
			u.SetGroupVersionKind(gvk)
			strip(u)
			n, err := redactObject(u)
			if err != nil {
				return nil, nil, fmt.Errorf("%s %s: %w", gvk.Kind, obj.GetName(), err)
			}
			out.Redactions += n
			objects = append(objects, u)
		}
	}
	return objects, pods, nil
}

func name(o runtime.Object) string {
	if m, err := meta.Accessor(o); err == nil {
		return m.GetName()
	}
	return ""
}

// strip removes what loadCluster sets itself, IDs and the namespace, and a
// ConfigMap's data, which Themis never reads.
func strip(u *unstructured.Unstructured) {
	for _, f := range []string{"uid", "resourceVersion", "selfLink", "namespace"} {
		unstructured.RemoveNestedField(u.Object, "metadata", f)
	}
	if owners, ok, _ := unstructured.NestedSlice(u.Object, "metadata", "ownerReferences"); ok {
		for _, o := range owners {
			if m, ok := o.(map[string]any); ok {
				delete(m, "uid")
			}
		}
		_ = unstructured.SetNestedSlice(u.Object, owners, "metadata", "ownerReferences")
	}
	switch u.GetKind() {
	case "Event":
		for _, f := range []string{"uid", "resourceVersion", "namespace"} {
			unstructured.RemoveNestedField(u.Object, "involvedObject", f)
		}
	case "ConfigMap":
		unstructured.RemoveNestedField(u.Object, "data")
		unstructured.RemoveNestedField(u.Object, "binaryData")
		unstructured.RemoveNestedField(u.Object, "metadata", "annotations", "kubectl.kubernetes.io/last-applied-configuration")
	}
}

// redactObject applies Themis's redaction to every string of u.
func redactObject(u *unstructured.Unstructured) (int, error) {
	data, err := json.Marshal(u.Object)
	if err != nil {
		return 0, err
	}
	data, n := redact.Apply(data, redact.DefaultRules)
	if n == 0 {
		return 0, nil
	}
	m := map[string]any{}
	if err := json.Unmarshal(data, &m); err != nil {
		return 0, err
	}
	u.Object = m
	return n, nil
}

// replicaSets are the target's ReplicaSets, by name.
func (c Capturing) replicaSets(objects []*unstructured.Unstructured) []*unstructured.Unstructured {
	var out []*unstructured.Unstructured
	for _, u := range objects {
		if u.GetKind() != "ReplicaSet" {
			continue
		}
		for _, ref := range u.GetOwnerReferences() {
			if ref.Kind == c.Target.Kind && ref.Name == c.Target.Name {
				out = append(out, u)
			}
		}
	}
	return out
}

// neighbourReplicaSets are the namespace's ReplicaSets other than the
// target's, by name.
func (c Capturing) neighbourReplicaSets(objects, target []*unstructured.Unstructured) []*unstructured.Unstructured {
	var out []*unstructured.Unstructured
	for _, u := range objects {
		if u.GetKind() == "ReplicaSet" && !slices.Contains(target, u) {
			out = append(out, u)
		}
	}
	return out
}

// logs reads what each container of each pod logged, as Themis reads it:
// the last LogTailLines of its current run, as <pod>/<container>.txt, and of
// the run that last ended, when one did, as <container>.previous.txt. A
// container that never ran, or wrote nothing, has no file.
func (c Capturing) logs(ctx context.Context, r evidence.LogReader, pods []*corev1.Pod, out *Captured) (map[string][]byte, error) {
	logs := map[string][]byte{}
	for _, p := range pods {
		for _, s := range append(slices.Clone(p.Status.InitContainerStatuses), p.Status.ContainerStatuses...) {
			runs := map[string]bool{}
			if s.State.Running != nil || s.State.Terminated != nil {
				runs[s.Name+".txt"] = false
			}
			if s.LastTerminationState.Terminated != nil {
				runs[s.Name+".previous.txt"] = true
			}
			for _, file := range slices.Sorted(maps.Keys(runs)) {
				req := evidence.LogRequest{
					Namespace: c.Target.Namespace, Pod: p.Name, Container: s.Name,
					Previous: runs[file], TailLines: evidence.LogTailLines,
				}
				data, err := readLogs(ctx, r, req)
				if err != nil {
					out.Skipped = append(out.Skipped, fmt.Sprintf("logs of %s/%s: %v", p.Name, file, err))
					continue
				}
				if strings.TrimSpace(string(data)) == "" {
					continue
				}
				text, n, err := redactText(data)
				if err != nil {
					return nil, err
				}
				out.Redactions += n
				logs[p.Name+"/"+file] = text
			}
		}
	}
	return logs, nil
}

// redactText redacts logs as Themis redacts those it hands over: as the text
// of a JSON string.
func redactText(data []byte) ([]byte, int, error) {
	quoted, err := json.Marshal(string(data))
	if err != nil {
		return nil, 0, err
	}
	quoted, n := redact.Apply(quoted, redact.DefaultRules)
	var text string
	if err := json.Unmarshal(quoted, &text); err != nil {
		return nil, 0, err
	}
	return []byte(text), n, nil
}

func readLogs(ctx context.Context, r evidence.LogReader, req evidence.LogRequest) ([]byte, error) {
	stream, err := r.Logs(ctx, req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = stream.Close() }()
	return io.ReadAll(io.LimitReader(stream, 16<<20))
}

// metrics reads what the metrics source says of each pod's containers, over
// the window the evidence reads by default, and of the target's ReplicaSets
// over their lives, through the source's own questions. Of the neighbours'
// ReplicaSets, it reads how their pods ran, without their use of their
// limits, which no evidence reads.
func (c Capturing) metrics(ctx context.Context, src metrics.Source, pods []*corev1.Pod, replicaSets, neighbours []*unstructured.Unstructured) (*caseMetrics, error) {
	m := &caseMetrics{Source: src.Name(), Pods: map[string]map[string]containerFigures{}}
	if m.Source != metrics.Prometheus && m.Source != metrics.Kubernetes {
		return nil, fmt.Errorf("metrics source %s: a case knows only %s and %s", m.Source, metrics.Prometheus, metrics.Kubernetes)
	}
	history := m.Source == metrics.Prometheus
	for _, p := range pods {
		of := metrics.Pods{Namespace: c.Target.Namespace, Names: []string{p.Name}}
		figures := map[string]containerFigures{}
		set := func(read func(context.Context, metrics.Pods, time.Duration) (metrics.Reading, error), put func(*containerFigures, float64)) error {
			r, err := read(ctx, of, evidence.DefaultWindow)
			if err != nil {
				return fmt.Errorf("metrics of pod %s: %w", p.Name, err)
			}
			if !r.Answered() {
				return nil
			}
			for container, v := range r.Containers {
				f := figures[container]
				put(&f, v)
				figures[container] = f
			}
			return nil
		}
		memory := func(f *containerFigures, v float64) { f.Memory = bytesQuantity(v) }
		cpu := func(f *containerFigures, v float64) { f.CPU = coresQuantity(v) }
		if err := set(src.Memory, memory); err != nil {
			return nil, err
		}
		if err := set(src.CPU, cpu); err != nil {
			return nil, err
		}
		if history {
			if err := set(src.PeakMemory, func(f *containerFigures, v float64) { f.PeakMemory = bytesQuantity(v) }); err != nil {
				return nil, err
			}
			if err := set(src.Throttling, func(f *containerFigures, v float64) { f.Throttled = share(v) }); err != nil {
				return nil, err
			}
		}
		// The metrics API gives both figures or none.
		for container, f := range figures {
			if !history && (f.Memory == "" || f.CPU == "") {
				delete(figures, container)
			}
		}
		if len(figures) > 0 {
			m.Pods[p.Name] = figures
		}
	}
	if !history {
		return m, nil
	}
	for _, rs := range slices.Concat(replicaSets, neighbours) {
		h, ok, err := c.revision(ctx, src, rs, slices.Contains(replicaSets, rs))
		if err != nil {
			return nil, err
		}
		if ok {
			if m.Revisions == nil {
				m.Revisions = map[string]revisionHistory{}
			}
			m.Revisions[rs.GetName()] = h
		}
	}
	return m, nil
}

// useSamples is how many times, at most, a ReplicaSet's use of its limits is
// sampled over its life, a minute apart at the least.
const useSamples = 60

// revision is how a ReplicaSet's pods ran over its life, as the source's
// history says, with its use of its limits sampled evenly when sampled is
// set; false when the source has none of its pods.
func (c Capturing) revision(ctx context.Context, src metrics.Source, rs *unstructured.Unstructured, sampled bool) (revisionHistory, bool, error) {
	of := metrics.ReplicaSet{Namespace: c.Target.Namespace, Name: rs.GetName()}
	rec, err := src.History(ctx, of, rs.GetCreationTimestamp().UTC())
	if err != nil {
		return revisionHistory{}, false, fmt.Errorf("history of ReplicaSet %s: %w", rs.GetName(), err)
	}
	if !rec.Answered() || rec.SeenFrom.IsZero() {
		return revisionHistory{}, false, nil
	}
	h := revisionHistory{
		SeenFrom: rec.SeenFrom, SeenUntil: rec.SeenUntil,
		Restarts: rec.Restarts, FirstRestartAt: rec.FirstRestart,
		OOMKilled: rec.OOMKilled, FirstOOMKillAt: rec.FirstOOMKill,
		FirstThrottledAt: rec.FirstThrottled,
	}
	if rec.Throttled != nil {
		h.Throttled = share(*rec.Throttled)
	}
	span := rec.SeenUntil.Sub(rec.SeenFrom)
	n := min(max(int(span/time.Minute), 1), useSamples)
	step := span / time.Duration(n)
	if step <= 0 || !sampled {
		return h, true, nil
	}
	for i := 1; i <= n; i++ {
		at := rec.SeenFrom.Add(step * time.Duration(i)).Truncate(time.Second)
		u, err := src.Use(ctx, of, at.Add(-step), at)
		if err != nil {
			return revisionHistory{}, false, fmt.Errorf("use of ReplicaSet %s: %w", rs.GetName(), err)
		}
		if !u.Answered() {
			continue
		}
		h.Use = append(h.Use, useSample{At: at, Memory: shares(u.Memory), CPU: shares(u.CPU)})
	}
	return h, true, nil
}

func bytesQuantity(v float64) string {
	return resource.NewQuantity(int64(math.Round(v)), resource.BinarySI).String()
}

func coresQuantity(v float64) string {
	return resource.NewMilliQuantity(int64(math.Round(v*1000)), resource.DecimalSI).String()
}

// share rounds a share to what a case needs.
func share(v float64) *float64 {
	r := math.Round(v*10000) / 10000
	return &r
}

func shares(m map[string]float64) map[string]float64 {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[k] = *share(v)
	}
	return out
}

// alerts finds the alerts firing about the target, and of those, the first
// the pack's profile answers, as the case's alert. It returns every profile
// that alert matches, as Themis would combine them for the incident, or only
// the pack's without one.
func (c Capturing) alerts(cat catalog.Catalog, profile config.Profile, alerts []Alert, replicaSets []*unstructured.Unstructured, out *Captured) config.Matched {
	target := incident.TargetRef{Group: appsv1.GroupName, Kind: c.Target.Kind, Namespace: c.Target.Namespace, Name: c.Target.Name}
	about := func(a Alert) bool {
		if a.Labels["deployment"] == c.Target.Name {
			return true
		}
		pod := a.Labels["pod"]
		return pod != "" && slices.ContainsFunc(replicaSets, func(rs *unstructured.Unstructured) bool {
			return strings.HasPrefix(pod, rs.GetName()+"-")
		})
	}
	for _, a := range alerts {
		if !about(a) || slices.Contains(out.Firing, a.Name) {
			continue
		}
		out.Firing = append(out.Firing, a.Name)
	}
	slices.Sort(out.Firing)
	for _, name := range out.Firing {
		matched := config.MatchProfiles(cat.Profiles, name, nil, target)
		if slices.ContainsFunc(matched, func(p config.Profile) bool { return p.Name == profile.Name }) {
			out.Alert = name
			return matched
		}
	}
	return config.Matched{profile}
}

func clusterYAML(c Capturing, objects []*unstructured.Unstructured, skipped []string) ([]byte, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# Namespace %s as `scenario capture` read it at %s: its Deployments,\n", c.Target.Namespace, c.Now.Format(time.RFC3339))
	b.WriteString("# ReplicaSets, pods, ConfigMaps (names and history, no data),\n")
	b.WriteString("# PersistentVolumeClaims, Services, EndpointSlices and events, redacted as\n")
	b.WriteString("# Themis redacts evidence.\n")
	for _, s := range skipped {
		fmt.Fprintf(&b, "# Left out: %s.\n", s)
	}
	for i, u := range objects {
		if i > 0 {
			b.WriteString("---\n")
		}
		data, err := yaml.Marshal(u.Object)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", u.GetKind(), u.GetName(), err)
		}
		b.Write(data)
	}
	return []byte(b.String()), nil
}

func caseYAML(c Capturing, matched config.Matched, out Captured) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "# Captured by `scenario capture` from a live cluster at %s.\n", c.Now.Format(time.RFC3339))
	if len(out.Firing) > 0 {
		fmt.Fprintf(&b, "# Alerts firing about the target then: %s.\n", strings.Join(out.Firing, ", "))
	} else {
		b.WriteString("# No alert was firing about the target then.\n")
	}
	b.WriteString("# TODO: say what is wrong in description, choose the difficulty, and\n")
	b.WriteString("# write truth: the root causes, the decision and the checks' answers.\n")
	b.WriteString("# docs/scenarios.md explains each field.\n\n")
	fmt.Fprintf(&b, "name: %s\nversion: 1\n", c.Name)
	b.WriteString("description: \"TODO: what is wrong in this cluster, in one sentence\"\n")
	fmt.Fprintf(&b, "tags: [%s, captured]\n", c.Pack)
	fmt.Fprintf(&b, "source: %s\n", SourceCaptured)
	b.WriteString("difficulty: \"TODO: easy, medium or hard\"\n")
	fmt.Fprintf(&b, "incident_class: %s\n", strings.ReplaceAll(c.Pack, "-", "_"))
	if out.Alert != "" {
		fmt.Fprintf(&b, "alert: %s\n", out.Alert)
	}
	fmt.Fprintf(&b, "now: %q\n", c.Now.Format(time.RFC3339))
	fmt.Fprintf(&b, "target: {kind: %s, namespace: %s, name: %s}\n", c.Target.Kind, c.Target.Namespace, c.Target.Name)
	fmt.Fprintf(&b, "# What Themis collects under %s.\nevidence:\n", config.Named(matched.Names()))
	ev := matched.Evidence()
	fmt.Fprintf(&b, "  initial: [%s]\n", strings.Join(ev.Initial, ", "))
	fmt.Fprintf(&b, "  allowed: [%s]\n", strings.Join(ev.Allowed, ", "))
	b.WriteString("truth:\n")
	b.WriteString("  # TODO: the root causes accepted as correct, from rootCauses in the\n")
	b.WriteString("  # pack's scenario.yaml.\n")
	b.WriteString("  root_causes: []\n")
	b.WriteString("  # TODO: propose, abstain or either. To propose a rollback, also list\n")
	b.WriteString("  # acceptable_revisions.\n")
	b.WriteString("  decision: TODO\n")
	b.WriteString("  # TODO: the checks' right answers in this cluster: \"true\", \"false\" or\n")
	b.WriteString("  # \"unknown\".\n")
	b.WriteString("  predicates: {}\n")
	return []byte(b.String())
}

func write(path string, data []byte) error {
	return os.WriteFile(path, data, 0o644) //nolint:gosec // a case file
}
