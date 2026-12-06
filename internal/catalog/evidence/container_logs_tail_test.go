package evidence_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hzerrad/themis/internal/catalog/evidence"
	"github.com/hzerrad/themis/internal/incident"
	"github.com/hzerrad/themis/internal/testutil/kubetest"
)

// fakeLogs serves logs by "pod/container", and "pod/container/previous" for
// the previous run.
type fakeLogs map[string]string

func (f fakeLogs) Logs(_ context.Context, req evidence.LogRequest) (io.ReadCloser, error) {
	key := req.Pod + "/" + req.Container
	if req.Previous {
		key += "/previous"
	}
	logs, ok := f[key]
	if !ok {
		return nil, errors.New("no logs")
	}
	return io.NopCloser(strings.NewReader(logs)), nil
}

func collectLogs(t *testing.T, logs fakeLogs, target incident.TargetRef, params map[string]string) evidence.Item {
	t.Helper()
	item, err := evidence.NewContainerLogsTail(logs).Collect(t.Context(), k8s, read(t, target), params)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	if !json.Valid(item.Data) {
		t.Fatalf("Data is not valid JSON: %s", item.Data)
	}
	return item
}

// Without parameters, the logs are those of the pod needing attention, from
// the run that crashed. Logs are sensitive, whatever they hold.
func TestLogsTail_DefaultsToTheCrashedRunOfTheWorstPod(t *testing.T) {
	logs := fakeLogs{
		"checkout-7d9f8b6c4-x2kqp/app/previous": "loading catalog into memory\n",
		"checkout-5c6a1e2f3-a1b2c/app":          "serving\n",
	}
	item := collectLogs(t, logs, loadScenario1(t), nil)
	if item.Classification != evidence.ClassificationSensitive {
		t.Errorf("Classification = %q, want sensitive", item.Classification)
	}
	data := string(item.Data)
	if !strings.Contains(data, "loading catalog into memory") {
		t.Errorf("Data lacks the crashed run's logs: %s", data)
	}
	if !strings.Contains(data, "checkout-7d9f8b6c4-x2kqp") {
		t.Errorf("Data does not name the pod: %s", data)
	}
}

func TestLogsTail_NamedPod(t *testing.T) {
	logs := fakeLogs{"checkout-5c6a1e2f3-a1b2c/app": "serving\n"}
	data := string(collectLogs(t, logs, loadScenario1(t), map[string]string{"pod": "checkout-5c6a1e2f3-a1b2c"}).Data)
	if !strings.Contains(data, "serving") {
		t.Errorf("Data lacks the named pod's logs: %s", data)
	}
}

// The pod parameter comes from the model: it cannot reach another workload.
func TestLogsTail_PodOfAnotherWorkloadRefused(t *testing.T) {
	logs := fakeLogs{"cart-6b7c8d9e0-z9y8x/app": "cart secrets\n"}
	_, err := evidence.NewContainerLogsTail(logs).Collect(t.Context(), k8s, read(t, loadScenario1(t)), map[string]string{"pod": "cart-6b7c8d9e0-z9y8x"})
	if !errors.Is(err, evidence.ErrInvalidParams) {
		t.Errorf("err = %v, want ErrInvalidParams", err)
	}
}

func TestLogsTail_TruncatesAndKeepsUTF8(t *testing.T) {
	var big bytes.Buffer
	for big.Len() < 5<<20 {
		big.WriteString("line of log output \xff\xfe é\n")
	}
	big.WriteString("the last line")
	logs := fakeLogs{"checkout-7d9f8b6c4-x2kqp/app/previous": big.String()}

	item := collectLogs(t, logs, loadScenario1(t), nil)
	if len(item.Data) > evidence.MaxLogBytes+1024 {
		t.Errorf("len(Data) = %d, want about %d", len(item.Data), evidence.MaxLogBytes)
	}
	if !item.Truncated {
		t.Error("Truncated = false")
	}
	if item.OriginalBytes <= evidence.MaxLogBytes {
		t.Errorf("OriginalBytes = %d", item.OriginalBytes)
	}
	var view map[string]any
	if err := json.Unmarshal(item.Data, &view); err != nil {
		t.Fatal(err)
	}
	for _, v := range view {
		if s, ok := v.(string); ok && !utf8.ValidString(s) {
			t.Error("Data holds invalid UTF-8")
		}
	}
	if !strings.Contains(string(item.Data), "the last line") {
		t.Error("the tail was not kept")
	}
}

// A container that never ran has no logs, and the API server refuses to read
// them. That isn't a crash that wrote nothing, so the note says so.
func TestLogsTail_ContainerThatNeverRanIsExplained(t *testing.T) {
	ns := k8s.NewNamespace(t)
	d := k8s.NewDeployment(t, ns, "checkout")
	rs := k8s.NewReplicaSet(t, ns, "checkout-7d9f", kubetest.RefTo(d, "apps/v1", "Deployment"))
	unscheduled := k8s.NewPod(t, ns, "checkout-7d9f-a", kubetest.RefTo(rs, "apps/v1", "ReplicaSet"))
	pulling := k8s.NewPod(t, ns, "checkout-7d9f-b", kubetest.RefTo(rs, "apps/v1", "ReplicaSet"))
	pulling.Status.ContainerStatuses = []corev1.ContainerStatus{{
		Name: pulling.Spec.Containers[0].Name, Image: pulling.Spec.Containers[0].Image,
		State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff"}},
	}}
	if err := k8s.Status().Update(t.Context(), pulling); err != nil {
		t.Fatal(err)
	}
	unscheduled.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodScheduled, Status: corev1.ConditionFalse, Reason: "Unschedulable"}}
	if err := k8s.Status().Update(t.Context(), unscheduled); err != nil {
		t.Fatal(err)
	}
	target := incident.TargetRef{Group: "apps", Kind: "Deployment", Namespace: ns, Name: d.Name, UID: string(d.UID)}

	const unplaced = "The container hasn't started yet, so it has no logs. The pod isn't scheduled to a node (Unschedulable)."
	container := unscheduled.Spec.Containers[0].Name
	for _, tc := range []struct {
		params map[string]string
		want   string
	}{
		{map[string]string{"pod": unscheduled.Name}, unplaced},
		// A pending pod has no container statuses, but its spec's containers
		// are still its own.
		{map[string]string{"pod": unscheduled.Name, "container": container}, unplaced},
		{map[string]string{"pod": pulling.Name}, "The container hasn't started yet (ImagePullBackOff), so it has no logs."},
	} {
		// fakeLogs fails every read: a container that never ran isn't read.
		var view evidence.LogsView
		if err := json.Unmarshal(collectLogs(t, fakeLogs{}, target, tc.params).Data, &view); err != nil {
			t.Fatal(err)
		}
		if view.Note != tc.want {
			t.Errorf("%v: Note = %q, want %q", tc.params, view.Note, tc.want)
		}
		if view.Logs != "" || view.Previous {
			t.Errorf("%v: view = %+v, want no logs", tc.params, view)
		}
	}
	_, err := evidence.NewContainerLogsTail(fakeLogs{}).Collect(t.Context(), k8s, read(t, target), map[string]string{"pod": unscheduled.Name, "container": "nope"})
	if !errors.Is(err, evidence.ErrInvalidParams) || !strings.Contains(err.Error(), `has no container "nope"`) {
		t.Errorf("a container the pod's spec hasn't got: err = %v", err)
	}
}

// What the kubelet streams once the crashed pod's runs are gone.
const (
	previousGone = "unable to retrieve container logs for containerd://pppppppppppppppppppppppppppppppppppppppppppppppppppppppppppppppp"
	currentGone  = "unable to retrieve container logs for containerd://cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc\n"
)

func logsView(t *testing.T, logs fakeLogs, params map[string]string) evidence.LogsView {
	t.Helper()
	var view evidence.LogsView
	if err := json.Unmarshal(collectLogs(t, logs, loadScenario1(t), params).Data, &view); err != nil {
		t.Fatal(err)
	}
	return view
}

// The kubelet's message is not the container's output: the current run is
// read instead.
func TestLogsTail_GonePreviousRunFallsBackToTheCurrentRun(t *testing.T) {
	view := logsView(t, fakeLogs{
		"checkout-7d9f8b6c4-x2kqp/app/previous": previousGone,
		"checkout-7d9f8b6c4-x2kqp/app":          "loading catalog into memory\n",
	}, nil)
	if view.Previous || view.Logs != "loading catalog into memory\n" {
		t.Errorf("got previous=%v logs=%q, want the current run's logs", view.Previous, view.Logs)
	}
	if !strings.Contains(view.Note, "these are the current run's") {
		t.Errorf("Note = %q, want it to say why the current run is shown", view.Note)
	}
}

func TestLogsTail_GoneLogsAreExplained(t *testing.T) {
	for name, c := range map[string]struct {
		logs   fakeLogs
		params map[string]string
		note   string
	}{
		"both runs gone": {
			fakeLogs{"checkout-7d9f8b6c4-x2kqp/app/previous": previousGone, "checkout-7d9f8b6c4-x2kqp/app": currentGone},
			nil,
			"nor of the current run",
		},
		"the asked run gone": {
			fakeLogs{"checkout-7d9f8b6c4-x2kqp/app/previous": previousGone},
			map[string]string{"previous": "true"},
			"the run that last ended",
		},
		"the current run gone": {
			fakeLogs{"checkout-7d9f8b6c4-x2kqp/app": currentGone},
			map[string]string{"previous": "false"},
			"the logs of the current run",
		},
	} {
		t.Run(name, func(t *testing.T) {
			view := logsView(t, c.logs, c.params)
			if view.Logs != "" || !strings.Contains(view.Note, c.note) {
				t.Errorf("got logs=%q note=%q, want no logs and a note saying %q", view.Logs, view.Note, c.note)
			}
			if strings.Contains(view.Note, "wrote no output") {
				t.Errorf("Note = %q: gone logs are not silence", view.Note)
			}
		})
	}
}

// Silence is not evidence: empty logs say so, and falling back to a current
// run that wrote nothing keeps both notes.
func TestLogsTail_EmptyLogsAreExplained(t *testing.T) {
	if view := logsView(t, fakeLogs{"checkout-7d9f8b6c4-x2kqp/app/previous": ""}, nil); !strings.Contains(view.Note, "proves nothing either way") {
		t.Errorf("empty logs carry no note: %q", view.Note)
	}
	view := logsView(t, fakeLogs{
		"checkout-7d9f8b6c4-x2kqp/app/previous": previousGone,
		"checkout-7d9f8b6c4-x2kqp/app":          "",
	}, nil)
	if !strings.Contains(view.Note, "the run that last ended") || !strings.Contains(view.Note, "proves nothing either way") {
		t.Errorf("Note = %q, want the fallback and the empty-logs notes", view.Note)
	}
}

// The note on silence says only what applies: memory only for a run killed
// for it, and a run that doesn't exist is said not to.
func TestLogsTail_SilenceExplainedByTheRun(t *testing.T) {
	const oomPod, healthy = "checkout-7d9f8b6c4-x2kqp", "checkout-5c6a1e2f3-a1b2c"
	for name, c := range map[string]struct {
		logs   fakeLogs
		params map[string]string
		want   string
		not    string
	}{
		"a run killed for memory": {
			fakeLogs{oomPod + "/app/previous": ""}, map[string]string{"pod": oomPod}, "too much memory", "",
		},
		"a run that wasn't": {
			fakeLogs{healthy + "/app": ""}, map[string]string{"pod": healthy}, "wrote nothing in this run", "memory",
		},
		"no run ended before": {
			fakeLogs{}, map[string]string{"pod": healthy, "previous": "true"}, "never restarted", "memory",
		},
		"waiting to start again": {
			fakeLogs{oomPod + "/app": ""}, map[string]string{"pod": oomPod, "previous": "false"}, "waiting to start again (CrashLoopBackOff)", "memory",
		},
	} {
		t.Run(name, func(t *testing.T) {
			view := logsView(t, c.logs, c.params)
			if !strings.Contains(view.Note, c.want) || (c.not != "" && strings.Contains(view.Note, c.not)) {
				t.Errorf("Note = %q, want it to say %q and not %q", view.Note, c.want, c.not)
			}
		})
	}
}

// A missing log file is reported with its path, which names the pod.
func TestLogsTail_GoneLogFileOfThisPodIsExplained(t *testing.T) {
	target := loadScenario1(t)
	var pod corev1.Pod
	if err := k8s.Get(t.Context(), client.ObjectKey{Namespace: target.Namespace, Name: "checkout-7d9f8b6c4-x2kqp"}, &pod); err != nil {
		t.Fatal(err)
	}
	gone := `failed to open log file "/var/log/pods/` + target.Namespace + `_checkout-7d9f8b6c4-x2kqp_` + string(pod.UID) + `/app/7.log": open: no such file or directory`
	logs := fakeLogs{"checkout-7d9f8b6c4-x2kqp/app/previous": gone}
	item, err := evidence.NewContainerLogsTail(logs).Collect(t.Context(), k8s, read(t, target), map[string]string{"previous": "true"})
	if err != nil {
		t.Fatal(err)
	}
	var view evidence.LogsView
	if err := json.Unmarshal(item.Data, &view); err != nil {
		t.Fatal(err)
	}
	if view.Logs != "" || !strings.Contains(view.Note, "no longer has") {
		t.Errorf("got logs=%q note=%q, want no logs and a note", view.Logs, view.Note)
	}
}

// A container cannot hide its logs by printing the kubelet's words about
// another container.
func TestLogsTail_KubeletWordsAboutAnotherContainerAreLogs(t *testing.T) {
	for _, out := range []string{
		"unable to retrieve container logs for containerd://0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		`failed to open log file "/var/log/pods/shop_other_0000/app/0.log": open: no such file or directory`,
	} {
		view := logsView(t, fakeLogs{"checkout-7d9f8b6c4-x2kqp/app/previous": out}, nil)
		if !view.Previous || view.Logs != out {
			t.Errorf("got previous=%v logs=%q, want the output as logs", view.Previous, view.Logs)
		}
	}
}
