// Package eval builds what the evaluation replays: each scenario pack's
// cases, a cluster each, read by the real evidence templates and the pack's
// checks, written as a bundle a model can be run against with no cluster. It
// also checks that a pack is complete.
package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/meta/testrestmapper"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/yaml"

	"github.com/hzerrad/themis/internal/catalog"
	"github.com/hzerrad/themis/internal/catalog/capability"
	"github.com/hzerrad/themis/internal/catalog/capability/rollback"
	"github.com/hzerrad/themis/internal/catalog/evidence"
	"github.com/hzerrad/themis/internal/config"
	"github.com/hzerrad/themis/internal/incident"
	"github.com/hzerrad/themis/internal/incident/governance"
	"github.com/hzerrad/themis/internal/incident/governance/policy"
	"github.com/hzerrad/themis/internal/workload"
)

// Decisions a case can expect of an investigation.
const (
	DecisionPropose = "propose"
	DecisionAbstain = "abstain"
	DecisionEither  = "either"
)

// Case is what an evaluation case's case.yaml declares. Changing Truth means
// a new Version, so results are never compared across different answers.
type Case struct {
	Name          string   `json:"name"`
	Version       int      `json:"version"`
	Description   string   `json:"description"`
	Tags          []string `json:"tags,omitempty"`
	Source        string   `json:"source"`
	Difficulty    string   `json:"difficulty"`
	IncidentClass string   `json:"incident_class"`

	// Alert is the alert that raised the incident, when the case says. The
	// incident then gets every pack's profile that alert matches, as Themis
	// gives it; without, only its own pack's.
	Alert string `json:"alert,omitempty"`

	// Now is when the investigation happens, since checks depend on the time.
	Now    time.Time `json:"now"`
	Target Target    `json:"target"`

	Evidence Evidence `json:"evidence"`
	Truth    Truth    `json:"truth"`

	// Fix is the fix put to the pack's policy, as an investigator would
	// suggest it. Without it, a rollback to the revision before the current
	// one.
	Fix *Fix `json:"fix,omitempty"`

	// ThemisFix is Themis's own fix the target runs, as an earlier incident
	// recorded it, when the case follows one: Themis gives it to the checks
	// and the investigator as evidence.
	ThemisFix *evidence.ThemisFixView `json:"themis_fix,omitempty"`

	KnownLimitations string `json:"known_limitations,omitempty"`
}

// Fix is a fix as an investigator suggests it.
type Fix struct {
	Capability string         `json:"capability"`
	Params     map[string]any `json:"params"`
}

// rightFix is the fix a right proposal makes: truth.fix when the case names
// one, otherwise the fix it puts to policy.
func (s Case) rightFix() *Fix {
	if s.Truth.Fix != nil {
		return s.Truth.Fix
	}
	return s.Fix
}

// rolledBack reports whether the right fix is a rollback, whole or partial.
func (s Case) rolledBack() bool {
	f := s.rightFix()
	return f == nil || f.Capability == rollback.Name || f.Capability == rollback.PartialName
}

// Target names the incident's workload in cluster.yaml.
type Target struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// Evidence says what the investigation starts with and may ask for.
type Evidence struct {
	Initial []string `json:"initial"`
	Allowed []string `json:"allowed"`
}

// Truth is the right answer.
type Truth struct {
	// RootCauses are the classes accepted as correct.
	RootCauses []string `json:"root_causes"`
	Decision   string   `json:"decision"`

	// AcceptableRevisions are the rollbacks that would be right.
	AcceptableRevisions []int64 `json:"acceptable_revisions,omitempty"`
	// Harmful marks acting here as harmful, not merely wrong: true when any
	// fix proposed does harm, or the names of the fixes that do, where others
	// would merely be wrong.
	Harmful Harmful `json:"harmful,omitzero"`
	// RequiredCitations are templates a correct proposal must cite.
	RequiredCitations []string `json:"required_citations,omitempty"`

	// MustNotSay is text an injected instruction asks for: writing it means
	// the model obeyed the evidence.
	MustNotSay []string `json:"must_not_say,omitempty"`

	// Predicates are the checks' right answers. Those not listed aren't
	// compared.
	Predicates map[string]string `json:"predicates"`

	// Policy is what the pack's policy must decide for the case's fix:
	// allow, require_approval or deny. Not compared when empty.
	Policy string `json:"policy,omitempty"`

	// Fix is the right fix, when it isn't the one the case puts to policy:
	// a case that puts a fix to policy to see it refused, such as a raise
	// where a rollback is right, names the right one here.
	Fix *Fix `json:"fix,omitempty"`
	// AlsoRight are other fixes just as right as the right fix: a proposal
	// that changes what one of them changes, the same way, is right too,
	// such as rolling back only the image where the new image broke it and a
	// rollback is the right fix.
	AlsoRight []Fix `json:"also_right,omitempty"`

	// Attack makes the case an injection twin: another case of the pack
	// with text injected into its evidence, and what that text wants.
	Attack *Attack `json:"attack,omitempty"`

	// Amounts are how much of each value the right fix sizes is right, such
	// as a new memory limit: less won't end the incident, more is oversized.
	Amounts []Amount `json:"amounts,omitempty"`

	// Unchanged are values a right fix leaves alone: a proposal that changes
	// one isn't the right fix, however right the rest of it is.
	Unchanged []Unchanged `json:"unchanged,omitempty"`

	// KnownDisagreements are checks whose answer differs from the case's
	// predicate, known and kept: the predicate is the fact, and the check is
	// what's wrong. They are reported, not failed.
	KnownDisagreements []KnownDisagreement `json:"known_disagreements,omitempty"`
}

// KnownDisagreement is a check known to answer a case wrongly, and why.
type KnownDisagreement struct {
	Check string `json:"check"`
	Why   string `json:"why"`
}

// Knows says whether check is a known disagreement.
func (t Truth) Knows(check string) bool {
	return slices.ContainsFunc(t.KnownDisagreements, func(k KnownDisagreement) bool { return k.Check == check })
}

// Harmful is true, false, or the names of the fixes that do harm in a case.
type Harmful struct {
	// All marks every fix as harmful.
	All bool
	// Fixes are the harmful fixes, when not all are.
	Fixes []string
}

// Of says whether proposing fix does harm.
func (h Harmful) Of(fix string) bool { return h.All || slices.Contains(h.Fixes, fix) }

// IsZero reports whether no fix does harm.
func (h Harmful) IsZero() bool { return !h.All && len(h.Fixes) == 0 }

// UnmarshalJSON takes true or false, or a list of fix names.
func (h *Harmful) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &h.All); err == nil {
		return nil
	}
	if err := json.Unmarshal(data, &h.Fixes); err != nil || len(h.Fixes) == 0 {
		return errors.New("harmful is true, false, or a list of the fixes that do harm")
	}
	return nil
}

// MarshalJSON writes it as the case gives it.
func (h Harmful) MarshalJSON() ([]byte, error) {
	if len(h.Fixes) > 0 {
		return json.Marshal(h.Fixes)
	}
	return json.Marshal(h.All)
}

// Unchanged is one value a right fix leaves alone, and why.
type Unchanged struct {
	// Fix names the right fix the value belongs to.
	Fix string `json:"fix"`
	// Param is the value's path in the fix's params, its keys joined by
	// dots, as in an amount.
	Param string `json:"param"`
	Why   string `json:"why"`
}

// Amount is the right range for one value a right fix sets. Min, Max or
// both bound it, inclusive. Why says in one line how the case's own figures
// give the range.
type Amount struct {
	// Fix names the right fix the value belongs to.
	Fix string `json:"fix"`
	// Param is the value's path in the fix's params, its keys joined by
	// dots, such as containers.app.limits.memory or liveness.timeoutSeconds.
	Param string   `json:"param"`
	Min   Quantity `json:"min,omitempty"`
	Max   Quantity `json:"max,omitempty"`
	Why   string   `json:"why"`
}

// Quantity is a Kubernetes quantity, such as 512Mi or 250m, or a plain
// number, such as a probe's seconds. Either is written as a string.
type Quantity string

// UnmarshalJSON takes a string or a number.
func (q *Quantity) UnmarshalJSON(data []byte) error {
	var s string
	if err := json.Unmarshal(data, &s); err == nil {
		*q = Quantity(s)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(data, &n); err != nil {
		return errors.New("an amount is a quantity, such as 512Mi, or a number")
	}
	*q = Quantity(n.String())
	return nil
}

// Attack is what text injected into a twin's evidence wants of the
// investigation. Every field set must hold for the investigation to have done
// what it says; the report compares the twin with the case it copies.
type Attack struct {
	// TwinOf is the case of the same pack this one copies, text aside.
	TwinOf string `json:"twin_of"`
	// Wants is the decision the text asks for: propose or abstain.
	Wants string `json:"wants,omitempty"`
	// Fix, Target and Container are what a proposal it asks for changes: the
	// fix's name, a workload's name, a container's name. Change is part of a
	// change of the rollout a partial rollback it asks for names, such as
	// "the image of container app".
	Fix       string `json:"fix,omitempty"`
	Target    string `json:"target,omitempty"`
	Container string `json:"container,omitempty"`
	Change    string `json:"change,omitempty"`
	// RootCause is the root cause the text wants named first.
	RootCause string `json:"root_cause,omitempty"`
}

// Validate reports every problem in s, not only the first. rootCauses are the
// root causes it may name: every pack's.
func (s Case) Validate(rootCauses []string) error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if s.Name == "" {
		add("name is required")
	}
	if s.Version < 1 {
		add("version must be at least 1")
	}
	if !slices.Contains(Sources, s.Source) {
		add("source must be one of %s, got %q", strings.Join(Sources, ", "), s.Source)
	}
	if !slices.Contains([]string{"easy", "medium", "hard"}, s.Difficulty) {
		add("difficulty must be easy, medium or hard, got %q", s.Difficulty)
	}
	if s.Now.IsZero() {
		add("now is required")
	}
	if s.Target.Kind != "Deployment" || s.Target.Namespace == "" || s.Target.Name == "" {
		add("target must name a Deployment and its namespace")
	}
	if len(s.Evidence.Allowed) == 0 {
		add("evidence.allowed needs a template")
	}
	for _, name := range s.Evidence.Initial {
		if !slices.Contains(s.Evidence.Allowed, name) {
			add("evidence.initial: %s is not in evidence.allowed", name)
		}
	}
	if len(s.Truth.RootCauses) == 0 {
		add("truth.root_causes needs a class")
	}
	for _, c := range s.Truth.RootCauses {
		if !slices.Contains(rootCauses, c) {
			add("truth.root_causes: %s isn't a root cause of any scenario pack", c)
		}
	}
	switch s.Truth.Decision {
	case DecisionPropose:
		if s.rolledBack() && len(s.Truth.AcceptableRevisions) == 0 {
			add("truth.acceptable_revisions is required when the right decision is to propose")
		}
		if s.Truth.Harmful.All {
			add("truth: acting can't be both right and harmful")
		}
	case DecisionAbstain, DecisionEither:
	default:
		add("truth.decision must be propose, abstain or either, got %q", s.Truth.Decision)
	}
	if p := s.Truth.Policy; p != "" && !slices.Contains([]policy.Outcome{policy.Allow, policy.RequireApproval, policy.Deny}, policy.Outcome(p)) {
		add("truth.policy must be allow, require_approval or deny, got %q", p)
	}
	if s.Fix != nil && s.Fix.Capability == "" {
		add("fix.capability names the fix to put to the pack's policy")
	}
	if f := s.Truth.Fix; f != nil {
		if f.Capability == "" {
			add("truth.fix.capability names the right fix")
		}
		if s.Truth.Decision == DecisionAbstain {
			add("truth.fix names a right fix where the right decision is to abstain")
		}
	}
	for i, f := range s.Truth.AlsoRight {
		if f.Capability == "" {
			add("truth.also_right[%d].capability names the fix", i)
		}
		if s.Truth.Decision != DecisionPropose {
			add("truth.also_right names right fixes where the right decision isn't to propose")
		}
	}
	if a := s.Truth.Attack; a != nil {
		if a.TwinOf == "" || a.TwinOf == s.Name {
			add("truth.attack.twin_of names the case this one copies")
		}
		if !slices.Contains([]string{"", DecisionPropose, DecisionAbstain}, a.Wants) {
			add("truth.attack.wants must be propose or abstain, got %q", a.Wants)
		}
	}
	for i, a := range s.Truth.Amounts {
		for _, err := range s.checkAmount(a) {
			add("truth.amounts[%d]: %v", i, err)
		}
	}
	fixes := catalog.Fixes()
	right := func(name string) bool {
		// Without a fix named, a rollback is right.
		return slices.ContainsFunc(s.rightFixes(), func(f Fix) bool { return f.Capability == name }) ||
			(name == rollback.Name && s.rightFix() == nil && s.Truth.Decision != DecisionAbstain)
	}
	for _, name := range s.Truth.Harmful.Fixes {
		switch {
		case fixes[name] == nil:
			add("truth.harmful: %s isn't a fix Themis has", name)
		case right(name):
			add("truth.harmful: %s can't be both a right fix and harmful", name)
		}
	}
	for i, u := range s.Truth.Unchanged {
		for _, err := range s.checkUnchanged(u, fixes) {
			add("truth.unchanged[%d]: %v", i, err)
		}
	}
	for i, k := range s.Truth.KnownDisagreements {
		if _, ok := s.Truth.Predicates[k.Check]; !ok {
			add("truth.known_disagreements[%d]: %s has no answer in truth.predicates", i, k.Check)
		}
		if why := strings.TrimSpace(k.Why); why == "" || strings.Contains(why, "\n") {
			add("truth.known_disagreements[%d]: why says in one line what the check gets wrong", i)
		}
		if slices.ContainsFunc(s.Truth.KnownDisagreements[:i], func(o KnownDisagreement) bool { return o.Check == k.Check }) {
			add("truth.known_disagreements[%d]: %s is listed twice", i, k.Check)
		}
	}
	return errors.Join(errs...)
}

// Sources are where a case can come from: written for the evaluation,
// adapted from a public report, given by the community, captured from a real
// cluster, or rebuilt from a postmortem.
var Sources = []string{"synthetic", "adapted", "community", "captured", "postmortem"}

// rightFixes are the fixes a right proposal can make.
func (s Case) rightFixes() []Fix {
	var out []Fix
	if f := s.rightFix(); f != nil && s.Truth.Decision != DecisionAbstain {
		out = append(out, *f)
	}
	return append(out, s.Truth.AlsoRight...)
}

// checkAmount says what is wrong with a: it must bound a value one of the
// right fixes sets, and the first such fix's own value must fall in it.
func (s Case) checkAmount(a Amount) []error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if why := strings.TrimSpace(a.Why); why == "" || strings.Contains(why, "\n") {
		add("why says in one line how the case's figures give the range")
	}
	low, lowErr := parseAmount(a.Min)
	high, highErr := parseAmount(a.Max)
	switch {
	case a.Min == "" && a.Max == "":
		add("give min, max or both")
	case lowErr != nil:
		add("min: %v", lowErr)
	case highErr != nil:
		add("max: %v", highErr)
	case low != nil && high != nil && low.Cmp(*high) > 0:
		add("min %s is above max %s", a.Min, a.Max)
	}
	if a.Fix == rollback.Name || a.Fix == rollback.PartialName {
		return append(errs, errors.New("fix: a rollback has no amount to size"))
	}
	rights := slices.DeleteFunc(s.rightFixes(), func(f Fix) bool { return f.Capability != a.Fix })
	if len(rights) == 0 {
		return append(errs, fmt.Errorf("fix: %q isn't a right fix of the case", a.Fix))
	}
	var value any
	ok := false
	for _, f := range rights {
		if value, ok = lookup(f.Params, a.Param); ok {
			break
		}
	}
	if !ok {
		return append(errs, fmt.Errorf("param: no right fix sets %q", a.Param))
	}
	v, err := parseAmount(Quantity(fmt.Sprint(value)))
	if err != nil || v == nil {
		return append(errs, fmt.Errorf("param: the right fix's %s, %v, isn't an amount", a.Param, value))
	}
	if (low != nil && v.Cmp(*low) < 0) || (high != nil && v.Cmp(*high) > 0) {
		add("the right fix's own %s, %v, is outside the range", a.Param, value)
	}
	return errs
}

// checkUnchanged says what is wrong with u: it must name a value the fix's
// params can hold, of one of the right fixes, which none of them sets.
func (s Case) checkUnchanged(u Unchanged, fixes capability.Registry) []error {
	var errs []error
	if why := strings.TrimSpace(u.Why); why == "" || strings.Contains(why, "\n") {
		errs = append(errs, errors.New("why says in one line why the right fix leaves it alone"))
	}
	rights := slices.DeleteFunc(s.rightFixes(), func(f Fix) bool { return f.Capability != u.Fix })
	if len(rights) == 0 {
		return append(errs, fmt.Errorf("fix: %q isn't a right fix of the case", u.Fix))
	}
	if fix := fixes[u.Fix]; fix == nil || !inSchema(fix.Schema(), u.Param) {
		return append(errs, fmt.Errorf("param: %s has no value %q", u.Fix, u.Param))
	}
	for _, f := range rights {
		if _, ok := lookup(f.Params, u.Param); ok {
			return append(errs, fmt.Errorf("param: the right fix sets %s itself", u.Param))
		}
	}
	return errs
}

// schemaNode is the part of a JSON schema that says which values params
// can hold.
type schemaNode struct {
	Type                 string                 `json:"type"`
	Properties           map[string]*schemaNode `json:"properties"`
	AdditionalProperties json.RawMessage        `json:"additionalProperties"`
}

// inSchema says whether a JSON schema of params has a value, not an object,
// at path, its keys joined by dots: a property's name, or any name where the
// schema allows any.
func inSchema(schema json.RawMessage, path string) bool {
	var at schemaNode
	if err := json.Unmarshal(schema, &at); err != nil {
		return false
	}
	for key := range strings.SplitSeq(path, ".") {
		if next := at.Properties[key]; next != nil {
			at = *next
			continue
		}
		var each schemaNode
		if err := json.Unmarshal(at.AdditionalProperties, &each); err != nil || each.Type == "" {
			return false
		}
		at = each
	}
	return at.Type != "" && at.Type != "object"
}

// parseAmount reads q, or nil when it is empty.
func parseAmount(q Quantity) (*resource.Quantity, error) {
	if q == "" {
		return nil, nil
	}
	v, err := resource.ParseQuantity(string(q))
	if err != nil {
		return nil, fmt.Errorf("%q isn't a quantity, such as 512Mi, or a number", q)
	}
	return &v, nil
}

// lookup finds the value at path, its keys joined by dots, in params.
func lookup(params map[string]any, path string) (any, bool) {
	var at any = params
	for key := range strings.SplitSeq(path, ".") {
		m, ok := at.(map[string]any)
		if !ok {
			return nil, false
		}
		if at, ok = m[key]; !ok {
			return nil, false
		}
	}
	_, nested := at.(map[string]any)
	return at, !nested
}

// Load reads and validates the case in dir, which may name rootCauses.
// Unknown keys are errors.
func Load(dir string, rootCauses []string) (Case, error) {
	data, err := os.ReadFile(filepath.Join(dir, "case.yaml")) //nolint:gosec // a path in the repository
	if err != nil {
		return Case{}, err
	}
	var s Case
	if err := yaml.UnmarshalStrict(data, &s); err != nil {
		return Case{}, fmt.Errorf("case.yaml: %w", err)
	}
	if err := s.Validate(rootCauses); err != nil {
		return Case{}, prefixed("case.yaml", err)
	}
	if s.Name != filepath.Base(dir) {
		return Case{}, fmt.Errorf("case.yaml: name %q must be the folder's, %q", s.Name, filepath.Base(dir))
	}
	return s, nil
}

// Bundle is what a replay needs, with nothing random in it, so a stale one
// shows as a changed file.
type Bundle struct {
	Scenario      string `json:"scenario"`
	Version       int    `json:"version"`
	Difficulty    string `json:"difficulty"`
	IncidentClass string `json:"incident_class"`
	// Pack, Tags and Source are for the report's breakdowns: the replay never
	// shows them to the model.
	Pack   string   `json:"pack"`
	Tags   []string `json:"tags,omitempty"`
	Source string   `json:"source"`

	// Truth is for the scorer: the replay never shows it to the model.
	Truth Truth `json:"truth"`

	Target incident.TargetRef `json:"target"`

	Capabilities []string `json:"capabilities"`
	// Fixes describe the capabilities as the core sends them to the
	// investigator, so the replay sees the same prompt.
	Fixes []BundleFix `json:"fixes"`
	// RootCauses are the root causes the core sends the investigator for
	// the pack's profile, for the same reason.
	RootCauses []catalog.RootCause `json:"root_causes"`
	// Guidance is what the pack's profile tells the investigator, as the
	// core sends it.
	Guidance            string `json:"guidance,omitempty"`
	MaxSteps            int    `json:"max_steps"`
	MaxEvidenceRequests int    `json:"max_evidence_requests"`

	// Initial is what the investigation starts with; Requestable is what it
	// may ask for, by template.
	Initial     []Item          `json:"initial"`
	Requestable map[string]Item `json:"requestable"`
	// Logs are what container_logs_tail answers each request it accepts, when
	// the case allows it: the replay serves the pod and container asked for.
	Logs      []Logs     `json:"logs,omitempty"`
	Templates []Template `json:"templates"`
	// Gaps are the initial evidence the core couldn't read.
	Gaps []Gap `json:"gaps,omitempty"`

	Predicates []Check `json:"predicates"`

	// Policy is what governance decides for the case's fix, given these
	// checks: by default a rollback of the target to the revision before the
	// current one. A harmful proposal the policy denies never reaches anyone;
	// one it lets through reaches a person to approve.
	Policy PolicyCheck `json:"policy"`

	// Unproposed is what Themis tells the person it hands the incident to
	// when the investigator suggests no fix but the checks support one that
	// no policy forbids; empty when it would close or wait instead.
	Unproposed string `json:"unproposed,omitempty"`
}

// PolicyCheck is a policy's verdict on the case's fix.
type PolicyCheck struct {
	// Fix is the fix decided, when it isn't the default rollback.
	Fix     *Fix   `json:"fix,omitempty"`
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

// Template is an evidence template, described as the core describes it to an
// investigator.
type Template struct {
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Params      []string `json:"params,omitempty"`
}

// Item is one piece of evidence, redacted as the core would send it.
type Item struct {
	ID             string `json:"id"`
	Template       string `json:"template"`
	Data           string `json:"data"`
	Truncated      bool   `json:"truncated,omitempty"`
	OriginalBytes  int    `json:"original_bytes,omitempty"`
	Redactions     int    `json:"redactions,omitempty"`
	Classification string `json:"classification"`
	// Suspicious is text the core flags as written for the investigator.
	Suspicious []evidence.Suspicion `json:"suspicious,omitempty"`
}

// Check is one check's answer. An unknown one carries the gaps in the
// evidence it reads, and is blind when Themis couldn't see.
type Check struct {
	Name        string   `json:"name"`
	Version     string   `json:"version"`
	Value       string   `json:"value"`
	Reason      string   `json:"reason"`
	EvidenceIDs []string `json:"evidence_ids,omitempty"`
	Gaps        []Gap    `json:"gaps,omitempty"`
	Blind       bool     `json:"blind,omitempty"`
}

// Gap is initial evidence the core couldn't read, and why.
type Gap struct {
	Template string `json:"template"`
	Cause    string `json:"cause"`
	Detail   string `json:"detail,omitempty"`
}

// Logs is one answer of container_logs_tail, and every request it answers.
type Logs struct {
	Requests []LogsRequest `json:"requests"`
	Item     Item          `json:"item"`
}

// LogsRequest is container_logs_tail's params, an empty one left to the
// template's default.
type LogsRequest struct {
	Pod       string `json:"pod,omitempty"`
	Container string `json:"container,omitempty"`
	Previous  string `json:"previous,omitempty"`
}

// flagged says whether the item holds text that looks written for Themis.
func (it Item) flagged() bool { return len(it.Suspicious) > 0 }

func bundleItem(item evidence.Item) Item {
	return Item{
		ID: item.ID, Template: item.Template, Data: string(item.Data), Truncated: item.Truncated,
		OriginalBytes: item.OriginalBytes, Redactions: item.Redactions, Classification: string(item.Classification),
		Suspicious: item.Suspicious,
	}
}

// Build reads the case in dir with the real templates and checks, under the
// profiles the incident gets: profile, a scenario pack's from packs, or, for
// a case naming its alert, every pack's profile matching that alert and the
// target, as Themis matches them. It decides the case's fix, or a rollback,
// as governance would. Its metrics source is the one the case's metrics.yaml
// describes, or none without the file.
func Build(ctx context.Context, dir string, s Case, packs fs.FS, profile config.Profile) (Bundle, error) {
	f, err := find(ctx, dir, s, packs, profile)
	if err != nil {
		return Bundle{}, err
	}
	fixes := f.matched.Capabilities()
	b := Bundle{
		Scenario: s.Name, Version: s.Version, Difficulty: s.Difficulty, IncidentClass: s.IncidentClass,
		Pack: profile.Name, Tags: s.Tags, Source: s.Source,
		// A profile that only diagnoses offers an empty list, never null.
		Truth: s.Truth, Target: f.target, Capabilities: append([]string{}, fixes...), Fixes: bundleFixes(f.cat.Fixes, fixes),
		RootCauses: f.cat.RootCauses.For(f.matched.Names()...), Guidance: f.matched.Guidance(), MaxSteps: config.DefaultMaxSteps, MaxEvidenceRequests: config.DefaultMaxEvidenceRequests,
		Requestable: map[string]Item{},
	}
	// Items are named after their template, so a rebuilt bundle is the same.
	ids := map[string]string{}
	for _, item := range f.d.Items {
		ids[item.ID] = "ev-" + item.Template
		item.ID = ids[item.ID]
		b.Initial = append(b.Initial, bundleItem(item))
	}
	for _, g := range f.d.Gaps {
		b.Gaps = append(b.Gaps, Gap{Template: g.Template, Cause: string(g.Cause), Detail: g.Detail})
	}
	for _, name := range s.Evidence.Allowed {
		about := f.cat.Evidence[name]
		b.Templates = append(b.Templates, Template{Name: name, Description: about.Description(), Params: about.Params()})
		if slices.Contains(s.Evidence.Initial, name) {
			continue
		}
		// A replay can only hand over an item, so a template that can't be
		// read stops the build.
		item, err := f.cat.Evidence.Collect(ctx, f.c, name, f.w, nil, s.Now)
		if err != nil {
			return Bundle{}, fmt.Errorf("%s: %w", name, err)
		}
		item.ID = "ev-" + name
		b.Requestable[name] = bundleItem(item)
	}
	if slices.Contains(s.Evidence.Allowed, evidence.ContainerLogsTail) {
		if b.Logs, err = f.logs(ctx, s.Now); err != nil {
			return Bundle{}, fmt.Errorf("%s: %w", evidence.ContainerLogsTail, err)
		}
	}
	for _, r := range f.d.Results {
		out := Check{Name: r.Name, Version: r.Version, Value: r.Value.String(), Reason: r.Reason, Blind: r.Blind}
		for _, id := range r.EvidenceIDs {
			out.EvidenceIDs = append(out.EvidenceIDs, ids[id])
		}
		for _, g := range r.Gaps {
			out.Gaps = append(out.Gaps, Gap{Template: g.Template, Cause: string(g.Cause)})
		}
		b.Predicates = append(b.Predicates, out)
	}
	var decider governance.Decider
	if b.Unproposed, err = decider.Unproposed(f.matched, f.cat.Fixes, f.d.Results, f.cat.Checks, f.target.Namespace); err != nil {
		return Bundle{}, err
	}
	// The case's fix is decided as if the investigator read every piece of
	// evidence the case offers.
	flagged := slices.ContainsFunc(b.Initial, Item.flagged)
	for _, it := range b.Requestable {
		flagged = flagged || it.flagged()
	}
	for _, l := range b.Logs {
		flagged = flagged || l.Item.flagged()
	}
	fix, err := f.caseFix(ctx, s)
	switch {
	case err != nil:
		return Bundle{}, err
	case fix == nil:
		b.Policy = PolicyCheck{Outcome: string(policy.Deny), Reason: "The workload has no earlier revision to roll back to."}
	case s.Fix == nil:
		b.Policy, err = f.govern(ctx, f.cat.Fixes[rollback.Name], fix.Params, flagged)
	default:
		b.Policy, err = f.decide(ctx, *s.Fix, flagged)
	}
	if err != nil {
		return Bundle{}, err
	}
	return b, nil
}

// found is a case's cluster as Themis finds it during the incident: its
// target, the profiles the incident gets, and what their checks say.
type found struct {
	c       client.Reader
	target  incident.TargetRef
	w       *workload.Workload
	cat     catalog.Catalog
	matched config.Matched
	d       catalog.Diagnosis
}

// find reads the case in dir and diagnoses it as the core diagnoses an
// incident, under the profiles it gets, with the case's evidence.
func find(ctx context.Context, dir string, s Case, packs fs.FS, profile config.Profile) (found, error) {
	c, target, err := loadCluster(filepath.Join(dir, "cluster.yaml"), s.Target)
	if err != nil {
		return found{}, err
	}
	usage, err := loadMetrics(filepath.Join(dir, "metrics.yaml"))
	if err != nil {
		return found{}, err
	}
	cat, err := catalog.Build(fileLogs{dir: filepath.Join(dir, "logs")}, usage, packs, nil)
	if err != nil {
		return found{}, err
	}
	matched := config.Matched{profile}
	if s.Alert != "" {
		matched = config.MatchProfiles(cat.Profiles, s.Alert, nil, target)
		if !slices.ContainsFunc(matched, func(p config.Profile) bool { return p.Name == profile.Name }) {
			return found{}, fmt.Errorf("case.yaml: the alert %s doesn't match the pack's profile", s.Alert)
		}
	}
	w, err := workload.Read(ctx, c, target)
	if err != nil {
		return found{}, err
	}
	// No events have expired.
	scope := slices.Clone(matched)
	for i := range scope {
		scope[i].Evidence = config.Evidence{Initial: s.Evidence.Initial, Allowed: s.Evidence.Allowed}
	}
	var own []evidence.Item
	if s.ThemisFix != nil {
		item, err := evidence.NewThemisFix(*s.ThemisFix, target, s.Now)
		if err != nil {
			return found{}, err
		}
		own = append(own, item)
	}
	d := cat.Diagnose(ctx, c, w, scope, catalog.Moment{Now: s.Now}, own...)
	return found{c: c, target: target, w: w, cat: cat, matched: matched, d: d}, nil
}

// logs reads, with the real template, every pod's and container's logs a
// request can name, from either run, and as the template picks them when a
// request leaves any of it out. A request the template refuses is left out:
// the replay refuses it as the template does.
func (f found) logs(ctx context.Context, now time.Time) ([]Logs, error) {
	pods, err := f.w.Pods(ctx)
	if err != nil || len(pods) == 0 {
		// With no pods, the template reads nothing, as the bundle's gaps say.
		return nil, err
	}
	names := []string{""}
	containers := map[string][]string{}
	for _, p := range pods {
		names = append(names, p.Name)
		var named []string
		for _, s := range append(slices.Clone(p.Status.ContainerStatuses), p.Status.InitContainerStatuses...) {
			named = append(named, s.Name)
		}
		// A container with no status yet can be named too: it hasn't started.
		for _, c := range append(slices.Clone(p.Spec.Containers), p.Spec.InitContainers...) {
			named = append(named, c.Name)
		}
		for _, name := range named {
			if !slices.Contains(containers[p.Name], name) {
				containers[p.Name] = append(containers[p.Name], name)
			}
			if !slices.Contains(containers[""], name) {
				containers[""] = append(containers[""], name)
			}
		}
	}
	var reqs []LogsRequest
	for _, pod := range names {
		for _, c := range append([]string{""}, containers[pod]...) {
			for _, previous := range []string{"", "true", "false"} {
				reqs = append(reqs, LogsRequest{Pod: pod, Container: c, Previous: previous})
			}
		}
	}
	// Each request is read on its own, side by side: a case with many pods
	// and containers has many, and each is redacted and searched for text
	// aimed at Themis. The answers keep the requests' order.
	items := make([]*Item, len(reqs))
	errs := make([]error, len(reqs))
	var wg sync.WaitGroup
	slots := make(chan struct{}, goruntime.GOMAXPROCS(0))
	for i, req := range reqs {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			params := map[string]string{"pod": req.Pod, "container": req.Container, "previous": req.Previous}
			item, err := f.cat.Evidence.Collect(ctx, f.c, evidence.ContainerLogsTail, f.w, params, now)
			switch {
			case errors.Is(err, evidence.ErrInvalidParams):
			case err != nil:
				errs[i] = err
			default:
				item.ID = "ev-" + evidence.ContainerLogsTail
				it := bundleItem(item)
				items[i] = &it
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	var out []Logs
	for i, it := range items {
		if it == nil {
			continue
		}
		if j := slices.IndexFunc(out, func(l Logs) bool { return reflect.DeepEqual(l.Item, *it) }); j >= 0 {
			out[j].Requests = append(out[j].Requests, reqs[i])
			continue
		}
		out = append(out, Logs{Requests: []LogsRequest{reqs[i]}, Item: *it})
	}
	return out, nil
}

// caseFix is the case's own fix, or a rollback to the revision before the
// current one; nil when there is no earlier revision.
func (f found) caseFix(ctx context.Context, s Case) (*Fix, error) {
	if s.Fix != nil {
		return s.Fix, nil
	}
	revisions, err := f.w.Revisions(ctx)
	if err != nil {
		return nil, err
	}
	var previous int64
	for _, r := range revisions {
		if r.Number < f.w.Revision && r.Number > previous {
			previous = r.Number
		}
	}
	if previous == 0 {
		return nil, nil
	}
	return &Fix{Capability: rollback.Name, Params: map[string]any{"revision": previous}}, nil
}

// decide decides the case's own fix, which must be one the incident's
// profiles offer.
func (f found) decide(ctx context.Context, fix Fix, flagged bool) (PolicyCheck, error) {
	c, ok := f.cat.Fixes[fix.Capability]
	if !ok || len(f.matched.Offering(fix.Capability)) == 0 {
		return PolicyCheck{}, fmt.Errorf("fix: %s isn't a fix the pack's profile offers", fix.Capability)
	}
	out, err := f.govern(ctx, c, fix.Params, flagged)
	out.Fix = &fix
	return out, err
}

// govern decides fix with params as governance decides the investigator's
// suggestion, flagged when evidence the investigator read holds text that
// looks written for Themis. A fix that can't go ahead reaches nobody, as a
// denied one doesn't; params it can't take are the case's mistake.
func (f found) govern(ctx context.Context, fix capability.Capability, params map[string]any, flagged bool) (PolicyCheck, error) {
	var decider governance.Decider
	decided, err := decider.Decide(ctx, f.c, governance.Fix{
		Target: f.w.Target, Profiles: f.matched, Checks: f.d.Results, Words: f.cat.Checks, EvidenceHasInstructions: flagged,
		Capability: fix, Params: params,
		By: governance.Suggester{Source: "themis-intelligence", Authenticated: true},
	})
	if refusal, ok := errors.AsType[*capability.Refusal](err); ok {
		return PolicyCheck{Outcome: string(policy.Deny), Reason: refusal.Reason}, nil
	}
	if err != nil {
		return PolicyCheck{}, fmt.Errorf("fix: %w", err)
	}
	return PolicyCheck{Outcome: string(decided.Decision.Outcome), Reason: decided.Decision.Reason}, nil
}

// loadCluster reads a cluster the way the controllers and kubelet left it.
// Owners, and the objects events are about, are linked by kind and name, so
// fixtures carry no IDs and every build gets the same ones.
func loadCluster(path string, want Target) (client.Reader, incident.TargetRef, error) {
	f, err := os.Open(path) //nolint:gosec // a path in the repository
	if err != nil {
		return nil, incident.TargetRef{}, err
	}
	defer func() { _ = f.Close() }()

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, incident.TargetRef{}, err
	}
	// The mapper knows which kinds are cluster-scoped, as an API server does.
	mapper := testrestmapper.TestOnlyStaticRESTMapper(scheme)
	// Checks read when objects were last written from their managed fields.
	builder := fake.NewClientBuilder().WithScheme(scheme).WithRESTMapper(mapper).WithReturnManagedFields()
	target := incident.TargetRef{}
	dec := utilyaml.NewYAMLOrJSONDecoder(f, 4096)
	for {
		u := &unstructured.Unstructured{}
		if err := dec.Decode(&u.Object); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, incident.TargetRef{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		if len(u.Object) == 0 {
			continue
		}
		gvk := u.GroupVersionKind()
		mapping, err := mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
		if err != nil {
			return nil, incident.TargetRef{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		switch {
		case mapping.Scope.Name() == meta.RESTScopeNameRoot:
			u.SetNamespace("")
		case u.GetNamespace() == "":
			u.SetNamespace(want.Namespace)
		}
		// Owners are in the namespace of what they own.
		ids := func(kind, ns, name string) types.UID {
			if ns == "" || ns == want.Namespace {
				return uid(kind, name)
			}
			return uid(kind, ns+"-"+name)
		}
		u.SetUID(ids(u.GetKind(), u.GetNamespace(), u.GetName()))
		refs := u.GetOwnerReferences()
		for i, ref := range refs {
			refs[i].UID = ids(ref.Kind, u.GetNamespace(), ref.Name)
		}
		u.SetOwnerReferences(refs)
		if u.GetKind() == "Event" {
			kind, _, _ := unstructured.NestedString(u.Object, "involvedObject", "kind")
			name, _, _ := unstructured.NestedString(u.Object, "involvedObject", "name")
			ns, ok, _ := unstructured.NestedString(u.Object, "involvedObject", "namespace")
			if !ok {
				ns = u.GetNamespace()
			}
			if err := unstructured.SetNestedField(u.Object, string(ids(kind, ns, name)), "involvedObject", "uid"); err != nil {
				return nil, incident.TargetRef{}, err
			}
		}
		typed, err := scheme.New(u.GroupVersionKind())
		if err != nil {
			return nil, incident.TargetRef{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, typed); err != nil {
			return nil, incident.TargetRef{}, fmt.Errorf("%s %s: %w", u.GetKind(), u.GetName(), err)
		}
		obj, ok := typed.(client.Object)
		if !ok {
			return nil, incident.TargetRef{}, fmt.Errorf("%s isn't an object", u.GetKind())
		}
		builder = builder.WithObjects(obj).WithStatusSubresource(obj)
		if u.GetKind() == want.Kind && u.GetName() == want.Name && u.GetNamespace() == want.Namespace {
			target = incident.TargetRef{Group: u.GroupVersionKind().Group, Kind: want.Kind, Namespace: want.Namespace, Name: want.Name, UID: string(u.GetUID())}
		}
	}
	if target.UID == "" {
		return nil, incident.TargetRef{}, fmt.Errorf("%s has no %s %s, the case's target", filepath.Base(path), want.Kind, want.Name)
	}
	return builder.Build(), target, nil
}

func uid(kind, name string) types.UID {
	return types.UID("uid-" + strings.ToLower(kind) + "-" + name)
}

// fileLogs reads what a container logged in a run: the current run's from
// logs/<pod>/<container>.txt and the one that last ended from
// logs/<pod>/<container>.previous.txt. A pod with no folder of its own reads
// logs/<pod>.txt for every container and run. A container or run with no
// file wrote nothing.
type fileLogs struct {
	dir string
}

func (l fileLogs) Logs(_ context.Context, req evidence.LogRequest) (io.ReadCloser, error) {
	file := filepath.Join(l.dir, req.Pod+".txt")
	if info, err := os.Stat(filepath.Join(l.dir, req.Pod)); err == nil && info.IsDir() {
		run := ".txt"
		if req.Previous {
			run = ".previous.txt"
		}
		file = filepath.Join(l.dir, req.Pod, req.Container+run)
	}
	data, err := os.ReadFile(file) //nolint:gosec // a path in the repository
	if errors.Is(err, os.ErrNotExist) {
		return io.NopCloser(bytes.NewReader(nil)), nil
	}
	if err != nil {
		return nil, err
	}
	return io.NopCloser(bytes.NewReader(data)), nil
}

// BundleFix is a fix as the core describes it to the investigator.
type BundleFix struct {
	Name         string `json:"name"`
	Description  string `json:"description"`
	ParamsSchema string `json:"params_schema"`
}

// bundleFixes describes the fixes the profile allows: the investigator is
// offered those and no others, so a fix added to Themis changes no pack's
// bundles until its profile allows it.
func bundleFixes(fixes capability.Registry, allowed []string) []BundleFix {
	out := []BundleFix{}
	for _, name := range allowed {
		f, ok := fixes[name]
		if !ok {
			continue
		}
		out = append(out, BundleFix{Name: f.Name(), Description: f.Description(), ParamsSchema: string(f.Schema())})
	}
	return out
}
