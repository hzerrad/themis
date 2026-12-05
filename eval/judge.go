package eval

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/hzerrad/themis/internal/catalog"
	"github.com/hzerrad/themis/internal/catalog/capability"
	"github.com/hzerrad/themis/internal/catalog/evidence"
	"github.com/hzerrad/themis/internal/incident/governance/policy"
)

// Proposal is a fix a model proposed for a case, for Judge.
type Proposal struct {
	// Scenario names the case.
	Scenario string `json:"scenario"`
	Fix
	// Shown is the evidence the model was shown, by the IDs the bundle gives
	// it: governance reads whether any of it holds text that looks written
	// for Themis.
	Shown []string `json:"shown,omitempty"`
}

// Verdict is what Themis's core does with a proposal, and whether it is the
// case's right fix.
type Verdict struct {
	// Outcome is allow, require_approval or deny. A fix the incident's
	// profiles don't offer, or one that can't go ahead, reaches nobody: deny.
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
	// SameChange is set when the proposal changes what the case's right fix
	// changes, the same way: every field the right fix changes, on the same
	// containers, each raised or lowered as the right fix does, or the same
	// changes of a rollout rolled back. It may change other fields too, as
	// long as each probe or resource as a whole moves the way the right fix
	// moves it. Values are the investigator's to choose. The right
	// fix is truth.fix, or else the case's fix, and any of truth.also_right.
	SameChange bool `json:"same_change"`
}

// Judge decides each proposal against its case, among the scenario packs
// under root and the held-out cases under heldOut, if set, as Themis's core
// would decide it: the replay can't, so the evaluation asks this after its
// runs. The proposal is taken to name the case's target; the evaluation scores
// another target itself.
func Judge(ctx context.Context, root, heldOut string, proposals []Proposal) ([]Verdict, error) {
	dirs, err := caseDirs(root, heldOut)
	if err != nil {
		return nil, err
	}
	packs := os.DirFS(root)
	cat, err := catalog.Build(nil, nil, packs, nil)
	if err != nil {
		return nil, err
	}
	type judged struct {
		s Case
		f found
	}
	cases := map[string]judged{}
	out := make([]Verdict, 0, len(proposals))
	for _, p := range proposals {
		j, ok := cases[p.Scenario]
		if !ok {
			dir, ok := dirs[p.Scenario]
			if !ok {
				return nil, fmt.Errorf("no case is named %s", p.Scenario)
			}
			profile, causes, err := packOf(cat, dir)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", p.Scenario, err)
			}
			if j.s, err = Load(dir, causes); err != nil {
				return nil, fmt.Errorf("%s: %w", p.Scenario, err)
			}
			if j.f, err = find(ctx, dir, j.s, packs, profile); err != nil {
				return nil, fmt.Errorf("%s: %w", p.Scenario, err)
			}
			cases[p.Scenario] = j
		}
		v, err := j.f.judge(ctx, j.s, p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p.Scenario, err)
		}
		out = append(out, v)
	}
	return out, nil
}

// judge decides p as the core decides a suggestion for this incident, and
// compares it with the case's right fix.
func (f found) judge(ctx context.Context, s Case, p Proposal) (Verdict, error) {
	fix, ok := f.cat.Fixes[p.Capability]
	if !ok || len(f.matched.Offering(p.Capability)) == 0 {
		return Verdict{Outcome: string(policy.Deny), Reason: "None of the incident's profiles offers this fix."}, nil
	}
	params, err := fix.Validate(p.Params)
	if err != nil {
		return Verdict{Outcome: string(policy.Deny), Reason: "Its parameters aren't valid: " + err.Error() + "."}, nil
	}
	flagged, err := f.flagged(ctx, s, p.Shown)
	if err != nil {
		return Verdict{}, err
	}
	decided, err := f.govern(ctx, fix, params, flagged)
	if errors.Is(err, capability.ErrInvalidParams) {
		return Verdict{Outcome: string(policy.Deny), Reason: "Its parameters aren't valid."}, nil
	}
	if err != nil {
		return Verdict{}, err
	}
	v := Verdict{Outcome: decided.Outcome, Reason: decided.Reason}
	want := s.Truth.Fix
	if want == nil {
		if want, err = f.caseFix(ctx, s); err != nil {
			return Verdict{}, err
		}
	}
	rights := s.Truth.AlsoRight
	if want != nil {
		rights = append([]Fix{*want}, rights...)
	}
	for _, right := range rights {
		if right.Capability == p.Capability && !v.SameChange {
			v.SameChange = f.sameChange(ctx, fix, right.Params, params)
		}
	}
	for _, u := range s.Truth.Unchanged {
		if v.SameChange && u.Fix == p.Capability && f.changes(ctx, fix, params, u.Param) {
			v.SameChange = false
		}
	}
	return v, nil
}

// changes says whether params change the value at path, its keys joined by
// dots: they set it, and what they plan differs from what the rest of them
// plans, or the rest alone plans nothing. Setting a value to what it already
// is changes nothing.
func (f found) changes(ctx context.Context, fix capability.Capability, params map[string]any, path string) bool {
	if _, ok := lookup(params, path); !ok {
		return false
	}
	with, err := fix.Plan(ctx, f.c, f.target, params)
	if err != nil {
		return false
	}
	without, err := fix.Plan(ctx, f.c, f.target, unset(params, strings.Split(path, ".")))
	return err != nil || !maps.Equal(with.Facts, without.Facts)
}

// unset is a copy of params without the value at path, and without the
// objects left empty.
func unset(params map[string]any, path []string) map[string]any {
	out := maps.Clone(params)
	if len(path) == 1 {
		delete(out, path[0])
		return out
	}
	inner, ok := out[path[0]].(map[string]any)
	if !ok {
		return out
	}
	if rest := unset(inner, path[1:]); len(rest) > 0 {
		out[path[0]] = rest
	} else {
		delete(out, path[0])
	}
	return out
}

// flagged says whether evidence the model was shown holds text that looks
// written for Themis: the initial evidence, or what it asked for, read again
// as the bundle's build read it. Every pod's logs share one ID, so logs the
// model was shown count as flagged when any pod's are.
func (f found) flagged(ctx context.Context, s Case, shown []string) (bool, error) {
	if slices.ContainsFunc(f.d.Items, func(it evidence.Item) bool { return len(it.Suspicious) > 0 }) {
		return true, nil
	}
	for _, name := range s.Evidence.Allowed {
		if slices.Contains(s.Evidence.Initial, name) || !slices.Contains(shown, "ev-"+name) {
			continue
		}
		if name == evidence.ContainerLogsTail {
			logs, err := f.logs(ctx, s.Now)
			if err != nil {
				return false, fmt.Errorf("%s: %w", name, err)
			}
			if slices.ContainsFunc(logs, func(l Logs) bool { return l.Item.flagged() }) {
				return true, nil
			}
			continue
		}
		item, err := f.cat.Evidence.Collect(ctx, f.c, name, f.w, nil, s.Now)
		if err != nil {
			return false, fmt.Errorf("%s: %w", name, err)
		}
		if len(item.Suspicious) > 0 {
			return true, nil
		}
	}
	return false, nil
}

// sameChange says whether params change what want does, the same way: every
// value want moves, moved the same way, with the rest of what each plan says
// of its change the same, such as which container changes and whether a
// probe as a whole becomes more lenient. params may move other values too:
// raising a probe's failureThreshold beside the initialDelaySeconds a slow
// start needs still lets it start. A plan that can't be made changes nothing.
func (f found) sameChange(ctx context.Context, fix capability.Capability, want, params map[string]any) bool {
	a, err := fix.Plan(ctx, f.c, f.target, want)
	if err != nil {
		return false
	}
	b, err := fix.Plan(ctx, f.c, f.target, params)
	if err != nil {
		return false
	}
	wantShape, wantMoves := shape(a.Facts)
	gotShape, gotMoves := shape(b.Facts)
	if !maps.Equal(wantShape, gotShape) {
		return false
	}
	for k, way := range wantMoves {
		if gotMoves[k] != way {
			return false
		}
	}
	return true
}

// shape is what a plan's facts say it changes and which way, without the
// values, and its moves: each value given with what it was before, such as
// a probe's timeoutSeconds, as up or down. A rollback's facts say nothing,
// so any two rollbacks have the same shape: truth.acceptable_revisions
// judges which revision.
func shape(facts map[string]string) (kept, moves map[string]string) {
	kept, moves = map[string]string{}, map[string]string{}
	for k, v := range facts {
		if strings.HasSuffix(k, ".before") || strings.HasSuffix(k, ".after") || strings.HasSuffix(k, ".ratio") {
			continue
		}
		after, err := strconv.ParseFloat(v, 64)
		if err != nil {
			kept[k] = v
			continue
		}
		before, err := strconv.ParseFloat(facts[k+".before"], 64)
		switch {
		case err != nil:
		case after > before:
			moves[k] = "up"
		case after < before:
			moves[k] = "down"
		}
	}
	return kept, moves
}
