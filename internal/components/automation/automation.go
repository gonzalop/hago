// Package automation is the automation integration: automation.*
// entities for the automations of configuration.yaml (usually
// automations.yaml), their triggers, conditions and actions, and the
// trigger, turn_on, turn_off, toggle and reload actions.
//
// Its logbook descriptions are in internal/components/logbook.
//
// shortcut: no referenced
// entities/devices/areas/floors/labels (search), no reproduce_state and
// no did_not_trigger reporting (not-triggered traces) yet.
package automation

import (
	"context"
	"log/slog"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/components/blueprint"
	tracecomp "github.com/gonzalop/hago/internal/components/trace"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the integration's domain.
const Domain = "automation"

// Events of the integration.
const (
	EventAutomationReloaded  = "automation_reloaded"
	EventAutomationTriggered = "automation_triggered"
)

// logger is the integration's logger (LOGGER).
const logger = "homeassistant.components.automation"

// Options are what Setup needs.
type Options struct {
	Entities *entity.Manager
	// Issues gets the repair issues of automations that failed to
	// validate or called a missing action.
	Issues *registry.IssueRegistry
	WS     *wsapi.API
	Config *config.Config
	// Load reads configuration.yaml again for reload.
	Load func() (*config.Config, error)
	// Auth makes reload an admin service; without it any caller may reload.
	Auth *auth.Manager
}

// Automations is the set-up integration.
type Automations struct {
	m      *entity.Manager
	comp   *entity.Component
	engine *script.Engine
	bp     *blueprint.DomainBlueprints
	issues *registry.IssueRegistry
	traces *tracecomp.Traces // nil without the trace integration
	load   func() (*config.Config, error)
	log    *slog.Logger

	mu       sync.Mutex // guards issue ids
	reloadMu sync.Mutex // one reload at a time
}

// HasConfig reports whether configuration.yaml has an automation section
// (automation is in default_config; hago sets it up only then).
//
// shortcut: HA sets automation up through default_config even without a
// section.
func HasConfig(c *config.Config) bool { return len(c.ExtractDomainConfigs(Domain)) > 0 }

// Setup is async_setup: the automations of cfg, then the services and
// the automation/config command.
func Setup(ctx context.Context, o Options) (*Automations, error) {
	h := o.Entities.Hass()
	a := &Automations{m: o.Entities, comp: o.Entities.NewComponent(Domain, 0), engine: script.Shared(h),
		issues: o.Issues, traces: tracecomp.Get(h), load: o.Load, log: h.Log}
	a.bp = blueprint.NewDomainBlueprints(blueprint.DomainBlueprintsOptions{
		Hass:     h,
		Domain:   Domain,
		Logger:   h.Log,
		Schema:   automationBlueprintSchema,
		Register: true,
		InUse: func(path string) bool {
			return len(a.withBlueprint(path)) > 0
		},
		ReloadConsumers: func(ctx context.Context, _ string) error {
			return a.Reload(ctx, "")
		},
	})
	if err := a.processConfig(ctx, a.validator(o.Config).validateConfig(o.Config)); err != nil {
		return nil, err
	}
	if err := a.bp.Populate(); err != nil {
		h.Log.Warn("Failed to populate default blueprints", "domain", Domain, "error", err)
	}
	a.registerServices(o.Auth)
	if o.WS != nil {
		o.WS.Register(&wsapi.Command{Type: "automation/config", Admin: true,
			Fields: []schema.Field{schema.F(schema.Required("entity_id"), schema.Str)},
			Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
				id, _ := m.Data.GetStr("entity_id")
				e, ok := a.comp.Entity(id.(string)).(baseEntity)
				if !ok {
					c.SendError(m.ID, "not_found", "Entity not found")
					return nil
				}
				var raw any
				if r := e.rawConfig(); r != nil {
					raw = r
				}
				c.SendResult(m.ID, pyval.DictOf("config", raw))
				return nil
			}})
	}
	return a, nil
}

// Engine is the script engine the automations validate and run with.
func (a *Automations) Engine() *script.Engine { return a.engine }

// Blueprints returns the DomainBlueprints manager for automation.
func (a *Automations) Blueprints() *blueprint.DomainBlueprints { return a.bp }

func (a *Automations) withBlueprint(path string) []string {
	var out []string
	for _, e := range a.entities() {
		if e.referencedBlueprint() == path {
			out = append(out, e.EntityBase().EntityID())
		}
	}
	return out
}

func (a *Automations) validator(c *config.Config) *validator {
	return &validator{e: a.engine, bp: a.bp, log: a.log, near: c.Near}
}

// automationName is _automation_name.
func automationName(ic *itemConfig, listNo int) string {
	if alias, ok := ic.conf.GetStr("alias"); ok && pyval.Truthy(alias) {
		return pyval.Str(alias)
	}
	return Domain + " " + pyval.Str(int64(listNo))
}

// numbered is an AutomationEntityConfig: a config and its list_no.
type numbered struct {
	ic     *itemConfig
	listNo int
}

func number(configs []*itemConfig) []numbered {
	out := make([]numbered, len(configs))
	for i, ic := range configs {
		out[i] = numbered{ic, i}
	}
	return out
}

func (a *Automations) entities() []baseEntity {
	var out []baseEntity
	for _, e := range a.comp.Entities() {
		if b, ok := e.(baseEntity); ok {
			out = append(out, b)
		}
	}
	return out
}

func matches(e baseEntity, c numbered) bool {
	return e.name() == automationName(c.ic, c.listNo) && rawEqual(e.rawConfig(), c.ic.raw)
}

func rawEqual(a, b *pyval.Dict) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return pyval.Equal(a, b)
}

// processConfig is async_process_config: automations whose name and raw
// config are unchanged (matched by id when they have one) keep running;
// the others are removed and made again.
func (a *Automations) processConfig(ctx context.Context, configs []*itemConfig) error {
	all := number(configs)
	existing := a.entities()
	// find_matches
	autoMatched := make([]bool, len(existing))
	configMatched := make([]bool, len(all))
	withID := map[string]int{}
	var withoutID []int
	for i, c := range all {
		if id := c.ic.id(); id != nil && *id != "" {
			withID[*id] = i
			continue
		}
		withoutID = append(withoutID, i)
	}
	for i, e := range existing {
		if id := e.uniqueID(); id != nil && *id != "" {
			j, ok := withID[*id]
			if !ok {
				continue
			}
			delete(withID, *id)
			if matches(e, all[j]) {
				autoMatched[i], configMatched[j] = true, true
			}
			continue
		}
		for _, j := range withoutID {
			if configMatched[j] {
				continue
			}
			if matches(e, all[j]) {
				autoMatched[i], configMatched[j] = true, true
				break
			}
		}
	}
	var old []baseEntity
	for i, e := range existing {
		if !autoMatched[i] {
			old = append(old, e)
		}
	}
	var add []numbered
	for j, c := range all {
		if !configMatched[j] {
			add = append(add, c)
		}
	}
	return a.replace(ctx, old, add)
}

// processSingle is async_process_single_config: only the automations with
// the id.
func (a *Automations) processSingle(ctx context.Context, configs []*itemConfig, id string) error {
	var wanted []numbered
	for _, c := range number(configs) {
		if cid := c.ic.id(); cid != nil && *cid == id {
			wanted = append(wanted, c)
		}
	}
	var current baseEntity
	for _, e := range a.entities() {
		if uid := e.uniqueID(); uid != nil && *uid == id {
			current = e
			break
		}
	}
	if current != nil && len(wanted) > 0 && matches(current, wanted[0]) {
		return nil
	}
	var old []baseEntity
	if current != nil {
		old = append(old, current)
	}
	return a.replace(ctx, old, wanted)
}

// replace is _async_replace_automations.
//
// shortcut: HA keeps the repair issues of removed automations that the
// new ones re-create (with their ignored flag); here they are deleted and
// made again.
func (a *Automations) replace(ctx context.Context, old []baseEntity, configs []numbered) error {
	for _, e := range old {
		a.comp.RemoveEntity(ctx, e.EntityBase().EntityID())
	}
	return a.comp.AddEntities(ctx, a.create(configs), false)
}

// create is _create_automation_entities.
func (a *Automations) create(configs []numbered) []entity.Entity {
	var out []entity.Entity
	for _, c := range configs {
		ic := c.ic
		name := automationName(ic, c.listNo)
		if ic.status != statusOK {
			out = append(out, a.newUnavailable(ic, name))
			continue
		}
		e := a.newEntity(ic, name)
		if e == nil {
			continue
		}
		out = append(out, e)
	}
	return out
}

func get(d *pyval.Dict, k string) any {
	v, _ := d.GetStr(k)
	return v
}

// newEntity makes an AutomationEntity; nil when its conditions cannot be
// made (_async_process_if).
func (a *Automations) newEntity(ic *itemConfig, name string) *Entity {
	c := ic.conf
	e := &Entity{a: a, id: ic.id(), nm: name, raw: ic.raw, blueprintInputs: ic.blueprintInputs, logger: logger}
	maxRuns, _ := pyval.AsIndex(get(c, "max"))
	e.script = a.engine.New(get(c, "actions").(*pyval.List), name, Domain, script.Options{
		Logger: logger, RunningDescription: "automation actions", ChangeListener: func() { entity.WriteState(e) },
		Mode: pyval.Str(get(c, "mode")), Max: maxRuns, MaxExceeded: pyval.Str(get(c, "max_exceeded")),
	})
	if conds, ok := c.GetStr("conditions"); ok {
		cc, err := a.engine.Cond.ConditionsFromConfig(conds.(*pyval.List), func(msg string) {
			a.log.Warn(msg, "logger", logger)
		}, name)
		if err != nil {
			a.log.Warn("Invalid condition: "+err.Error(), "logger", logger)
			e.script.Unload(context.Background())
			return nil
		}
		e.cond = cc
	}
	vars, _ := get(c, "variables").(*acv.ScriptVariables)
	tvars, _ := get(c, "trigger_variables").(*acv.ScriptVariables)
	switch {
	case vars != nil && tvars != nil:
		merged := tvars.Vars.Copy()
		for i := range vars.Vars.Len() {
			k, v := vars.Vars.At(i)
			_ = merged.Set(k, v)
		}
		e.variables = &acv.ScriptVariables{Vars: merged}
	case tvars != nil:
		e.variables = tvars
	default:
		e.variables = vars
	}
	e.triggerVariables = tvars
	if v, ok := c.GetStr("initial_state"); ok {
		b := pyval.Truthy(v)
		e.initialState = &b
	}
	e.triggers = get(c, "triggers").(*pyval.List)
	e.storedTraces = tracecomp.DefaultStoredTraces
	if tc, ok := get(c, "trace").(*pyval.Dict); ok {
		if n, ok := pyval.AsIndex(get(tc, "stored_traces")); ok {
			e.storedTraces = n
		}
	}
	e.Attr.UniqueID = e.id
	e.Attr.Name = entity.Set(&e.nm)
	return e
}

// reload is _async_reload_service_handler.
//
// shortcut: concurrent reloads are not batched (ReloadServiceHelper).
func (a *Automations) reload(ctx context.Context, id string, hctx *core.Context) error {
	if err := a.reloadConfig(ctx, id); err != nil {
		return err
	}
	_ = a.m.Hass().Bus.Fire(EventAutomationReloaded, nil, core.OriginLocal, hctx)
	return nil
}

func (a *Automations) reloadConfig(ctx context.Context, id string) error {
	a.reloadMu.Lock()
	defer a.reloadMu.Unlock()
	if a.bp != nil {
		a.bp.ResetCache()
	}
	c, err := a.load()
	if err != nil {
		return config.LoadError(err)
	}
	configs := a.validator(c).validateConfig(c)
	if id != "" {
		return a.processSingle(ctx, configs, id)
	}
	return a.processConfig(ctx, configs)
}

// Reload is the automation.reload action of the config editor's hook:
// the automation with id ("" for all).
func (a *Automations) Reload(ctx context.Context, id string) error {
	data := pyval.NewDict()
	if id != "" {
		_ = data.Set("id", id)
	}
	_, err := a.m.Hass().Services.Call(ctx, Domain, "reload", data, core.CallOptions{Blocking: true})
	return err
}

func (a *Automations) registerServices(am *auth.Manager) {
	h := a.m.Hass()
	a.comp.RegisterEntityService("trigger", entity.Service{
		Fields: []schema.Field{
			schema.F(schema.Default("variables", pyval.NewDict()), schema.Mapping),
			schema.F(schema.Default("skip_condition", true), schema.Bool),
		},
		Func: func(ctx context.Context, en entity.Entity, call *core.ServiceCall) (any, error) {
			e, ok := en.(*Entity)
			if !ok {
				return nil, nil
			}
			vars := pyval.NewDict()
			if v, ok := call.Data.GetStr("variables"); ok {
				if d, ok := v.(*pyval.Dict); ok {
					vars = d.Copy()
				}
			}
			_ = vars.Set("trigger", pyval.DictOf("platform", nil))
			skip, _ := call.Data.GetStr("skip_condition")
			e.trigger(ctx, vars, call.Context, skip == true)
			return nil, nil
		},
	})
	toggle := func(fn func(context.Context, *Entity, *pyval.Dict) error) entity.ServiceFunc {
		return func(ctx context.Context, en entity.Entity, call *core.ServiceCall) (any, error) {
			e, ok := en.(*Entity)
			if !ok {
				return nil, entity.ErrNotImplemented
			}
			return nil, fn(ctx, e, call.Data)
		}
	}
	a.comp.RegisterEntityService("toggle", entity.Service{Func: toggle(func(ctx context.Context, e *Entity, p *pyval.Dict) error {
		return entity.DoToggle(ctx, e, p)
	})})
	a.comp.RegisterEntityService("turn_on", entity.Service{Func: toggle(func(ctx context.Context, e *Entity, p *pyval.Dict) error { return e.TurnOn(ctx, p) })})
	a.comp.RegisterEntityService("turn_off", entity.Service{
		Fields: []schema.Field{schema.F(schema.Default("stop_actions", true), schema.Boolean)},
		Func:   toggle(func(ctx context.Context, e *Entity, p *pyval.Dict) error { return e.TurnOff(ctx, p) }),
	})
	reloadSchema := schema.NewDict(schema.PreventExtra, schema.F(schema.Optional("id"), schema.Str))
	sch := func(d *pyval.Dict) (*pyval.Dict, error) {
		if d == nil {
			d = pyval.NewDict()
		}
		v, err := reloadSchema.Validate(d)
		if err != nil {
			return nil, err
		}
		return v.(*pyval.Dict), nil
	}
	reload := func(ctx context.Context, call *core.ServiceCall) error {
		id, _ := call.Data.GetStr("id")
		s, _ := id.(string)
		return a.reload(ctx, s, call.Context)
	}
	if am != nil {
		am.RegisterAdminService(Domain, "reload", sch, func(call *core.ServiceCall) error {
			return reload(context.Background(), call)
		})
		return
	}
	h.Services.Register(Domain, "reload", &core.Service{Schema: sch,
		Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) { return nil, reload(ctx, call) }})
}
