package evidence_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/hzerrad/themis/internal/catalog/evidence"
	"github.com/hzerrad/themis/internal/catalog/evidence/metrics"
)

// Each neighbour shows what its pods' status says failed and between which
// times that began; a Deployment with no pod left, when the history last saw
// those of its newest ReplicaSet since a minute before the target's rollout.
// The target, its pods and a pod no workload owns are left out.
func TestNeighbourHealth(t *testing.T) {
	target := loadScenario1(t)
	k8s.Load(t, target.Namespace, "test/fixtures/neighbours/cluster.yaml")
	w := read(t, target)
	revisions, err := w.Revisions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var rollout time.Time
	for _, r := range revisions {
		if r.Number == w.Revision {
			rollout = r.Object.CreationTimestamp.UTC()
		}
	}
	if w.WrittenAt.After(rollout) {
		rollout = w.WrittenAt
	}
	gone := rollout.Add(10 * time.Minute)
	src := &fakeSource{
		noHistory: metrics.NotInHistory("idle-3e4f5a6b7"),
		records:   map[string]metrics.Record{"cache-9a8b7c6d5": {SeenFrom: rollout.Add(-time.Hour), SeenUntil: gone}},
	}
	item, err := evidence.NewNeighbourHealth(src).Collect(t.Context(), k8s, w, nil)
	if err != nil {
		t.Fatal(err)
	}
	var view evidence.NeighbourHealthView
	if err := json.Unmarshal(item.Data, &view); err != nil {
		t.Fatal(err)
	}
	since := rollout.Add(-time.Minute)
	if !view.Since.Equal(since) || !src.since["cache-9a8b7c6d5"].Equal(since) || view.TotalWorkloads != 4 {
		t.Fatalf("since %v, asked from %v, %d workloads: want %v and 4", view.Since, src.since["cache-9a8b7c6d5"], view.TotalWorkloads, since)
	}
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	byName := map[string]evidence.NeighbourView{}
	var order []string
	for _, n := range view.Workloads {
		byName[n.Name] = n
		order = append(order, n.Name)
	}
	// Failing first, then the rest, each by kind and name.
	if want := []string{"cache", "web", "db", "idle"}; len(order) != 4 || order[0] != want[0] || order[1] != want[1] || order[2] != want[2] || order[3] != want[3] {
		t.Errorf("order %v, want %v", order, want)
	}
	if h := byName["cache"].History; h == nil || h.ReplicaSet != "cache-9a8b7c6d5" || !h.LastSeen.Equal(gone) || h.NoneSince {
		t.Errorf("cache history %+v, want its newest ReplicaSet last seen at %v", h, gone)
	}
	if h := byName["idle"].History; h == nil || !h.NoneSince || !h.LastSeen.IsZero() || h.Unavailable != "" {
		t.Errorf("idle history %+v, want none of its pods since", h)
	}
	web := byName["web"].Failures
	if len(web) != 1 || web[0].What != "web OOMKilled" || !web[0].BeganAfter.Equal(at("2026-10-27T09:05:00Z")) ||
		!web[0].BeganBy.Equal(web[0].BeganAfter) || !web[0].Recovered.Equal(at("2026-10-27T09:05:02Z")) {
		t.Errorf("web failures %+v, want one OOM kill at 09:05:00, recovered at 09:05:02", web)
	}
	// A container that died more than once began failing somewhere between
	// the pod's start and its last ended run; so did its pod's readiness.
	db := byName["db"]
	start := at("2026-10-27T08:00:00Z")
	if db.Kind != "StatefulSet" || db.Ready != 0 || db.Replicas != 1 || len(db.Failures) != 2 ||
		db.Failures[0].What != "db Error, restarted 3 times" || !db.Failures[0].BeganAfter.Equal(start) ||
		!db.Failures[0].BeganBy.Equal(at("2026-10-27T09:12:00Z")) || !db.Failures[0].Recovered.IsZero() ||
		db.Failures[1].What != "not ready (db CrashLoopBackOff)" || !db.Failures[1].BeganAfter.Equal(start) ||
		!db.Failures[1].BeganBy.Equal(at("2026-10-27T09:04:00Z")) {
		t.Errorf("db %+v, want its restarts and readiness bounded by its pod's start", db)
	}
}
