package check_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/hzerrad/themis/internal/catalog/check"
	"github.com/hzerrad/themis/internal/catalog/evidence"
)

// A definition is compiled when Themis starts, and one that doesn't compile
// is refused with a message naming the check.
func TestCompile(t *testing.T) {
	const valid = `
- name: has_pods
  version: "1"
  description: The workload runs pods
  reads: [pod_states]
  answers:
    - when: size(pod_states.pods) > 0
      answer: true
      reason: ${size(pod_states.pods)} pods
      cite: [ids.pod_states]
    - answer: false
      reason: no pods
`
	tests := []struct {
		name, edit, with, want string
	}{
		{"valid", "", "", ""},
		{"bad CEL", "size(pod_states.pods) > 0", "size(pod_states.pods) >", "check has_pods: answer 1: when: ERROR"},
		{"unknown evidence template", "reads: [pod_states]", "reads: [pod_state]", `check has_pods: reads unknown evidence template "pod_state"`},
		{"missing reason", "reason: no pods", "cite: [ids.pod_states]", "check has_pods: answer 2: reason is required"},
		{"containers of a false answer", "reason: no pods", "reason: no pods\n      containers: \"['app']\"", "check has_pods: answer 2: containers is only for a true answer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			defs, err := check.Parse([]byte(strings.Replace(valid, tt.edit, tt.with, 1)))
			if err != nil {
				t.Fatal(err)
			}
			_, err = check.Compile(defs, []string{evidence.PodStates})
			if got := errText(err); tt.want == "" && got != "" || !strings.HasPrefix(got, tt.want) {
				t.Errorf("error = %q, want it to start %q", got, tt.want)
			}
		})
	}
}

// A true answer names the containers it is true of. One that names none is
// unknown, so it never justifies a change to any container.
func TestContainers(t *testing.T) {
	const def = `
- name: has_pods
  version: "1"
  description: The workload runs pods
  reads: [pod_states]
  answers:
    - when: size(pod_states.pods) > 0
      answer: true
      reason: pods
      containers: %s
    - answer: false
      reason: no pods
`
	for expr, want := range map[string]struct {
		value check.Truth
		of    []string
	}{
		"pod_states.pods.map(p, p.containers.map(c, c.name)).flatten()": {check.True, []string{"app"}},
		"pod_states.pods.filter(p, false).map(p, p.name)":               {value: check.Unknown},
	} {
		defs, err := check.Parse([]byte(strings.Replace(def, "%s", expr, 1)))
		if err != nil {
			t.Fatal(err)
		}
		list, err := check.Compile(defs, []string{evidence.PodStates})
		if err != nil {
			t.Fatal(err)
		}
		got := list.Evaluate(evidence.Bundle{Items: []evidence.Item{item(t, "ps", evidence.PodStates, pods(healthyPod("checkout-1", "2")))}}, now)[0]
		if got.Value != want.value || !slices.Equal(got.Containers, want.of) {
			t.Errorf("%s: %s of %v, want %s of %v", expr, got.Value, got.Containers, want.value, want.of)
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
