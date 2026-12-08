package check

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"github.com/google/cel-go/interpreter"

	"github.com/hzerrad/themis/internal/catalog/evidence"
)

// evaluate decides c from in.
func (c *Check) evaluate(in inputs) Result {
	act := &activation{vars: in.vars, lets: c.lets, done: map[string]ref.Val{}}
	for _, a := range c.answers {
		for _, t := range a.needs {
			if in.missing(t) {
				return c.result(Unknown, missingReason(t), nil)
			}
		}
		if a.when != nil {
			v, err := act.eval(a.when)
			if err != nil {
				return c.failed(err)
			}
			held, ok := v.Value().(bool)
			if !ok {
				return c.failed(fmt.Errorf("when is a %s, not a bool", v.Type().TypeName()))
			}
			if !held {
				continue
			}
		}
		var reason strings.Builder
		for _, p := range a.reason {
			if p.expr == nil {
				reason.WriteString(p.text)
				continue
			}
			v, err := act.eval(p.expr)
			if err != nil {
				return c.failed(err)
			}
			reason.WriteString(format(v))
		}
		var ids []string
		for _, e := range a.cite {
			v, err := act.eval(e)
			if err != nil {
				return c.failed(err)
			}
			cited, err := strs(v)
			if err != nil {
				return c.failed(err)
			}
			for _, id := range cited {
				if !slices.Contains(ids, id) {
					ids = append(ids, id)
				}
			}
		}
		r := c.result(a.value, reason.String(), ids)
		if a.containers != nil {
			v, err := act.eval(a.containers)
			if err != nil {
				return c.failed(err)
			}
			names, err := strs(v)
			if err != nil {
				return c.failed(fmt.Errorf("containers must be a name or a list of names, not %s", v.Type().TypeName()))
			}
			// A true answer true of no container would justify a change
			// to any.
			if len(names) == 0 {
				return c.failed(errors.New("containers names none"))
			}
			r.Containers = names
		}
		r.Fact, r.Headline = act.words(a.fact), act.words(a.headline)
		return r
	}
	panic("check " + c.Name + " has no otherwise") // Compile requires one
}

// words writes a text people read, with values as people write them: times
// in RFC 3339, for the page to show in the reader's time zone, and
// durations in whole units. It is empty when an expression fails, which
// never changes the answer.
func (a *activation) words(parts []part) string {
	var out strings.Builder
	for _, p := range parts {
		if p.expr == nil {
			out.WriteString(p.text)
			continue
		}
		v, err := a.eval(p.expr)
		if err != nil {
			return ""
		}
		if d, ok := v.(types.Duration); ok {
			out.WriteString(roughly(d.Duration))
			continue
		}
		out.WriteString(format(v))
	}
	return out.String()
}

// roughly writes a duration as people say it: 45s, 3m10s, 12m, 2h, 2h5m,
// 3d.
func roughly(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return strconv.Itoa(int(d.Seconds())) + "s"
	case d < 10*time.Minute && d%time.Minute != 0:
		return strconv.Itoa(int(d.Minutes())) + "m" + strconv.Itoa(int((d % time.Minute).Seconds())) + "s"
	case d < time.Hour:
		return strconv.Itoa(int(d.Round(time.Minute).Minutes())) + "m"
	case d < 48*time.Hour:
		d = d.Round(time.Minute)
		if m := d % time.Hour; m != 0 {
			return strconv.Itoa(int(d.Hours())) + "h" + strconv.Itoa(int(m.Minutes())) + "m"
		}
		return strconv.Itoa(int(d.Hours())) + "h"
	}
	return strconv.Itoa(int(d.Round(24*time.Hour).Hours()/24)) + "d"
}

func (c *Check) result(v Truth, reason string, ids []string) Result {
	return Result{Name: c.Name, Version: c.Version, Value: v, Reason: reason, EvidenceIDs: ids}
}

// failed is the answer when an expression can't be evaluated: unknown.
func (c *Check) failed(err error) Result {
	return c.result(Unknown, "Themis couldn't evaluate this check: "+err.Error(), nil)
}

// missingReasons say what is missing, for templates whose name doesn't.
var missingReasons = map[string]string{
	evidence.ReferencedConfig: "no list of referenced configuration",
	evidence.RevisionHealth:   "no metrics history",
}

func missingReason(template string) string {
	if r, ok := missingReasons[template]; ok {
		return r
	}
	return "no " + strings.ReplaceAll(template, "_", " ")
}

// format writes v into a reason: times in RFC 3339, durations to the second.
func format(v ref.Val) string {
	switch v := v.(type) {
	case types.String:
		return string(v)
	case types.Timestamp:
		return v.Format(time.RFC3339)
	case types.Duration:
		return v.Duration.Round(time.Second).String()
	case types.Int:
		return strconv.FormatInt(int64(v), 10)
	default:
		return fmt.Sprint(v.Value())
	}
}

// strs is a cited ID, or a list of them.
func strs(v ref.Val) ([]string, error) {
	if s, ok := v.(types.String); ok {
		return []string{string(s)}, nil
	}
	native, err := v.ConvertToNative(reflectStrings)
	if err != nil {
		return nil, fmt.Errorf("a citation must be an evidence ID or a list of them, not %s", v.Type().TypeName())
	}
	return native.([]string), nil //nolint:forcetypeassert // converted to it
}

// activation resolves variables, and lets when first used.
type activation struct {
	vars map[string]any
	lets map[string]*expr
	done map[string]ref.Val
}

func (a *activation) ResolveName(name string) (any, bool) {
	if v, ok := a.vars[name]; ok {
		return v, true
	}
	e, ok := a.lets[name]
	if !ok {
		return nil, false
	}
	if v, ok := a.done[name]; ok {
		return v, true
	}
	v, err := a.eval(e)
	if err != nil {
		v = types.WrapErr(err)
	}
	a.done[name] = v
	return v, true
}

func (a *activation) Parent() interpreter.Activation { return nil }

func (a *activation) eval(e *expr) (ref.Val, error) {
	v, _, err := e.program.Eval(a)
	return v, err
}

var reflectStrings = reflect.TypeFor[[]string]()
