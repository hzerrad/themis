package evidence

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"maps"
	"slices"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hzerrad/themis/internal/catalog/evidence/metrics"
	"github.com/hzerrad/themis/internal/workload"
)

// NeighbourHealth is the template that reads how the target's neighbours,
// the other Deployments and StatefulSets in its namespace, run: how many of
// their pods are ready, what failed in them and when it began, and, for a
// Deployment with no pod left, when the metrics history last saw its pods.
const NeighbourHealth = "neighbour_health"

// maxNeighbours bounds an item; failing workloads are kept first.
const maxNeighbours = 50

// NeighbourHealthView is how each neighbour runs, failing ones first.
type NeighbourHealthView struct {
	// Since is where the history of a Deployment with no pod left is read
	// from: a minute, the history's finest step, before the target's current
	// revision rolled out. Empty when that isn't known.
	Since          time.Time       `json:"since,omitzero"`
	Workloads      []NeighbourView `json:"workloads"`
	TotalWorkloads int             `json:"totalWorkloads"`
}

// NeighbourView is how one neighbour runs. It describes state only: pod
// specs often hold literal secrets.
type NeighbourView struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Replicas is how many pods it asks for, Ready how many are ready, and
	// Pods how many it has, other than those shutting down.
	Replicas int32 `json:"replicas"`
	Ready    int32 `json:"ready"`
	Pods     int   `json:"pods"`
	// Failures are what its pods' status shows wrong.
	Failures []NeighbourFailureView `json:"failures"`
	// History is when the metrics history last saw its pods, for a
	// Deployment with none left.
	History *NeighbourHistoryView `json:"history,omitempty"`
}

// NeighbourFailureView is one failure a pod's status shows, and when it
// began: no earlier than BeganAfter and no later than BeganBy, as far as the
// status dates it. A container that died once began failing when it died; one
// that died again since, somewhere between the pod's start and the start of
// its last ended run, which the status alone can't narrow. Recovered is when
// a container that died started the run it is in, when that runs and its pod
// is ready again; empty while the failure goes on.
type NeighbourFailureView struct {
	Pod        string    `json:"pod"`
	What       string    `json:"what"`
	BeganAfter time.Time `json:"beganAfter,omitzero"`
	BeganBy    time.Time `json:"beganBy,omitzero"`
	Recovered  time.Time `json:"recovered,omitzero"`
}

// NeighbourHistoryView is what the metrics history says of a Deployment's
// pods since the view's Since: the last time it has any (LastSeen), or that
// it has none since then (NoneSince). Unavailable says why it can't tell.
type NeighbourHistoryView struct {
	ReplicaSet  string    `json:"replicaSet"`
	Source      string    `json:"source,omitempty"`
	Unavailable string    `json:"unavailable,omitempty"`
	LastSeen    time.Time `json:"lastSeen,omitzero"`
	NoneSince   bool      `json:"noneSince,omitzero"`
}

type neighbourHealth struct{ source metrics.Source }

// NewNeighbourHealth returns the neighbour_health template, reading source's
// history for a Deployment with no pod left.
func NewNeighbourHealth(source metrics.Source) Template {
	return neighbourHealth{source: orNone(source)}
}

func (neighbourHealth) Name() string { return NeighbourHealth }

func (neighbourHealth) Description() string {
	return "How the other Deployments and StatefulSets in the target's namespace run: how many of their pods are ready, which of their pods failed, how, and between which times that began, from the pods' status; and, for a Deployment with no pod left, when the metrics history last saw its pods since the target's rollout."
}

func (neighbourHealth) Params() []string { return nil }

// neighbour is one workload beside the target, with what its pods show.
type neighbour struct {
	view NeighbourView
	// newest is a Deployment's newest ReplicaSet, which a history reads.
	newest *appsv1.ReplicaSet
}

func (h neighbourHealth) Collect(ctx context.Context, c client.Reader, w *workload.Workload, _ map[string]string) (Item, error) {
	ns := client.InNamespace(w.Target.Namespace)
	var (
		deployments  appsv1.DeploymentList
		statefulSets appsv1.StatefulSetList
		replicaSets  appsv1.ReplicaSetList
		pods         corev1.PodList
	)
	for _, list := range []client.ObjectList{&deployments, &statefulSets, &replicaSets, &pods} {
		if err := c.List(ctx, list, ns); err != nil {
			return Item{}, err
		}
	}

	byKey := map[string]*neighbour{}
	key := func(kind, name string) string { return kind + "/" + name }
	for i := range deployments.Items {
		d := &deployments.Items[i]
		if d.Name == w.Target.Name {
			continue
		}
		byKey[key("Deployment", d.Name)] = &neighbour{view: NeighbourView{
			Kind: "Deployment", Name: d.Name, Replicas: replicasOf(d.Spec.Replicas), Ready: d.Status.ReadyReplicas,
		}}
	}
	for i := range statefulSets.Items {
		s := &statefulSets.Items[i]
		byKey[key("StatefulSet", s.Name)] = &neighbour{view: NeighbourView{
			Kind: "StatefulSet", Name: s.Name, Replicas: replicasOf(s.Spec.Replicas), Ready: s.Status.ReadyReplicas,
		}}
	}
	// Each ReplicaSet's Deployment, and each Deployment's newest ReplicaSet.
	deploymentOf := map[string]string{}
	for i := range replicaSets.Items {
		rs := &replicaSets.Items[i]
		owner := metav1.GetControllerOf(rs)
		if owner == nil || owner.Kind != "Deployment" {
			continue
		}
		deploymentOf[rs.Name] = owner.Name
		n, ok := byKey[key("Deployment", owner.Name)]
		if ok && (n.newest == nil || revisionOf(rs) > revisionOf(n.newest)) {
			n.newest = rs
		}
	}
	for i := range pods.Items {
		p := &pods.Items[i]
		if p.DeletionTimestamp != nil {
			continue
		}
		owner := metav1.GetControllerOf(p)
		if owner == nil {
			continue
		}
		var n *neighbour
		switch owner.Kind {
		case "ReplicaSet":
			n = byKey[key("Deployment", deploymentOf[owner.Name])]
		case "StatefulSet":
			n = byKey[key("StatefulSet", owner.Name)]
		}
		if n == nil {
			continue
		}
		n.view.Pods++
		n.view.Failures = append(n.view.Failures, podFailures(p)...)
	}

	view := NeighbourHealthView{}
	since, known, err := rolloutSince(ctx, w)
	if err != nil {
		return Item{}, err
	}
	if known {
		view.Since = since.Add(-time.Minute)
	}
	for _, k := range slices.Sorted(maps.Keys(byKey)) {
		n := byKey[k]
		if n.view.Kind == "Deployment" && n.view.Pods == 0 && n.newest != nil {
			hist := h.history(ctx, w.Target.Namespace, n.newest.Name, view.Since)
			n.view.History = &hist
		}
		view.Workloads = append(view.Workloads, n.view)
	}
	view.TotalWorkloads = len(view.Workloads)
	slices.SortStableFunc(view.Workloads, func(a, b NeighbourView) int {
		return cmp.Compare(neighbourRank(a), neighbourRank(b))
	})
	truncated := len(view.Workloads) > maxNeighbours
	if truncated {
		view.Workloads = view.Workloads[:maxNeighbours]
	}
	data, err := json.Marshal(view, json.Deterministic(true))
	if err != nil {
		return Item{}, err
	}
	return Item{Data: data, Truncated: truncated}, nil
}

// history is when the metrics history last saw the pods of ReplicaSet rs
// since since. A source that has none of them since then, or saw them last
// before it, says so; one that can't answer, or failed, says why, and the
// pods' status still stands.
func (h neighbourHealth) history(ctx context.Context, namespace, rs string, since time.Time) NeighbourHistoryView {
	out := NeighbourHistoryView{ReplicaSet: rs}
	if since.IsZero() {
		out.Unavailable = "the target's rollout time is unknown, so there is no time to read the history from"
		return out
	}
	rec, err := h.source.History(ctx, metrics.ReplicaSet{Namespace: namespace, Name: rs}, since)
	if err != nil {
		out.Unavailable = bounded("the metrics history couldn't be read: "+err.Error(), maxMessageBytes)
		return out
	}
	out.Source = rec.Source
	switch {
	case rec.Answered() && !rec.SeenUntil.Before(since):
		out.LastSeen = rec.SeenUntil
	case rec.Answered(), rec.Unavailable == metrics.NotInHistory(rs):
		out.NoneSince = true
	default:
		out.Unavailable = rec.Unavailable
	}
	return out
}

// podFailures are what p's status shows wrong, each with when it began, as
// far as the status dates it.
func podFailures(p *corev1.Pod) []NeighbourFailureView {
	started := p.CreationTimestamp.UTC()
	if p.Status.StartTime != nil {
		started = p.Status.StartTime.UTC()
	}
	var out []NeighbourFailureView
	ready := podReady(p)
	restarted := false
	for _, cs := range append(slices.Clone(p.Status.InitContainerStatuses), p.Status.ContainerStatuses...) {
		t := cs.LastTerminationState.Terminated
		if cs.RestartCount == 0 || t == nil || t.Reason == "Completed" {
			continue
		}
		restarted = true
		f := NeighbourFailureView{Pod: p.Name, What: cs.Name + " " + bounded(t.Reason, maxReasonBytes)}
		if cs.RestartCount == 1 {
			f.BeganAfter, f.BeganBy = t.FinishedAt.UTC(), t.FinishedAt.UTC()
		} else {
			f.What += ", restarted " + strconv.Itoa(int(cs.RestartCount)) + " times"
			f.BeganAfter, f.BeganBy = started, t.StartedAt.UTC()
		}
		if ready && cs.State.Running != nil {
			f.Recovered = cs.State.Running.StartedAt.UTC()
		}
		out = append(out, f)
	}
	if p.Status.Phase == corev1.PodSucceeded || ready {
		return out
	}
	// Not ready since its Ready condition last changed, or since it was made
	// when it has none. With a container that died, it may have been ready
	// and not ready again since it started.
	since := p.CreationTimestamp.UTC()
	for _, cond := range p.Status.Conditions {
		if cond.Type == corev1.PodReady && !cond.LastTransitionTime.IsZero() {
			since = cond.LastTransitionTime.UTC()
		}
	}
	f := NeighbourFailureView{Pod: p.Name, What: "not ready", BeganAfter: since, BeganBy: since}
	if why := waitingReason(p); why != "" {
		f.What += " (" + why + ")"
	}
	if restarted {
		f.BeganAfter = started
	}
	return append(out, f)
}

func podReady(p *corev1.Pod) bool {
	for _, cond := range p.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

// waitingReason is why the first container that waits does, if one does.
func waitingReason(p *corev1.Pod) string {
	for _, cs := range append(slices.Clone(p.Status.InitContainerStatuses), p.Status.ContainerStatuses...) {
		if cs.State.Waiting != nil && cs.State.Waiting.Reason != "" {
			return cs.Name + " " + bounded(cs.State.Waiting.Reason, maxReasonBytes)
		}
	}
	return ""
}

// neighbourRank orders neighbours for truncation: failing, then healthy.
func neighbourRank(n NeighbourView) int {
	if len(n.Failures) > 0 || n.Ready < n.Replicas || (n.History != nil && !n.History.NoneSince) {
		return 0
	}
	return 1
}

func replicasOf(r *int32) int32 {
	if r == nil {
		return 1
	}
	return *r
}

func revisionOf(rs *appsv1.ReplicaSet) int64 {
	n, _ := strconv.ParseInt(rs.Annotations[revisionAnnotation], 10, 64)
	return n
}

// rolloutSince is when the target's current revision rolled out: when its
// ReplicaSet was made, or when a later template change took it up again.
// False when Kubernetes keeps no current revision.
func rolloutSince(ctx context.Context, w *workload.Workload) (time.Time, bool, error) {
	current, _, err := currentAndPrior(ctx, w)
	if err != nil || current == nil {
		return time.Time{}, false, err
	}
	return rolledOut(w, current), true, nil
}

// currentAndPrior are the target's current revision and the newest one
// before it, each nil when Kubernetes keeps none.
func currentAndPrior(ctx context.Context, w *workload.Workload) (current, prior *workload.Revision, err error) {
	revisions, err := w.Revisions(ctx)
	if err != nil {
		return nil, nil, err
	}
	for i := range revisions {
		r := &revisions[i]
		switch {
		case r.Number == w.Revision && w.Revision > 0:
			current = r
		case r.Number > 0 && r.Number < w.Revision && (prior == nil || r.Number > prior.Number):
			prior = r
		}
	}
	return current, prior, nil
}

// rolledOut is when the current revision rolled out: when its ReplicaSet was
// made, or when a later template change took it up again.
func rolledOut(w *workload.Workload, current *workload.Revision) time.Time {
	since := current.Object.CreationTimestamp.UTC()
	if w.WrittenAt.After(since) {
		since = w.WrittenAt
	}
	return since
}
