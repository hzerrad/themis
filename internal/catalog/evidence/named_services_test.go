package evidence_test

import (
	"encoding/json"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/hzerrad/themis/internal/catalog/evidence"
	"github.com/hzerrad/themis/internal/catalog/evidence/metrics"
)

// A Service counts as named only by an address in a line that reports a
// failure: its name with a port, or with its namespace after it, never as a
// bare word, and the port must be one it serves. Each Service named says
// which neighbours it selects and since when it has had ready endpoints, or
// none: from its EndpointSlices and the pods behind them, or, with no pod
// of its neighbours left, from the history, a minute after it last saw them.
func TestNamedServices(t *testing.T) {
	target := loadScenario1(t)
	ns := target.Namespace
	k8s.Load(t, ns, "test/fixtures/neighbours/cluster.yaml")
	svc := func(name string, port int32, selector map[string]string) {
		k8s.Create(t, &corev1.Service{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns},
			Spec:       corev1.ServiceSpec{Selector: selector, Ports: []corev1.ServicePort{{Port: port}}},
		})
	}
	svc("cache", 6379, map[string]string{"app": "cache"})
	svc("web", 8080, map[string]string{"app": "web"})
	svc("db", 5432, map[string]string{"app": "db"})
	svc("checkout", 8080, map[string]string{"app": "checkout"})
	k8s.Create(t, &discoveryv1.EndpointSlice{
		ObjectMeta:  metav1.ObjectMeta{Name: "web-1", Namespace: ns, Labels: map[string]string{discoveryv1.LabelServiceName: "web"}},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints: []discoveryv1.Endpoint{{
			Addresses: []string{"10.244.0.9"}, Conditions: discoveryv1.EndpointConditions{Ready: new(true)},
			TargetRef: &corev1.ObjectReference{Kind: "Pod", Name: "web-7c6b5a4d3-q1w2e"},
		}},
	})
	logs := fakeLogs{"checkout-7d9f8b6c4-x2kqp/app/previous": "" +
		"connected to db:5432\n" +
		"error: dial tcp cache:6379: connect: connection refused\n" +
		"GET http://web." + ns + ".svc.cluster.local:9999/ failed\n" +
		"error: checkout and db timed out\n"}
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
		noHistory: metrics.NotInHistory("cache-5f6d7c8b9"),
		records:   map[string]metrics.Record{"cache-9a8b7c6d5": {SeenFrom: gone.Add(-time.Hour), SeenUntil: gone}},
	}
	item, err := evidence.NewNamedServices(logs, src).Collect(t.Context(), k8s, w, nil)
	if err != nil {
		t.Fatal(err)
	}
	var view evidence.NamedServicesView
	if err := json.Unmarshal(item.Data, &view); err != nil {
		t.Fatal(err)
	}
	byName := map[string]evidence.NamedServiceView{}
	for _, s := range view.Services {
		byName[s.Name] = s
	}
	if len(view.Services) != 2 {
		t.Fatalf("services %+v, want cache and web only: db is in no failure, checkout only a word", view.Services)
	}
	cache := byName["cache"]
	if cache.Address != "cache:6379" || cache.PortServed == nil || !*cache.PortServed || len(cache.Selects) != 1 ||
		cache.Selects[0] != "Deployment cache" || !cache.NoneReadySince.Equal(gone.Add(time.Minute)) || cache.Slices != 0 {
		t.Errorf("cache %+v, want named on its port, selecting cache, with none ready from a minute after the history last saw it", cache)
	}
	web := byName["web"]
	if web.PortServed == nil || *web.PortServed || web.Port != 9999 || web.ReadyNow != 1 ||
		!web.ReadySince.Equal(time.Date(2026, 10, 27, 9, 5, 10, 0, time.UTC)) {
		t.Errorf("web %+v, want a port it doesn't serve, and ready since its pod became ready", web)
	}
}
