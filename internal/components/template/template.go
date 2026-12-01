// Package templatecomp is the template integration
// (homeassistant/components/template): state-based and trigger-based
// template sensors, binary sensors, switches, buttons, covers, lights,
// numbers and selects whose state and attributes are templates.
//
// Template helpers (config entries, their flows and
// template/start_preview) are in helpers.go.
//
// shortcut: no platforms beyond sensor, binary_sensor, switch, button,
// cover, light, number and select; invalid sections are logged without
// the persistent "Invalid config" notification and invalid trigger/action
// format sections log without creating repair issues.
package templatecomp

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/automation/condition"
	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/automation/trigger"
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
	"github.com/gonzalop/hago/internal/wsapi"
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
	m            *entity.Manager
	env          *template.Env
	bp           *blueprint.DomainBlueprints
	load         func() (*config.Config, error)
	schemas      *schemas
	log          *slog.Logger
	mu           sync.Mutex
	coordinators []*coordinator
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
	eng := script.Shared(h)
	sections := validateConfig(t.schemas, t.bp, eng.Trig, eng.Cond, o.Config,
		func(msg string) { t.log.Warn(msg) }, func(msg string) { t.log.Error(msg) })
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
	cvv := acv.New(env)
	cond := &condition.Env{}
	trig := &trigger.Env{Cond: cond, CV: func() *acv.V { return cvv }}
	resolved := validateConfig(newSchemas(env), bp, trig, cond, cfg, nil, func(msg string) { msgs = append(msgs, msg) })
	sections := make([]*pyval.Dict, len(resolved))
	for i, r := range resolved {
		s := r.conf
		sections[i] = s
		for _, p := range Platforms {
			if _, ok := s.GetStr(p); ok && !supported[p] {
				msgs = append(msgs, msgPlatform(p))
			}
		}
	}
	return sections, msgs
}

func msgPlatform(p string) string { return "hago does not support template " + p + " entities yet" }

// validateConfig is async_validate_config: the valid sections of every
// template key; invalid ones go to logErr and are dropped.
func validateConfig(schemas *schemas, bp *blueprint.DomainBlueprints, trig *trigger.Env, cond *condition.Env, cfg *config.Config, logWarn, logErr func(string)) []resolvedSection {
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
			if logWarn != nil {
				validateTriggerFormat(res.conf, logWarn)
			}
			if trig != nil {
				if trigs, ok := res.conf.GetStr("triggers"); ok && trigs != nil {
					vt, err := trig.ValidateList(trigs.(*pyval.List))
					if err != nil {
						if iv, ok := errors.AsType[*schema.Invalid](err); ok {
							err = schema.Prepend(iv, "triggers")
						}
						logErr(cfg.SchemaErrorAt(err, bases[j], Domain, ""))
						continue
					}
					_ = res.conf.Set("triggers", vt)
				}
			}
			if cond != nil {
				if conds, ok := res.conf.GetStr("conditions"); ok && conds != nil {
					vc, err := cond.ValidateList(conds.(*pyval.List))
					if err != nil {
						if iv, ok := errors.AsType[*schema.Invalid](err); ok {
							err = schema.Prepend(iv, "conditions")
						}
						logErr(cfg.SchemaErrorAt(err, bases[j], Domain, ""))
						continue
					}
					_ = res.conf.Set("conditions", vc)
				}
			}
			out = append(out, res)
		}
	}
	return out
}

func validateTriggerFormat(s *pyval.Dict, logWarn func(string)) {
	_, hasTrig := s.GetStr("triggers")
	if hasTrig {
		hasPlat := false
		for _, p := range Platforms {
			if _, ok := s.GetStr(p); ok {
				hasPlat = true
				break
			}
		}
		if !hasPlat {
			logWarn("Invalid template configuration found, trigger option is missing matching domain")
		}
		return
	}
	if _, hasAct := s.GetStr("actions"); hasAct {
		logWarn("Invalid template configuration found, action option requires a trigger")
	}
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
			d, bpPath, err = resolveBlueprintSection(bp, d)
			if err != nil {
				return resolvedSection{}, err
			}
			v = d
		} else if sectionVars, ok := d.GetStr("variables"); ok && !d.HasStr("triggers") {
			d.Delete("variables")
			mergePlatformVariables(d, Platforms, sectionVars)
		}
	}
	out, err := schemas.section(v)
	if err != nil {
		return resolvedSection{}, err
	}
	return resolvedSection{conf: out.(*pyval.Dict), blueprintPath: bpPath}, nil
}

func resolveBlueprintSection(bp *blueprint.DomainBlueprints, d *pyval.Dict) (*pyval.Dict, string, error) {
	bpInputs, err := bp.InputsFromConfig(d)
	if err != nil {
		return nil, "", err
	}
	var bpPath string
	if ubd, ok := bpInputs.ConfigWithInputs.DictOK(blueprint.ConfUseBlueprint); ok {
		bpPath = ubd.Str("path")
	}
	sub, err := bpInputs.Substitute()
	if err != nil {
		return nil, "", err
	}
	var foundPlatforms []string
	for _, p := range Platforms {
		if sub.HasStr(p) {
			foundPlatforms = append(foundPlatforms, p)
		}
	}
	if len(foundPlatforms) > 1 {
		return nil, "", schema.Errorf("more than one platform defined per blueprint")
	}
	if len(foundPlatforms) != 1 {
		return sub, bpPath, nil
	}
	platform := foundPlatforms[0]
	if err := applyBlueprintProps(sub, platform); err != nil {
		return nil, "", err
	}
	if sectionVars, ok := sub.GetStr("variables"); ok && !sub.HasStr("triggers") {
		sub.Delete("variables")
		mergePlatformVariables(sub, []string{platform}, sectionVars)
	}
	return sub, bpPath, nil
}

func applyBlueprintProps(d *pyval.Dict, platform string) error {
	for _, prop := range []string{"name", "unique_id"} {
		propVal, ok := d.GetStr(prop)
		if !ok {
			continue
		}
		d.Delete(prop)
		switch x := d.Value(platform).(type) {
		case *pyval.Dict:
			_ = x.Set(prop, propVal)
		case *pyval.List:
			if len(x.Items) > 1 {
				return schema.Errorf("more than one " + platform + " entity defined in blueprint")
			}
			if len(x.Items) == 1 {
				if ec, ok := x.Items[0].(*pyval.Dict); ok {
					_ = ec.Set(prop, propVal)
				}
			}
		}
	}
	return nil
}

func mergePlatformVariables(d *pyval.Dict, platforms []string, sectionVars any) {
	for _, p := range platforms {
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

var platformScriptOptions = map[string][]string{
	button.Domain:     {"press"},
	cover.Domain:      coverScripts,
	light.Domain:      lightScripts,
	number.Domain:     {"set_value"},
	selectcomp.Domain: {"select_option"},
	switchcomp.Domain: {"turn_on", "turn_off"},
}

func configBreadcrumbs(conf *pyval.Dict) string {
	if v, ok := conf.GetStr("default_entity_id"); ok && v != nil {
		s := pyval.Str(v)
		if _, obj, ok := strings.Cut(s, "."); ok {
			return obj
		}
		return s
	}
	if v, ok := conf.GetStr("unique_id"); ok && v != nil {
		return "unique_id: " + pyval.Str(v)
	}
	if v, ok := conf.GetStr("name"); ok {
		if t, ok := v.(*Template); ok {
			return t.Src
		}
	}
	return "Template Entity"
}

func humanizeErr(err error, data any) string {
	if iv, ok := errors.AsType[*schema.Invalid](err); ok {
		return wsapi.Humanize(data, iv)
	}
	return err.Error()
}

func validateActionsAndConditions(h *core.Hass, typ string, conf *pyval.Dict) bool {
	eng := script.Shared(h)
	var breadcrumb string
	if conds, ok := conf.GetStr("conditions"); ok && conds != nil {
		vc, err := eng.Cond.ValidateList(conds.(*pyval.List))
		if err != nil {
			breadcrumb = configBreadcrumbs(conf)
			h.Log.Error(fmt.Sprintf("The condition for %s failed to setup: %s", breadcrumb, humanizeErr(err, conds)))
			return false
		}
		_ = conf.Set("conditions", vc)
	}
	for _, opt := range platformScriptOptions[typ] {
		act, ok := conf.GetStr(opt)
		if !ok || act == nil {
			continue
		}
		va, err := eng.ValidateActions(act.(*pyval.List))
		if err != nil {
			if breadcrumb == "" {
				breadcrumb = configBreadcrumbs(conf)
			}
			h.Log.Error(fmt.Sprintf("The '%s' actions for %s failed to setup: %s", opt, breadcrumb, humanizeErr(err, act)))
			return false
		}
		_ = conf.Set(opt, va)
	}
	return true
}

func (t *Integration) shutdownCoordinators(ctx context.Context) {
	for _, coord := range t.coordinators {
		coord.shutdown(ctx)
	}
	t.coordinators = nil
}

// processConfig is process_config.
func (t *Integration) processConfig(ctx context.Context, sections []resolvedSection) error {
	t.shutdownCoordinators(ctx)
	h := t.m.Hass()
	eng := script.Shared(h)
	for _, res := range sections {
		s := res.conf
		var coord *coordinator
		if _, ok := s.GetStr("triggers"); ok {
			if actions, ok := s.GetStr("actions"); ok && actions != nil {
				va, err := eng.ValidateActions(actions.(*pyval.List))
				if err != nil {
					breadcrumb := "template section"
					if uid, ok := s.GetStr("unique_id"); ok && uid != nil {
						breadcrumb = "template section with unique_id: " + pyval.Str(uid)
					}
					t.log.Error(fmt.Sprintf("The 'actions' for %s failed to setup: %s", breadcrumb, humanizeErr(err, actions)))
					continue
				}
				_ = s.Set("actions", va)
			}
			coord = newCoordinator(h, t.env, s, res.blueprintPath, t.log)
			t.coordinators = append(t.coordinators, coord)
			coord.setup()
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
				if !validateActionsAndConditions(h, p, conf) {
					continue
				}
				uid := uniqueID(conf, prefix)
				e := newEntity(t.env, h, p, conf, uid, coord)
				if res.blueprintPath != "" {
					if wb, ok := e.(withBlueprint); ok {
						wb.setBlueprintPath(res.blueprintPath)
					}
				}
				ents = append(ents, e)
			}
			if len(ents) > 0 {
				if err := t.platform(p).AddEntities(ctx, ents, false, nil); err != nil {
					return err
				}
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
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.bp != nil {
		t.bp.ResetCache()
	}
	cfg, err := t.load()
	if err != nil {
		return &reloadFailed{err}
	}
	eng := script.Shared(t.m.Hass())
	sections := validateConfig(t.schemas, t.bp, eng.Trig, eng.Cond, cfg,
		func(msg string) { t.log.Warn(msg) }, func(msg string) { t.log.Error(msg) })
	t.shutdownCoordinators(ctx)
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
