package eval_test

import (
	"context"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/hzerrad/themis/eval"
	"github.com/hzerrad/themis/internal/catalog"
	"github.com/hzerrad/themis/internal/catalog/evidence"
	"github.com/hzerrad/themis/internal/catalog/evidence/metrics"
)

const leaked = "hunter2-do-not-leak"

// A captured case, once its author fills in what capture leaves to them,
// loads and builds a bundle like any other, and holds no secret: no Secret,
// no ConfigMap data, nothing redaction hides.
func TestCapture_BuildsAndLeaksNothing(t *testing.T) {
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	c := fake.NewClientBuilder().WithScheme(clientgoscheme.Scheme).WithObjects(capturedCluster(now)...).Build()
	logs := &recordedLogs{}
	parent := t.TempDir()
	dir := filepath.Join(parent, "captured-oom")
	live := eval.Live{
		Objects: c, Logs: logs, Metrics: fixedFigures{},
		Alerts: []eval.Alert{
			{Name: "KubePodOOMKilled", Labels: map[string]string{"pod": "checkout-new-x1"}},
			{Name: "KubePodCrashLooping", Labels: map[string]string{"pod": "cart-1-a"}},
		},
	}
	got, err := eval.Capture(t.Context(), live, eval.Capturing{
		Root: packs, Pack: "rollout-regression", Name: "captured-oom", Dir: parent,
		Target: eval.Target{Kind: "Deployment", Namespace: "shop", Name: "checkout"}, Now: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Alert != "KubePodOOMKilled" || len(got.Firing) != 1 || !got.Metrics || got.Logs != 2 {
		t.Errorf("captured %+v, want the target's alert, metrics and logs of its 2 pods that ran", got)
	}
	if !logs.previous["checkout-new-x1"] || logs.previous["checkout-old-y1"] {
		t.Errorf("logs read from the previous run: %v, want only the restarted pod's", logs.previous)
	}
	if _, err := eval.Load(dir, []string{"memory_limit_regression"}); err == nil {
		t.Error("a captured case loaded before its truth was written")
	}

	data, err := os.ReadFile(filepath.Join(dir, "case.yaml")) //nolint:gosec // the test's own folder
	if err != nil {
		t.Fatal(err)
	}
	// The alert matches oom-limit-too-low too, so the investigator gets its
	// evidence as well, after the pack's, which has the higher priority.
	for _, want := range []string{
		"initial: [rollout_history, pod_states, target_events, referenced_config, revision_health, neighbour_health, named_services, container_memory]",
		"allowed: [rollout_history, pod_states, target_events, referenced_config, container_logs_tail, revision_health, neighbour_health, named_services, container_memory]",
	} {
		if !strings.Contains(string(data), want) {
			t.Errorf("case.yaml lacks %s:\n%s", want, data)
		}
	}
	filled := strings.NewReplacer(
		`difficulty: "TODO: easy, medium or hard"`, "difficulty: easy",
		"root_causes: []", "root_causes: [memory_limit_regression]",
		"decision: TODO", "decision: abstain",
	).Replace(string(data))
	if err := os.WriteFile(filepath.Join(dir, "case.yaml"), []byte(filled), 0o644); err != nil { //nolint:gosec // a case file
		t.Fatal(err)
	}
	s, err := eval.Load(dir, []string{"memory_limit_regression"})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Build(nil, nil, os.DirFS(packs), nil)
	if err != nil {
		t.Fatal(err)
	}
	profile, _ := cat.Profile("rollout-regression")
	b, err := eval.Build(t.Context(), dir, s, os.DirFS(packs), profile)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Gaps) > 0 {
		t.Errorf("gaps in the bundle: %+v", b.Gaps)
	}
	if logs := b.Requestable[evidence.ContainerLogsTail].Data; !strings.Contains(logs, "loading model") || !strings.Contains(logs, "[REDACTED]") {
		t.Errorf("the bundle's logs aren't the pod's, redacted: %s", logs)
	}
	// A neighbour with no pod left carries its history through the capture,
	// so the replay can say when its pods went: here, before the rollout.
	figures, err := os.ReadFile(filepath.Join(dir, "metrics.yaml")) //nolint:gosec // the test's own folder
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(figures), "cart-1:") {
		t.Errorf("metrics.yaml lacks cart's history:\n%s", figures)
	}
	for _, it := range b.Initial {
		if it.Template == evidence.NeighbourHealth && !strings.Contains(it.Data, `"replicaSet":"cart-1","source":"prometheus","noneSince":true`) {
			t.Errorf("neighbour health %s, want cart's pods gone before the rollout", it.Data)
		}
	}

	cluster, err := os.ReadFile(filepath.Join(dir, "cluster.yaml")) //nolint:gosec // the test's own folder
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"kind: Service\n", "kind: EndpointSlice\n", "clusterIP: 10.96.0.20"} {
		if !strings.Contains(string(cluster), want) {
			t.Errorf("cluster.yaml lacks %q", want)
		}
	}

	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		text, err := os.ReadFile(path) //nolint:gosec // the test's own folder
		if err != nil {
			return err
		}
		for _, secret := range []string{leaked, "db-credentials", "config.yaml"} {
			if strings.Contains(string(text), secret) {
				t.Errorf("%s holds %q", filepath.Base(path), secret)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// capturedCluster is a namespace mid-incident: revision 2 of checkout is
// OOMKilled, beside revision 1, another app, a Secret and a ConfigMap.
func capturedCluster(now time.Time) []client.Object {
	at := func(d time.Duration) metav1.Time { return metav1.NewTime(now.Add(-d)) }
	meta := func(name string, age time.Duration, ownerKind, owner string) metav1.ObjectMeta {
		m := metav1.ObjectMeta{Name: name, Namespace: "shop", CreationTimestamp: at(age), Labels: map[string]string{"app": "checkout"}}
		if owner != "" {
			m.OwnerReferences = []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: ownerKind, Name: owner, UID: "real-uid", Controller: new(true)}}
		}
		return m
	}
	template := func(limit string) corev1.PodTemplateSpec {
		return corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "checkout"}},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "app", Image: "example/checkout:1",
				Env:       []corev1.EnvVar{{Name: "DSN", Value: "postgres://app:" + leaked + "@db/shop"}},
				Resources: corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse(limit)}},
			}}},
		}
	}
	dep := &appsv1.Deployment{
		ObjectMeta: meta("checkout", 48*time.Hour, "", ""),
		Spec:       appsv1.DeploymentSpec{Replicas: new(int32(1)), Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "checkout"}}, Template: template("64Mi")},
	}
	dep.Annotations = map[string]string{"deployment.kubernetes.io/revision": "2"}
	rs := func(name, revision, limit string, age time.Duration) *appsv1.ReplicaSet {
		r := &appsv1.ReplicaSet{ObjectMeta: meta(name, age, "Deployment", "checkout"), Spec: appsv1.ReplicaSetSpec{Template: template(limit)}}
		r.Annotations = map[string]string{"deployment.kubernetes.io/revision": revision}
		return r
	}
	pod := func(name, owner string, status corev1.ContainerStatus, age time.Duration) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: meta(name, age, "ReplicaSet", owner), Spec: template("64Mi").Spec,
			Status: corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{status}},
		}
	}
	running := corev1.ContainerStatus{Name: "app", Ready: true, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: at(47 * time.Hour)}}}
	oomed := corev1.ContainerStatus{
		Name: "app", RestartCount: 4,
		State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "OOMKilled", ExitCode: 137, FinishedAt: at(time.Minute)}},
	}
	// cart, beside it, was scaled to zero.
	cart := &appsv1.Deployment{ObjectMeta: meta("cart", 48*time.Hour, "", ""), Spec: appsv1.DeploymentSpec{Replicas: new(int32(0)), Template: template("64Mi")}}
	cartRS := &appsv1.ReplicaSet{ObjectMeta: meta("cart-1", 48*time.Hour, "Deployment", "cart"), Spec: appsv1.ReplicaSetSpec{Template: template("64Mi")}}
	cartRS.Annotations = map[string]string{"deployment.kubernetes.io/revision": "1"}
	// cart's Service, with no ready endpoint since cart went.
	cartService := &corev1.Service{ObjectMeta: meta("cart", 48*time.Hour, "", ""), Spec: corev1.ServiceSpec{
		Selector: map[string]string{"app": "cart"}, ClusterIP: "10.96.0.20", Ports: []corev1.ServicePort{{Port: 8080}},
	}}
	cartSlice := &discoveryv1.EndpointSlice{ObjectMeta: meta("cart-x7k2p", 48*time.Hour, "", ""), AddressType: discoveryv1.AddressTypeIPv4}
	cartSlice.Labels = map[string]string{discoveryv1.LabelServiceName: "cart"}
	return []client.Object{
		dep, cart, cartRS, cartService, cartSlice,
		rs("checkout-old", "1", "256Mi", 48*time.Hour),
		rs("checkout-new", "2", "64Mi", 20*time.Minute),
		pod("checkout-old-y1", "checkout-old", running, 47*time.Hour),
		pod("checkout-new-x1", "checkout-new", oomed, 20*time.Minute),
		pod("checkout-new-z9", "checkout-new", corev1.ContainerStatus{Name: "app", State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}}, time.Minute),
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "db-credentials", Namespace: "shop"}, StringData: map[string]string{"password": leaked}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "checkout-settings", Namespace: "shop"}, Data: map[string]string{"config.yaml": "password: " + leaked}},
		&corev1.Event{
			ObjectMeta:     metav1.ObjectMeta{Name: "checkout-new-x1.backoff", Namespace: "shop"},
			InvolvedObject: corev1.ObjectReference{Kind: "Pod", Name: "checkout-new-x1", Namespace: "shop", UID: "real-uid"},
			Type:           corev1.EventTypeWarning, Reason: "BackOff", Message: "Back-off restarting failed container app",
			Count: 9, FirstTimestamp: at(15 * time.Minute), LastTimestamp: at(time.Minute),
		},
	}
}

type recordedLogs struct{ previous map[string]bool }

func (l *recordedLogs) Logs(_ context.Context, req evidence.LogRequest) (io.ReadCloser, error) {
	if l.previous == nil {
		l.previous = map[string]bool{}
	}
	l.previous[req.Pod] = req.Previous
	return io.NopCloser(strings.NewReader("2026-12-05T11:59:00Z INFO loading model, token=" + leaked + "\n")), nil
}

// fixedFigures is a Prometheus that has the same figures for every pod, and
// a history of each ReplicaSet.
type fixedFigures struct{}

func (fixedFigures) Name() string { return metrics.Prometheus }

func (fixedFigures) Memory(context.Context, metrics.Pods, time.Duration) (metrics.Reading, error) {
	return metrics.Reading{Containers: map[string]float64{"app": 60 << 20}}, nil
}

func (fixedFigures) PeakMemory(context.Context, metrics.Pods, time.Duration) (metrics.Reading, error) {
	return metrics.Reading{Containers: map[string]float64{"app": 64 << 20}}, nil
}

func (fixedFigures) CPU(context.Context, metrics.Pods, time.Duration) (metrics.Reading, error) {
	return metrics.Reading{Containers: map[string]float64{"app": 0.12}}, nil
}

func (fixedFigures) Throttling(context.Context, metrics.Pods, time.Duration) (metrics.Reading, error) {
	return metrics.Reading{Unavailable: metrics.NoThrottlingFigures}, nil
}

func (fixedFigures) History(_ context.Context, rs metrics.ReplicaSet, since time.Time) (metrics.Record, error) {
	return metrics.Record{SeenFrom: since, SeenUntil: since.Add(10 * time.Minute), Restarts: 1, FirstRestart: since.Add(time.Minute)}, nil
}

func (fixedFigures) Use(context.Context, metrics.ReplicaSet, time.Time, time.Time) (metrics.Use, error) {
	return metrics.Use{Memory: map[string]float64{"app": 0.5}}, nil
}
