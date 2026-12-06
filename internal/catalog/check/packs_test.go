package check_test

import (
	"testing"
	"time"

	"github.com/hzerrad/themis/internal/catalog/check"
	"github.com/hzerrad/themis/internal/catalog/evidence"
)

// probed is scenario 1's history with a liveness probe on revision 2's app:
// a kill comes at the earliest 10s + 4 periods of 10s + 30s to stop in.
func probed() evidence.RolloutHistoryView {
	h := history()
	h.Revisions[0].Containers = []evidence.TemplateContainerView{{Name: "app", Probes: map[string]evidence.ProbeView{
		"liveness":  {InitialDelaySeconds: 10, PeriodSeconds: 10, TimeoutSeconds: 1, FailureThreshold: 3, SuccessThreshold: 1},
		"readiness": {InitialDelaySeconds: 5, PeriodSeconds: 5, TimeoutSeconds: 1, FailureThreshold: 3, SuccessThreshold: 1},
	}}}
	return h
}

// killedPod is revision 2's pod, its app killed for its liveness probe 35s
// into a run that started 10 minutes after the rollout.
func killedPod() evidence.PodView {
	exit := int32(137)
	return evidence.PodView{Name: "checkout-7d9f8b6c4-x2kqp", Revision: "2", Phase: "Running", Containers: []evidence.ContainerView{{
		Name: "app", RestartCount: 3,
		State: &evidence.StateView{Status: "waiting", Reason: "CrashLoopBackOff"},
		LastTermination: &evidence.StateView{
			Status: "terminated", Reason: "Error", ExitCode: &exit,
			StartedAt: rolloutAt.Add(10 * time.Minute), FinishedAt: rolloutAt.Add(10*time.Minute + 35*time.Second),
		},
	}}}
}

func probeEvent(object, message string, first time.Time) evidence.EventView {
	return evidence.EventView{Object: object, Type: "Warning", Reason: "Unhealthy", Message: message, Count: 3, FirstSeen: first, LastSeen: first.Add(time.Minute)}
}

var killing = evidence.EventView{
	Object: "Pod/checkout-7d9f8b6c4-x2kqp", Type: "Normal", Reason: "Killing",
	Message: "Container app failed liveness probe, will be restarted", Count: 3,
	FirstSeen: rolloutAt.Add(2 * time.Minute), LastSeen: rolloutAt.Add(10*time.Minute + 35*time.Second),
}

func probeBundle(t *testing.T, p evidence.PodView, e ...evidence.EventView) evidence.Bundle {
	return evidence.Bundle{Items: []evidence.Item{
		item(t, "rh", evidence.RolloutHistory, probed()),
		item(t, "ps", evidence.PodStates, pods(p, healthyPod("checkout-5c6a1e2f3-a1b2c", "1"))),
		item(t, "ev", evidence.TargetEvents, events(e...)),
	}}
}

// A probe that found nothing listening is no slow answer, the kubelet's gRPC
// probe's "failed to connect" either; a readiness probe that found nothing
// listening while the container started again after a liveness kill says
// nothing of how the probes fail; another revision's failures are its own.
func TestProbeTimeouts(t *testing.T) {
	const pod = "Pod/checkout-7d9f8b6c4-x2kqp"
	timeout := probeEvent(pod, `Liveness probe failed: Get "http://10.0.0.1:8080/livez": context deadline exceeded (Client.Timeout exceeded while awaiting headers)`, rolloutAt.Add(90*time.Second))
	for _, tt := range []struct {
		name   string
		events []evidence.EventView
		want   check.Truth
	}{
		{"every failure a timeout", []evidence.EventView{killing, timeout}, check.True},
		{"liveness found nothing listening", []evidence.EventView{
			killing,
			probeEvent(pod, `Liveness probe failed: Get "http://10.0.0.1:8080/livez": dial tcp 10.0.0.1:8080: connect: connection refused`, rolloutAt.Add(90*time.Second)),
		}, check.False},
		{"gRPC probe couldn't connect", []evidence.EventView{
			killing,
			probeEvent(pod, `Liveness probe failed: timeout: failed to connect service "10.0.0.1:9555" within 1s: context deadline exceeded`, rolloutAt.Add(90*time.Second)),
		}, check.False},
		{"readiness refused while it started again", []evidence.EventView{
			killing, timeout,
			probeEvent(pod, `Readiness probe failed: Get "http://10.0.0.1:8080/readyz": dial tcp 10.0.0.1:8080: connect: connection refused`, rolloutAt.Add(2*time.Minute+2*time.Second)),
		}, check.True},
		{"readiness refused before any kill", []evidence.EventView{
			killing, timeout,
			probeEvent(pod, `Readiness probe failed: Get "http://10.0.0.1:8080/readyz": dial tcp 10.0.0.1:8080: connect: connection refused`, rolloutAt.Add(time.Minute)),
		}, check.False},
		{"only revision 1's pods timed out", []evidence.EventView{
			probeEvent("Pod/checkout-5c6a1e2f3-a1b2c", `Readiness probe failed: Get "http://10.0.0.2:8080/readyz": context deadline exceeded`, rolloutAt.Add(-11*time.Minute)),
		}, check.False},
	} {
		t.Run(tt.name, func(t *testing.T) {
			assertTruth(t, run("probe_timeouts", probeBundle(t, killedPod(), tt.events...)), tt.want)
		})
	}
}

// A container stopped as soon as its liveness probe could fail it never
// passed the probe, unless a probe got an answer from it first: then
// something in it was up, and timing alone can't say it was still starting.
func TestKilledDuringStartup(t *testing.T) {
	const pod = "Pod/checkout-7d9f8b6c4-x2kqp"
	assertTruth(t, run("killed_during_startup", probeBundle(t, killedPod(), killing)), check.True)
	answered := probeEvent(pod, "Readiness probe failed: HTTP probe failed with statuscode: 503", rolloutAt.Add(10*time.Minute+10*time.Second))
	assertTruth(t, run("killed_during_startup", probeBundle(t, killedPod(), killing, answered)), check.Unknown)
	refused := probeEvent(pod, `Readiness probe failed: Get "http://10.0.0.1:8080/readyz": dial tcp 10.0.0.1:8080: connect: connection refused`, rolloutAt.Add(10*time.Minute+10*time.Second))
	assertTruth(t, run("killed_during_startup", probeBundle(t, killedPod(), killing, refused)), check.True)
}

// The peak covers only its window: a kill before it is shown by the
// kubelet's OOMKilled alone; one inside it, with the peak far below the
// limit, wasn't the limit's.
func TestMemoryAtLimitBeforeKill(t *testing.T) {
	limit, peak, share := int64(256<<20), float64(100<<20), 0.39
	memory := evidence.ContainerMemoryView{Window: "1h", Peak: evidence.ReadingView{Source: "prometheus"}, Containers: []evidence.MemoryUseView{
		{Name: "app", LimitBytes: &limit, PeakBytes: new(int64(peak)), PeakOfLimit: &share},
	}}
	killedAt := func(d time.Duration) evidence.Bundle {
		p := oomPod()
		p.Containers[0].LastTermination.FinishedAt = now.Add(-d)
		return evidence.Bundle{Items: []evidence.Item{
			item(t, "cm", evidence.ContainerMemory, memory),
			item(t, "ps", evidence.PodStates, pods(p)),
			item(t, "rh", evidence.RolloutHistory, history()),
		}}
	}
	assertTruth(t, run("memory_at_limit_before_kill", killedAt(5*time.Hour)), check.True)
	assertTruth(t, run("memory_at_limit_before_kill", killedAt(10*time.Minute)), check.False)
}

// Pods the current revision's ReplicaSet can't create are stuck too: the
// Deployment's ReplicaFailure condition, which its controller writes, names
// them.
func TestStuckPodsNewRevisionOnly(t *testing.T) {
	stuck := func(conditions ...evidence.ConditionView) evidence.Bundle {
		h := history()
		h.Deployment.Conditions = conditions
		return evidence.Bundle{Items: []evidence.Item{
			item(t, "rh", evidence.RolloutHistory, h),
			item(t, "ps", evidence.PodStates, pods(healthyPod("checkout-5c6a1e2f3-a1b2c", "1"))),
		}}
	}
	refused := evidence.ConditionView{
		Type: "ReplicaFailure", Status: "True", Reason: "FailedCreate",
		Message: `pods "checkout-7d9f8b6c4-k2m4p" is forbidden: exceeded quota: shop, requested: requests.cpu=2`,
	}
	assertTruth(t, run("stuck_pods_new_revision_only", stuck(refused)), check.True)
	assertTruth(t, run("stuck_pods_new_revision_only", stuck()), check.False)
	other := refused
	other.Message = `pods "checkout-5c6a1e2f3-k2m4p" is forbidden: exceeded quota: shop`
	assertTruth(t, run("stuck_pods_new_revision_only", stuck(other)), check.False)
}

// With nothing of the version before it, the current one is compared with
// itself: using clearly more of its CPU limit since it was first throttled
// than before, more load brought the throttling.
func TestThrottlingCameWithRollout_ComparedWithItself(t *testing.T) {
	throttledAt := rolloutAt.Add(9 * 24 * time.Hour)
	own := func(before, since float64) evidence.Bundle {
		current := evidence.RevisionRecordView{
			Revision: "2", Current: true, SeenFrom: rolloutAt, SeenUntil: throttledAt.Add(2 * time.Hour),
			ThrottledRatio: new(0.5), FirstThrottledAt: throttledAt,
			OwnUse: &evidence.OwnUseView{Until: throttledAt, CPU: []evidence.UseView{{Container: "app", First: &before, Last: &since}}},
		}
		earlier := evidence.RevisionRecordView{Revision: "1", Unavailable: "Prometheus has no pods of it"}
		return evidence.Bundle{Items: []evidence.Item{
			item(t, "rh", evidence.RolloutHistory, history()),
			item(t, "hh", evidence.RevisionHealth, health(current, earlier)),
		}}
	}
	assertTruth(t, run("throttling_came_with_rollout", own(0.45, 0.98)), check.False)
	assertTruth(t, run("throttling_came_with_rollout", own(0.95, 0.98)), check.Unknown)
}
