package evidence

import (
	"cmp"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/hzerrad/themis/internal/workload"
)

// ContainerLogsTail is the end of one container's logs, from a pod of the
// target.
const ContainerLogsTail = "container_logs_tail"

// MaxLogBytes bounds the logs of an item; the end is kept.
const MaxLogBytes = 16 << 10

// LogTailLines are asked of the API server; at most maxLogReadBytes are read.
const (
	LogTailLines    = 500
	maxLogReadBytes = 16 << 20
)

// ErrInvalidParams means a template's parameters are unknown or out of the
// target's scope.
var ErrInvalidParams = errors.New("invalid template parameters")

// LogRequest asks for the logs of one container.
type LogRequest struct {
	Namespace, Pod, Container string
	Previous                  bool
	TailLines                 int64
}

// LogReader reads container logs through the pods/log subresource.
type LogReader interface {
	Logs(ctx context.Context, req LogRequest) (io.ReadCloser, error)
}

// ClientsetLogs reads logs with a clientset.
type ClientsetLogs struct {
	Clientset kubernetes.Interface
}

func (c ClientsetLogs) Logs(ctx context.Context, req LogRequest) (io.ReadCloser, error) {
	return c.Clientset.CoreV1().Pods(req.Namespace).GetLogs(req.Pod, &corev1.PodLogOptions{
		Container: req.Container,
		Previous:  req.Previous,
		TailLines: ptr.To(req.TailLines),
	}).Stream(ctx)
}

type LogsView struct {
	Pod       string `json:"pod"`
	Container string `json:"container"`
	Previous  bool   `json:"previousRun"`
	Logs      string `json:"logs"`

	// Note explains empty logs, so silence is not read as evidence.
	Note string `json:"note,omitempty"`
}

// The Note of a run that wrote nothing: in general, and when the kernel
// killed it for using too much memory, which often leaves nothing written.
const (
	emptyLogsNote    = "The container wrote nothing in this run, so the silence proves nothing either way."
	oomEmptyLogsNote = "The container wrote nothing. Processes killed for using too much memory often write nothing, so the silence proves nothing either way."
)

// noPreviousNote is the Note when the run that last ended is asked for and
// there is none: the container never restarted.
const noPreviousNote = "The container never restarted, so it has no run that ended before this one."

// silence explains a run that wrote nothing, by how the container stands: a
// run that doesn't exist yet, a run killed for memory, or any other.
func silence(s corev1.ContainerStatus, previous bool) string {
	run := s.State.Terminated
	if previous {
		run = s.LastTerminationState.Terminated
	}
	switch {
	case run != nil && run.Reason == "OOMKilled":
		return oomEmptyLogsNote
	case !previous && s.State.Waiting != nil:
		why := ""
		if s.State.Waiting.Reason != "" {
			why = " (" + s.State.Waiting.Reason + ")"
		}
		return "The container is waiting to start again" + why + " and has no current run, so the silence proves nothing either way."
	}
	return emptyLogsNote
}

// neverRan reports whether a container has never run, so it has no logs to
// read: the API server refuses to read them, rather than returning none.
func neverRan(s corev1.ContainerStatus) bool {
	return s.State.Running == nil && s.State.Terminated == nil && s.LastTerminationState.Terminated == nil && s.RestartCount == 0
}

// notStartedNote says why a container of pod that never ran has no logs, so
// silence isn't read as a crash that wrote nothing: what it waits for, or
// else what the pod's conditions say holds it back.
func notStartedNote(pod *corev1.Pod, s corev1.ContainerStatus) string {
	if w := s.State.Waiting; w != nil && w.Reason != "" {
		return "The container hasn't started yet (" + w.Reason + "), so it has no logs."
	}
	const note = "The container hasn't started yet, so it has no logs."
	if c := condition(pod, corev1.PodScheduled); c != nil && c.Status == corev1.ConditionFalse {
		if c.Reason != "" {
			return note + " The pod isn't scheduled to a node (" + c.Reason + ")."
		}
		return note + " The pod isn't scheduled to a node."
	}
	isInit := slices.ContainsFunc(pod.Spec.InitContainers, func(c corev1.Container) bool { return c.Name == s.Name })
	if c := condition(pod, corev1.PodInitialized); c != nil && c.Status == corev1.ConditionFalse && !isInit {
		return note + " The pod's init containers haven't finished."
	}
	return note
}

// condition is the pod's condition of type t, or nil.
func condition(pod *corev1.Pod, t corev1.PodConditionType) *corev1.PodCondition {
	for i, c := range pod.Status.Conditions {
		if c.Type == t {
			return &pod.Status.Conditions[i]
		}
	}
	return nil
}

// The kubelet streams these, as if they were the logs, when it no longer has
// a run's logs: its container is gone, or its log file is.
var (
	goneContainer = regexp.MustCompile(`\Aunable to retrieve container logs for (\S+)\s*\z`)
	goneLogFile   = regexp.MustCompile(`\A(?:failed to resolve log path|failed to open log file|failed to try resolving symlinks in path) "([^"]+)"[^\n]*\s*\z`)
)

// logsGone reports whether raw is the kubelet saying it no longer has logs
// of this container. A container that prints the same words about another
// container is read as logs.
func logsGone(raw []byte, pod *corev1.Pod, status corev1.ContainerStatus) bool {
	if m := goneContainer.FindSubmatch(raw); m != nil {
		id := string(m[1])
		last := status.LastTerminationState.Terminated
		return id == status.ContainerID || (last != nil && id == last.ContainerID)
	}
	if m := goneLogFile.FindSubmatch(raw); m != nil {
		return strings.Contains(string(m[1]), "_"+string(pod.UID)+"/"+status.Name+"/")
	}
	return false
}

func goneNote(previous bool) string {
	if previous {
		return "the kubelet no longer has the logs of the run that last ended"
	}
	return "the kubelet no longer has the logs of the current run"
}

type containerLogsTail struct {
	logs LogReader
}

// NewContainerLogsTail returns the container_logs_tail template. Its optional
// parameters are pod, container and previous ("true" or "false"); by default
// it reads the pod needing attention most, from the run that last ended.
func NewContainerLogsTail(logs LogReader) Template { return containerLogsTail{logs: logs} }

func (containerLogsTail) Name() string { return ContainerLogsTail }

func (containerLogsTail) Description() string {
	return "The end of one container's logs. Defaults to the pod needing attention most, from the run that last ended."
}

func (containerLogsTail) Params() []string { return []string{"pod", "container", "previous"} }

func (l containerLogsTail) Collect(ctx context.Context, c client.Reader, w *workload.Workload, params map[string]string) (Item, error) {
	for k := range params {
		if k != "pod" && k != "container" && k != "previous" {
			return Item{}, fmt.Errorf("%w: unknown parameter %q", ErrInvalidParams, k)
		}
	}
	all, err := w.Pods(ctx)
	if err != nil {
		return Item{}, err
	}
	pods := make([]*corev1.Pod, 0, len(all))
	for _, p := range all {
		pods = append(pods, p.Pod)
	}
	pod, err := pickPod(pods, params["pod"])
	if err != nil {
		return Item{}, err
	}
	status, err := pickContainer(pod, params["container"])
	if err != nil {
		return Item{}, err
	}
	previous := status.LastTerminationState.Terminated != nil
	switch params["previous"] {
	case "":
	case "true":
		previous = true
	case "false":
		previous = false
	default:
		return Item{}, fmt.Errorf("%w: previous must be true or false", ErrInvalidParams)
	}

	if neverRan(status) {
		data, err := json.Marshal(LogsView{Pod: pod.Name, Container: status.Name, Note: notStartedNote(pod, status)}, json.Deterministic(true))
		if err != nil {
			return Item{}, err
		}
		return Item{Data: data, Classification: ClassificationSensitive}, nil
	}
	if previous && status.LastTerminationState.Terminated == nil {
		data, err := json.Marshal(LogsView{Pod: pod.Name, Container: status.Name, Previous: true, Note: noPreviousNote}, json.Deterministic(true))
		if err != nil {
			return Item{}, err
		}
		return Item{Data: data, Classification: ClassificationSensitive}, nil
	}

	req := LogRequest{
		Namespace: w.Target.Namespace, Pod: pod.Name, Container: status.Name, Previous: previous,
		TailLines: LogTailLines,
	}
	raw, read, err := l.read(ctx, req)
	if err != nil {
		return Item{}, err
	}
	gone := logsGone(raw, pod, status)
	var notes []string
	// Without a run asked for, the current one stands in for a gone one.
	if gone && previous && params["previous"] == "" {
		req.Previous, previous = false, false
		if raw, read, err = l.read(ctx, req); err != nil {
			return Item{}, err
		}
		if gone = logsGone(raw, pod, status); gone {
			notes = append(notes, goneNote(true)+", nor of the current run")
		} else {
			notes = append(notes, goneNote(true)+", so these are the current run's")
		}
	} else if gone {
		notes = append(notes, goneNote(previous))
	}
	if gone {
		raw, read = nil, 0
	}

	// The pod was picked by name: drop logs of another pod since recreated
	// under it.
	var now corev1.Pod
	if err := c.Get(ctx, client.ObjectKeyFromObject(pod), &now); err != nil {
		return Item{}, fmt.Errorf("recheck pod %s: %w", pod.Name, err)
	}
	if now.UID != pod.UID {
		return Item{}, fmt.Errorf("%w: %s", ErrPodReplaced, pod.Name)
	}

	logs := tailUTF8(strings.ToValidUTF8(string(raw), "\uFFFD"), MaxLogBytes)
	if !gone && strings.TrimSpace(logs) == "" {
		notes = append(notes, silence(status, previous))
	}
	view := LogsView{Pod: pod.Name, Container: status.Name, Previous: previous, Logs: logs, Note: strings.Join(notes, "; ")}
	data, err := json.Marshal(view, json.Deterministic(true))
	if err != nil {
		return Item{}, err
	}
	return Item{
		Data:           data,
		Truncated:      int64(len(logs)) < read,
		OriginalBytes:  int(read),
		Classification: ClassificationSensitive,
	}, nil
}

// read returns the end of a container's logs and how many bytes were read.
func (l containerLogsTail) read(ctx context.Context, req LogRequest) ([]byte, int64, error) {
	stream, err := l.logs.Logs(ctx, req)
	if err != nil {
		return nil, 0, fmt.Errorf("read logs of %s/%s: %w", req.Pod, req.Container, err)
	}
	defer func() { _ = stream.Close() }()
	var tail tailBuffer
	read, err := io.Copy(&tail, io.LimitReader(stream, maxLogReadBytes))
	if err != nil {
		return nil, 0, fmt.Errorf("read logs of %s/%s: %w", req.Pod, req.Container, err)
	}
	return tail.buf, read, nil
}

// pickPod returns the named pod, which must be the target's, or the one
// needing attention most.
func pickPod(pods []*corev1.Pod, name string) (*corev1.Pod, error) {
	if name != "" {
		for _, p := range pods {
			if p.Name == name {
				return p, nil
			}
		}
		return nil, fmt.Errorf("%w: pod %q is not the target's", ErrInvalidParams, name)
	}
	if len(pods) == 0 {
		return nil, ErrNoPods
	}
	return slices.MinFunc(pods, func(a, b *corev1.Pod) int {
		return cmp.Or(
			cmp.Compare(healthRank(viewPod(a, "")), healthRank(viewPod(b, ""))),
			cmp.Compare(a.Name, b.Name),
		)
	}), nil
}

// pickContainer returns the named container, or the one restarted most. A
// container of the pod's spec with no status yet hasn't started.
func pickContainer(pod *corev1.Pod, name string) (corev1.ContainerStatus, error) {
	statuses := pod.Status.ContainerStatuses
	if name != "" {
		for _, s := range append(slices.Clone(statuses), pod.Status.InitContainerStatuses...) {
			if s.Name == name {
				return s, nil
			}
		}
		named := func(c corev1.Container) bool { return c.Name == name }
		if slices.ContainsFunc(pod.Spec.Containers, named) || slices.ContainsFunc(pod.Spec.InitContainers, named) {
			return corev1.ContainerStatus{Name: name}, nil
		}
		return corev1.ContainerStatus{}, fmt.Errorf("%w: pod %s has no container %q", ErrInvalidParams, pod.Name, name)
	}
	if len(statuses) == 0 {
		if len(pod.Spec.Containers) == 0 {
			return corev1.ContainerStatus{}, fmt.Errorf("pod %s has no containers", pod.Name)
		}
		return corev1.ContainerStatus{Name: pod.Spec.Containers[0].Name}, nil
	}
	return slices.MaxFunc(statuses, func(a, b corev1.ContainerStatus) int {
		return cmp.Or(cmp.Compare(a.RestartCount, b.RestartCount), cmp.Compare(b.Name, a.Name))
	}), nil
}

// tailBuffer keeps the last 2*MaxLogBytes bytes written to it, enough to
// cut MaxLogBytes on a rune boundary after invalid bytes are replaced.
type tailBuffer struct {
	buf []byte
}

func (b *tailBuffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	if over := len(b.buf) - 2*MaxLogBytes; over > 0 {
		b.buf = append(b.buf[:0], b.buf[over:]...)
	}
	return len(p), nil
}

// tailUTF8 keeps the last n bytes of s, starting on a rune boundary.
func tailUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := len(s) - n
	for i < len(s) && !utf8.RuneStart(s[i]) {
		i++
	}
	return s[i:]
}
