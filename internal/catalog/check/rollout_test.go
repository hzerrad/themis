package check_test

import (
	"encoding/json/v2"
	"strings"
	"testing"
	"time"

	"github.com/hzerrad/themis/internal/catalog"
	"github.com/hzerrad/themis/internal/catalog/check"
	"github.com/hzerrad/themis/internal/catalog/evidence"
)

var (
	rolloutAt = time.Date(2026, 10, 27, 9, 0, 0, 0, time.UTC)
	now       = rolloutAt.Add(20 * time.Minute)
)

func item(t *testing.T, id, template string, view any) evidence.Item {
	t.Helper()
	data, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	return evidence.Item{ID: id, Template: template, Data: data}
}

// history is scenario 1's: revision 2 lowered the memory limit.
func history() evidence.RolloutHistoryView {
	return evidence.RolloutHistoryView{
		Deployment: evidence.DeploymentView{Name: "checkout", Revision: "2"},
		Revisions: []evidence.RevisionView{
			{ReplicaSet: "checkout-7d9f8b6c4", Revision: "2", Current: true, CreatedAt: rolloutAt, Replicas: 1},
			{ReplicaSet: "checkout-5c6a1e2f3", Revision: "1", CreatedAt: rolloutAt.Add(-7 * 24 * time.Hour), Replicas: 3, ReadyReplicas: 3},
		},
		Change: &evidence.TemplateChangeView{From: "1", To: "2", App: []string{"the memory limit of container app changed from 256Mi to 64Mi"}},
	}
}

func healthyPod(name, revision string) evidence.PodView {
	return evidence.PodView{Name: name, Revision: revision, Phase: "Running", Ready: true, Containers: []evidence.ContainerView{
		{Name: "app", Ready: true, State: &evidence.StateView{Status: "running"}},
	}}
}

func oomPod() evidence.PodView {
	exit := int32(137)
	return evidence.PodView{Name: "checkout-7d9f8b6c4-x2kqp", Revision: "2", Phase: "Running", Containers: []evidence.ContainerView{{
		Name: "app", RestartCount: 7,
		State:           &evidence.StateView{Status: "waiting", Reason: "CrashLoopBackOff"},
		LastTermination: &evidence.StateView{Status: "terminated", Reason: "OOMKilled", ExitCode: &exit, FinishedAt: rolloutAt.Add(14 * time.Minute)},
	}}}
}

func pods(p ...evidence.PodView) evidence.PodStatesView {
	return evidence.PodStatesView{Pods: p, TotalPods: len(p)}
}

func events(e ...evidence.EventView) evidence.TargetEventsView {
	return evidence.TargetEventsView{Events: e, TotalEvents: len(e)}
}

var backOff = evidence.EventView{
	Object: "Pod/checkout-7d9f8b6c4-x2kqp", Type: "Warning", Reason: "BackOff",
	FirstSeen: rolloutAt.Add(90 * time.Second), LastSeen: rolloutAt.Add(14 * time.Minute),
}

// scenario1 is the bad rollout: revision 2 is OOMKilled, revision 1 serves.
func scenario1(t *testing.T) evidence.Bundle {
	return evidence.Bundle{Items: []evidence.Item{
		item(t, "rh", evidence.RolloutHistory, history()),
		item(t, "ps", evidence.PodStates, pods(oomPod(),
			healthyPod("checkout-5c6a1e2f3-a1b2c", "1"), healthyPod("checkout-5c6a1e2f3-d3e4f", "1"))),
		item(t, "ev", evidence.TargetEvents, events(
			evidence.EventView{Object: "Deployment/checkout", Type: "Normal", Reason: "ScalingReplicaSet", FirstSeen: rolloutAt, LastSeen: rolloutAt},
			backOff,
		)),
	}}
}

func without(b evidence.Bundle, template string) evidence.Bundle {
	var out evidence.Bundle
	for _, it := range b.Items {
		if it.Template != template {
			out.Items = append(out.Items, it)
		}
	}
	return out
}

func replace(t *testing.T, b evidence.Bundle, template string, view any) evidence.Bundle {
	t.Helper()
	out := without(b, template)
	out.Items = append(out.Items, item(t, template+"-2", template, view))
	return out
}

// themis is every check Themis ships, and rollout those the rollout-regression
// pack's profile runs, as the catalog compiles them.
var themis, rollout = func() (check.List, check.List) {
	c, err := catalog.Themis(nil)
	if err != nil {
		panic(err)
	}
	p, ok := c.Profile("rollout-regression")
	if !ok {
		panic("no rollout-regression pack")
	}
	return c.Checks, c.Checks.For(p.Checks)
}()

// run evaluates the check named name on b, as of now.
func run(name string, b evidence.Bundle) check.Result { return runAt(name, b, now) }

func runAt(name string, b evidence.Bundle, at time.Time) check.Result {
	c, ok := themis.Get(name)
	if !ok {
		panic("no check " + name)
	}
	return check.List{c}.Evaluate(b, at)[0]
}

func assertTruth(t *testing.T, r check.Result, want check.Truth) {
	t.Helper()
	if r.Value != want {
		t.Errorf("%s = %s (%s), want %s", r.Name, r.Value, r.Reason, want)
	}
	if r.Reason == "" {
		t.Errorf("%s has no reason", r.Name)
	}
}

func TestOOMKilledNewRevision(t *testing.T) {
	b := scenario1(t)
	r := run("oom_killed_new_revision", b)
	assertTruth(t, r, check.True)
	if len(r.EvidenceIDs) == 0 || r.EvidenceIDs[0] != "ps" {
		t.Errorf("EvidenceIDs = %v, want ps", r.EvidenceIDs)
	}

	crashed := oomPod()
	crashed.Containers[0].LastTermination.Reason = "Error"
	assertTruth(t, run("oom_killed_new_revision", replace(t, b, evidence.PodStates, pods(crashed))), check.False)

	// Only the old revision was OOMKilled: not the new revision's doing.
	old := oomPod()
	old.Revision = "1"
	assertTruth(t, run("oom_killed_new_revision", replace(t, b, evidence.PodStates, pods(old, healthyPod("checkout-7d9f8b6c4-ab12c", "2")))), check.False)

	assertTruth(t, run("oom_killed_new_revision", without(b, evidence.PodStates)), check.Unknown)
	assertTruth(t, run("oom_killed_new_revision", replace(t, b, evidence.PodStates, pods())), check.Unknown)
}

func TestFailureOnsetAfterRollout(t *testing.T) {
	b := scenario1(t)
	assertTruth(t, run("failure_onset_after_rollout", b), check.True)

	// The crash loop predates the rollout (scenario 3).
	early := evidence.EventView{
		Object: "Pod/checkout-5c6a1e2f3-a1b2c", Type: "Warning", Reason: "BackOff",
		FirstSeen: rolloutAt.Add(-3 * time.Hour), LastSeen: rolloutAt,
	}
	assertTruth(t, run("failure_onset_after_rollout", replace(t, b, evidence.TargetEvents, events(backOff, early))), check.False)

	// A warning before the rollout about a pod of revision 1 counts only if
	// the pod didn't recover from it: ready since, its container running from
	// before the warning, and the warning over before the rollout.
	blip := evidence.EventView{
		Object: "Pod/checkout-5c6a1e2f3-a1b2c", Type: "Warning", Reason: "Unhealthy",
		FirstSeen: rolloutAt.Add(-11 * time.Minute), LastSeen: rolloutAt.Add(-10 * time.Minute),
	}
	podStartedAt := func(started time.Time) evidence.PodView {
		p := healthyPod("checkout-5c6a1e2f3-a1b2c", "1")
		p.Containers = []evidence.ContainerView{{Name: "app", Ready: true, State: &evidence.StateView{Status: "running", StartedAt: started}}}
		return p
	}
	onset := func(p evidence.PodView, e evidence.EventView) evidence.Bundle {
		return replace(t, replace(t, b, evidence.TargetEvents, events(backOff, e)), evidence.PodStates, pods(oomPod(), p))
	}
	for _, tt := range []struct {
		name  string
		pod   evidence.PodView
		event evidence.EventView
		want  check.Truth
	}{
		{"recovered from a blip", podStartedAt(rolloutAt.Add(-24 * time.Hour)), blip, check.True},
		{"restarted after the warning", podStartedAt(rolloutAt.Add(-5 * time.Minute)), blip, check.False},
		{
			"warned until after the rollout", podStartedAt(rolloutAt.Add(-24 * time.Hour)),
			evidence.EventView{Object: blip.Object, Type: "Warning", Reason: "Unhealthy", FirstSeen: blip.FirstSeen, LastSeen: rolloutAt.Add(time.Minute)},
			check.False,
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertTruth(t, run("failure_onset_after_rollout", onset(tt.pod, tt.event)), tt.want)
		})
	}

	assertTruth(t, run("failure_onset_after_rollout", without(b, evidence.RolloutHistory)), check.Unknown)

	// Anyone may write an event: one the pods don't bear out, ready and never
	// restarted, can't make it true.
	healthy := replace(t, b, evidence.PodStates, pods(healthyPod("checkout-7d9f8b6c4-x2kqp", "2")))
	assertTruth(t, run("failure_onset_after_rollout", healthy), check.Unknown)

	// Without the events an earlier failure could be hiding there: the pods
	// alone can't make it true, though they can still show it false.
	assertTruth(t, run("failure_onset_after_rollout", without(b, evidence.TargetEvents)), check.Unknown)
	crashedBefore := oomPod()
	crashedBefore.Containers[0].LastTermination.FinishedAt = rolloutAt.Add(-time.Hour)
	assertTruth(t, run("failure_onset_after_rollout", replace(t, without(b, evidence.TargetEvents), evidence.PodStates, pods(crashedBefore))), check.False)
}

// A Deployment's first revision replaced none: its creation is no rollout to
// blame, nor one recent, and there is nothing healthy to go back to.
func TestFirstRevision(t *testing.T) {
	h := history()
	h.Revisions = h.Revisions[:1]
	b := replace(t, scenario1(t), evidence.RolloutHistory, h)
	for _, name := range []string{"failure_onset_after_rollout", "rollout_recent", "earlier_revision_healthy", "failures_came_with_rollout"} {
		assertTruth(t, run(name, b), check.False)
	}
	if r := run("earlier_revision_healthy", b); r.Reason != "checkout has no earlier revision to roll back to" {
		t.Errorf("reason = %q, want it to say there is nothing to roll back to", r.Reason)
	}
}

// A failure without a time could predate the rollout (Review Focus 5).
func TestTimelinePredicates_UnknownOnMissingTimestamps(t *testing.T) {
	undated := evidence.EventView{Object: "Pod/checkout-7d9f8b6c4-x2kqp", Type: "Warning", Reason: "BackOff"}
	crashed := oomPod()
	crashed.Containers[0].LastTermination.FinishedAt = time.Time{}
	b := replace(t, replace(t, scenario1(t), evidence.TargetEvents, events(undated)), evidence.PodStates, pods(crashed))

	assertTruth(t, run("failure_onset_after_rollout", b), check.Unknown)

	h := history()
	h.Revisions[0].CreatedAt = time.Time{}
	assertTruth(t, runAt("rollout_recent", replace(t, scenario1(t), evidence.RolloutHistory, h), now), check.Unknown)
}

func TestFailureOnsetAfterRollout_NoFailureSeen(t *testing.T) {
	b := replace(t, replace(t, scenario1(t), evidence.TargetEvents, events()), evidence.PodStates, pods(healthyPod("checkout-7d9f8b6c4-x2kqp", "2")))
	assertTruth(t, run("failure_onset_after_rollout", b), check.Unknown)
}

func TestRolloutRecent(t *testing.T) {
	b := scenario1(t)
	assertTruth(t, runAt("rollout_recent", b, now), check.True)
	assertTruth(t, runAt("rollout_recent", b, now.Add(24*time.Hour)), check.False)
	assertTruth(t, runAt("rollout_recent", without(b, evidence.RolloutHistory), now), check.Unknown)
}

func TestEarlierRevisionHealthy(t *testing.T) {
	b := scenario1(t)
	assertTruth(t, run("earlier_revision_healthy", b), check.True)

	// Both revisions fail (scenario 2).
	old := oomPod()
	old.Name, old.Revision = "checkout-5c6a1e2f3-a1b2c", "1"
	assertTruth(t, run("earlier_revision_healthy", replace(t, b, evidence.PodStates, pods(oomPod(), old))), check.False)

	assertTruth(t, run("earlier_revision_healthy", without(b, evidence.RolloutHistory)), check.Unknown)
}

// The prior revision was scaled down, so only its ReplicaSet is left: without
// a history of its pods, nothing tells how it ran.
func TestEarlierRevisionHealthy_ScaledDown(t *testing.T) {
	h := history()
	h.Revisions[1].Replicas, h.Revisions[1].ReadyReplicas = 0, 0
	b := replace(t, replace(t, scenario1(t), evidence.RolloutHistory, h), evidence.PodStates, pods(oomPod()))
	for _, name := range []string{"earlier_revision_healthy", "failures_came_with_rollout"} {
		r := run(name, b)
		assertTruth(t, r, check.Unknown)
		if r.Reason != "no metrics history" {
			t.Errorf("%s reason = %q, want it to say there is no metrics history", name, r.Reason)
		}
	}
	none := health(evidence.RevisionRecordView{Revision: "2", Current: true, SeenFrom: rolloutAt})
	assertTruth(t, run("earlier_revision_healthy", with(t, b, none)), check.Unknown)
}

// health is what the metrics history says of revision 1 and 2's pods.
func health(records ...evidence.RevisionRecordView) evidence.RevisionHealthView {
	for i := range records {
		records[i].Source = "prometheus"
	}
	return evidence.RevisionHealthView{Revisions: records}
}

func with(t *testing.T, b evidence.Bundle, h evidence.RevisionHealthView) evidence.Bundle {
	t.Helper()
	return replace(t, b, evidence.RevisionHealth, h)
}

// scaledDown is scenario 1 once revision 1's pods are gone, with what the
// metrics history says of both revisions: revision 2's first OOM kill came
// 14 minutes after its rollout, at its pod's last end.
func scaledDown(t *testing.T, earlier evidence.RevisionRecordView) evidence.Bundle {
	t.Helper()
	b := replace(t, scenario1(t), evidence.PodStates, pods(oomPod()))
	current := evidence.RevisionRecordView{
		Revision: "2", Current: true, SeenFrom: rolloutAt.Add(30 * time.Second), SeenUntil: now,
		Restarts: 7, FirstRestartAt: rolloutAt.Add(14 * time.Minute), OOMKilled: 1, FirstOOMKillAt: rolloutAt.Add(14 * time.Minute),
	}
	earlier.Revision = "1"
	return with(t, b, health(current, earlier))
}

// Once its pods are gone, the history says how the earlier revision ran.
func TestEarlierRevisionHealthy_FromHistory(t *testing.T) {
	week := rolloutAt.Add(-7 * 24 * time.Hour)
	healthy := evidence.RevisionRecordView{SeenFrom: week, SeenUntil: rolloutAt.Add(5 * time.Minute)}
	r := run("earlier_revision_healthy", scaledDown(t, healthy))
	assertTruth(t, r, check.True)
	if !strings.Contains(r.Reason, "revision 1 ran 168h5m0s with no restart or OOM kill") {
		t.Errorf("reason = %q, want how long revision 1 ran", r.Reason)
	}

	oom := healthy
	oom.Restarts, oom.FirstRestartAt, oom.OOMKilled, oom.FirstOOMKillAt = 2, week.Add(time.Hour), 1, week.Add(time.Hour)
	assertTruth(t, run("earlier_revision_healthy", scaledDown(t, oom)), check.False)

	crashed := healthy
	crashed.Restarts, crashed.FirstRestartAt = 1, week.Add(time.Hour)
	assertTruth(t, run("earlier_revision_healthy", scaledDown(t, crashed)), check.False)

	// Pods still there decide, whatever the history says.
	b := with(t, scenario1(t), health(oom))
	assertTruth(t, run("earlier_revision_healthy", b), check.True)
}

func TestFailuresCameWithRollout(t *testing.T) {
	week := rolloutAt.Add(-7 * 24 * time.Hour)
	seen := func(from, until time.Time) evidence.RevisionRecordView {
		return evidence.RevisionRecordView{SeenFrom: from, SeenUntil: until}
	}
	// Revision 1's pods run healthy beside revision 2's failing one.
	assertTruth(t, run("failures_came_with_rollout", scenario1(t)), check.True)
	// Revision 1's pods fail too.
	old := oomPod()
	old.Name, old.Revision = "checkout-5c6a1e2f3-a1b2c", "1"
	assertTruth(t, run("failures_came_with_rollout", replace(t, scenario1(t), evidence.PodStates, pods(oomPod(), old))), check.False)

	tests := []struct {
		name    string
		earlier evidence.RevisionRecordView
		want    check.Truth
	}{
		// Revision 2 failed 14 minutes in; revision 1 ran a week.
		{"the earlier ran longer", seen(week, rolloutAt.Add(5*time.Minute)), check.True},
		// Revision 1's pods ran on past revision 2's first failure.
		{"the earlier ran while it failed", seen(rolloutAt.Add(-10*time.Minute), rolloutAt.Add(20*time.Minute)), check.True},
		// The history has a minute of revision 1, less than the 90 seconds
		// revision 2 ran before its pod's first BackOff: no reason to think
		// revision 1 better.
		{"the current ran as long", seen(rolloutAt.Add(-30*time.Second), rolloutAt.Add(30*time.Second)), check.False},
		{"the earlier failed too", evidence.RevisionRecordView{SeenFrom: week, SeenUntil: rolloutAt, Restarts: 3, FirstRestartAt: week.Add(time.Hour)}, check.False},
		{"no history of the earlier", evidence.RevisionRecordView{Unavailable: "Prometheus has no pods of it"}, check.Unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertTruth(t, run("failures_came_with_rollout", scaledDown(t, tt.earlier)), tt.want)
		})
	}

	// With nothing of revision 1, revision 2 is compared with itself. It ran
	// 14 minutes before its first OOM kill: a run that started after that
	// and failed sooner shows something since brought the failures; a kill
	// at the end of its first run, as long, can't tell.
	gone := evidence.RevisionRecordView{Unavailable: "Prometheus has no pods of it"}
	runFrom := func(start, end time.Duration) evidence.PodView {
		p := oomPod()
		p.Containers[0].RestartCount = 1
		p.Containers[0].LastTermination.StartedAt = rolloutAt.Add(start)
		p.Containers[0].LastTermination.FinishedAt = rolloutAt.Add(end)
		return p
	}
	for _, tt := range []struct {
		name string
		pod  evidence.PodView
		want check.Truth
	}{
		{"fails sooner since its first failure", runFrom(16*time.Minute, 18*time.Minute), check.False},
		{"killed only at the end of its first run", runFrom(time.Minute, 14*time.Minute), check.Unknown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertTruth(t, run("failures_came_with_rollout", replace(t, scaledDown(t, gone), evidence.PodStates, pods(tt.pod))), tt.want)
		})
	}

	// A failure dated before the rollout wasn't brought by it.
	early := oomPod()
	early.Containers[0].RestartCount = 1
	early.Containers[0].LastTermination.FinishedAt = rolloutAt.Add(-time.Minute)
	b := replace(t, scaledDown(t, seen(week, rolloutAt)), evidence.PodStates, pods(early))
	b = with(t, b, health(evidence.RevisionRecordView{Revision: "2", Current: true, SeenFrom: rolloutAt}, evidence.RevisionRecordView{Revision: "1", SeenFrom: week, SeenUntil: rolloutAt}))
	assertTruth(t, run("failures_came_with_rollout", b), check.False)

	// Nothing failing: nothing to say the rollout brought.
	healthy := replace(t, scaledDown(t, seen(week, rolloutAt)), evidence.PodStates, pods(healthyPod("checkout-7d9f8b6c4-x2kqp", "2")))
	assertTruth(t, run("failures_came_with_rollout", healthy), check.Unknown)
}

// A rollout that changed what the pods run may have brought a failure; one
// that changed only their labels and annotations, such as a restart, can't
// have, however the versions ran: a rollback would undo nothing they run.
func TestRolloutChangedTheApp(t *testing.T) {
	restart := history()
	restart.Change = &evidence.TemplateChangeView{From: "1", To: "2", Metadata: []string{"the annotation kubectl.kubernetes.io/restartedAt was added"}}
	same := history()
	same.Change = &evidence.TemplateChangeView{From: "1", To: "2"}
	unsaid := history()
	unsaid.Change = nil
	for _, tt := range []struct {
		name   string
		h      evidence.RolloutHistoryView
		want   check.Truth
		reason string
	}{
		{"the memory limit", history(), check.True, "revision 2 changed what its pods run (the memory limit of container app changed from 256Mi to 64Mi)"},
		{"a restart", restart, check.False, "revision 2 changed only its pods' labels and annotations (the annotation kubectl.kubernetes.io/restartedAt was added), nothing they run"},
		{"the same template", same, check.False, "revisions 1 and 2 have the same pod template"},
		{"not said", unsaid, check.Unknown, "the rollout history doesn't say what revision 2 changed from revision 1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			b := replace(t, scenario1(t), evidence.RolloutHistory, tt.h)
			r := run("rollout_changed_the_app", b)
			assertTruth(t, r, tt.want)
			if r.Reason != tt.reason {
				t.Errorf("reason = %q, want %q", r.Reason, tt.reason)
			}
			// Revision 1's pods run healthy beside revision 2's failing one,
			// and still the rollout brought nothing it didn't change.
			if got := run("failures_came_with_rollout", b).Value; tt.want == check.False && got != check.False {
				t.Errorf("failures_came_with_rollout = %s, want false", got)
			}
		})
	}
}

// Once the earlier version's pods are gone, how much of its limit each
// version used over the same time since it started decides, for OOM kills
// and for throttling: the current one using more than measurement noise
// beyond what the one before used at that age and in its last that long
// brought them; no more than either, more demand did.
func TestRolloutBroughtIt_UseAtTheSameAge(t *testing.T) {
	share := func(v float64) *float64 { return &v }
	week := rolloutAt.Add(-7 * 24 * time.Hour)
	tests := []struct {
		name        string
		first, last *float64
		now         float64
		want        check.Truth
		says        string
	}{
		{"about half as much before", share(0.45), share(0.47), 0.96, check.True, "uses more of its LIMIT than revision 1 did"},
		{"as much at the same age", share(0.6), share(0.61), 0.64, check.False, "as much of its LIMIT as revision 1 did at the same age"},
		{"at the noise, the same", share(0.5), share(0.5), 0.55, check.False, "at the same age, within measurement noise (5% of the limit)"},
		{"past the noise, more", share(0.5), share(0.5), 0.551, check.True, "by more than measurement noise (5% of the limit)"},
		{"climbing before the rollout", share(0.55), share(0.9), 0.93, check.False, "revision 1 had come to use as much of its LIMIT before the rollout"},
		{"climbing, and more still", share(0.4), share(0.6), 0.97, check.True, "uses more of its LIMIT"},
		{"its start is past the history", nil, share(0.47), 0.96, check.True, "against 47% in revision 1's last 20m"},
		{"its start is past the history, and it used as much", nil, share(0.92), 0.95, check.False, "had come to use as much"},
	}
	for _, tt := range tests {
		earlier := []evidence.UseView{{Container: "app", First: tt.first, Last: tt.last}}
		current := []evidence.UseView{{Container: "app", First: share(tt.now)}, {Container: "sidecar", First: share(0.1)}}
		t.Run("memory, "+tt.name, func(t *testing.T) {
			b := scaledDown(t, evidence.RevisionRecordView{SeenFrom: week, SeenUntil: rolloutAt.Add(5 * time.Minute), Memory: earlier})
			h := health(
				evidence.RevisionRecordView{
					Revision: "2", Current: true, SeenFrom: rolloutAt.Add(30 * time.Second), SeenUntil: now,
					Restarts: 7, FirstRestartAt: rolloutAt.Add(14 * time.Minute), OOMKilled: 1, FirstOOMKillAt: rolloutAt.Add(14 * time.Minute), Memory: current,
				},
				evidence.RevisionRecordView{Revision: "1", SeenFrom: week, SeenUntil: rolloutAt.Add(5 * time.Minute), Memory: earlier})
			h.ComparedAge = "20m"
			r := run("failures_came_with_rollout", with(t, b, h))
			assertTruth(t, r, tt.want)
			if says := strings.ReplaceAll(tt.says, "LIMIT", "memory limit"); !strings.Contains(r.Reason, says) {
				t.Errorf("reason = %q, want it to say %q", r.Reason, says)
			}
		})
		t.Run("CPU, "+tt.name, func(t *testing.T) {
			h := health(
				evidence.RevisionRecordView{
					Revision: "2", Current: true, SeenFrom: rolloutAt.Add(30 * time.Second), SeenUntil: now,
					FirstThrottledAt: rolloutAt.Add(5 * time.Minute), CPU: current,
				},
				evidence.RevisionRecordView{Revision: "1", SeenFrom: week, SeenUntil: rolloutAt.Add(2 * time.Minute), CPU: earlier})
			h.ComparedAge = "20m"
			r := run("throttling_came_with_rollout", with(t, scenario1(t), h))
			assertTruth(t, r, tt.want)
			if says := strings.ReplaceAll(tt.says, "LIMIT", "CPU limit"); !strings.Contains(r.Reason, says) {
				t.Errorf("reason = %q, want it to say %q", r.Reason, says)
			}
		})
	}

	// The whole reason, once.
	b := scaledDown(t, evidence.RevisionRecordView{})
	h := health(
		evidence.RevisionRecordView{
			Revision: "2", Current: true, SeenFrom: rolloutAt, SeenUntil: now, OOMKilled: 1, FirstOOMKillAt: rolloutAt.Add(14 * time.Minute),
			Memory: []evidence.UseView{{Container: "app", First: share(0.96)}},
		},
		evidence.RevisionRecordView{
			Revision: "1", SeenFrom: week, SeenUntil: rolloutAt.Add(5 * time.Minute),
			Memory: []evidence.UseView{{Container: "app", First: share(0.45), Last: share(0.47)}},
		})
	h.ComparedAge = "20m"
	want := "revision 2 changed what its pods run (the memory limit of container app changed from 256Mi to 64Mi), and uses more of its memory limit " +
		"than revision 1 did, by more than measurement noise (5% of the limit): app used 96% of its memory limit on average in revision 2's first 20m, " +
		"against 45% in revision 1's first 20m and 47% in its last 20m, in prometheus's history"
	if r := run("failures_came_with_rollout", with(t, b, h)); r.Reason != want {
		t.Errorf("reason = %q\nwant %q", r.Reason, want)
	}
}

func TestGitOpsManaged(t *testing.T) {
	b := scenario1(t)
	assertTruth(t, run("gitops_managed", b), check.False)

	argo := history()
	argo.Deployment.Markers = map[string]string{"argocd.argoproj.io/tracking-id": "shop:apps/Deployment:shop/checkout"}
	assertTruth(t, run("gitops_managed", replace(t, b, evidence.RolloutHistory, argo)), check.True)

	flux := history()
	flux.Deployment.Managers = []string{"kube-controller-manager", "kustomize-controller"}
	assertTruth(t, run("gitops_managed", replace(t, b, evidence.RolloutHistory, flux)), check.True)

	assertTruth(t, run("gitops_managed", without(b, evidence.RolloutHistory)), check.Unknown)
}

func TestRollout_EveryResultCitesEvidence(t *testing.T) {
	results := rollout.Evaluate(scenario1(t), now)
	names := map[string]bool{}
	for _, r := range results {
		if r.Name == "" || r.Version == "" {
			t.Errorf("result without name or version: %+v", r)
		}
		if names[r.Name] {
			t.Errorf("%s evaluated twice", r.Name)
		}
		names[r.Name] = true
		if r.Value != check.Unknown && len(r.EvidenceIDs) == 0 {
			t.Errorf("%s = %s cites no evidence", r.Name, r.Value)
		}
	}
	if len(results) != 11 {
		t.Errorf("Evaluate returned %d results, want 11", len(results))
	}
}

func TestTruth_String(t *testing.T) {
	for truth, want := range map[check.Truth]string{check.True: "true", check.False: "false", check.Unknown: "unknown"} {
		if truth.String() != want {
			t.Errorf("String() = %q, want %q", truth.String(), want)
		}
	}
	var zero check.Truth
	if zero != check.Unknown {
		t.Error("the zero Truth is not Unknown")
	}
}

func TestTruth_JSON(t *testing.T) {
	b, err := json.Marshal([]check.Truth{check.True, check.Unknown})
	if err != nil || string(b) != `["true","unknown"]` {
		t.Errorf("Marshal = %s, %v", b, err)
	}
}

// Rolling out a template seen before reuses its old ReplicaSet: the rollout
// starts when the template changed, not when the ReplicaSet was created.
func TestRolloutTime_ReusedReplicaSet(t *testing.T) {
	h := history()
	h.Revisions[0].CreatedAt = rolloutAt.Add(-48 * time.Hour)
	h.Deployment.TemplateChangedAt = rolloutAt
	b := replace(t, scenario1(t), evidence.RolloutHistory, h)

	assertTruth(t, runAt("rollout_recent", b, now), check.True)
	assertTruth(t, run("failure_onset_after_rollout", b), check.True)
}

func TestConfigChangedBeforeFailure(t *testing.T) {
	cm := func(at time.Time) evidence.ConfigRefView {
		return evidence.ConfigRefView{Kind: evidence.ConfigKindConfigMap, Name: "settings", ChangedAt: at}
	}
	failedAt := rolloutAt.Add(10 * time.Minute)
	crashed := func(restarts int32) evidence.PodStatesView {
		return evidence.PodStatesView{Pods: []evidence.PodView{{Name: "p", Revision: "2", StartedAt: rolloutAt, Containers: []evidence.ContainerView{
			{Name: "app", RestartCount: restarts, LastTermination: &evidence.StateView{Reason: "Error", FinishedAt: failedAt}},
		}}}}
	}
	// A warning event about the pod, three minutes after the rollout.
	early := []evidence.EventView{{Object: "Pod/p", Type: "Warning", Reason: "BackOff", FirstSeen: rolloutAt.Add(3 * time.Minute)}}
	// The kubelet's BackOff event, recorded a second after the container's
	// second end, as the status shows it on its second restart.
	late := []evidence.EventView{{Object: "Pod/p", Type: "Warning", Reason: "BackOff", FirstSeen: failedAt.Add(time.Second)}}
	tests := []struct {
		name   string
		refs   []evidence.ConfigRefView
		want   check.Truth
		reason string
		// restarts are the container's; events, what target_events says.
		restarts int32
		events   []evidence.EventView
	}{
		{"nothing referenced", nil, check.False, "", 0, nil},
		{"changed before the rollout", []evidence.ConfigRefView{cm(rolloutAt.Add(-time.Hour))}, check.False, "", 0, nil},
		{"written with the rollout", []evidence.ConfigRefView{cm(rolloutAt.Add(30 * time.Second))}, check.False, "", 0, nil},
		{"changed between the rollout and the failure", []evidence.ConfigRefView{cm(rolloutAt.Add(5 * time.Minute))}, check.True, "", 0, nil},
		{"changed after the failure", []evidence.ConfigRefView{cm(failedAt.Add(time.Minute))}, check.False, "", 0, nil},
		{"doesn't say when", []evidence.ConfigRefView{cm(time.Time{})}, check.Unknown, "", 0, nil},
		{"required and missing", []evidence.ConfigRefView{{Kind: evidence.ConfigKindConfigMap, Name: "gone", Missing: true}}, check.Unknown, "", 0, nil},
		{"optional and missing", []evidence.ConfigRefView{{Kind: evidence.ConfigKindConfigMap, Name: "gone", Missing: true, Optional: true}}, check.False, "", 0, nil},
		{"a Secret can't be checked", []evidence.ConfigRefView{{Kind: evidence.ConfigKindSecret, Name: "db"}}, check.False, "1 referenced Secret(s) can't be checked", 0, nil},
		// The status dates a container's only failure: an event anyone could
		// write can't move it earlier.
		{"an earlier event the status dates otherwise", []evidence.ConfigRefView{cm(rolloutAt.Add(5 * time.Minute))}, check.True, "", 1, early},
		// A container that restarted many times failed first before its last
		// end: an event about its pod, since it started, dates that.
		{"restarted many times, dated by an event", []evidence.ConfigRefView{cm(rolloutAt.Add(5 * time.Minute))}, check.False, "", 7, early},
		{"restarted twice, its event just after its last end", nil, check.False, "", 2, late},
		{"restarted many times, no event", []evidence.ConfigRefView{cm(rolloutAt.Add(5 * time.Minute))}, check.Unknown, "no failure with a known time", 7, nil},
		// With no ConfigMap referenced, none changed, though the first of
		// failures that have times can't be dated.
		{"nothing referenced, restarted many times, no event", nil, check.False, "reference no ConfigMap", 7, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := evidence.Bundle{Items: []evidence.Item{
				item(t, "cfg", evidence.ReferencedConfig, evidence.ReferencedConfigView{Refs: tt.refs}),
				item(t, "h", evidence.RolloutHistory, history()),
				item(t, "p", evidence.PodStates, crashed(tt.restarts)),
				item(t, "e", evidence.TargetEvents, events(tt.events...)),
			}}
			got := run("config_changed_before_failure", b)
			if got.Value != tt.want {
				t.Errorf("value = %s (%s), want %s", got.Value, got.Reason, tt.want)
			}
			if !strings.Contains(got.Reason, tt.reason) {
				t.Errorf("reason = %q, want it to say %q", got.Reason, tt.reason)
			}
		})
	}
	// Without the list of referenced config, nothing can be said.
	if got := run("config_changed_before_failure", evidence.Bundle{}); got.Value != check.Unknown {
		t.Errorf("without the list: value = %s, want unknown", got.Value)
	}
}

// A failure has ended when every pod of the current revision has run
// healthy since the latest change, here a ConfigMap edited after the
// rollout, and failed only before it.
func TestFailuresOngoing(t *testing.T) {
	exit := int32(78)
	edited := rolloutAt.Add(15 * time.Minute)
	recovered := func(restarts int32) evidence.PodView {
		c := evidence.ContainerView{
			Name: "app", Ready: true, RestartCount: restarts,
			State: &evidence.StateView{Status: "running", StartedAt: rolloutAt.Add(16 * time.Minute)},
		}
		if restarts > 0 {
			c.LastTermination = &evidence.StateView{Status: "terminated", Reason: "Error", ExitCode: &exit, FinishedAt: rolloutAt.Add(12 * time.Minute)}
		}
		return evidence.PodView{Name: "p", Revision: "2", Phase: "Running", Ready: true, Containers: []evidence.ContainerView{c}}
	}
	config := func(at time.Time) evidence.ReferencedConfigView {
		return evidence.ReferencedConfigView{Refs: []evidence.ConfigRefView{{Kind: evidence.ConfigKindConfigMap, Name: "settings", ChangedAt: at}}}
	}
	// The kubelet's back-off before the run that works, and a warning after it.
	waited := evidence.EventView{Object: "Pod/p", Type: "Warning", Reason: "BackOff", FirstSeen: rolloutAt.Add(time.Minute), LastSeen: edited.Add(30 * time.Second)}
	late := waited
	late.LastSeen = rolloutAt.Add(18 * time.Minute)
	bundle := func(restarts int32, cfg *evidence.ReferencedConfigView, e ...evidence.EventView) evidence.Bundle {
		b := evidence.Bundle{Items: []evidence.Item{
			item(t, "h", evidence.RolloutHistory, history()),
			item(t, "p", evidence.PodStates, pods(recovered(restarts))),
			item(t, "e", evidence.TargetEvents, events(e...)),
		}}
		if cfg != nil {
			b.Items = append(b.Items, item(t, "cfg", evidence.ReferencedConfig, *cfg))
		}
		return b
	}
	at := func(t time.Time) *evidence.ReferencedConfigView { c := config(t); return &c }
	tests := []struct {
		name string
		b    evidence.Bundle
		want check.Truth
	}{
		{"failing now", scenario1(t), check.True},
		{"healthy since the config changed", bundle(4, at(edited), waited), check.False},
		{"failed after the config changed", bundle(4, at(rolloutAt.Add(10*time.Minute)), waited), check.True},
		{"a warning since it last started", bundle(4, at(edited), late), check.Unknown},
		{"a config change with no time", bundle(4, at(time.Time{}), waited), check.Unknown},
		{"never failed", bundle(0, at(edited)), check.Unknown},
		{"no referenced config", bundle(4, nil, waited), check.Unknown},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := run("failures_ongoing", tt.b)
			assertTruth(t, r, tt.want)
			if tt.want == check.False && !strings.Contains(r.Fact, "healthy since") {
				t.Errorf("fact = %q, want when the pods became healthy", r.Fact)
			}
		})
	}
}
