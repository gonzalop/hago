// Package script is the script integration: script.* entities for the
// scripts of configuration.yaml (usually scripts.yaml), each also a
// script.<key> action, and the turn_on, turn_off, toggle and reload
// actions.
//
// Its logbook descriptions are in internal/components/logbook.
//
// shortcut: no referenced entities/devices/areas/floors/labels (search) yet.
package script

import (
	"context"
	"log/slog"
	"sync"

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
const Domain = "script"

// EventScriptStarted is EVENT_SCRIPT_STARTED.
const EventScriptStarted = "script_started"

// logger is the integration's logger (LOGGER).
const logger = "homeassistant.components.script"

// Options are what Setup needs.
type Options struct {
	Entities *entity.Manager
	// Issues gets the repair issues of scripts that failed to validate.
	Issues *registry.IssueRegistry
	WS     *wsapi.API
	Config *config.Config
	// Load reads configuration.yaml again for reload.
	Load func() (*config.Config, error)
}

// Scripts is the set-up integration.
type Scripts struct {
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

// HasConfig reports whether configuration.yaml has a script section
// (script is in default_config; hago sets it up only then).
//
// shortcut: HA sets script up through default_config even without a
// section.
func HasConfig(c *config.Config) bool { return len(c.ExtractDomainConfigs(Domain)) > 0 }

// Setup is async_setup: the scripts of cfg, then the services and the
// script/config command.
func Setup(ctx context.Context, o Options) (*Scripts, error) {
	h := o.Entities.Hass()
	s := &Scripts{m: o.Entities, comp: o.Entities.NewComponent(Domain, 0), engine: script.Shared(h), issues: o.Issues,
		traces: tracecomp.Get(h), load: o.Load, log: h.Log}
	s.bp = blueprint.NewDomainBlueprints(blueprint.DomainBlueprintsOptions{
		Hass:     h,
		Domain:   Domain,
		Logger:   h.Log,
		Schema:   blueprint.BlueprintSchema,
		Register: true,
		InUse: func(path string) bool {
			return len(s.withBlueprint(path)) > 0
		},
		ReloadConsumers: func(ctx context.Context, _ string) error {
			_, err := h.Services.Call(ctx, Domain, "reload", pyval.NewDict(), core.CallOptions{Blocking: true})
			return err
		},
	})
	if err := s.processConfig(ctx, s.validator().validateConfig(o.Config)); err != nil {
		return nil, err
	}
	if err := s.bp.Populate(); err != nil {
		h.Log.Warn("Failed to populate default blueprints", "domain", Domain, "error", err)
	}
	s.registerServices()
	if o.WS != nil {
		o.WS.Register(&wsapi.Command{Type: "script/config", Admin: true,
			Fields: []schema.Field{schema.F(schema.Required("entity_id"), schema.Str)},
			Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
				id, _ := m.Data.GetStr("entity_id")
				e, ok := s.comp.Entity(id.(string)).(baseEntity)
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
	return s, nil
}

// Blueprints returns the DomainBlueprints manager for script.
func (s *Scripts) Blueprints() *blueprint.DomainBlueprints { return s.bp }

func (s *Scripts) withBlueprint(path string) []string {
	var out []string
	for _, e := range s.comp.Entities() {
		if b, ok := e.(baseEntity); ok && b.referencedBlueprint() == path {
			out = append(out, b.EntityBase().EntityID())
		}
	}
	return out
}

func (s *Scripts) validator() *validator { return &validator{e: s.engine, bp: s.bp, log: s.log} }

// Check is async_validate_config for check_config: returns the validated
// scripts dict keyed by object id and logs invalid items to log.
func Check(e *script.Engine, c *config.Config, log *slog.Logger) *pyval.Dict {
	var bp *blueprint.DomainBlueprints
	if c != nil && c.Dir != "" {
		bp = blueprint.NewDomainBlueprints(blueprint.DomainBlueprintsOptions{
			ConfigDir: c.Dir,
			Domain:    Domain,
			Logger:    log,
			Schema:    blueprint.BlueprintSchema,
		})
	}
	items := (&validator{e: e, bp: bp, log: log}).validateConfig(c)
	out := pyval.NewDict()
	for _, ic := range items {
		_ = out.Set(ic.key, ic.conf)
	}
	return out
}

// processConfig is async_process_config: scripts whose key and raw
// config are unchanged keep running; the others are removed and made
// again.
func (s *Scripts) processConfig(ctx context.Context, configs []*itemConfig) error {
	var existing []baseEntity
	for _, e := range s.comp.Entities() {
		if b, ok := e.(baseEntity); ok {
			existing = append(existing, b)
		}
	}
	scriptMatched := make([]bool, len(existing))
	configMatched := make([]bool, len(configs))
	for i, e := range existing {
		for j, ic := range configs {
			if configMatched[j] {
				continue
			}
			if e.key() == ic.key && rawEqual(e.rawConfig(), ic.raw) {
				scriptMatched[i], configMatched[j] = true, true
				break
			}
		}
	}
	for i, e := range existing {
		if !scriptMatched[i] {
			s.comp.RemoveEntity(ctx, e.EntityBase().EntityID())
		}
	}
	var add []entity.Entity
	for j, ic := range configs {
		if configMatched[j] {
			continue
		}
		if ic.status != statusOK {
			add = append(add, s.newUnavailable(ic))
			continue
		}
		add = append(add, s.newEntity(ic))
	}
	return s.comp.AddEntities(ctx, add, false)
}

func rawEqual(a, b *pyval.Dict) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return pyval.Equal(a, b)
}

// reload is _reload_service.
func (s *Scripts) reload(ctx context.Context) error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()
	if s.bp != nil {
		s.bp.ResetCache()
	}
	c, err := s.load()
	if err != nil {
		return config.LoadError(err)
	}
	return s.processConfig(ctx, s.validator().validateConfig(c))
}

// targeted is async_extract_from_service: the script entities a call
// targets.
func (s *Scripts) targeted(call *core.ServiceCall) []*Entity {
	var out []*Entity
	for _, e := range s.comp.ExtractFromService(call, true) {
		if se, ok := e.(*Entity); ok {
			out = append(out, se)
		}
	}
	return out
}

func (s *Scripts) registerServices() {
	h := s.m.Hass()
	reg := func(name string, sch core.ServiceSchema, fn func(context.Context, *core.ServiceCall) error) {
		h.Services.Register(Domain, name, &core.Service{Schema: sch,
			Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) { return nil, fn(ctx, call) }})
	}
	empty := schema.NewDict(schema.PreventExtra)
	reg("reload", func(d *pyval.Dict) (*pyval.Dict, error) {
		if d == nil {
			d = pyval.NewDict()
		}
		v, err := empty.Validate(d)
		if err != nil {
			return nil, err
		}
		return v.(*pyval.Dict), nil
	}, func(ctx context.Context, _ *core.ServiceCall) error { return s.reload(ctx) })
	// SCRIPT_TURN_ONOFF_SCHEMA
	onOff := entity.ServiceSchema([]schema.Field{
		schema.F(schema.Optional("variables"), schema.KeyedBy(schema.Str, acv.MatchAll)),
	}, schema.PreventExtra)
	reg("turn_on", onOff, func(ctx context.Context, call *core.ServiceCall) error {
		variables, _ := call.Data.GetStr("variables")
		vd, _ := variables.(*pyval.Dict)
		for _, e := range s.targeted(call) {
			e.turnOn(ctx, vd, call.Context)
		}
		return nil
	})
	reg("turn_off", onOff, func(ctx context.Context, call *core.ServiceCall) error {
		entities := s.targeted(call)
		for _, e := range entities {
			e.SetContext(call.Context)
		}
		var done []*core.Future
		for _, e := range entities {
			f := core.NewFuture()
			done = append(done, f)
			h.GoEager(ctx, func(ctx context.Context) {
				defer f.Set()
				e.script.Stop(ctx)
			})
		}
		for _, f := range done {
			h.Wait(ctx, f)
		}
		return nil
	})
	reg("toggle", onOff, func(ctx context.Context, call *core.ServiceCall) error {
		for _, e := range s.targeted(call) {
			if e.script.IsRunning() {
				e.script.Stop(ctx)
				continue
			}
			e.turnOn(ctx, nil, call.Context)
		}
		return nil
	})
}
