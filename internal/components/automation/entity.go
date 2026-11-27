package automation

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/condition"
	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/automation/trace"
	"github.com/gonzalop/hago/internal/components/blueprint"
	tracecomp "github.com/gonzalop/hago/internal/components/trace"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// baseEntity is BaseAutomationEntity.
type baseEntity interface {
	entity.Entity
	name() string
	uniqueID() *string
	rawConfig() *pyval.Dict
	referencedBlueprint() string
	references() *script.References
}

// unrecorded is _entity_component_unrecorded_attributes.
var unrecorded = []string{"last_triggered", "mode", "current", "max", "id"}

// capabilities is capability_attributes: the id when there is one.
func capabilities(id *string) *pyval.Dict {
	if id == nil {
		return nil
	}
	return pyval.DictOf("id", *id)
}

// Entity is AutomationEntity.
type Entity struct {
	entity.Toggle
	entity.Restore
	a                *Automations
	id               *string
	nm               string
	raw              *pyval.Dict
	blueprintInputs  *pyval.Dict
	triggers         *pyval.List
	conditions       *pyval.List
	cond             *condition.ConditionsChecker
	script           *script.Script
	initialState     *bool
	variables        *acv.ScriptVariables
	triggerVariables *acv.ScriptVariables
	storedTraces     int

	mu      sync.Mutex
	enabled bool   // _is_enabled
	detach  func() // _async_detach_triggers: nil when not attached
	logger  string
}

// noop is async_noop: attached, but nothing to detach.
func noop() {}

func (e *Entity) name() string           { return e.nm }
func (e *Entity) uniqueID() *string      { return e.id }
func (e *Entity) rawConfig() *pyval.Dict { return e.raw }
func (e *Entity) referencedBlueprint() string {
	return blueprintPathFromConfig(e.blueprintInputs)
}

func blueprintPathFromConfig(d *pyval.Dict) string {
	if d == nil {
		return ""
	}
	ub, ok := d.GetStr(blueprint.ConfUseBlueprint)
	if !ok {
		return ""
	}
	ubd, ok := ub.(*pyval.Dict)
	if !ok {
		return ""
	}
	p, ok := ubd.GetStr("path")
	if !ok {
		return ""
	}
	s, _ := p.(string)
	return s
}

// ShouldPoll is false (_attr_should_poll).
func (*Entity) ShouldPoll() bool { return false }

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (*Entity) UnrecordedAttributes() []string { return unrecorded }

// CapabilityAttributes is capability_attributes.
func (e *Entity) CapabilityAttributes() *pyval.Dict { return capabilities(e.id) }

// IsOn is is_on: the triggers are attached or the automation is enabled.
func (e *Entity) IsOn() *bool {
	e.mu.Lock()
	on := e.detach != nil || e.enabled
	e.mu.Unlock()
	return &on
}

// ExtraStateAttributes is extra_state_attributes.
func (e *Entity) ExtraStateAttributes() *pyval.Dict {
	s := e.script
	var last any
	if t := s.LastTriggered(); !t.IsZero() {
		last = pyval.FromInstant(t, dtutil.Zone(time.UTC))
	}
	attrs := pyval.DictOf("last_triggered", last, "mode", s.Mode(), "current", int64(s.Runs()))
	if s.SupportsMax() {
		_ = attrs.Set("max", int64(s.Max()))
	}
	return attrs
}

func (e *Entity) log(level slog.Level, msg string) {
	e.mu.Lock()
	l := e.logger
	e.mu.Unlock()
	e.Hass().Log.Log(context.Background(), level, msg, "logger", l)
}

// updateLogger is _async_update_logger.
func (e *Entity) updateLogger() {
	_, objectID, _ := strings.Cut(e.EntityID(), ".")
	l := logger + "." + objectID
	e.mu.Lock()
	e.logger = l
	e.mu.Unlock()
	e.script.SetLogger(l)
}

// AddedToHass is async_added_to_hass: the state comes from initial_state,
// else the restored state, else on.
func (e *Entity) AddedToHass(context.Context) error {
	e.updateLogger()
	enable := true
	if st := e.LastState(); st != nil {
		enable = st.State == entity.StateOn
		if v, ok := st.Attributes.GetStr("last_triggered"); ok && v != nil {
			var t time.Time
			if s, ok := v.(string); ok {
				if dt, ok := dtutil.ParseDatetime(s); ok {
					t = dt.Instant()
				}
			}
			e.script.SetLastTriggered(t)
		}
	}
	if e.initialState != nil {
		enable = *e.initialState
	}
	if enable {
		e.enable()
	}
	return nil
}

// TurnOn is async_turn_on.
func (e *Entity) TurnOn(context.Context, *pyval.Dict) error {
	e.enable()
	entity.WriteState(e)
	return nil
}

// TurnOff is async_turn_off: stop_actions (default true) stops the runs.
func (e *Entity) TurnOff(ctx context.Context, params *pyval.Dict) error {
	stop := true
	if params != nil {
		if v, ok := params.GetStr("stop_actions"); ok {
			stop = pyval.Truthy(v)
		}
	}
	e.disable(ctx, stop)
	entity.WriteState(e)
	return nil
}

// enable is _async_enable: the triggers attach now, or in a startup job
// when the instance has not started yet.
func (e *Entity) enable() {
	e.mu.Lock()
	if e.enabled {
		e.mu.Unlock()
		return
	}
	e.enabled = true
	e.mu.Unlock()
	h := e.Hass()
	if h.State() != core.StateNotRunning {
		e.attachForEntityID()
		return
	}
	h.AddStartupJob(func(context.Context) {
		// _async_enable_automation
		e.mu.Lock()
		skip := !e.enabled || e.detach != nil
		e.mu.Unlock()
		if skip {
			return
		}
		e.attachForEntityID()
		entity.WriteState(e)
	})
}

// disable is _async_disable.
func (e *Entity) disable(ctx context.Context, stopActions bool) {
	e.mu.Lock()
	if !e.enabled && e.script.Runs() == 0 {
		e.mu.Unlock()
		return
	}
	e.enabled = false
	detach := e.detach
	e.detach = nil
	e.mu.Unlock()
	if detach != nil {
		detach()
	}
	if stopActions {
		e.script.Stop(ctx)
	}
}

// attachForEntityID is _async_attach_triggers_for_entity_id.
func (e *Entity) attachForEntityID() {
	for {
		entityID := e.EntityID()
		detach := e.attachTriggers()
		e.mu.Lock()
		if !e.enabled || e.detach != nil {
			e.mu.Unlock()
			if detach != nil {
				detach()
			}
			return
		}
		if e.EntityID() == entityID {
			if detach == nil {
				detach = noop
			}
			e.detach = detach
			e.mu.Unlock()
			return
		}
		e.mu.Unlock()
		if detach != nil {
			detach()
		}
	}
}

// attachTriggers is _async_attach_triggers: nil when nothing attached.
func (e *Entity) attachTriggers() func() {
	h := e.Hass()
	var this any
	if st := h.States.Get(e.EntityID()); st != nil {
		this = st.AsDict()
	}
	variables := pyval.DictOf("this", this)
	if e.triggerVariables != nil {
		v, err := e.triggerVariables.Render(variables, true)
		if err != nil {
			e.log(slog.LevelError, "Error rendering trigger variables: "+err.Error())
			return nil
		}
		variables = v
	}
	remove, err := e.a.engine.Trig.Initialize(e.triggers, e.triggerAction, Domain, e.nm,
		func(level slog.Level, msg string) { e.log(level, msg+" "+e.nm) }, acv.VarsMap(variables))
	if err != nil {
		e.log(slog.LevelError, "Got error '"+err.Error()+"' when setting up triggers for "+e.nm)
		return nil
	}
	return remove
}

// triggerAction is the trigger action: _async_trigger_if_enabled, started
// eagerly as HA runs the job.
func (e *Entity) triggerAction(vars *pyval.Dict, hctx *core.Context) {
	e.Hass().GoEager(context.Background(), func(ctx context.Context) {
		e.mu.Lock()
		enabled := e.enabled
		e.mu.Unlock()
		if enabled {
			e.trigger(ctx, vars, hctx, false)
		}
	})
}

// trigger is async_trigger, traced (trace_automation) when the
// automation has an id.
func (e *Entity) trigger(ctx context.Context, runVars *pyval.Dict, hctx *core.Context, skipCondition bool) {
	h := e.Hass()
	parentID := ""
	if hctx != nil {
		parentID = hctx.ID
	}
	triggerCtx := core.NewContext("", parentID)
	ctx, at := tracecomp.NewActionTrace(ctx, h, Domain, e.id, e.raw, e.blueprintInputs, triggerCtx)
	if e.id != nil && *e.id != "" {
		e.a.traces.Store(at, e.storedTraces)
		defer func() { at.Finished(ctx) }()
	}
	var this any
	if st := h.States.Get(e.EntityID()); st != nil {
		this = st.AsDict()
	}
	variables := pyval.DictOf("this", this)
	if runVars != nil {
		for i := range runVars.Len() {
			k, v := runVars.At(i)
			_ = variables.Set(k, v)
		}
	}
	if e.variables != nil {
		v, err := e.variables.Render(variables, false)
		if err != nil {
			e.log(slog.LevelError, "Error rendering variables: "+err.Error())
			at.SetError(err)
			return
		}
		variables = v
	}
	ctx = at.Begin(ctx)
	var trig *pyval.Dict
	if t, ok := variables.GetStr("trigger"); ok {
		trig, _ = t.(*pyval.Dict)
	}
	triggerPath := "trigger"
	var description any
	if trig != nil {
		description, _ = trig.GetStr("description")
		if idx, ok := trig.GetStr("idx"); ok {
			triggerPath += "/" + pyval.Str(idx)
		}
	}
	at.SetTriggerDescription(description)
	trace.Append(ctx, trace.NewElement(ctx, variables, triggerPath), 0)
	if !skipCondition && e.cond != nil {
		pass, err := e.cond.Check(ctx, acv.VarsMap(variables))
		if err != nil {
			if isHomeAssistantError(err) || isInvalid(err) {
				e.log(slog.LevelError, "Error while checking conditions of automation "+e.EntityID()+": "+err.Error())
			} else {
				e.log(slog.LevelError, "Unexpected error while checking conditions of automation "+e.EntityID())
			}
			at.SetError(err)
			return
		}
		if !pass {
			trace.SetExecution(ctx, "failed_conditions", nil)
			return
		}
	}
	e.SetContext(triggerCtx)
	data := pyval.DictOf("name", e.nm, "entity_id", e.EntityID())
	if trig != nil {
		if d, ok := trig.GetStr("description"); ok {
			_ = data.Set("source", d)
		}
	}
	if e.id != nil && *e.id != "" {
		_ = data.Set("item_id", *e.id)
		_ = data.Set("run_id", at.RunID())
	}
	started := func() { _ = h.Bus.Fire(EventAutomationTriggered, data, core.OriginLocal, triggerCtx) }
	_, err := e.script.Run(script.WithEmptyStack(trace.WithPath(ctx, "action")), variables, triggerCtx, started)
	switch {
	case err == nil, errors.Is(err, script.ErrCancelled):
	default:
		at.SetError(err)
		if snf, ok := errors.AsType[*core.ServiceNotFound](err); ok {
			e.createServiceNotFoundIssue(snf.Domain + "." + snf.Service)
			return
		}
		if isHomeAssistantError(err) || isInvalid(err) {
			e.log(slog.LevelError, "Error while executing automation "+e.EntityID()+": "+err.Error())
			return
		}
		e.log(slog.LevelError, "Unexpected error while executing automation "+e.EntityID())
	}
}

func isInvalid(err error) bool {
	_, ok := errors.AsType[*schema.Invalid](err)
	return ok
}

// editPath is _edit_path.
func editPath(id *string) string {
	if id == nil {
		return "/config/automation/edit/None"
	}
	return "/config/automation/edit/" + *id
}

// createServiceNotFoundIssue is _async_create_service_not_found_issue.
func (e *Entity) createServiceNotFoundIssue(service string) {
	if e.a.issues == nil {
		return
	}
	name := e.nm
	if name == "" {
		name = e.EntityID()
	}
	_, _ = e.a.issues.GetOrCreate(Domain, e.EntityID()+"_service_not_found_"+service, registry.IssueCreate{
		IsFixable: true, IsPersistent: true, Severity: "error", TranslationKey: "service_not_found",
		TranslationPlaceholders: pyval.DictOf("service", service, "entity_id", e.EntityID(), "name", name,
			"edit", editPath(e.id)),
	})
}

// WillRemoveFromHass detaches the triggers and unloads the script.
func (e *Entity) WillRemoveFromHass(ctx context.Context) {
	e.disable(ctx, false)
	e.script.Unload(ctx)
	if e.cond != nil {
		e.cond.Unload()
	}
}

// EntityIDChanged is async_entity_id_changed: the logger follows the
// entity id and the triggers, which captured `this`, attach again.
//
// shortcut: service_not_found issues are not moved to the new entity id.
func (e *Entity) EntityIDChanged(string) {
	e.updateLogger()
	e.mu.Lock()
	detach := e.detach
	e.detach = nil
	e.mu.Unlock()
	if detach == nil {
		return
	}
	detach()
	entity.WriteState(e)
	e.Hass().Go(context.Background(), func(context.Context) { e.attachForEntityID() })
}

// unavailableEntity is UnavailableAutomationEntity: an automation that
// failed to validate, with a repair issue.
type unavailableEntity struct {
	entity.Base
	a               *Automations
	id              *string
	nm              string
	raw             *pyval.Dict
	blueprintInputs *pyval.Dict
	errorText       string
	status          string
	issueID         string // the issue's id, made from the entity id when added; guarded by a.mu
}

func (a *Automations) newUnavailable(ic *itemConfig, name string) *unavailableEntity {
	e := &unavailableEntity{a: a, id: ic.id(), nm: name, raw: ic.raw, blueprintInputs: ic.blueprintInputs,
		errorText: ic.errorText, status: ic.status}
	e.Attr.UniqueID = e.id
	e.Attr.Name = entity.Set(&e.nm)
	e.Attr.Available = entity.Set(false)
	return e
}

func (*unavailableEntity) ShouldPoll() bool                    { return false }
func (*unavailableEntity) UnrecordedAttributes() []string      { return unrecorded }
func (e *unavailableEntity) CapabilityAttributes() *pyval.Dict { return capabilities(e.id) }
func (e *unavailableEntity) name() string                      { return e.nm }
func (e *unavailableEntity) uniqueID() *string                 { return e.id }
func (e *unavailableEntity) rawConfig() *pyval.Dict            { return e.raw }
func (e *unavailableEntity) referencedBlueprint() string {
	if p := blueprintPathFromConfig(e.blueprintInputs); p != "" {
		return p
	}
	return blueprintPathFromConfig(e.raw)
}

func (*unavailableEntity) references() *script.References { return &script.References{} }

func (e *unavailableEntity) issueIDFor(entityID string) string {
	return entityID + "_validation_" + e.status
}

// createIssue is _async_create_issue.
func (e *unavailableEntity) createIssue() {
	if e.a.issues == nil {
		return
	}
	entityID := e.EntityID()
	name := e.nm
	if name == "" {
		name = entityID
	}
	id := e.issueIDFor(entityID)
	e.a.mu.Lock()
	e.issueID = id
	e.a.mu.Unlock()
	_, _ = e.a.issues.GetOrCreate(Domain, id, registry.IssueCreate{
		Severity: "error", TranslationKey: "validation_" + e.status,
		TranslationPlaceholders: pyval.DictOf("edit", editPath(e.id), "entity_id", entityID,
			"error", e.errorText, "name", name),
	})
}

// AddedToHass creates the repair issue.
func (e *unavailableEntity) AddedToHass(context.Context) error {
	e.createIssue()
	return nil
}

// EntityIDChanged moves the repair issue.
func (e *unavailableEntity) EntityIDChanged(old string) {
	if e.a.issues != nil {
		e.a.issues.Delete(Domain, e.issueIDFor(old))
	}
	e.createIssue()
}

// WillRemoveFromHass deletes the repair issue.
//
// shortcut: HA defers the delete to the end of a reload so an issue the
// new entity re-creates keeps its ignored flag; here the issue is
// deleted and made again.
func (e *unavailableEntity) WillRemoveFromHass(context.Context) {
	e.a.mu.Lock()
	id := e.issueID
	e.a.mu.Unlock()
	if e.a.issues != nil && id != "" {
		e.a.issues.Delete(Domain, id)
	}
}
