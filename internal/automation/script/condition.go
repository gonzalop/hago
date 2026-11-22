package script

import (
	"context"
	"log/slog"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/trace"
	"github.com/gonzalop/hago/internal/pyval"
)

// getCondition is _async_get_condition: the checker of a condition
// config, made once per script (HA keys the cache by the config's items;
// here it is the config itself), optionally without its enabled option.
func (s *Script) getCondition(config *pyval.Dict, dropEnabled bool) (condition.Checker, error) {
	s.mu.Lock()
	c, ok := s.conditions[config]
	s.mu.Unlock()
	if ok {
		return c, nil
	}
	conf := config
	if _, has := config.GetStr("enabled"); has && dropEnabled {
		conf = config.Copy()
		conf.Delete("enabled")
	}
	c, err := s.e.Cond.FromConfig(conf)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	if s.conditions == nil {
		s.conditions = map[*pyval.Dict]condition.Checker{}
	}
	s.conditions[config] = c
	s.mu.Unlock()
	return c, nil
}

// condition is _async_step_condition.
func (r *run) condition(ctx context.Context) error {
	name, _ := r.action.GetStr("condition")
	last := aliasOr(r.action, pyval.Str(name))
	r.s.setLastAction(&last)
	// The enabled option was already rendered with the run variables.
	cond, err := r.s.getCondition(r.action, true)
	if err != nil {
		return err
	}
	trace.Top(ctx).SetReuseByChild()
	check, err := cond.Check(ctx, r.vars.Map())
	if err != nil {
		ce, ok := err.(condition.Error)
		if !ok {
			return err
		}
		r.log(slog.LevelWarn, "Error in 'condition' evaluation:\n%s", ce)
		check = condition.False
	}
	r.log(slog.LevelDebug, "Test condition %s: %s", last, check.PyRepr())
	trace.UpdateResult(ctx, "result", check.PyValue())
	if check != condition.True {
		return conditionFail{}
	}
	return nil
}
