package script

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/trace"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// REPEAT_WARN_ITERATIONS and REPEAT_TERMINATE_ITERATIONS.
const (
	repeatWarnIterations      = 5000
	repeatTerminateIterations = 10000
)

// stepData is what a step prepares once (_ChooseData, _IfData, the
// parallel, repeat and sequence scripts).
type stepData struct {
	// scripts: sequence [seq]; choose: the choices, then the default;
	// if: then, else; parallel: the branches; repeat: [seq]. A missing
	// default or else is nil.
	scripts []*Script
	// conds: choose: per choice; if: [if].
	conds [][]condition.Checker
}

// prepared returns the step's data, made by build on first use.
func (s *Script) prepared(step int, build func(action *pyval.Dict) (*stepData, error)) (*stepData, error) {
	s.mu.Lock()
	d := s.steps[step]
	s.mu.Unlock()
	if d != nil {
		return d, nil
	}
	d, err := build(s.Sequence[step])
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if cur := s.steps[step]; cur != nil {
		d = cur
	} else {
		s.steps[step] = d
	}
	s.mu.Unlock()
	return d, nil
}

// conditions makes the checkers of a condition list.
func (s *Script) conditionList(v any) ([]condition.Checker, error) {
	l, _ := v.(*pyval.List)
	if l == nil {
		return nil, nil
	}
	out := make([]condition.Checker, 0, len(l.Items))
	for _, c := range l.Items {
		ch, err := s.getCondition(c.(*pyval.Dict), false)
		if err != nil {
			return nil, err
		}
		out = append(out, ch)
	}
	return out, nil
}

func (s *Script) stepName(action *pyval.Dict, def string, step int) string {
	return aliasOr(action, fmt.Sprintf("%s at step %d", def, step+1))
}

// testConditions is _test_conditions: None (condition.None) when a
// condition failed with a ConditionError. The test is traced at the
// current path (trace_condition_function), each condition under
// condPath ("" for name).
func (r *run) testConditions(ctx context.Context, conds []condition.Checker, name, condPath string) (res condition.Result, err error) {
	if condPath == "" {
		condPath = name
	}
	vars := r.vars.Map()
	ctx, el := trace.Condition(ctx, condition.Snapshot(ctx, vars))
	defer func() {
		if err != nil {
			el.SetError(err)
			return
		}
		el.UpdateResult("result", res.PyValue())
	}()
	ctx = trace.WithPath(ctx, condPath)
	for i, c := range conds {
		res, err := c.Check(trace.WithPath(ctx, strconv.Itoa(i)), vars)
		if err != nil {
			ce, ok := err.(condition.Error)
			if !ok {
				return condition.False, err
			}
			r.log(slog.LevelWarn, "Error in '%s[%d]' evaluation: %s", name, i, ce)
			return condition.None, nil
		}
		if res == condition.False {
			return condition.False, nil
		}
	}
	return condition.True, nil
}

func (r *run) sequence(ctx context.Context) error {
	d, err := r.s.prepared(r.step, func(a *pyval.Dict) (*stepData, error) {
		seq, _ := a.GetStr("sequence")
		return &stepData{scripts: []*Script{r.s.subScript(seq, r.s.Name+": "+r.s.stepName(a, "Sequence action", r.step), true)}}, nil
	})
	if err != nil {
		return err
	}
	return r.runScript(trace.WithPath(ctx, "sequence"), d.scripts[0], false)
}

// choose is _async_step_choose.
func (r *run) choose(ctx context.Context) error {
	d, err := r.s.prepared(r.step, func(a *pyval.Dict) (*stepData, error) {
		name := r.s.Name + ": " + r.s.stepName(a, "Choose", r.step)
		d := &stepData{}
		choices, _ := a.GetStr("choose")
		for i, c := range choices.(*pyval.List).Items {
			choice := c.(*pyval.Dict)
			conds, _ := choice.GetStr("conditions")
			checks, err := r.s.conditionList(conds)
			if err != nil {
				return nil, err
			}
			seq, _ := choice.GetStr("sequence")
			d.conds = append(d.conds, checks)
			d.scripts = append(d.scripts, r.s.subScript(seq, name+": "+aliasOr(choice, fmt.Sprintf("choice %d", i+1)), true))
		}
		var def *Script
		if seq, ok := a.GetStr("default"); ok {
			def = r.s.subScript(seq, name+": default", true)
		}
		d.scripts = append(d.scripts, def)
		return d, nil
	})
	if err != nil {
		return err
	}
	cctx := trace.WithPath(ctx, "choose")
	for i, conds := range d.conds {
		ictx := trace.WithPath(cctx, strconv.Itoa(i))
		res, err := r.testConditions(ictx, conds, "choose", "conditions")
		if err != nil {
			return err
		}
		if res == condition.True {
			trace.SetResult(ictx, "choice", int64(i))
			return r.runScript(trace.WithPath(ictx, "sequence"), d.scripts[i], false)
		}
	}
	if def := d.scripts[len(d.scripts)-1]; def != nil {
		trace.SetResult(ctx, "choice", "default")
		return r.runScript(trace.WithPath(ctx, "default"), def, false)
	}
	return nil
}

// ifStep is _async_step_if.
func (r *run) ifStep(ctx context.Context) error {
	d, err := r.s.prepared(r.step, func(a *pyval.Dict) (*stepData, error) {
		name := r.s.Name + ": " + r.s.stepName(a, "If", r.step)
		conds, _ := a.GetStr("if")
		checks, err := r.s.conditionList(conds)
		if err != nil {
			return nil, err
		}
		then, _ := a.GetStr("then")
		d := &stepData{conds: [][]condition.Checker{checks}, scripts: []*Script{r.s.subScript(then, name, true), nil}}
		if els, ok := a.GetStr("else"); ok {
			d.scripts[1] = r.s.subScript(els, name, true)
		}
		return d, nil
	})
	if err != nil {
		return err
	}
	res, err := r.testConditions(trace.WithPath(ctx, "if"), d.conds[0], "if", "condition")
	if err != nil {
		return err
	}
	if res == condition.True {
		trace.SetResult(ctx, "choice", "then")
		return r.runScript(trace.WithPath(ctx, "then"), d.scripts[0], false)
	}
	if d.scripts[1] != nil {
		trace.SetResult(ctx, "choice", "else")
		return r.runScript(trace.WithPath(ctx, "else"), d.scripts[1], false)
	}
	return nil
}

// parallel is _async_step_parallel: the branches start in order, each
// running until it first waits (as asyncio tasks do), and the first
// error, in branch order, is raised once all have ended. Branches
// cancelled by a stop end quietly.
// shortcut: after their first wait, branches run on their own goroutines,
// so steps of branches woken together interleave nondeterministically
// (HA runs them one at a time on the loop).
func (r *run) parallel(ctx context.Context) error {
	d, err := r.s.prepared(r.step, func(a *pyval.Dict) (*stepData, error) {
		name := r.s.Name + ": " + r.s.stepName(a, "Parallel action", r.step)
		branches, _ := a.GetStr("parallel")
		d := &stepData{}
		for i, b := range branches.(*pyval.List).Items {
			branch := b.(*pyval.Dict)
			seq, _ := branch.GetStr("sequence")
			enabled := true
			if e, ok := branch.GetStr("enabled"); ok {
				enabled = pyval.Truthy(e)
			}
			d.scripts = append(d.scripts, r.s.subScript(seq, name+": "+aliasOr(branch, fmt.Sprintf("parallel %d", i+1)), enabled))
		}
		return d, nil
	})
	if err != nil {
		return err
	}
	h := r.s.e.Hass
	errs := make([]error, len(d.scripts))
	dones := make([]*core.Future, len(d.scripts))
	pctx := trace.WithPath(ctx, "parallel")
	for i, sub := range d.scripts {
		done := core.NewFuture()
		dones[i] = done
		bctx := trace.Fork(trace.WithPath(pctx, strconv.Itoa(i), "sequence"))
		h.GoEager(bctx, func(ctx context.Context) {
			errs[i] = r.runScript(ctx, sub, true)
			done.Set()
		})
	}
	for _, done := range dones {
		h.Wait(ctx, done)
	}
	for _, err := range errs {
		if err != nil && !errors.Is(err, ErrCancelled) {
			return err
		}
	}
	return nil
}

// pyInt is int() of a rendered value.
func pyInt(v any) (int64, error) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, nil
		}
		return 0, nil
	case int64:
		return x, nil
	case float64:
		if math.IsInf(x, 0) {
			return 0, pyval.Errorf("OverflowError", "cannot convert float infinity to integer")
		}
		if math.IsNaN(x) {
			return 0, pyval.ValueError("cannot convert float NaN to integer")
		}
		return int64(x), nil
	case string:
		s := strings.ReplaceAll(strings.TrimSpace(x), "_", "")
		if n, err := strconv.ParseInt(s, 10, 64); err == nil && !strings.HasPrefix(strings.TrimSpace(x), "_") {
			return n, nil
		}
		return 0, pyval.ValueError("invalid literal for int() with base 10: %s", pyval.Repr(x))
	}
	return 0, pyval.TypeError("int() argument must be a string, a bytes-like object or a real number, not '%s'", pyval.QualName(v))
}

// repeat is _async_step_repeat.
func (r *run) repeat(ctx context.Context) error {
	ctx = trace.WithPath(ctx, "repeat")
	outer := r.vars
	r.vars = r.vars.EnterScope(false)
	defer func() { r.vars = outer }()
	conf, _ := r.action.GetStr("repeat")
	repeat := conf.(*pyval.Dict)
	description := aliasOr(r.action, "sequence")
	d, err := r.s.prepared(r.step, func(a *pyval.Dict) (*stepData, error) {
		seq, _ := repeat.GetStr("sequence")
		return &stepData{scripts: []*Script{r.s.subScript(seq, r.s.Name+": "+r.s.stepName(a, "Repeat", r.step), true)}}, nil
	})
	if err != nil {
		return err
	}
	sub := d.scripts[0]
	setVar := func(i int, count int, item any) {
		vars := pyval.DictOf("first", i == 1, "index", int64(i))
		if count != 0 {
			_ = vars.Set("last", i == count)
		}
		if item != nil {
			_ = vars.Set("item", item)
		}
		r.vars.DefineLocal("repeat", vars)
	}
	runSeq := func(i int, extra string) error {
		r.log(slog.LevelDebug, "Repeating %s: Iteration %d%s", description, i, extra)
		return r.runScript(trace.WithPath(ctx, "sequence"), sub, false)
	}
	if c, ok := repeat.GetStr("count"); ok {
		var count int64
		if t, isTpl := c.(*cv.Template); isTpl {
			out, err := t.Render(r.vars.Map())
			if err == nil {
				count, err = pyInt(out)
			}
			if err != nil {
				var te *template.Error
				var pe *pyval.Error
				if !errors.As(err, &te) && !(errors.As(err, &pe) && pe.Kind == "ValueError") {
					return err
				}
				msg := err.Error()
				if te == nil {
					msg = pe.Msg
				}
				r.log(slog.LevelError, "Error rendering %s repeat count template: %s", r.s.Name, msg)
				return &abortScript{cause: err}
			}
		} else {
			count, _ = c.(int64)
		}
		extra := fmt.Sprintf(" of %d", count)
		for i := 1; i <= int(count); i++ {
			setVar(i, int(count), nil)
			if err := runSeq(i, extra); err != nil {
				return err
			}
			if r.stop.Done() {
				break
			}
		}
		return nil
	}
	if fe, ok := repeat.GetStr("for_each"); ok {
		out, err := cv.RenderComplex(fe, r.vars.Map(), false)
		if err != nil {
			r.log(slog.LevelError, "Error rendering %s repeat for each items template: %s", r.s.Name, err)
			return &abortScript{cause: err}
		}
		items, isList := out.(*pyval.List)
		if !isList {
			r.log(slog.LevelError, "Repeat 'for_each' must be a list of items in %s, got: %s", r.s.Name, pyval.Str(out))
			return &abortScript{msg: "Repeat 'for_each' must be a list of items"}
		}
		n := len(items.Items)
		for i, item := range items.Items {
			setVar(i+1, n, item)
			extra := fmt.Sprintf(" of %d with item: %s", n, pyval.Repr(item))
			if r.stop.Done() {
				break
			}
			if err := runSeq(i+1, extra); err != nil {
				return err
			}
		}
		return nil
	}
	if w, ok := repeat.GetStr("while"); ok {
		conds, err := r.s.conditionList(w)
		if err != nil {
			return err
		}
		warned := false
		for i := 1; ; i++ {
			setVar(i, 0, nil)
			if r.stop.Done() {
				return nil
			}
			res, err := r.testConditions(ctx, conds, "while", "")
			if err != nil {
				return err
			}
			if res != condition.True {
				return nil
			}
			if i > repeatWarnIterations {
				if !warned {
					warned = true
					r.log(slog.LevelWarn, "While condition %s looped %d times", pyval.Str(w), repeatWarnIterations)
				}
				if i > repeatTerminateIterations {
					r.log(levelCritical, "While condition %s terminated because it looped %d times", pyval.Str(w), repeatTerminateIterations)
					return &abortScript{msg: fmt.Sprintf("While condition %s terminated because it looped  %d times", pyval.Str(w), repeatTerminateIterations)}
				}
			}
			if err := runSeq(i, ""); err != nil {
				return err
			}
		}
	}
	u, _ := repeat.GetStr("until")
	conds, err := r.s.conditionList(u)
	if err != nil {
		return err
	}
	warned := false
	for i := 1; ; i++ {
		setVar(i, 0, nil)
		if err := runSeq(i, ""); err != nil {
			return err
		}
		if r.stop.Done() {
			return nil
		}
		res, err := r.testConditions(ctx, conds, "until", "")
		if err != nil {
			return err
		}
		if res != condition.False {
			return nil
		}
		if i >= repeatWarnIterations {
			if !warned {
				warned = true
				r.log(slog.LevelWarn, "Until condition %s looped %d times", pyval.Str(u), repeatWarnIterations)
			}
			if i >= repeatTerminateIterations {
				r.log(levelCritical, "Until condition %s terminated because it looped %d times", pyval.Str(u), repeatTerminateIterations)
				return &abortScript{msg: fmt.Sprintf("Until condition %s terminated because it looped %d times", pyval.Str(u), repeatTerminateIterations)}
			}
		}
	}
}
