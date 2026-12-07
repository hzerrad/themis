package evidence

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hzerrad/themis/internal/catalog/evidence/metrics"
	"github.com/hzerrad/themis/internal/workload"
)

// NamedServices is the template that reads which Services in the target's
// namespace its own failures name, by address, in its error log lines or in
// the warning events about its pods; which of its neighbours each selects;
// and whether each had ready endpoints, and since when.
const NamedServices = "named_services"

const (
	// maxNamedServices bounds an item.
	maxNamedServices = 20
	// maxFailingPodsRead bounds how many failing pods' logs are read.
	maxFailingPodsRead = 3
	// historyStep is the metrics history's finest step: a time it reports
	// is within it of when the pods went.
	historyStep = time.Minute
)

// NamedServicesView is what the target's failures name, and how each
// Service they name stood.
type NamedServicesView struct {
	// Read says what failure evidence was read: log runs and warning
	// events. Unread says what couldn't be, and why.
	Read   []string `json:"read"`
	Unread []string `json:"unread,omitempty"`
	// Services are those the failures name, by name.
	Services []NamedServiceView `json:"services"`
}

// NamedServiceView is one Service the target's failures name.
type NamedServiceView struct {
	Name string `json:"name"`
	// Address is how the failures name it, such as redis-cart:6379, and
	// Where says where: a log run or an event.
	Address string `json:"address"`
	Where   string `json:"where"`
	// Port is the port the address gives, 0 when none; PortServed whether
	// it is one of the Service's ports or target ports, null when no port
	// is given.
	Port       int   `json:"port,omitzero"`
	PortServed *bool `json:"portServed"`
	// Selects are the neighbours whose pods its selector selects, each as
	// kind and name. SelectsTarget is set when it selects the target's own
	// pods: then the target's failures can be why it has no ready pods.
	Selects       []string `json:"selects"`
	SelectsTarget bool     `json:"selectsTarget,omitzero"`
	// Slices is how many EndpointSlices it has, and ReadyNow how many ready
	// endpoints they list.
	Slices   int `json:"slices"`
	ReadyNow int `json:"readyNow"`
	// NoneReadySince is a time from which it has had no ready endpoint, up to
	// now: when its EndpointSlices, listing none, last changed, or a minute,
	// the history's step, after the metrics history last saw the pods of
	// the neighbours it selects, when none is left. Empty when neither
	// shows it.
	NoneReadySince time.Time `json:"noneReadySince,omitzero"`
	// ReadySince is a time from which it has had a ready endpoint, up to now:
	// when an EndpointSlice listing one last changed, or when the pod
	// behind one last became ready. Empty while it has none.
	ReadySince time.Time `json:"readySince,omitzero"`
	// From says what NoneReadySince or ReadySince rests on; Unknown why
	// neither is known.
	From    string `json:"from,omitempty"`
	Unknown string `json:"unknown,omitempty"`
}

type namedServices struct {
	logs   LogReader
	source metrics.Source
}

// NewNamedServices returns the named_services template, reading the
// target's logs with logs, and source's history for neighbours with no pod
// left.
func NewNamedServices(logs LogReader, source metrics.Source) Template {
	return namedServices{logs: logs, source: orNone(source)}
}

func (namedServices) Name() string { return NamedServices }

func (namedServices) Description() string {
	return "The Services in the target's namespace that its own failures name by address, in its error log lines or the warning events about its pods: the address, whether its port is one the Service serves, which other Deployments and StatefulSets the Service selects, and how many ready endpoints it has now and since when it has had none, or some, from its EndpointSlices and the metrics history."
}

func (namedServices) Params() []string { return nil }

// failureText is one piece of the target's failure evidence: a line, and
// where it was read.
type failureText struct{ text, where string }

func (n namedServices) Collect(ctx context.Context, c client.Reader, w *workload.Workload, _ map[string]string) (Item, error) {
	ns := client.InNamespace(w.Target.Namespace)
	var (
		services     corev1.ServiceList
		slicesList   discoveryv1.EndpointSliceList
		deployments  appsv1.DeploymentList
		statefulSets appsv1.StatefulSetList
		replicaSets  appsv1.ReplicaSetList
		pods         corev1.PodList
	)
	for _, list := range []client.ObjectList{&services, &slicesList, &deployments, &statefulSets, &replicaSets, &pods} {
		if err := c.List(ctx, list, ns); err != nil {
			return Item{}, err
		}
	}
	view := NamedServicesView{Read: []string{}, Services: []NamedServiceView{}}
	texts, err := n.failures(ctx, c, w, &view)
	if err != nil {
		return Item{}, err
	}

	slices.SortFunc(services.Items, func(a, b corev1.Service) int { return cmp.Compare(a.Name, b.Name) })
	for i := range services.Items {
		s := &services.Items[i]
		v, ok := named(s, texts)
		if !ok {
			continue
		}
		selector := labels.SelectorFromSet(s.Spec.Selector)
		if len(s.Spec.Selector) > 0 {
			v.SelectsTarget = selector.Matches(labels.Set(w.Template.Labels))
			for j := range deployments.Items {
				d := &deployments.Items[j]
				if d.Name != w.Target.Name && selector.Matches(labels.Set(d.Spec.Template.Labels)) {
					v.Selects = append(v.Selects, "Deployment "+d.Name)
				}
			}
			for j := range statefulSets.Items {
				st := &statefulSets.Items[j]
				if selector.Matches(labels.Set(st.Spec.Template.Labels)) {
					v.Selects = append(v.Selects, "StatefulSet "+st.Name)
				}
			}
		}
		n.readiness(ctx, s, &v, slicesList.Items, pods.Items, replicaSets.Items, w)
		view.Services = append(view.Services, v)
	}
	truncated := len(view.Services) > maxNamedServices
	if truncated {
		view.Services = view.Services[:maxNamedServices]
	}
	data, err := json.Marshal(view, json.Deterministic(true))
	if err != nil {
		return Item{}, err
	}
	return Item{Data: data, Truncated: truncated, Classification: ClassificationSensitive}, nil
}

// failureWords mark a log line that reports a failure.
var failureWords = regexp.MustCompile(`(?i)\b(?:error|err|errors|exception|fail|failed|failure|failing|refused|timeout|timed out|unreachable|unavailable|unable|cannot|can't|couldn't|could not|no route|reset by peer|no such host|fatal|panic)\b`)

// failures reads the target's failure evidence: the warning events about its
// pods, and the lines that report a failure in the logs of its failing pods,
// of each container's run that last ended when it restarted, else of its
// current run when it isn't ready. Logs Themis can't read are noted, not an
// error: the events still stand.
func (n namedServices) failures(ctx context.Context, c client.Reader, w *workload.Workload, view *NamedServicesView) ([]failureText, error) {
	all, err := w.Pods(ctx)
	if err != nil {
		return nil, err
	}
	var out []failureText
	byUID := map[string]string{}
	var failing []*corev1.Pod
	for _, p := range all {
		byUID[string(p.UID)] = p.Name
		if healthRank(viewPod(p.Pod, "")) < 2 {
			failing = append(failing, p.Pod)
		}
	}
	var events corev1.EventList
	if err := c.List(ctx, &events, client.InNamespace(w.Target.Namespace)); err != nil {
		return nil, err
	}
	slices.SortFunc(events.Items, func(a, b corev1.Event) int { return cmp.Compare(a.Name, b.Name) })
	read := 0
	for i := range events.Items {
		ev := &events.Items[i]
		pod, ok := byUID[string(ev.InvolvedObject.UID)]
		if !ok || ev.Type != corev1.EventTypeWarning {
			continue
		}
		read++
		out = append(out, failureText{text: bounded(ev.Message, maxMessageBytes), where: "the " + bounded(ev.Reason, maxReasonBytes) + " event about pod " + pod})
	}
	if read > 0 {
		words := " warning events about its pods"
		if read == 1 {
			words = " warning event about its pods"
		}
		view.Read = append(view.Read, strconv.Itoa(read)+words)
	}
	slices.SortFunc(failing, func(a, b *corev1.Pod) int {
		return cmp.Or(cmp.Compare(healthRank(viewPod(a, "")), healthRank(viewPod(b, ""))), cmp.Compare(a.Name, b.Name))
	})
	tail := containerLogsTail{logs: n.logs}
	for _, p := range failing[:min(len(failing), maxFailingPodsRead)] {
		for _, s := range p.Status.ContainerStatuses {
			previous := s.RestartCount > 0 && s.LastTerminationState.Terminated != nil
			if !previous && (s.Ready || neverRan(s)) {
				continue
			}
			run := "current run"
			if previous {
				run = "run that last ended"
			}
			where := "the logs of " + p.Name + "/" + s.Name + ", its " + run
			if n.logs == nil {
				view.Unread = append(view.Unread, where+": Themis reads no logs here")
				continue
			}
			raw, _, err := tail.read(ctx, LogRequest{Namespace: w.Target.Namespace, Pod: p.Name, Container: s.Name, Previous: previous, TailLines: LogTailLines})
			if err != nil {
				view.Unread = append(view.Unread, bounded(where+": "+err.Error(), maxMessageBytes))
				continue
			}
			if logsGone(raw, p, s) {
				view.Unread = append(view.Unread, where+": "+goneNote(previous))
				continue
			}
			view.Read = append(view.Read, where)
			for line := range strings.Lines(tailUTF8(strings.ToValidUTF8(string(raw), "�"), MaxLogBytes)) {
				if failureWords.MatchString(line) {
					out = append(out, failureText{text: line, where: where})
				}
			}
		}
	}
	return out, nil
}

// hostPort finds what may be an address: a host name or IPv4 address, and
// a port after it. What comes before is checked apart, since Go's regular
// expressions have no lookbehind.
var hostPort = regexp.MustCompile(`([A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?)(?::([0-9]{1,5}))?`)

// named finds the address in texts that names s best: one whose port s
// serves, then one with no port, then any. A Service is named by its name,
// with its namespace, with .svc and the cluster's domain after it, or by its
// cluster IP. Its bare name counts only with a port or after a scheme, as in
// redis://cache: a bare word such as "cache" or "redis" is too often just a
// word.
func named(s *corev1.Service, texts []failureText) (NamedServiceView, bool) {
	ips := map[string]bool{}
	for _, ip := range append([]string{s.Spec.ClusterIP}, s.Spec.ClusterIPs...) {
		if ip != "" && ip != corev1.ClusterIPNone {
			ips[ip] = true
		}
	}
	qualified := s.Name + "." + s.Namespace
	best, found := NamedServiceView{}, false
	rank := func(v NamedServiceView) int {
		switch {
		case v.PortServed != nil && *v.PortServed:
			return 0
		case v.PortServed == nil:
			return 1
		}
		return 2
	}
	for _, t := range texts {
		for _, m := range hostPort.FindAllStringSubmatchIndex(t.text, -1) {
			if m[0] > 0 && isNameByte(t.text[m[0]-1]) {
				continue
			}
			host, port := t.text[m[2]:m[3]], ""
			if m[4] >= 0 {
				port = t.text[m[4]:m[5]]
			}
			schemed := m[0] >= 3 && t.text[m[0]-3:m[0]] == "://"
			ok := ips[host] && net.ParseIP(host) != nil ||
				host == qualified || host == qualified+".svc" || strings.HasPrefix(host, qualified+".svc.") ||
				host == s.Name && (port != "" || schemed)
			if !ok {
				continue
			}
			v := NamedServiceView{Name: s.Name, Address: bounded(t.text[m[0]:m[1]], maxReasonBytes), Where: t.where, Selects: []string{}}
			if port != "" {
				p, _ := strconv.Atoi(port)
				served := serves(s, p)
				v.Port, v.PortServed = p, &served
			}
			if !found || rank(v) < rank(best) {
				best, found = v, true
			}
		}
	}
	return best, found
}

// isNameByte reports whether b can be part of a host name, or of a word
// joined to one, so an address found right after it is part of something
// longer.
func isNameByte(b byte) bool {
	return b == '_' || b == '.' || b == '-' || b >= '0' && b <= '9' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z'
}

// serves says whether port is one of s's ports or numbered target ports.
func serves(s *corev1.Service, port int) bool {
	for _, p := range s.Spec.Ports {
		if int(p.Port) == port || p.TargetPort.IntValue() == port {
			return true
		}
	}
	return false
}

// readiness fills in how many ready endpoints s has, and since when it has
// had none, or some: from its EndpointSlices, which list each endpoint and
// whether it is ready, and are unchanged since they were last written; from
// the pods behind its ready endpoints, ready since their Ready condition last
// changed; and, with none ready and no pod of its neighbours left, from the
// metrics history of the neighbours' ReplicaSets.
func (n namedServices) readiness(ctx context.Context, s *corev1.Service, v *NamedServiceView, all []discoveryv1.EndpointSlice, pods []corev1.Pod, replicaSets []appsv1.ReplicaSet, w *workload.Workload) {
	var noneSince, readySince time.Time
	podsByName := map[string]*corev1.Pod{}
	for i := range pods {
		podsByName[pods[i].Name] = &pods[i]
	}
	for i := range all {
		es := &all[i]
		if es.Labels[discoveryv1.LabelServiceName] != s.Name {
			continue
		}
		v.Slices++
		written := lastWritten(es.ObjectMeta)
		ready := 0
		for _, e := range es.Endpoints {
			if e.Conditions.Ready == nil || !*e.Conditions.Ready {
				continue
			}
			ready++
			if e.TargetRef == nil || e.TargetRef.Kind != "Pod" {
				continue
			}
			if p, ok := podsByName[e.TargetRef.Name]; ok && podReady(p) {
				if at := readyAt(p); !at.IsZero() && (readySince.IsZero() || at.Before(readySince)) {
					readySince = at
				}
			}
		}
		v.ReadyNow += ready
		switch {
		case ready > 0 && (readySince.IsZero() || written.Before(readySince)):
			readySince = written
		case ready == 0 && written.After(noneSince):
			noneSince = written
		}
	}
	switch {
	case v.ReadyNow > 0:
		v.ReadySince, v.From = readySince, "its EndpointSlices and the pods behind its ready endpoints"
		return
	case v.Slices > 0:
		v.NoneReadySince, v.From = noneSince, "its EndpointSlices, which list no ready endpoint and haven't changed since"
	}
	if len(v.Selects) == 0 || v.SelectsTarget {
		if v.Slices == 0 {
			v.Unknown = "it has no EndpointSlices"
		}
		return
	}
	// With no pod of the neighbours left, the history says by when they
	// went: none ready since then.
	selector := labels.SelectorFromSet(s.Spec.Selector)
	for i := range pods {
		if pods[i].DeletionTimestamp == nil && selector.Matches(labels.Set(pods[i].Labels)) {
			if v.Slices == 0 {
				v.Unknown = "it has no EndpointSlices"
			}
			return
		}
	}
	gone, why := n.goneBy(ctx, v, replicaSets, w)
	switch {
	case !gone.IsZero() && (v.NoneReadySince.IsZero() || gone.Before(v.NoneReadySince)):
		v.NoneReadySince, v.From = gone, why
	case v.Slices == 0:
		v.Unknown = "it has no EndpointSlices, and " + why
	}
}

// goneBy is when the pods of the Deployments s selects were gone by, from the
// metrics history of each of their ReplicaSets: a minute, its step, after it
// last saw any, or the time it is read from when it has none since. Zero,
// with why, when the history can't say, or s selects a StatefulSet, whose
// pods it doesn't read.
func (n namedServices) goneBy(ctx context.Context, v *NamedServiceView, replicaSets []appsv1.ReplicaSet, w *workload.Workload) (time.Time, string) {
	since, known, err := rolloutSince(ctx, w)
	if err != nil || !known {
		return time.Time{}, "the target's rollout time is unknown, so there is no time to read the history from"
	}
	since = since.Add(-historyStep)
	selected := map[string]bool{}
	for _, name := range v.Selects {
		kind, rest, _ := strings.Cut(name, " ")
		if kind != "Deployment" {
			return time.Time{}, "it selects a StatefulSet, whose pods the metrics history isn't read for"
		}
		selected[rest] = true
	}
	// The history must have seen the pods since, to say by when they went:
	// one that has none of them may keep none at all.
	gone, source, seen := since, "", false
	for i := range replicaSets {
		rs := &replicaSets[i]
		owner := metav1.GetControllerOf(rs)
		if owner == nil || owner.Kind != "Deployment" || !selected[owner.Name] {
			continue
		}
		rec, err := n.source.History(ctx, metrics.ReplicaSet{Namespace: rs.Namespace, Name: rs.Name}, since)
		switch {
		case err != nil:
			return time.Time{}, bounded("the metrics history couldn't be read: "+err.Error(), maxMessageBytes)
		case rec.Answered() && !rec.SeenUntil.Before(since):
			if by := rec.SeenUntil.Add(historyStep); by.After(gone) {
				gone = by
			}
			source, seen = cmp.Or(rec.Source, source), true
		case rec.Answered(), rec.Unavailable == metrics.NotInHistory(rs.Name):
		default:
			return time.Time{}, "the metrics history can't say when its pods went: " + rec.Unavailable
		}
	}
	if !seen {
		return time.Time{}, "the metrics history has none of its pods since the rollout"
	}
	from := "the metrics history"
	if source != "" {
		from = source + "'s history"
	}
	return gone, from + ", which last saw its pods a minute or less before then"
}

// lastWritten is when an object was last written: the latest time its
// managed fields record, or when it was made.
func lastWritten(m metav1.ObjectMeta) time.Time {
	at := m.CreationTimestamp.UTC()
	for _, mf := range m.ManagedFields {
		if mf.Time != nil && mf.Time.UTC().After(at) {
			at = mf.Time.UTC()
		}
	}
	return at
}

// readyAt is when a ready pod last became ready.
func readyAt(p *corev1.Pod) time.Time {
	for _, cond := range p.Status.Conditions {
		if cond.Type == corev1.PodReady && cond.Status == corev1.ConditionTrue {
			return cond.LastTransitionTime.UTC()
		}
	}
	return time.Time{}
}
