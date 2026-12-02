// Package checkconfig is helpers/check_config.py: validating
// configuration.yaml without setting anything up.
package checkconfig

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	automationcomp "github.com/gonzalop/hago/internal/components/automation"
	awscomp "github.com/gonzalop/hago/internal/components/aws"
	"github.com/gonzalop/hago/internal/components/commandline"
	"github.com/gonzalop/hago/internal/components/counter"
	"github.com/gonzalop/hago/internal/components/deviceautomation"
	"github.com/gonzalop/hago/internal/components/generichygrostat"
	"github.com/gonzalop/hago/internal/components/group"
	"github.com/gonzalop/hago/internal/components/inputboolean"
	"github.com/gonzalop/hago/internal/components/inputbutton"
	"github.com/gonzalop/hago/internal/components/inputdatetime"
	"github.com/gonzalop/hago/internal/components/inputnumber"
	"github.com/gonzalop/hago/internal/components/inputselect"
	"github.com/gonzalop/hago/internal/components/inputtext"
	"github.com/gonzalop/hago/internal/components/logbook"
	"github.com/gonzalop/hago/internal/components/logger"
	"github.com/gonzalop/hago/internal/components/lovelace"
	"github.com/gonzalop/hago/internal/components/mqtt"
	"github.com/gonzalop/hago/internal/components/person"
	"github.com/gonzalop/hago/internal/components/platforms"
	"github.com/gonzalop/hago/internal/components/prometheus"
	"github.com/gonzalop/hago/internal/components/rest"
	"github.com/gonzalop/hago/internal/components/restcommand"
	"github.com/gonzalop/hago/internal/components/schedule"
	scriptcomp "github.com/gonzalop/hago/internal/components/script"
	"github.com/gonzalop/hago/internal/components/shellcommand"
	"github.com/gonzalop/hago/internal/components/sidecar"
	"github.com/gonzalop/hago/internal/components/systemlog"
	templatecomp "github.com/gonzalop/hago/internal/components/template"
	"github.com/gonzalop/hago/internal/components/timer"
	"github.com/gonzalop/hago/internal/components/utilitymeter"
	"github.com/gonzalop/hago/internal/components/zone"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/frontend"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Item is CheckConfigError. Domain is "" and Config nil when there are
// none.
type Item struct {
	Message string
	Domain  string
	Config  any
}

// Result is HomeAssistantConfig.
type Result struct {
	Errors, Warnings []Item
	// Components are the validated sections by domain.
	Components *pyval.Dict
	// Config is the loaded configuration.yaml (nil if it did not load),
	// for the source of each value.
	Config *config.Config
}

// ErrorStr is error_str.
func (r *Result) ErrorStr() string { return joinMessages(r.Errors) }

// WarningStr is warning_str.
func (r *Result) WarningStr() string { return joinMessages(r.Warnings) }

func joinMessages(items []Item) string {
	msgs := make([]string, len(items))
	for i, it := range items {
		msgs[i] = it.Message
	}
	return strings.Join(msgs, "\n")
}

// The domains of the items without one in Grouped.
const (
	GeneralErrors   = "General Errors"
	GeneralWarnings = "General Warnings"
)

// Grouped is the script's res["except"] and res["warn"]: the messages and
// attached configs by domain.
func (r *Result) Grouped() (errs, warns *pyval.Dict) {
	return byDomain(r.Errors, GeneralErrors), byDomain(r.Warnings, GeneralWarnings)
}

func byDomain(items []Item, general string) *pyval.Dict {
	out := pyval.NewDict()
	for _, it := range items {
		dom := it.Domain
		if dom == "" {
			dom = general
		}
		v, ok := out.GetStr(dom)
		if !ok {
			v = pyval.NewList()
			_ = out.Set(dom, v)
		}
		l := v.(*pyval.List)
		l.Items = append(l.Items, it.Message)
		if pyval.Truthy(it.Config) {
			l.Items = append(l.Items, it.Config)
		}
	}
	return out
}

func (r *Result) addError(msg, domain string, conf any) *Result {
	r.Errors = append(r.Errors, Item{msg, domain, conf})
	return r
}

func (r *Result) addWarning(msg, domain string, conf any) {
	r.Warnings = append(r.Warnings, Item{msg, domain, conf})
}

// checkers are the CONFIG_SCHEMA checks of the integrations hago
// validates.
var checkers = map[string]func(*config.Config, *slog.Logger) (any, error){
	group.Domain: noLog(group.Check), person.Domain: noLog(person.Check), zone.Domain: noLog(zone.Check),
	counter.Domain: counter.Check, inputboolean.Domain: inputboolean.Check, inputbutton.Domain: inputbutton.Check,
	inputdatetime.Domain: inputdatetime.Check, inputnumber.Domain: inputnumber.Check, inputselect.Domain: inputselect.Check,
	inputtext.Domain: inputtext.Check, schedule.Domain: schedule.Check, timer.Domain: timer.Check,
	logger.Domain:  func(c *config.Config, _ *slog.Logger) (any, error) { return logger.ConfigSchema(c.Data) },
	logbook.Domain: func(c *config.Config, _ *slog.Logger) (any, error) { return logbook.ConfigSchema(c.Data) },
	// cv.deprecated logs a WARNING, which check_config leaves out.
	recorder.Domain: func(c *config.Config, _ *slog.Logger) (any, error) {
		return recorder.ConfigSchema(func(string) {}, c.Near)(c.Data)
	},
	mqtt.Domain:         noLog(mqtt.Check),
	awscomp.Domain:      noLog(awscomp.Check),
	prometheus.Domain:   noLog(prometheus.Check),
	shellcommand.Domain: noLog(shellcommand.Check),
	utilitymeter.Domain: func(c *config.Config, _ *slog.Logger) (any, error) {
		raw, _ := c.Data.GetStr(utilitymeter.Domain)
		return utilitymeter.Check(raw)
	},
	generichygrostat.Domain: func(c *config.Config, _ *slog.Logger) (any, error) {
		raw, _ := c.Data.GetStr(generichygrostat.Domain)
		return generichygrostat.Check(raw)
	},
	sidecar.Domain: func(c *config.Config, _ *slog.Logger) (any, error) { return sidecar.ConfigSchema(c.Data) },
}

func noLog(f func(*config.Config) (any, error)) func(*config.Config, *slog.Logger) (any, error) {
	return func(c *config.Config, _ *slog.Logger) (any, error) { return f(c) }
}

// emptySchema are the integrations hago sets up whose CONFIG_SCHEMA is
// cv.empty_config_schema: they take no options.
var emptySchema = map[string]bool{
	"api": true, "auth": true, "backup": true, "blueprint": true, "brands": true, "config": true, "default_config": true,
	"device_automation": true, "hardware": true, "map_tiles": true, "mobile_app": true, "network": true, "onboarding": true,
	"persistent_notification": true, "repairs": true, "search": true, "ssdp": true, "sun": true, "system_health": true, "tag": true,
	"trace": true, "webhook": true, "websocket_api": true, "zeroconf": true,
}

// frontendSchemas are the CONFIG_SCHEMAs of the frontend and of its
// dependencies hago validates (lovelace, http, system_log): with frontend or default_config
// in the config, their errors are errors, not warnings. logErr gets what
// they log.
var frontendSchemas = map[string]func(c *config.Config, logErr func(string)) schema.Validator{
	frontend.Domain: func(_ *config.Config, logErr func(string)) schema.Validator { return frontend.ConfigSchema(logErr) },
	lovelace.Domain: func(c *config.Config, logErr func(string)) schema.Validator {
		return lovelace.ConfigSchema(logErr, c.Near)
	},
	// The base_url warning is a WARNING log line, which check_config leaves out.
	httpapi.Domain: func(c *config.Config, _ func(string)) schema.Validator {
		return httpapi.ConfigSchema(func(string) {}, c.Near)
	},
	systemlog.Domain: func(*config.Config, func(string)) schema.Validator { return systemlog.ConfigSchema },
}

// Check is async_check_ha_config_file for the config dir. log gets what
// HA logs while loading.
//
// shortcut: of the integrations HA knows, hago validates group, person,
// template, automation, script, scene, zone, frontend, lovelace, http,
// logger, logbook, recorder, system_log, the helpers (input_*, counter, timer, schedule),
// the platform entries of the entity domains hago has (against
// PLATFORM_SCHEMA_BASE only, see platforms.Check) and the ones without
// options; every other section is reported as not supported (hago
// ignores it). Domains are checked in config order (HA uses a set).
func Check(dir string, log *slog.Logger) *Result {
	r := &Result{Components: pyval.NewDict()}
	path := filepath.Join(dir, config.YAMLFile)
	if st, err := os.Stat(path); err != nil || !st.Mode().IsRegular() {
		return r.addError("File configuration.yaml not found.", "", nil)
	}
	c, err := config.LoadFile(dir, log)
	if err != nil {
		return r.addError("Error loading "+path+": "+err.Error(), "", nil)
	}
	r.Config = c

	if !r.checkCore(c, log) {
		return r
	}
	var domains []string
	for i := range c.Data.Len() {
		k, _ := c.Data.At(i)
		d, err := config.DomainKey(k)
		if err != nil {
			// HA's check raises here; the script reports it as a
			// general error.
			r.Components = pyval.NewDict()
			r.Warnings = nil
			r.Errors = []Item{{Message: err.Error()}}
			return r
		}
		if d != "homeassistant" && !slices.Contains(domains, d) {
			domains = append(domains, d)
		}
	}
	env := template.NewHAEnv()
	var eng *script.Engine
	getEngine := func() *script.Engine {
		if eng == nil {
			eng = newCheckEngine(dir, env, log)
		}
		return eng
	}
	frontendDeps := slices.Contains(domains, frontend.Domain) || slices.Contains(domains, "default_config")
	for _, d := range domains {
		switch {
		case !metadata.Integration(d):
			r.addWarning("Integration error: "+d+" - Integration '"+d+"' not found.", "", nil)
		case checkers[d] != nil:
			v, err := checkers[d](c, log)
			if err != nil {
				r.addWarning(c.SchemaError(err, d, ""), d, c.Domain(d))
				continue
			}
			if v != nil {
				_ = r.Components.Set(d, v)
			}
		case frontendSchemas[d] != nil:
			v, err := frontendSchemas[d](c, func(m string) { r.addWarning(m, d, nil) })(c.Data)
			switch {
			case err != nil && frontendDeps:
				r.addError(c.SchemaError(err, d, ""), d, c.Domain(d))
			case err != nil:
				r.addWarning(c.SchemaError(err, d, ""), d, c.Domain(d))
			default:
				_ = r.Components.Set(d, v)
			}
		case d == templatecomp.Domain:
			sections, msgs := templatecomp.Check(env, c)
			for _, m := range msgs {
				r.addWarning(m, d, nil)
			}
			l := pyval.NewList()
			for _, s := range sections {
				l.Items = append(l.Items, s)
			}
			_ = r.Components.Set(d, l)
		case d == rest.Domain:
			v, err := rest.Check(env, c)
			if err != nil {
				r.addWarning(c.SchemaError(err, d, ""), d, c.Domain(d))
				continue
			}
			if v != nil {
				_ = r.Components.Set(d, v)
			}
		case d == restcommand.Domain:
			v, err := restcommand.Check(env, c)
			if err != nil {
				r.addWarning(c.SchemaError(err, d, ""), d, c.Domain(d))
				continue
			}
			if v != nil {
				_ = r.Components.Set(d, v)
			}
		case d == commandline.Domain:
			v, err := commandline.Check(env, c)
			if err != nil {
				r.addWarning(c.SchemaError(err, d, ""), d, c.Domain(d))
				continue
			}
			if v != nil {
				_ = r.Components.Set(d, v)
			}
		case d == automationcomp.Domain:
			dlog := errCaptureLogger(log, func(m string) { r.addWarning(m, d, nil) })
			_ = r.Components.Set(d, automationcomp.Check(getEngine(), c, dlog))
		case d == scriptcomp.Domain:
			dlog := errCaptureLogger(log, func(m string) { r.addWarning(m, d, nil) })
			_ = r.Components.Set(d, scriptcomp.Check(getEngine(), c, dlog))
		case platforms.Domains[d] != nil:
			l := pyval.NewList()
			for _, e := range platforms.Check(c, d) {
				switch e.Kind {
				case platforms.Invalid:
					r.addWarning(c.SchemaErrorAt(e.Err, e.Item.Path, d, ""), d, e.Item.Config)
					continue
				case platforms.NotFound:
					r.addWarning(platformError(d, e.Platform, platforms.NotFoundMsg(e.Platform)), "", nil)
					continue
				case platforms.NoModule:
					r.addWarning(platformError(d, e.Platform, platforms.NoModuleMsg(e.Platform, d)), "", nil)
					continue
				case platforms.Unsupported:
					r.addWarning(platforms.UnsupportedMsg(e.Platform, d), "", nil)
				}
				l.Items = append(l.Items, e.Config)
			}
			_ = r.Components.Set(d, l)
		case emptySchema[d]:
			if v := c.Domain(d); pyval.Truthy(v) {
				r.addWarning(fmt.Sprintf("The %s integration does not support any configuration parameters, got %s. "+
					"Please remove the configuration parameters from your configuration.", d, describeKeys(v)), d, nil)
			}
			_ = r.Components.Set(d, c.Domain(d))
		default:
			r.addWarning("Integration error: "+d+" - hago does not support this integration yet; its configuration is ignored", "", nil)
		}
	}
	return r
}

func platformError(domain, p, msg string) string {
	return "Platform error '" + domain + "' from integration '" + p + "' - " + msg
}

// checkCore validates the homeassistant section (CORE_CONFIG_SCHEMA) and
// merges the packages. It is false when the check cannot go on.
func (r *Result) checkCore(c *config.Config, log *slog.Logger) bool {
	const domain = "homeassistant"
	raw, ok := c.Data.GetStr(domain)
	if !ok {
		raw = pyval.NewDict()
	}
	if _, ok := raw.(*pyval.Dict); !ok {
		// HA formats it against the section itself, which has no source.
		r.addError("Invalid config for 'homeassistant': expected a mapping '', got "+pyval.Repr(raw), domain, raw)
		return true
	}
	core, err := coreconfig.ValidateYAML(raw, log)
	if err != nil {
		r.addError(c.SchemaErrorAt(err, []any{domain}, domain, ""), domain, raw)
		return true
	}
	_ = r.Components.Set(domain, core)
	packages, _ := core.GetStr("packages")
	core.Delete("packages")
	pkgs := packages.(*pyval.Dict)
	packErr := func(name, comp any, msg string) {
		d := domain + ".packages." + pyval.Str(name)
		if comp != nil {
			d += "." + pyval.Str(comp)
		}
		conf, _ := pkgs.Get(name)
		r.addWarning("Setup of package '"+pyval.Str(name)+"' failed: "+msg, d, conf)
	}
	if err := c.MergePackagesConfig(pkgs, packErr); err != nil {
		r.Errors = []Item{{Message: err.Error()}}
		return false
	}
	return true
}

// describeKeys is _describe_config_keys: the key names, never the values.
func describeKeys(v any) string {
	items := []any{v}
	if l, ok := v.(*pyval.List); ok {
		items = l.Items
	}
	var keys []string
	for _, it := range items {
		if d, ok := it.(*pyval.Dict); ok {
			for i := range d.Len() {
				k, _ := d.At(i)
				if s := pyval.Str(k); !slices.Contains(keys, s) {
					keys = append(keys, s)
				}
			}
		}
	}
	if len(keys) == 0 {
		return "a value of type " + pyval.TypeName(v)
	}
	slices.Sort(keys)
	return strings.Join(keys, ", ")
}

func newCheckEngine(dir string, env *template.Env, log *slog.Logger) *script.Engine {
	discard := slog.New(slog.DiscardHandler)
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	entries := configentries.New(h, configentries.Options{Log: discard})
	_ = entries.Load()
	reg := registry.New(h, registry.Options{ReadOnly: true, ConfigEntries: entries})
	_ = reg.Load()
	eng := script.NewEngine(h, acv.New(env), reg.Entities)
	eng.SetConfig(coreconfig.New(h, coreconfig.Options{}))
	daEnv := &deviceautomation.Env{
		Hass:          h,
		Registries:    func() *registry.Registries { return reg },
		ConfigEntries: entries,
		Cond:          eng.Cond,
		Trig:          eng.Trig,
		CV:            func() *acv.V { return eng.CV },
	}
	deviceautomation.Setup(daEnv, nil)
	eng.Validators.Device = daEnv.ValidateAction
	return eng
}

func errCaptureLogger(next *slog.Logger, onErr func(string)) *slog.Logger {
	return slog.New(&errCaptureHandler{next: next.Handler(), onErr: onErr})
}

type errCaptureHandler struct {
	next  slog.Handler
	onErr func(string)
}

func (h *errCaptureHandler) Enabled(ctx context.Context, lv slog.Level) bool {
	return lv >= slog.LevelError || h.next.Enabled(ctx, lv)
}

func (h *errCaptureHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelError && h.onErr != nil {
		h.onErr(r.Message)
	}
	if h.next.Enabled(ctx, r.Level) {
		return h.next.Handle(ctx, r)
	}
	return nil
}

func (h *errCaptureHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &errCaptureHandler{next: h.next.WithAttrs(attrs), onErr: h.onErr}
}

func (h *errCaptureHandler) WithGroup(name string) slog.Handler {
	return &errCaptureHandler{next: h.next.WithGroup(name), onErr: h.onErr}
}
