package templatecomp

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

const coordinatorName = "Trigger Update Coordinator"

type triggerData struct {
	runVars map[string]any
	hctx    *core.Context
}

// coordinator is TriggerUpdateCoordinator: evaluates section triggers,
// trigger_variables, conditions and actions, and notifies its entities.
type coordinator struct {
	hass          *core.Hass
	env           *template.Env
	conf          *pyval.Dict
	log           logger
	trigVars      *scriptVariables
	runVars       *scriptVariables
	blueprintPath string

	mu               sync.Mutex
	unsubStart       func()
	unsubTrigger     func()
	renderedTrigVars map[string]any
	condFunc         *condition.ConditionsChecker
	script           *script.Script
	entities         []*common
	data             *triggerData
	shutDown         bool
}

func newCoordinator(hass *core.Hass, env *template.Env, conf *pyval.Dict, bpPath string, log logger) *coordinator {
	c := &coordinator{
		hass:          hass,
		env:           env,
		conf:          conf,
		log:           log,
		blueprintPath: bpPath,
	}
	if v, _ := conf.GetStr("trigger_variables"); v != nil {
		c.trigVars, _ = v.(*scriptVariables)
	}
	if v, _ := conf.GetStr("variables"); v != nil {
		c.runVars, _ = v.(*scriptVariables)
	}
	return c
}

func (c *coordinator) setup() {
	if c.hass.State() == core.StateRunning {
		c.attachTriggers()
		return
	}
	unsub := c.hass.Bus.ListenOnce(core.EventHomeAssistantStart, func(*core.Event) {
		c.attachTriggers()
	})
	c.mu.Lock()
	if c.shutDown {
		c.mu.Unlock()
		unsub()
		return
	}
	c.unsubStart = unsub
	c.mu.Unlock()
}

func (c *coordinator) shutdown(ctx context.Context) {
	c.mu.Lock()
	c.shutDown = true
	unsubStart := c.unsubStart
	unsubTrigger := c.unsubTrigger
	sc := c.script
	cf := c.condFunc
	c.unsubStart = nil
	c.unsubTrigger = nil
	c.script = nil
	c.condFunc = nil
	c.mu.Unlock()

	if unsubStart != nil {
		unsubStart()
	}
	if unsubTrigger != nil {
		unsubTrigger()
	}
	if sc != nil {
		sc.Unload(ctx)
	}
	if cf != nil {
		cf.Unload()
	}
}

func (c *coordinator) addEntity(e *common) {
	c.mu.Lock()
	c.entities = append(c.entities, e)
	c.mu.Unlock()
}

func (c *coordinator) removeEntity(e *common) {
	c.mu.Lock()
	if i := slices.Index(c.entities, e); i >= 0 {
		c.entities = slices.Delete(c.entities, i, i+1)
	}
	c.mu.Unlock()
}

func (c *coordinator) triggerVariables() map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.renderedTrigVars) == 0 {
		return nil
	}
	return maps.Clone(c.renderedTrigVars)
}

func (c *coordinator) getData() *triggerData {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.data
}

func (c *coordinator) attachTriggers() {
	c.mu.Lock()
	if c.shutDown {
		c.mu.Unlock()
		return
	}
	c.unsubStart = nil
	c.mu.Unlock()

	eng := script.Shared(c.hass)
	var sc *script.Script
	if v, _ := c.conf.GetStr("actions"); v != nil {
		if actions, ok := v.(*pyval.List); ok {
			sc = eng.New(actions, coordinatorName, Domain, script.Options{})
		}
	}

	var cf *condition.ConditionsChecker
	if v, _ := c.conf.GetStr("conditions"); v != nil {
		if conds, ok := v.(*pyval.List); ok {
			var err error
			cf, err = eng.Cond.ConditionsFromConfig(conds, func(msg string) {
				c.log.Warn(msg)
			}, "template entity")
			if err != nil {
				c.log.Error("Error setting up conditions: " + err.Error())
				if sc != nil {
					sc.Unload(context.Background())
				}
				return
			}
		}
	}

	var trigVars map[string]any
	if c.trigVars != nil {
		var err error
		trigVars, err = c.trigVars.render(c.env, nil, true)
		if err != nil {
			c.log.Error("Error rendering trigger variables: " + err.Error())
			if sc != nil {
				sc.Unload(context.Background())
			}
			if cf != nil {
				cf.Unload()
			}
			return
		}
	}

	c.mu.Lock()
	if c.shutDown {
		c.mu.Unlock()
		if sc != nil {
			sc.Unload(context.Background())
		}
		if cf != nil {
			cf.Unload()
		}
		return
	}
	c.script = sc
	c.condFunc = cf
	c.renderedTrigVars = trigVars
	c.mu.Unlock()

	action := func(vars *pyval.Dict, hctx *core.Context) {
		if sc != nil {
			c.hass.GoEager(context.Background(), func(ctx context.Context) {
				c.handleTriggeredWithScript(ctx, vars, hctx)
			})
			return
		}
		c.handleTriggered(context.Background(), vars, hctx)
	}

	trigs, _ := c.conf.GetStr("triggers")
	trigList, _ := trigs.(*pyval.List)
	if trigList == nil {
		return
	}
	logCB := func(level slog.Level, msg string) {
		switch level {
		case slog.LevelError:
			c.log.Error(msg)
		case slog.LevelWarn:
			c.log.Warn(msg)
		}
	}
	unsub, err := eng.Trig.Initialize(trigList, action, Domain, coordinatorName, logCB, maps.Clone(trigVars))
	if err != nil {
		c.log.Error("Error setting up triggers: " + err.Error())
		return
	}
	c.mu.Lock()
	if c.shutDown {
		c.mu.Unlock()
		if unsub != nil {
			unsub()
		}
		return
	}
	c.unsubTrigger = unsub
	c.mu.Unlock()
}

func (c *coordinator) renderRunVariables(runVars *pyval.Dict) (map[string]any, error) {
	c.mu.Lock()
	trigVars := c.renderedTrigVars
	c.mu.Unlock()

	extra := 0
	if runVars != nil {
		extra = runVars.Len()
	}
	vars := make(map[string]any, len(trigVars)+extra)
	maps.Copy(vars, trigVars)
	if runVars != nil {
		for i := range runVars.Len() {
			k, v := runVars.At(i)
			if ks, ok := k.(string); ok {
				vars[ks] = v
			}
		}
	}
	if c.runVars == nil {
		return vars, nil
	}
	// Trigger variables can be overridden but trigger data can't, so drop
	// variables that collide with trigger data before rendering.
	section := c.runVars.cloneWithout(runVars)
	rendered, err := section.simpleRender(c.env, vars)
	if err != nil {
		return nil, err
	}
	maps.Copy(vars, rendered)
	return vars, nil
}

func (c *coordinator) entityIdentifiers() []string {
	c.mu.Lock()
	ents := slices.Clone(c.entities)
	c.mu.Unlock()
	if len(ents) > 0 {
		out := make([]string, 0, len(ents))
		for _, e := range ents {
			if id := e.b.EntityID(); id != "" {
				out = append(out, id)
			}
		}
		slices.Sort(out)
		if len(out) > 0 {
			return out
		}
	}
	var out []string
	for _, p := range Platforms {
		for _, ec := range entityConfigs(c.conf, p) {
			out = append(out, identifier(p, ec))
		}
	}
	return out
}

func (c *coordinator) renderVariablesAndConditions(ctx context.Context, runVars *pyval.Dict) (map[string]any, bool) {
	vars, err := c.renderRunVariables(runVars)
	if err != nil {
		if ids := c.entityIdentifiers(); len(ids) > 0 {
			c.log.Error("Error rendering variables for " + strings.Join(ids, ", ") + ": " + err.Error())
		} else {
			c.log.Error("Error rendering variables: " + err.Error())
		}
		return nil, false
	}
	c.mu.Lock()
	cf := c.condFunc
	c.mu.Unlock()
	if cf != nil {
		pass, err := cf.Check(ctx, vars)
		if err != nil || !pass {
			return nil, false
		}
	}
	return vars, true
}

func (c *coordinator) handleTriggeredWithScript(ctx context.Context, runVars *pyval.Dict, hctx *core.Context) {
	vars, ok := c.renderVariablesAndConditions(ctx, runVars)
	if !ok {
		return
	}
	var parentID string
	if hctx != nil {
		parentID = hctx.ID
	}
	scriptCtx := core.NewContext("", parentID)
	c.mu.Lock()
	sc := c.script
	c.mu.Unlock()
	if sc == nil {
		return
	}
	res, err := sc.Run(ctx, dictFromMap(vars), scriptCtx, nil)
	if err != nil || res == nil {
		return
	}
	c.mu.Lock()
	shutDown := c.shutDown
	c.mu.Unlock()
	if shutDown {
		return
	}
	c.executeUpdate(varsFromDict(res.Variables), hctx)
}

func (c *coordinator) handleTriggered(ctx context.Context, runVars *pyval.Dict, hctx *core.Context) {
	vars, ok := c.renderVariablesAndConditions(ctx, runVars)
	if !ok {
		return
	}
	c.executeUpdate(vars, hctx)
}

func (c *coordinator) executeUpdate(runVars map[string]any, hctx *core.Context) {
	data := &triggerData{runVars: runVars, hctx: hctx}
	c.mu.Lock()
	if c.shutDown {
		c.mu.Unlock()
		return
	}
	c.data = data
	ents := slices.Clone(c.entities)
	c.mu.Unlock()
	for _, e := range ents {
		e.processData(context.Background(), data)
	}
}

func dictFromMap(m map[string]any) *pyval.Dict {
	d := pyval.NewDict()
	for k, v := range m {
		_ = d.Set(k, v)
	}
	return d
}

func varsFromDict(d *pyval.Dict) map[string]any {
	if d == nil {
		return nil
	}
	out := make(map[string]any, d.Len())
	for i := range d.Len() {
		k, v := d.At(i)
		if ks, ok := k.(string); ok {
			out[ks] = v
		}
	}
	return out
}
