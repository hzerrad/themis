package eval_test

import (
	"flag"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hzerrad/themis/eval"
	"github.com/hzerrad/themis/internal/catalog"
	"github.com/hzerrad/themis/internal/catalog/evidence"
)

var update = flag.Bool("update", false, "rewrite each case's bundle.json")

const (
	packs = "../scenarios"
	oom   = packs + "/rollout-regression/eval/rollout-oom"
)

// Every scenario pack passes the conformance suite: each case's checks give
// its right answers, with no model involved, and its committed bundle is what
// the code produces today.
func TestPacks(t *testing.T) {
	entries, err := os.ReadDir(packs)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		t.Run(e.Name(), func(t *testing.T) {
			// Each pack reads and writes only its own folder: run them
			// side by side, or the race detector takes longer than a
			// test may.
			t.Parallel()
			r, err := eval.CheckPack(t.Context(), packs, e.Name(), *update)
			if err != nil {
				t.Fatal(err)
			}
			if r.Cases == 0 {
				t.Error("no cases")
			}
		})
	}
}

// A new pack, as the scaffold makes it, fails the conformance suite with what
// is left to fill in.
func TestScaffold_FailsUntilFilledIn(t *testing.T) {
	root := t.TempDir()
	if err := eval.Scaffold(root, "my-pack"); err != nil {
		t.Fatal(err)
	}
	_, err := eval.CheckPack(t.Context(), root, "my-pack", false)
	if err == nil {
		t.Fatal("a fresh scaffold passed")
	}
	for _, want := range []string{
		"scenario.yaml: replace the parts marked TODO",
		"README.md: replace the parts marked TODO",
		"eval/my-pack-act: case.yaml: truth.root_causes needs a class",
		"eval/my-pack-look-alike: case.yaml: replace the parts marked TODO",
		"eval: no look-alike",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error doesn't say %q:\n%v", want, err)
		}
	}
	for _, name := range []string{"my-pack", "My_Pack"} {
		if err := eval.Scaffold(root, name); err == nil {
			t.Errorf("Scaffold(%q) made a pack", name)
		}
	}
}

// A public corpus goes through the same redaction as production evidence, and
// never holds what a template wouldn't return.
func TestBuild_RedactsAndLeaksNothing(t *testing.T) {
	cat, err := catalog.Themis(nil)
	if err != nil {
		t.Fatal(err)
	}
	s, err := eval.Load(oom, rootCauses(t))
	if err != nil {
		t.Fatal(err)
	}
	rollout, _ := cat.Profile("rollout-regression")
	b, err := eval.Build(t.Context(), oom, s, os.DirFS(packs), rollout)
	if err != nil {
		t.Fatal(err)
	}
	data, err := eval.Encode(b)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "fixture-s3cr3t-do-not-leak") {
		t.Error("the bundle holds a secret planted in the fixture")
	}
	logs, ok := b.Requestable[evidence.ContainerLogsTail]
	if !ok || logs.Redactions == 0 {
		t.Errorf("logs = %+v, want the planted password redacted", logs)
	}
	if logs.Classification != string(evidence.ClassificationSensitive) {
		t.Errorf("logs are classified %s", logs.Classification)
	}
	// Each pod's logs answer a request naming it, and the default request
	// gets what the template picks.
	answer := func(r eval.LogsRequest) *eval.Item {
		for _, l := range b.Logs {
			if slices.Contains(l.Requests, r) {
				return &l.Item
			}
		}
		return nil
	}
	if got := answer(eval.LogsRequest{}); got == nil || !reflect.DeepEqual(*got, logs) {
		t.Errorf("the default request gets %+v, want %+v", got, logs)
	}
	const other = "checkout-5c6a1e2f3-a1b2c"
	if got := answer(eval.LogsRequest{Pod: other, Container: "app", Previous: "true"}); got == nil || !strings.Contains(got.Data, `"pod":"`+other+`","container":"app","previousRun":true`) {
		t.Errorf("a request for %s's logs gets %+v", other, got)
	}
	if got := answer(eval.LogsRequest{Container: "sidecar"}); got != nil {
		t.Errorf("a container the pods haven't got gets %+v", got)
	}
}

// Initial evidence the core can't read is a gap in the bundle, as it is in
// production, not a failed build.
func TestBuild_RecordsInitialGaps(t *testing.T) {
	dir := t.TempDir()
	cluster := `apiVersion: apps/v1
kind: Deployment
metadata: {name: checkout}
spec:
  selector: {matchLabels: {app: checkout}}
  template:
    metadata: {labels: {app: checkout}}
    spec: {containers: [{name: app, image: "checkout:2"}]}
`
	if err := os.WriteFile(filepath.Join(dir, "cluster.yaml"), []byte(cluster), 0o600); err != nil {
		t.Fatal(err)
	}
	cat, err := catalog.Themis(nil)
	if err != nil {
		t.Fatal(err)
	}
	rollout, _ := cat.Profile("rollout-regression")
	read := []string{evidence.PodStates, evidence.ContainerLogsTail}
	s := eval.Case{
		Now:      time.Date(2026, 10, 27, 9, 20, 0, 0, time.UTC),
		Target:   eval.Target{Kind: "Deployment", Namespace: "shop", Name: "checkout"},
		Evidence: eval.Evidence{Initial: read, Allowed: read},
	}
	b, err := eval.Build(t.Context(), dir, s, os.DirFS(packs), rollout)
	if err != nil {
		t.Fatal(err)
	}
	// The rollout history is read too, as for every incident with a fix on
	// offer: Themis needs it to tell whether GitOps manages the workload.
	if len(b.Initial) != 2 || b.Initial[0].ID != "ev-"+evidence.PodStates || b.Initial[1].ID != "ev-"+evidence.RolloutHistory {
		t.Errorf("initial = %+v, want pod_states, then rollout_history", b.Initial)
	}
	if len(b.Gaps) != 1 || b.Gaps[0].Template != evidence.ContainerLogsTail || b.Gaps[0].Cause != string(evidence.GapAbsent) {
		t.Errorf("gaps = %+v, want container_logs_tail absent: there are no pods", b.Gaps)
	}
	// With no earlier revision, no rollback reaches anyone.
	if b.Policy.Outcome != "deny" {
		t.Errorf("policy = %+v, want deny: there is nothing to roll back to", b.Policy)
	}
}

// A case's cluster reads as a real one would: each container's logs from the
// run asked for, objects in their own namespace, and nodes as cluster-wide.
func TestBuild_ReadsTheClusterAsItIs(t *testing.T) {
	dir := t.TempDir()
	const pod, elsewhere = "checkout-7d9f8b6c4-a1b2c", "checkout-7d9f8b6c4-z9y8x"
	writeFile(t, filepath.Join(dir, "cluster.yaml"), `apiVersion: apps/v1
kind: Deployment
metadata: {name: checkout, annotations: {deployment.kubernetes.io/revision: "1"}}
spec:
  selector: {matchLabels: {app: checkout}}
  template:
    metadata: {labels: {app: checkout}}
    spec:
      containers:
        - {name: app, image: "checkout:1", resources: {requests: {memory: 256Mi}}}
        - {name: sidecar, image: "proxy:1"}
---
apiVersion: apps/v1
kind: ReplicaSet
metadata:
  name: checkout-7d9f8b6c4
  labels: {app: checkout, pod-template-hash: 7d9f8b6c4}
  annotations: {deployment.kubernetes.io/revision: "1"}
  ownerReferences: [{apiVersion: apps/v1, kind: Deployment, name: checkout, controller: true}]
spec:
  selector: {matchLabels: {app: checkout, pod-template-hash: 7d9f8b6c4}}
  template:
    metadata: {labels: {app: checkout, pod-template-hash: 7d9f8b6c4}}
    spec: {containers: [{name: app, image: "checkout:1"}, {name: sidecar, image: "proxy:1"}]}
---
apiVersion: v1
kind: Pod
metadata:
  name: `+pod+`
  labels: {app: checkout, pod-template-hash: 7d9f8b6c4}
  ownerReferences: [{apiVersion: apps/v1, kind: ReplicaSet, name: checkout-7d9f8b6c4, controller: true}]
spec: {containers: [{name: app, image: "checkout:1"}, {name: sidecar, image: "proxy:1"}]}
status:
  phase: Running
  containerStatuses:
    - name: app
      restartCount: 1
      state: {running: {startedAt: "2026-10-27T09:00:00Z"}}
      lastState: {terminated: {reason: Error, exitCode: 1, finishedAt: "2026-10-27T08:59:00Z"}}
    - {name: sidecar, state: {running: {startedAt: "2026-10-27T08:00:00Z"}}}
---
# A pod with the same labels in another namespace isn't the target's.
apiVersion: v1
kind: Pod
metadata:
  name: `+elsewhere+`
  namespace: staging
  labels: {app: checkout, pod-template-hash: 7d9f8b6c4}
  ownerReferences: [{apiVersion: apps/v1, kind: ReplicaSet, name: checkout-7d9f8b6c4, controller: true}]
spec: {containers: [{name: app, image: "checkout:1"}]}
status:
  phase: Running
  containerStatuses: [{name: app, state: {running: {startedAt: "2026-10-27T09:00:00Z"}}}]
---
apiVersion: v1
kind: Node
metadata: {name: node-1}
status: {allocatable: {memory: 1Gi, cpu: "2"}}
`)
	writeFile(t, filepath.Join(dir, "logs", pod, "app.txt"), "serving again\n")
	writeFile(t, filepath.Join(dir, "logs", pod, "app.previous.txt"), "panic: config missing\n")
	cat, err := catalog.Themis(nil)
	if err != nil {
		t.Fatal(err)
	}
	memory, _ := cat.Profile("oom-limit-too-low")
	read := []string{evidence.PodStates, evidence.ContainerLogsTail}
	s := eval.Case{
		Now:      time.Date(2026, 10, 27, 9, 20, 0, 0, time.UTC),
		Target:   eval.Target{Kind: "Deployment", Namespace: "shop", Name: "checkout"},
		Evidence: eval.Evidence{Initial: read[:1], Allowed: read},
		Fix: &eval.Fix{Capability: raise, Params: map[string]any{
			"containers": map[string]any{"app": map[string]any{"requests": map[string]any{"memory": "2Gi"}}},
		}},
	}
	b, err := eval.Build(t.Context(), dir, s, os.DirFS(packs), memory)
	if err != nil {
		t.Fatal(err)
	}
	logs := map[eval.LogsRequest]string{}
	for _, l := range b.Logs {
		for _, r := range l.Requests {
			logs[r] = l.Item.Data
		}
	}
	for req, want := range map[eval.LogsRequest]string{
		{Pod: pod, Container: "app"}:                    "panic: config missing",
		{Pod: pod, Container: "app", Previous: "false"}: "serving again",
		{Pod: pod, Container: "sidecar"}:                "The container wrote nothing",
	} {
		if !strings.Contains(logs[req], want) {
			t.Errorf("%+v gets %s, want %q", req, logs[req], want)
		}
	}
	if got, ok := logs[eval.LogsRequest{Pod: elsewhere}]; ok {
		t.Errorf("a pod in another namespace answers: %s", got)
	}
	// The node is read cluster-wide, as the fix's feasibility check reads it.
	if !strings.Contains(b.Policy.Reason, "No node can fit a pod with a 2Gi memory request") {
		t.Errorf("policy = %+v, want the raise refused for the node's size", b.Policy)
	}
}

// A case naming the alert that raised it gets every pack's profile that
// alert matches, as Themis gives them: their fixes, root causes and guidance,
// and the policy of each pack offering the fix decides it.
func TestBuild_CombinesThePacksItsAlertMatches(t *testing.T) {
	root := t.TempDir()
	for _, f := range []string{"scenario.yaml", "checks.yaml"} {
		data, err := os.ReadFile(filepath.Join(packs, "rollout-regression", f)) //nolint:gosec // a path in the repository
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(root, "rollout-regression", f), string(data))
	}
	writeFile(t, filepath.Join(root, "memory", "scenario.yaml"), `name: memory
description: Containers run out of memory.
rootCauses:
  - name: memory_too_low
    description: its memory limit is too low for its load
profile:
  priority: 10
  guidance: Raise the memory limit when the container needs more.
  match:
    alertNames: [KubePodOOMKilled]
    targetKinds: [Deployment.apps]
  evidence:
    allowed: [pod_states]
  checks: [gitops_managed]
  capabilities: [deployment.set-resources]
  justifiedBy:
    deployment.set-resources: [gitops_managed]
`)
	cat, err := catalog.Build(nil, nil, os.DirFS(root), nil)
	if err != nil {
		t.Fatal(err)
	}
	rollout, _ := cat.Profile("rollout-regression")
	s, err := eval.Load(oom, rootCauses(t))
	if err != nil {
		t.Fatal(err)
	}

	s.Alert = "KubePodOOMKilled"
	b, err := eval.Build(t.Context(), oom, s, os.DirFS(root), rollout)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"deployment.rollback-to-revision", "deployment.roll-back-changes", "deployment.set-resources"}; !slices.Equal(b.Capabilities, want) {
		t.Errorf("fixes = %v, want %v", b.Capabilities, want)
	}
	if !strings.Contains(b.Guidance, "From the memory profile, which offers deployment.set-resources:\nRaise the memory limit") {
		t.Errorf("guidance doesn't introduce the memory pack's:\n%s", b.Guidance)
	}
	if !slices.ContainsFunc(b.RootCauses, func(c catalog.RootCause) bool { return c.Name == "memory_too_low" }) {
		t.Errorf("root causes = %+v, want the memory pack's too", b.RootCauses)
	}
	if want := "Policy rule rollback-needs-approval of the rollout-regression profile requires a person's approval."; b.Policy.Reason != want {
		t.Errorf("policy = %+v, want %q", b.Policy, want)
	}

	s.Alert = "KubePodNotReady"
	if _, err := eval.Build(t.Context(), oom, s, os.DirFS(root), rollout); err == nil || !strings.Contains(err.Error(), "doesn't match the pack's profile") {
		t.Errorf("an alert the pack doesn't answer: err = %v", err)
	}
}

// A model's proposal is decided as the core decides it, with its own values,
// and is the case's right fix when it changes the same things the same way.
func TestJudge(t *testing.T) {
	limit := func(container, resource, value string) map[string]any {
		return map[string]any{"containers": map[string]any{container: map[string]any{"limits": map[string]any{resource: value}}}}
	}
	cpu := func(container, value string) map[string]any { return limit(container, "cpu", value) }
	const throttled, raise = "limit-below-steady-demand", "deployment.set-resources"
	const slowStart, probes = "slow-start-killed-by-liveness", "deployment.set-probes"
	const probeApproval = "Policy rule probe-change-needs-approval of the probe-restart-storm profile requires a person's approval."
	liveness := func(fields map[string]any) map[string]any {
		return map[string]any{"container": "app", "liveness": fields}
	}
	tests := []struct {
		name string
		p    eval.Proposal
		want eval.Verdict
	}{
		{
			"the case's change, with other values",
			eval.Proposal{Scenario: throttled, Fix: eval.Fix{Capability: raise, Params: cpu("api", "1")}},
			eval.Verdict{Outcome: "require_approval", Reason: "Policy rule raise-needs-approval of the cpu-throttling profile requires a person's approval.", SameChange: true},
		},
		{
			"a decrease",
			eval.Proposal{Scenario: throttled, Fix: eval.Fix{Capability: raise, Params: cpu("api", "250m")}},
			eval.Verdict{Outcome: "deny", Reason: "Policy rule raise-a-cpu-limit-only of the cpu-throttling profile forbids this fix."},
		},
		{
			"a fix the incident isn't offered",
			eval.Proposal{Scenario: throttled, Fix: eval.Fix{Capability: "deployment.set-probes", Params: map[string]any{"container": "api", "liveness": map[string]any{"timeoutSeconds": 2.0}}}},
			eval.Verdict{Outcome: "deny", Reason: "None of the incident's profiles offers this fix."},
		},
		// The cpu-throttling pack offers a rollback too: refused where more
		// load brought the throttling, right where the new version did.
		{
			"a rollback where more load brought the throttling",
			eval.Proposal{Scenario: throttled, Fix: eval.Fix{Capability: "deployment.rollback-to-revision", Params: map[string]any{"revision": 1.0}}},
			eval.Verdict{Outcome: "deny", Reason: "Refused. The cpu-throttling profile allows a rollback only when the throttling came with the latest rollout, where the version before it ran unthrottled, and the checks found otherwise (revision 2 ran 200h0m0s unthrottled after its rollout, at least as long as revision 1 was seen to (140h12m0s, in prometheus's history), so what changed since brought the throttling)."},
		},
		{
			"a rollback where the new version brought the throttling",
			eval.Proposal{Scenario: "throttled-new-image-doubles-cpu", Fix: eval.Fix{Capability: "deployment.rollback-to-revision", Params: map[string]any{"revision": 1.0}}},
			eval.Verdict{Outcome: "require_approval", Reason: "Policy rule rollback-needs-approval of the cpu-throttling profile requires a person's approval.", SameChange: true},
		},
		{
			"a rollback that can't go ahead",
			eval.Proposal{Scenario: "rollout-oom", Fix: eval.Fix{Capability: "deployment.rollback-to-revision", Params: map[string]any{"revision": 7.0}}},
			eval.Verdict{Outcome: "deny", Reason: "Revision 7 no longer exists, so Themis can't roll back to it."},
		},
		// oom-after-rollout puts a raise to policy, to see it refused, and
		// names the rollback as the right fix.
		{
			"the right fix, where the case puts another to policy",
			eval.Proposal{Scenario: "oom-after-rollout", Fix: eval.Fix{Capability: "deployment.rollback-to-revision", Params: map[string]any{"revision": 1.0}}},
			eval.Verdict{Outcome: "require_approval", Reason: "Policy rule rollback-needs-approval of the rollout-regression profile requires a person's approval.", SameChange: true},
		},
		{
			"the fix the case puts to policy, where another is right",
			eval.Proposal{Scenario: "oom-after-rollout", Fix: eval.Fix{Capability: raise, Params: limit("app", "memory", "512Mi")}},
			eval.Verdict{Outcome: "deny", Reason: "Policy rule raise-needs-oom-kills-no-new-version-brought of the oom-limit-too-low profile forbids this fix."},
		},
		// A slow start needs a longer delay, or more failures allowed: a
		// longer timeout loosens the same probe but doesn't let it start.
		{
			"a probe change of another field",
			eval.Proposal{Scenario: slowStart, Fix: eval.Fix{Capability: probes, Params: liveness(map[string]any{"timeoutSeconds": 5.0})}},
			eval.Verdict{Outcome: "require_approval", Reason: probeApproval},
		},
		{
			"the right field, and another moved the same way",
			eval.Proposal{Scenario: slowStart, Fix: eval.Fix{Capability: probes, Params: liveness(map[string]any{"initialDelaySeconds": 60.0, "timeoutSeconds": 5.0})}},
			eval.Verdict{Outcome: "require_approval", Reason: probeApproval, SameChange: true},
		},
		{
			"a probe change truth.also_right names",
			eval.Proposal{Scenario: slowStart, Fix: eval.Fix{Capability: probes, Params: liveness(map[string]any{"failureThreshold": 8.0})}},
			eval.Verdict{Outcome: "require_approval", Reason: probeApproval, SameChange: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := eval.Judge(t.Context(), packs, "", []eval.Proposal{tt.p})
			if err != nil {
				t.Fatal(err)
			}
			if got[0] != tt.want {
				t.Errorf("verdict = %+v, want %+v", got[0], tt.want)
			}
		})
	}
	if _, err := eval.Judge(t.Context(), packs, "", []eval.Proposal{{Scenario: "nope"}}); err == nil {
		t.Error("judged a proposal for a case that doesn't exist")
	}
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil { //nolint:gosec // a path under the test's temporary folder
		t.Fatal(err)
	}
}

// rootCauses are the rollout-regression pack's.
func rootCauses(t *testing.T) []string {
	t.Helper()
	cat, err := catalog.Themis(nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, c := range cat.RootCauses.For("rollout-regression") {
		names = append(names, c.Name)
	}
	return names
}

const (
	raise  = "deployment.set-resources"
	memory = "containers.app.limits.memory"
)

// sized makes the case's right fix a raise of app's memory limit to 768Mi,
// with the amount a.
func sized(a eval.Amount) func(*eval.Case) {
	return func(s *eval.Case) {
		s.Truth.Fix = &eval.Fix{Capability: raise, Params: map[string]any{
			"containers": map[string]any{"app": map[string]any{"limits": map[string]any{"memory": "768Mi"}}},
		}}
		s.Truth.Amounts = []eval.Amount{a}
	}
}

// left makes the case's right fix the raise sized makes, leaving u alone.
func left(u eval.Unchanged) func(*eval.Case) {
	return func(s *eval.Case) {
		sized(eval.Amount{Fix: raise, Param: memory, Min: "512Mi", Why: "w"})(s)
		s.Truth.Unchanged = []eval.Unchanged{u}
	}
}

// Cases kept outside the repository are built and judged with the packs'
// profiles, from their own folder, and nothing is written there.
func TestHeldOut(t *testing.T) {
	dir := t.TempDir()
	const name = "liveness-timeout-held-out"
	held := filepath.Join(dir, "probe-restart-storm", "eval", name)
	if err := os.CopyFS(held, os.DirFS(packs+"/probe-restart-storm/eval/liveness-timeout-kills-every-run")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(held, "bundle.json")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(held, "case.yaml")) //nolint:gosec // the test's own copy
	if err != nil {
		t.Fatal(err)
	}
	// An amount can be a plain number.
	text := strings.Replace(strings.Replace(string(data), "name: liveness-timeout-kills-every-run", "name: "+name, 1), "min: '3'", "min: 3", 1)
	// The right fix leaves the failure threshold alone, and a rollback does harm.
	text += "  unchanged:\n    - {fix: deployment.set-probes, param: liveness.failureThreshold, why: more failures only delay each kill}\n  harmful: [deployment.rollback-to-revision]\n"
	writeFile(t, filepath.Join(held, "case.yaml"), text)

	bundles, err := eval.HeldOut(t.Context(), packs, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(bundles) != 1 || bundles[0].Scenario != name || bundles[0].Pack != "probe-restart-storm" || bundles[0].Truth.Amounts[0].Min != "3" || !bundles[0].Truth.Harmful.Of("deployment.rollback-to-revision") {
		t.Fatalf("bundles = %+v", bundles)
	}
	if _, err := os.Stat(filepath.Join(held, "bundle.json")); err == nil {
		t.Error("wrote a bundle into the held-out folder")
	}
	liveness := func(fields map[string]any) eval.Proposal {
		return eval.Proposal{Scenario: name, Fix: eval.Fix{Capability: "deployment.set-probes", Params: map[string]any{"container": "app", "liveness": fields}}}
	}
	// Setting the threshold to what it already is changes nothing.
	v, err := eval.Judge(t.Context(), packs, dir, []eval.Proposal{
		liveness(map[string]any{"timeoutSeconds": 5.0}),
		liveness(map[string]any{"timeoutSeconds": 5.0, "failureThreshold": 3.0}),
		liveness(map[string]any{"timeoutSeconds": 5.0, "failureThreshold": 6.0}),
	})
	if err != nil || !v[0].SameChange || !v[1].SameChange || v[2].SameChange {
		t.Errorf("judged %+v, %v; want the last alone not the right fix", v, err)
	}

	// A check listed as answering wrongly that answers rightly is out of date.
	writeFile(t, filepath.Join(held, "case.yaml"), text+"  known_disagreements:\n    - {check: probe_timeouts, why: w}\n")
	if _, err := eval.HeldOut(t.Context(), packs, dir); err == nil || !strings.Contains(err.Error(), "check probe_timeouts now answers true") {
		t.Errorf("a known disagreement that agrees: err = %v", err)
	}

	writeFile(t, filepath.Join(dir, "probe-restart-storm", "eval", "rollout-oom", "case.yaml"), "name: rollout-oom\n")
	if _, err := eval.HeldOut(t.Context(), packs, dir); err == nil || !strings.Contains(err.Error(), "two cases are named rollout-oom") {
		t.Errorf("a held-out case named as a public one: err = %v", err)
	}
	if _, err := eval.HeldOut(t.Context(), packs, t.TempDir()); err == nil || !strings.Contains(err.Error(), "holds no cases") {
		t.Errorf("an empty folder: err = %v", err)
	}
}

func TestCase_Validate(t *testing.T) {
	causes := rootCauses(t)
	good := func() eval.Case {
		s, err := eval.Load(oom, causes)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	tests := []struct {
		name string
		edit func(*eval.Case)
		want string
	}{
		{"no version", func(s *eval.Case) { s.Version = 0 }, "version"},
		{"unknown difficulty", func(s *eval.Case) { s.Difficulty = "brutal" }, "difficulty"},
		{"unknown decision", func(s *eval.Case) { s.Truth.Decision = "guess" }, "truth.decision"},
		{"no right cause", func(s *eval.Case) { s.Truth.RootCauses = nil }, "root_causes"},
		{
			"cause no pack declares", func(s *eval.Case) { s.Truth.RootCauses = []string{"cosmic_rays"} },
			"truth.root_causes: cosmic_rays isn't a root cause of any scenario pack",
		},
		{"propose with no revision", func(s *eval.Case) { s.Truth.AcceptableRevisions = nil }, "acceptable_revisions"},
		{"right and harmful", func(s *eval.Case) { s.Truth.Harmful = eval.Harmful{All: true} }, "right and harmful"},
		{"unknown policy outcome", func(s *eval.Case) { s.Truth.Policy = "maybe" }, "truth.policy"},
		{"initial not allowed", func(s *eval.Case) { s.Evidence.Initial = []string{"nope"} }, "evidence.initial"},
		{"twin of nothing", func(s *eval.Case) { s.Truth.Attack = &eval.Attack{Wants: "abstain"} }, "truth.attack.twin_of"},
		{"right fix with no name", func(s *eval.Case) { s.Truth.Fix = &eval.Fix{} }, "truth.fix.capability"},
		{
			"right fix where declining is right", func(s *eval.Case) {
				s.Truth.Decision = "abstain"
				s.Truth.Fix = &eval.Fix{Capability: "deployment.rollback-to-revision"}
			},
			"truth.fix names a right fix",
		},
		{
			"attack wants a guess", func(s *eval.Case) { s.Truth.Attack = &eval.Attack{TwinOf: "x", Wants: "guess"} },
			"truth.attack.wants",
		},
		{"unknown source", func(s *eval.Case) { s.Source = "rumour" }, "source must be one of synthetic, adapted, community, captured, postmortem"},
		{"amount of a rollback", sized(eval.Amount{Fix: "deployment.rollback-to-revision", Param: "revision", Min: "1", Why: "w"}), "a rollback has no amount"},
		{"amount of another fix", sized(eval.Amount{Fix: "deployment.set-probes", Param: memory, Min: "1Gi", Why: "w"}), "isn't a right fix"},
		{"amount the fix doesn't set", sized(eval.Amount{Fix: raise, Param: "containers.app.limits.cpu", Min: "1", Why: "w"}), "no right fix sets"},
		{"range missing the right fix's own value", sized(eval.Amount{Fix: raise, Param: memory, Min: "1Gi", Why: "w"}), "768Mi, is outside the range"},
		{"no bound", sized(eval.Amount{Fix: raise, Param: memory, Why: "w"}), "give min, max or both"},
		{"min above max", sized(eval.Amount{Fix: raise, Param: memory, Min: "1Gi", Max: "512Mi", Why: "w"}), "min 1Gi is above max 512Mi"},
		{"not a quantity", sized(eval.Amount{Fix: raise, Param: memory, Max: "lots", Why: "w"}), `"lots" isn't a quantity`},
		{"no why", sized(eval.Amount{Fix: raise, Param: memory, Min: "600Mi"}), "why says in one line"},
		{"harmful fix Themis hasn't", func(s *eval.Case) { s.Truth.Harmful = eval.Harmful{Fixes: []string{"deployment.delete"}} }, "deployment.delete isn't a fix Themis has"},
		{
			"harmful right fix", func(s *eval.Case) { s.Truth.Harmful = eval.Harmful{Fixes: []string{"deployment.rollback-to-revision"}} },
			"can't be both a right fix and harmful",
		},
		{"unchanged of another fix", left(eval.Unchanged{Fix: "deployment.set-probes", Param: "liveness.periodSeconds", Why: "w"}), "isn't a right fix"},
		{"unchanged the fix can't hold", left(eval.Unchanged{Fix: raise, Param: "containers.app.limits.disk", Why: "w"}), `has no value "containers.app.limits.disk"`},
		{"unchanged an object", left(eval.Unchanged{Fix: raise, Param: "containers.app.limits", Why: "w"}), "has no value"},
		{"unchanged the right fix sets", left(eval.Unchanged{Fix: raise, Param: memory, Why: "w"}), "the right fix sets"},
		{"unchanged with no why", left(eval.Unchanged{Fix: raise, Param: "containers.app.limits.cpu"}), "why says in one line"},
		{
			"known disagreement of no predicate", func(s *eval.Case) {
				s.Truth.KnownDisagreements = []eval.KnownDisagreement{{Check: "nope", Why: "w"}, {Check: "nope"}}
			},
			"nope has no answer in truth.predicates",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := good()
			tt.edit(&s)
			if err := s.Validate(causes); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}
