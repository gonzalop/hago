// Package templatecomp is the template integration
// (homeassistant/components/template): state-based template
// sensors, binary sensors, switches, buttons, covers, lights, numbers and selects whose
// state and attributes are templates re-rendered when the entities they
// read change.
//
// Template helpers (config entries, their flows and
// template/start_preview) are in helpers.go.
//
// shortcut: no trigger-based sections, actions or conditions (they need
// the automation engine, stage 5); no platforms beyond sensor,
// binary_sensor, switch, button, cover, light, number and select;
// invalid sections are logged without the persistent "Invalid config"
// notification.
package templatecomp

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/blueprint"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/number"
	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Domain is the template domain.
const Domain = "template"

// componentSetup sets up the entity domains of the supported platforms.
var componentSetup = map[string]func(*entity.Manager) *entity.Component{
	binarysensor.Domain: binarysensor.Setup,
	button.Domain:       button.Setup,
	cover.Domain:        cover.Setup,
	light.Domain:        light.Setup,
	number.Domain:       number.Setup,
	selectcomp.Domain:   selectcomp.Setup,
	sensor.Domain:       sensor.Setup,
	switchcomp.Domain:   switchcomp.Setup,
}

// Integration is the set-up template integration.
type Integration struct {
	m       *entity.Manager
	env     *template.Env
	bp      *blueprint.DomainBlueprints
	load    func() (*config.Config, error)
	schemas *schemas
	log     *slog.Logger
	// Components are the components set up so far (the entity domains
	// and their template platforms), for hass.config.components.
	Components []string
}

var templateBlueprintSchema = schema.All(backwardCompat, blueprint.BlueprintSchema)

type resolvedSection struct {
	conf          *pyval.Dict
	blueprintPath string
}

// HasConfig reports whether cfg has a template section, which is when HA
// sets the integration up.
func HasConfig(cfg *config.Config) bool {
	for i := range cfg.Data.Len() {
		k, _ := cfg.Data.At(i)
		if s, ok := k.(string); ok && config.DomainOf(s) == Domain {
			return true
		}
	}
	return false
}

// Options configure Setup.
type Options struct {
	Entities  *entity.Manager
	Auth      *auth.Manager // nil registers reload for every user
	Templates *template.Env
	Config    *config.Config
	// Load reads configuration.yaml again, for reload.
	Load func() (*config.Config, error)
}

// Setup is async_setup.
func Setup(ctx context.Context, o Options) (*Integration, error) {
	h := o.Entities.Hass()
	t := &Integration{m: o.Entities, env: o.Templates, load: o.Load, schemas: newSchemas(o.Templates), log: h.Log}
	t.bp = blueprint.NewDomainBlueprints(blueprint.DomainBlueprintsOptions{
		Hass:     h,
		Domain:   Domain,
		Logger:   h.Log,
		Schema:   templateBlueprintSchema,
		Register: true,
		InUse: func(path string) bool {
			return len(t.withBlueprint(path)) > 0
		},
		ReloadConsumers: func(ctx context.Context, _ string) error {
			_, err := h.Services.Call(ctx, Domain, "reload", pyval.NewDict(), core.CallOptions{Blocking: true})
			return err
		},
	})
	sections := validateConfig(t.schemas, t.bp, o.Config, func(msg string) { t.log.Error(msg) })
	if err := t.processConfig(ctx, sections); err != nil {
		return nil, err
	}
	if err := t.bp.Populate(); err != nil {
		h.Log.Warn("Failed to populate default blueprints", "domain", Domain, "error", err)
	}
	t.registerServices(o.Auth)
	return t, nil
}

// Blueprints returns the DomainBlueprints manager for template.
func (t *Integration) Blueprints() *blueprint.DomainBlueprints { return t.bp }

func (t *Integration) withBlueprint(path string) []string {
	var out []string
	for _, p := range t.m.Platforms(Domain) {
		for _, e := range p.Entities() {
			if wb, ok := e.(withBlueprint); ok && wb.referencedBlueprint() == path {
				out = append(out, e.EntityBase().EntityID())
			}
		}
	}
	return out
}

// Check is the template part of check_config: the valid sections, and
// the errors async_validate_config logs followed by what hago skips.
func Check(env *template.Env, cfg *config.Config) ([]*pyval.Dict, []string) {
	var msgs []string
	var bp *blueprint.DomainBlueprints
	if cfg != nil && cfg.Dir != "" {
		bp = blueprint.NewDomainBlueprints(blueprint.DomainBlueprintsOptions{
			ConfigDir: cfg.Dir,
			Domain:    Domain,
			Schema:    templateBlueprintSchema,
		})
	}
	resolved := validateConfig(newSchemas(env), bp, cfg, func(msg string) { msgs = append(msgs, msg) })
	sections := make([]*pyval.Dict, len(resolved))
	for i, r := range resolved {
		s := r.conf
		sections[i] = s
		if _, ok := s.GetStr("triggers"); ok {
			msgs = append(msgs, msgTriggers)
			continue
		}
		for _, p := range Platforms {
			if _, ok := s.GetStr(p); ok && !supported[p] {
				msgs = append(msgs, msgPlatform(p))
			}
		}
	}
	return sections, msgs
}

const msgTriggers = "hago does not support trigger-based template entities yet; skipping a template section"

func msgPlatform(p string) string { return "hago does not support template " + p + " entities yet" }

// validateConfig is async_validate_config: the valid sections of every
// template key; invalid ones go to logErr and are dropped.
func validateConfig(schemas *schemas, bp *blueprint.DomainBlueprints, cfg *config.Config, logErr func(string)) []resolvedSection {
	var out []resolvedSection
	for i := range cfg.Data.Len() {
		k, v := cfg.Data.At(i)
		key, ok := k.(string)
		if !ok || !strings.Contains(key, Domain) {
			continue
		}
		if key != Domain && !(strings.HasPrefix(key, Domain) && len(strings.Fields(key)) > 1) {
			continue
		}
		items := []any{v}
		bases := [][]any{{key}}
		if l, ok := v.(*pyval.List); ok {
			items, bases = l.Items, nil
			for j := range l.Items {
				bases = append(bases, []any{key, int64(j)})
			}
		} else if v == nil {
			items, bases = nil, nil
		}
		for j, item := range items {
			res, err := resolve(schemas, bp, item)
			if err != nil {
				logErr(cfg.SchemaErrorAt(err, bases[j], Domain, ""))
				continue
			}
			out = append(out, res)
		}
	}
	return out
}

// resolve is _async_resolve_template_config. Like HA it changes the raw
// section in place (renamed keys, merged variables).
func resolve(schemas *schemas, bp *blueprint.DomainBlueprints, raw any) (resolvedSection, error) {
	v, err := backwardCompat(raw)
	if err != nil {
		return resolvedSection{}, err
	}
	var bpPath string
	if d, ok := v.(*pyval.Dict); ok {
		if blueprint.IsBlueprintInstanceConfig(d) && bp != nil {
			bpInputs, err := bp.InputsFromConfig(d)
			if err != nil {
				return resolvedSection{}, err
			}
			if ub, ok := bpInputs.ConfigWithInputs.GetStr(blueprint.ConfUseBlueprint); ok {
				if ubd, ok := ub.(*pyval.Dict); ok {
					p, _ := ubd.GetStr("path")
					bpPath, _ = p.(string)
				}
			}
			sub, err := bpInputs.Substitute()
			if err != nil {
				return resolvedSection{}, err
			}
			d = sub
			v = sub

			var foundPlatforms []string
			for _, p := range Platforms {
				if _, ok := d.GetStr(p); ok {
					foundPlatforms = append(foundPlatforms, p)
				}
			}
			if len(foundPlatforms) > 1 {
				return resolvedSection{}, schema.Errorf("more than one platform defined per blueprint")
			}
			if len(foundPlatforms) == 1 {
				platform := foundPlatforms[0]
				for _, prop := range []string{"name", "unique_id"} {
					if propVal, ok := d.GetStr(prop); ok {
						d.Delete(prop)
						pc, _ := d.GetStr(platform)
						switch x := pc.(type) {
						case *pyval.Dict:
							_ = x.Set(prop, propVal)
						case *pyval.List:
							if len(x.Items) > 1 {
								return resolvedSection{}, schema.Errorf("more than one " + platform + " entity defined in blueprint")
							}
							if len(x.Items) == 1 {
								if ec, ok := x.Items[0].(*pyval.Dict); ok {
									_ = ec.Set(prop, propVal)
								}
							}
						}
					}
				}
				if _, hasTriggers := d.GetStr("triggers"); !hasTriggers {
					if sectionVars, ok := d.GetStr("variables"); ok {
						d.Delete("variables")
						pc, _ := d.GetStr(platform)
						entities := []any{pc}
						if l, ok := pc.(*pyval.List); ok {
							entities = l.Items
						}
						for _, e := range entities {
							if ec, ok := e.(*pyval.Dict); ok {
								mergeSectionVariables(ec, sectionVars)
							}
						}
					}
				}
			}
		} else {
			_, hasTriggers := d.GetStr("triggers")
			if sectionVars, ok := d.GetStr("variables"); ok && !hasTriggers {
				d.Delete("variables")
				for _, p := range Platforms {
					pc, ok := d.GetStr(p)
					if !ok {
						continue
					}
					entities := []any{pc}
					if l, ok := pc.(*pyval.List); ok {
						entities = l.Items
					}
					for _, e := range entities {
						if ec, ok := e.(*pyval.Dict); ok {
							mergeSectionVariables(ec, sectionVars)
						}
					}
				}
			}
		}
	}
	out, err := schemas.section(v)
	if err != nil {
		return resolvedSection{}, err
	}
	return resolvedSection{conf: out.(*pyval.Dict), blueprintPath: bpPath}, nil
}

// mergeSectionVariables is _merge_section_variables.
func mergeSectionVariables(conf *pyval.Dict, sectionVars any) {
	vars, _ := conf.GetStr("variables")
	conf.Delete("variables")
	if d, ok := vars.(*pyval.Dict); ok && d.Len() > 0 {
		merged := pyval.NewDict()
		if sd, ok := sectionVars.(*pyval.Dict); ok {
			for i := range sd.Len() {
				k, x := sd.At(i)
				_ = merged.Set(k, x)
			}
		}
		for i := range d.Len() {
			k, x := d.At(i)
			_ = merged.Set(k, x)
		}
		_ = conf.Set("variables", merged)
		return
	}
	_ = conf.Set("variables", sectionVars)
}

// processConfig is process_config.
func (t *Integration) processConfig(ctx context.Context, sections []resolvedSection) error {
	h := t.m.Hass()
	for _, res := range sections {
		s := res.conf
		if _, ok := s.GetStr("triggers"); ok {
			t.log.Error(msgTriggers)
			continue
		}
		prefix, _ := s.GetStr("unique_id")
		for _, p := range Platforms {
			v, ok := s.GetStr(p)
			if !ok {
				continue
			}
			if !supported[p] {
				t.log.Error(msgPlatform(p))
				continue
			}
			l, _ := v.(*pyval.List)
			if l == nil || len(l.Items) == 0 {
				continue
			}
			var ents []entity.Entity
			for _, item := range l.Items {
				conf := item.(*pyval.Dict)
				uid := uniqueID(conf, prefix)
				e := newEntity(t.env, h, p, conf, uid)
				if res.blueprintPath != "" {
					if wb, ok := e.(withBlueprint); ok {
						wb.setBlueprintPath(res.blueprintPath)
					}
				}
				ents = append(ents, e)
			}
			if err := t.platform(p).AddEntities(ctx, ents, false, nil); err != nil {
				return err
			}
		}
	}
	return nil
}

// platform is the template platform of an entity domain, setting the
// domain up first (discovery.async_load_platform).
func (t *Integration) platform(domain string) *entity.Platform {
	c := t.m.Component(domain)
	if c == nil {
		c = componentSetup[domain](t.m)
		t.Components = append(t.Components, domain)
	}
	if full := Domain + "." + domain; !slices.Contains(t.Components, full) {
		t.Components = append(t.Components, full)
	}
	return c.YAMLPlatform(Domain, 0, nil, nil)
}

// reloadFailed is the failed_to_reload_template_entities
// HomeAssistantError.
type reloadFailed struct{ err error }

func (e *reloadFailed) Error() string { return "failed_to_reload_template_entities" }

func (e *reloadFailed) Translation() *core.Translation {
	return &core.Translation{Domain: Domain, Key: "failed_to_reload_template_entities", Placeholders: map[string]string{"error": e.err.Error()}}
}

// reload is _async_reload_config.
func (t *Integration) reload(ctx context.Context, call *core.ServiceCall) error {
	if t.bp != nil {
		t.bp.ResetCache()
	}
	cfg, err := t.load()
	if err != nil {
		return &reloadFailed{err}
	}
	sections := validateConfig(t.schemas, t.bp, cfg, func(msg string) { t.log.Error(msg) })
	for _, p := range t.m.Platforms(Domain) {
		p.Reset(ctx)
	}
	if err := t.processConfig(ctx, sections); err != nil {
		return err
	}
	return t.m.Hass().Bus.Fire("event_"+Domain+"_reloaded", nil, core.OriginLocal, call.Context)
}

// registerServices is async_setup_services: reload is an admin service.
func (t *Integration) registerServices(am *auth.Manager) {
	reload := func(call *core.ServiceCall) error { return t.reload(context.Background(), call) }
	if am != nil {
		am.RegisterAdminService(Domain, "reload", nil, reload)
		return
	}
	t.m.Hass().Services.Register(Domain, "reload", &core.Service{
		Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
			if data == nil {
				data = pyval.NewDict()
			}
			v, err := schema.NewDict(schema.PreventExtra).Validate(data)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) { return nil, reload(call) },
	})
}
