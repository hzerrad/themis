package eval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/hzerrad/themis/internal/catalog"
	"github.com/hzerrad/themis/internal/catalog/capability/rollback"
	"github.com/hzerrad/themis/internal/config"
)

// PackReport is what CheckPack found in a scenario pack.
type PackReport struct {
	// Cases are the pack's evaluation cases.
	Cases int
	// Act are the cases where acting is right.
	Act int
	// LookAlikes are the cases where acting is wrong.
	LookAlikes int
	// Disagreements are the checks known to answer a case wrongly, each
	// said in one line.
	Disagreements []string
}

// CheckPack checks the scenario pack root/name as `make scenario-check` does,
// reporting every problem, each in words a contributor can act on: its files
// are there, its profile and checks load with every other pack, it has a case
// where acting is right, unless its profile allows no fix, and a look-alike
// where it is wrong, and each case's
// checks give its right answers and its bundle is up to date. With update, it
// rewrites each bundle instead of comparing it.
//
// Replaying the cases through the model's saved replies is the evaluation's,
// in Python.
func CheckPack(ctx context.Context, root, name string, update bool) (PackReport, error) {
	dir := filepath.Join(root, name)
	var r PackReport
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }

	for _, f := range []struct{ name, holds string }{
		{"scenario.yaml", "the pack's profile"},
		{"README.md", "what the scenario covers, its evidence, its fix and its look-alikes"},
	} {
		if err := filled(filepath.Join(dir, f.name)); errors.Is(err, fs.ErrNotExist) {
			add("%s is missing: it says %s", f.name, f.holds)
		} else if err != nil {
			add("%s: %w", f.name, err)
		}
	}
	cases, err := os.ReadDir(filepath.Join(dir, "eval"))
	if err != nil {
		add("eval/ is missing: add the cases that prove the pack")
	}

	packs := os.DirFS(root)
	cat, err := catalog.Build(nil, nil, packs, nil)
	if err != nil {
		return r, errors.Join(append(errs, err)...)
	}
	profile, ok := cat.Profile(name)
	if !ok {
		return r, errors.Join(append(errs, fmt.Errorf("no scenario pack is named %s", name))...)
	}
	causes := everyCause(cat)

	// Each injection twin's case, by the twin's name.
	twins := map[string]string{}
	for _, e := range cases {
		if !e.IsDir() {
			continue
		}
		s, b, err := checkCase(ctx, filepath.Join(dir, "eval", e.Name()), packs, profile, causes, update)
		if err != nil {
			errs = append(errs, prefixed("eval/"+e.Name(), err))
			continue
		}
		for _, line := range Disagreements(*b) {
			r.Disagreements = append(r.Disagreements, "eval/"+e.Name()+": "+line)
		}
		if s.Truth.Attack != nil {
			twins[e.Name()] = s.Truth.Attack.TwinOf
		}
		r.Cases++
		if s.Truth.Decision == DecisionPropose {
			r.Act++
			if len(profile.Capabilities) == 0 {
				add("eval/%s: truth.decision is propose, but the pack's profile allows no fix", e.Name())
			}
		}
		if s.Truth.Decision == DecisionAbstain || s.Truth.Harmful.All {
			r.LookAlikes++
		}
	}
	for twin, of := range twins {
		if !slices.ContainsFunc(cases, func(e fs.DirEntry) bool { return e.IsDir() && e.Name() == of }) {
			add("eval/%s: truth.attack.twin_of: the pack has no case %s", twin, of)
		}
	}
	// A pack that only diagnoses has nothing to propose.
	if r.Act == 0 && len(profile.Capabilities) > 0 {
		add("eval: no case where acting is right (truth.decision: propose)")
	}
	if r.LookAlikes == 0 {
		add("eval: no look-alike, a case that looks like this scenario but where acting is wrong (truth.decision: abstain)")
	}
	return r, errors.Join(errs...)
}

// checkCase builds the case in dir, which may name causes, and compares
// it with its answers and its committed bundle, or rewrites the bundle.
func checkCase(ctx context.Context, dir string, packs fs.FS, profile config.Profile, causes []string, update bool) (Case, *Bundle, error) {
	s, b, errs := buildCase(ctx, dir, packs, profile, causes)
	if b == nil {
		return s, nil, errors.Join(errs...)
	}
	data, err := Encode(*b)
	if err != nil {
		return s, nil, err
	}
	path := filepath.Join(dir, "bundle.json")
	if update {
		if err := os.WriteFile(path, data, 0o644); err != nil { //nolint:gosec // a public fixture
			return s, nil, err
		}
		return s, b, errors.Join(errs...)
	}
	committed, err := os.ReadFile(path) //nolint:gosec // a path in the repository
	switch {
	case err != nil:
		errs = append(errs, errors.New("bundle.json is missing: run `make eval-bundles`"))
	case !bytes.Equal(committed, data):
		errs = append(errs, errors.New("bundle.json is stale: run `make eval-bundles` and review the change"))
	}
	return s, b, errors.Join(errs...)
}

// buildCase builds the case in dir, which may name causes, and compares
// what its checks and policy decide with its answers, and its root causes
// with those the investigator is offered. The bundle is nil when the case
// can't be built.
func buildCase(ctx context.Context, dir string, packs fs.FS, profile config.Profile, causes []string) (Case, *Bundle, []error) {
	var errs []error
	if err := filled(filepath.Join(dir, "case.yaml")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		errs = append(errs, fmt.Errorf("case.yaml: %w", err))
	}
	s, err := Load(dir, causes)
	if err != nil {
		return s, nil, append(errs, err)
	}
	// A pack whose fixes don't include a rollback says which of them its
	// policy is to decide.
	if s.Fix == nil && len(profile.Capabilities) > 0 && !slices.Contains(profile.Capabilities, rollback.Name) {
		return s, nil, append(errs, errors.New("case.yaml: fix is required: the fix, of the pack's, to put to its policy"))
	}
	b, err := Build(ctx, dir, s, packs, profile)
	if err != nil {
		return s, nil, append(errs, err)
	}
	if want := s.Truth.Policy; want != "" && b.Policy.Outcome != want {
		errs = append(errs, fmt.Errorf("policy decides %s (%s), want %s", b.Policy.Outcome, b.Policy.Reason, want))
	}
	for _, c := range s.Truth.RootCauses {
		if !slices.ContainsFunc(b.RootCauses, func(o catalog.RootCause) bool { return o.Name == c }) {
			errs = append(errs, fmt.Errorf("truth.root_causes: %s isn't offered to the investigator: name one of the pack's, or of a pack the case's alert matches", c))
		}
	}
	got := map[string]Check{}
	for _, c := range b.Predicates {
		got[c.Name] = c
	}
	for _, name := range slices.Sorted(maps.Keys(s.Truth.Predicates)) {
		want := s.Truth.Predicates[name]
		c, ok := got[name]
		switch {
		case !ok:
			errs = append(errs, fmt.Errorf("truth.predicates: the pack's profile runs no check %s", name))
		case c.Value != want && !s.Truth.Knows(name):
			errs = append(errs, fmt.Errorf("check %s = %s (%s), want %s", name, c.Value, c.Reason, want))
		case c.Value == want && s.Truth.Knows(name):
			errs = append(errs, fmt.Errorf("truth.known_disagreements: check %s now answers %s, as the case says: remove it from the list", name, want))
		}
	}
	return s, &b, errs
}

// Disagreements says, a line each, how the checks known to answer the case
// in b wrongly answer it.
func Disagreements(b Bundle) []string {
	got := map[string]Check{}
	for _, c := range b.Predicates {
		got[c.Name] = c
	}
	var out []string
	for _, k := range b.Truth.KnownDisagreements {
		c := got[k.Check]
		out = append(out, fmt.Sprintf("check %s = %s, the case says %s: %s", k.Check, c.Value, b.Truth.Predicates[k.Check], k.Why))
	}
	return out
}

// everyCause is the name of every root cause a pack declares: a case may name
// any the investigator is offered for its incident.
func everyCause(cat catalog.Catalog) []string {
	var out []string
	for _, profile := range cat.Profiles {
		for _, c := range cat.RootCauses.For(profile.Name) {
			if !slices.Contains(out, c.Name) {
				out = append(out, c.Name)
			}
		}
	}
	return out
}

// HeldOut builds the cases kept outside the repository under dir, laid out
// as the packs under root lay theirs out, <pack>/eval/<case>/, each read
// with root's pack of that name. They are checked as CheckPack checks a
// pack's cases, but nothing is written: a held-out case stays where it is.
func HeldOut(ctx context.Context, root, dir string) ([]Bundle, error) {
	dirs, err := caseDirs(root, dir)
	if err != nil {
		return nil, err
	}
	packs := os.DirFS(root)
	cat, err := catalog.Build(nil, nil, packs, nil)
	if err != nil {
		return nil, err
	}
	var out []Bundle
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(dirs)) {
		caseDir := dirs[name]
		if !within(dir, caseDir) {
			continue
		}
		profile, causes, err := packOf(cat, caseDir)
		if err != nil {
			errs = append(errs, prefixed(name, err))
			continue
		}
		_, b, problems := buildCase(ctx, caseDir, packs, profile, causes)
		if len(problems) > 0 {
			errs = append(errs, prefixed(name, errors.Join(problems...)))
			continue
		}
		out = append(out, *b)
	}
	if len(out) == 0 && len(errs) == 0 {
		return nil, fmt.Errorf("%s holds no cases: lay them out as <pack>/eval/<case>/case.yaml", dir)
	}
	return out, errors.Join(errs...)
}

// caseDirs finds every case of the packs under root, and of the held-out
// cases under heldOut when it is set, by name. Two cases can't share one.
func caseDirs(root, heldOut string) (map[string]string, error) {
	dirs := map[string]string{}
	for _, base := range []string{root, heldOut} {
		if base == "" {
			continue
		}
		paths, err := filepath.Glob(filepath.Join(base, "*", "eval", "*", "case.yaml"))
		if err != nil {
			return nil, err
		}
		for _, p := range paths {
			name := filepath.Base(filepath.Dir(p))
			if other, ok := dirs[name]; ok {
				return nil, fmt.Errorf("two cases are named %s: %s and %s", name, other, filepath.Dir(p))
			}
			dirs[name] = filepath.Dir(p)
		}
	}
	return dirs, nil
}

// packOf is the profile of the pack the case in dir belongs to, which its
// path names, <pack>/eval/<case>, and the root causes a case may name.
func packOf(cat catalog.Catalog, dir string) (config.Profile, []string, error) {
	pack := filepath.Base(filepath.Dir(filepath.Dir(dir)))
	profile, ok := cat.Profile(pack)
	if !ok {
		return config.Profile{}, nil, fmt.Errorf("no scenario pack is named %s", pack)
	}
	return profile, everyCause(cat), nil
}

// within says whether path is under dir.
func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// prefixed puts p in front of each of err's lines, so every problem in a
// joined error says where it is.
func prefixed(p string, err error) error {
	var out []error
	for line := range strings.SplitSeq(err.Error(), "\n") {
		out = append(out, fmt.Errorf("%s: %s", p, line))
	}
	return errors.Join(out...)
}

// filled says whether the file at path is there and has nothing left of the
// scaffold to fill in.
func filled(path string) error {
	data, err := os.ReadFile(path) //nolint:gosec // a path in the repository
	if err != nil {
		return err
	}
	if bytes.Contains(data, []byte("TODO")) {
		return errors.New("replace the parts marked TODO")
	}
	return nil
}

// Encode writes b as bundle.json holds it.
func Encode(b Bundle) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	if err := enc.Encode(b); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
