package script

import (
	"context"
	"errors"
	"sync"
	"time"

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
)

// baseEntity is BaseScriptEntity.
type baseEntity interface {
	entity.Entity
	key() string
	rawConfig() *pyval.Dict
	referencedBlueprint() string
	references() *script.References
}

// unrecorded is _entity_component_unrecorded_attributes.
var unrecorded = []string{"last_triggered", "mode", "current", "max", "last_action"}

// Entity is ScriptEntity: a script and its runs.
type Entity struct {
	entity.Toggle
	entity.Restore
	s               *Scripts
	id              string
	raw             *pyval.Dict
	blueprintInputs *pyval.Dict
	script          *script.Script
	description     string
	fields          any
	// storedTraces is trace: stored_traces.
	storedTraces int

	mu      sync.Mutex
	waiters []*core.Future // _changed waiters: set by the change listener
}

func (s *Scripts) newEntity(ic *itemConfig) *Entity {
	c := ic.conf
	e := &Entity{s: s, id: ic.key, raw: ic.raw, blueprintInputs: ic.blueprintInputs}
	e.description = pyval.Str(c.Value("description"))
	e.storedTraces = tracecomp.DefaultStoredTraces
	if tc, ok := c.Value("trace").(*pyval.Dict); ok {
		if n, ok := pyval.AsIndex(tc.Value("stored_traces")); ok {
			e.storedTraces = n
		}
	}
	e.fields = c.Value("fields")
	name := ic.key
	if alias, ok := c.GetStr("alias"); ok {
		name = pyval.Str(alias)
	}
	var vars *acv.ScriptVariables
	if v, ok := c.GetStr("variables"); ok {
		vars = v.(*acv.ScriptVariables)
	}
	maxRuns, _ := pyval.AsIndex(c.Value("max"))
	e.script = s.engine.New(c.Value("sequence").(*pyval.List), name, Domain, script.Options{
		Logger: logger + "." + ic.key, RunningDescription: "script sequence", ChangeListener: e.changeListener,
		Mode: pyval.Str(c.Value("mode")), Max: maxRuns, MaxExceeded: pyval.Str(c.Value("max_exceeded")), Variables: vars,
	})
	uid := ic.key
	e.Attr.UniqueID = &uid
	e.Attr.Name = entity.Set(&name)
	if icon, ok := c.GetStr("icon"); ok {
		s := pyval.Str(icon)
		e.Attr.Icon = entity.Set(&s)
	}
	e.SetEntityID(Domain + "." + ic.key)
	return e
}

// ShouldPoll is false (_attr_should_poll).
func (*Entity) ShouldPoll() bool { return false }

func (e *Entity) key() string            { return e.id }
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

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (*Entity) UnrecordedAttributes() []string { return unrecorded }

// IsOn is is_on: the script is running.
func (e *Entity) IsOn() *bool {
	on := e.script.IsRunning()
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
	if a := s.LastAction(); a != nil {
		_ = attrs.Set("last_action", *a)
	}
	return attrs
}

// changeListener is async_change_listener.
func (e *Entity) changeListener() {
	entity.WriteState(e)

	e.mu.Lock()
	waiters := e.waiters
	e.waiters = nil
	e.mu.Unlock()
	for _, w := range waiters {
		w.Set()
	}
}

// turnOn is async_turn_on(variables, context, wait=False).
func (e *Entity) turnOn(ctx context.Context, variables *pyval.Dict, hctx *core.Context) {
	_, _ = e.startRun(ctx, variables, hctx, false)
}

// startRun is _async_start_run. When wait is false the run goes on in
// the background with an empty script stack, and startRun returns at the
// first state change (or when the run finishes without changing state).
func (e *Entity) startRun(ctx context.Context, variables *pyval.Dict, hctx *core.Context, wait bool) (any, error) {
	e.SetContext(hctx)
	if wait {
		res, err := e.run(ctx, variables, hctx)
		if err != nil || res == nil {
			return nil, err
		}
		return res.ServiceResponse, nil
	}
	changed := core.NewFuture()
	done := core.NewFuture()
	e.mu.Lock()
	e.waiters = append(e.waiters, changed)
	e.mu.Unlock()
	h := e.Hass()
	// A new task: it keeps the caller's trace (to link the run from it)
	// but not its script stack or cancellation.
	h.GoEager(trace.Carry(context.Background(), ctx), func(ctx context.Context) {
		defer done.Set()
		_, _ = e.run(ctx, variables, hctx)
	})
	h.Wait(ctx, changed, done)
	if !changed.Done() {
		e.mu.Lock()
		for i, w := range e.waiters {
			if w == changed {
				e.waiters = append(e.waiters[:i], e.waiters[i+1:]...)
				break
			}
		}
		e.mu.Unlock()
	}
	return nil, nil
}

// run is _async_run, traced (trace_script).
func (e *Entity) run(ctx context.Context, variables *pyval.Dict, hctx *core.Context) (res *script.Result, err error) {
	h := e.Hass()
	ctx, st := tracecomp.NewActionTrace(ctx, h, Domain, &e.id, e.raw, e.blueprintInputs, hctx)
	e.s.traces.Store(st, e.storedTraces)
	ctx = st.Begin(ctx)
	defer func() {
		if err != nil && !errors.Is(err, script.ErrCancelled) {
			st.SetError(err)
		}
		st.Finished(ctx)
	}()
	_ = h.Bus.Fire(EventScriptStarted, pyval.DictOf("name", e.script.Name, "entity_id", e.EntityID(),
		"item_id", e.id, "run_id", st.RunID()), core.OriginLocal, hctx)
	var this any
	if st := h.States.Get(e.EntityID()); st != nil {
		this = st.AsDict()
	}
	vars := pyval.DictOf("this", this)
	if variables != nil {
		for i := range variables.Len() {
			k, v := variables.At(i)
			_ = vars.Set(k, v)
		}
	}
	return e.script.Run(trace.WithPath(ctx, "sequence"), vars, hctx, nil)
}

// serviceHandler is _service_handler: script.<key>.
func (e *Entity) serviceHandler(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
	data := call.Data
	if data == nil {
		data = pyval.NewDict()
	}
	resp, err := e.startRun(ctx, data, call.Context, true)
	if err != nil || !call.ReturnResponse {
		return nil, err
	}
	if d, ok := resp.(*pyval.Dict); ok && d.Len() > 0 {
		return d, nil
	}
	return pyval.NewDict(), nil
}

// AddedToHass registers the script's service and its description and
// restores last_triggered.
func (e *Entity) AddedToHass(context.Context) error {
	h := e.Hass()
	h.Services.Register(Domain, e.id, &core.Service{Handler: e.serviceHandler, SupportsResponse: core.ResponseOptional,
		Schema: func(d *pyval.Dict) (*pyval.Dict, error) { return d, nil }})
	name := e.script.Name
	if re := e.RegistryEntry(); re != nil && re.Name != nil {
		name = *re.Name
	}
	h.Services.SetDescription(Domain, e.id, pyval.DictOf("name", name, "description", e.description, "fields", e.fields))
	if st := e.LastState(); st != nil {
		if v, ok := st.Attributes.GetStr("last_triggered"); ok {
			if s, ok := v.(string); ok {
				if dt, ok := dtutil.ParseDatetime(s); ok {
					e.script.SetLastTriggered(dt.Instant())
				}
			}
		}
	}
	return nil
}

// WillRemoveFromHass removes the service and unloads the script.
func (e *Entity) WillRemoveFromHass(ctx context.Context) {
	e.Hass().Services.Remove(Domain, e.id)
	e.script.Unload(ctx)
}

// unavailableEntity is UnavailableScriptEntity: a script that failed to
// validate, with a repair issue.
type unavailableEntity struct {
	entity.Base
	s               *Scripts
	id              string
	raw             *pyval.Dict
	blueprintInputs *pyval.Dict
	name            string
	errorText       string
	status          string
	issueID         string // the issue's id, made from the entity id when added; guarded by s.mu
}

func (s *Scripts) newUnavailable(ic *itemConfig) *unavailableEntity {
	name := ic.key
	if ic.raw != nil {
		if alias, ok := ic.raw.GetStr("alias"); ok {
			name = pyval.Str(alias)
		}
	}
	e := &unavailableEntity{s: s, id: ic.key, raw: ic.raw, blueprintInputs: ic.blueprintInputs,
		name: name, errorText: ic.errorText, status: ic.status}
	uid := ic.key
	e.Attr.UniqueID = &uid
	e.Attr.Name = entity.Set(&name)
	e.Attr.Available = entity.Set(false)
	return e
}

// ShouldPoll is false (_attr_should_poll).
func (*unavailableEntity) ShouldPoll() bool { return false }

func (e *unavailableEntity) key() string            { return e.id }
func (e *unavailableEntity) rawConfig() *pyval.Dict { return e.raw }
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
	if e.s.issues == nil {
		return
	}
	entityID := e.EntityID()
	name := e.name
	if name == "" {
		name = entityID
	}
	id := e.issueIDFor(entityID)
	e.s.mu.Lock()
	e.issueID = id
	e.s.mu.Unlock()
	_, _ = e.s.issues.GetOrCreate(Domain, id, registry.IssueCreate{
		Severity: "error", TranslationKey: "validation_" + e.status,
		TranslationPlaceholders: pyval.DictOf("edit", "/config/script/edit/"+e.id, "entity_id", entityID,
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
	if e.s.issues != nil {
		e.s.issues.Delete(Domain, e.issueIDFor(old))
	}
	e.createIssue()
}

// WillRemoveFromHass deletes the repair issue.
//
// shortcut: HA defers the delete to the end of a reload so an issue the
// new entity re-creates keeps its ignored flag; here the issue is
// deleted and made again.
func (e *unavailableEntity) WillRemoveFromHass(context.Context) {
	e.s.mu.Lock()
	id := e.issueID
	e.s.mu.Unlock()
	if e.s.issues != nil && id != "" {
		e.s.issues.Delete(Domain, id)
	}
}
