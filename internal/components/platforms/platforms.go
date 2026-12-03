// Package platforms is the entity platform sections of configuration.yaml
// (sensor:, light:, ... with "- platform: <integration>" entries): their
// validation (the platform part of async_process_component_config and
// check_config) and their setup (EntityComponent.async_setup).
//
// shortcut: of the YAML platforms, only the integrations hago implements
// (scene's homeassistant, rest, statistics, switch's light, group, integration,
// derivative, min_max, threshold, trend, filter, tod, generic_thermostat, and
// generic_hygrostat) are set up. platform: template gets HA's repair issue
// (the pinned release no longer sets it up); every other integration's
// platform is reported as not supported, without its PLATFORM_SCHEMA.
package platforms

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/alarmcontrolpanel"
	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/calendar"
	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/date"
	"github.com/gonzalop/hago/internal/components/datetime"
	"github.com/gonzalop/hago/internal/components/derivative"
	"github.com/gonzalop/hago/internal/components/devicetracker"
	"github.com/gonzalop/hago/internal/components/event"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/filter"
	"github.com/gonzalop/hago/internal/components/generichygrostat"
	"github.com/gonzalop/hago/internal/components/genericthermostat"
	"github.com/gonzalop/hago/internal/components/group"
	"github.com/gonzalop/hago/internal/components/humidifier"
	"github.com/gonzalop/hago/internal/components/image"
	"github.com/gonzalop/hago/internal/components/integration"
	"github.com/gonzalop/hago/internal/components/lawnmower"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/minmax"
	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/number"
	"github.com/gonzalop/hago/internal/components/rest"
	"github.com/gonzalop/hago/internal/components/scene"
	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/siren"
	"github.com/gonzalop/hago/internal/components/statistics"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/components/text"
	"github.com/gonzalop/hago/internal/components/threshold"
	timecomp "github.com/gonzalop/hago/internal/components/time"
	"github.com/gonzalop/hago/internal/components/tod"
	"github.com/gonzalop/hago/internal/components/trend"
	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/components/vacuum"
	"github.com/gonzalop/hago/internal/components/valve"
	"github.com/gonzalop/hago/internal/components/waterheater"
	"github.com/gonzalop/hago/internal/components/weather"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Domains are the entity domains hago has, with their component setup.
var Domains = map[string]func(*entity.Manager) *entity.Component{
	alarmcontrolpanel.Domain: alarmcontrolpanel.Setup,
	binarysensor.Domain:      binarysensor.Setup,
	button.Domain:            button.Setup,
	calendar.Domain:          calendar.Setup,
	camera.Domain:            camera.Setup,
	climate.Domain:           climate.Setup,
	cover.Domain:             cover.Setup,
	date.Domain:              date.Setup,
	datetime.Domain:          datetime.Setup,
	devicetracker.Domain:     devicetracker.Setup,
	event.Domain:             event.Setup,
	fan.Domain:               fan.Setup,
	humidifier.Domain:        humidifier.Setup,
	image.Domain:             image.Setup,
	lawnmower.Domain:         lawnmower.Setup,
	light.Domain:             light.Setup,
	lock.Domain:              lock.Setup,
	notify.Domain:            notify.Setup,
	number.Domain:            number.Setup,
	scene.Domain:             scene.Setup,
	siren.Domain:             siren.Setup,
	selectcomp.Domain:        selectcomp.Setup,
	sensor.Domain:            sensor.Setup,
	switchcomp.Domain:        switchcomp.Setup,
	text.Domain:              text.Setup,
	timecomp.Domain:          timecomp.Setup,
	update.Domain:            update.Setup,
	vacuum.Domain:            vacuum.Setup,
	valve.Domain:             valve.Setup,
	waterheater.Domain:       waterheater.Setup,
	weather.Domain:           weather.Setup,
}

// Dependencies are the integrations a domain in Domains sets up first
// (manifest dependencies hago has beyond http).
var Dependencies = map[string][]string{
	camera.Domain: {camera.WebRTCDomain},
	notify.Domain: {"repairs"},
}

const templateDomain = "template"

// templatePlatforms are the entity domains with a platform module in the
// template integration (of those in Domains).
var templatePlatforms = map[string]bool{
	alarmcontrolpanel.Domain: true, binarysensor.Domain: true, button.Domain: true, cover.Domain: true, image.Domain: true, light.Domain: true, number.Domain: true,
	selectcomp.Domain: true, sensor.Domain: true, switchcomp.Domain: true, vacuum.Domain: true, waterheater.Domain: true,
}

// Result kinds of an entry.
const (
	Valid       = iota // validated, its integration's platform loads
	Invalid            // PLATFORM_SCHEMA_BASE failed: Err
	NotFound           // no such integration
	NoModule           // the integration has no platform for the domain
	Unsupported        // an integration hago lacks the platform of
)

// Entry is one platform entry of a domain's sections, checked.
type Entry struct {
	Item config.PlatformItem
	Kind int
	// Platform is the validated platform name; Config the validated entry.
	Platform string
	Config   *pyval.Dict
	Err      error
}

// Check validates domain's platform entries against PLATFORM_SCHEMA_BASE
// and finds their integrations.
//
// shortcut: the platform name is the validated one; HA looks up the raw
// value (and its check crashes on a non-string one).
func Check(c *config.Config, domain string) []Entry {
	var out []Entry
	for _, it := range c.PerPlatform(domain) {
		e := Entry{Item: it}
		raw := it.Config
		if domain == scene.Domain {
			raw = scene.HassDomainValidator(raw)
		}
		v, err := schema.PlatformSchemaBase.Validate(raw)
		if err != nil {
			e.Kind, e.Err = Invalid, err
			out = append(out, e)
			continue
		}
		e.Config = v.(*pyval.Dict)
		p, _ := e.Config.GetStr("platform")
		e.Platform = p.(string)
		switch {
		case !metadata.Integration(e.Platform):
			e.Kind = NotFound
		case domain == scene.Domain && e.Platform == scene.HassDomain:
			pv, err := scene.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv.(*pyval.Dict)
			}
		case e.Platform == rest.Domain && rest.HasPlatform(domain):
			pv, err := rest.ValidatePlatform(template.NewHAEnv(), domain, e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == rest.Domain:
			e.Kind = NoModule
		case e.Platform == statistics.Domain && statistics.HasPlatform(domain):
			pv, err := statistics.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == statistics.Domain:
			e.Kind = NoModule
		case e.Platform == integration.Domain && integration.HasPlatform(domain):
			pv, err := integration.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == integration.Domain:
			e.Kind = NoModule
		case e.Platform == derivative.Domain && derivative.HasPlatform(domain):
			pv, err := derivative.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == derivative.Domain:
			e.Kind = NoModule
		case e.Platform == minmax.Domain && domain == sensor.Domain:
			pv, err := minmax.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == minmax.Domain:
			e.Kind = NoModule
		case e.Platform == threshold.Domain && domain == binarysensor.Domain:
			pv, err := threshold.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == threshold.Domain:
			e.Kind = NoModule
		case e.Platform == trend.Domain && domain == binarysensor.Domain:
			pv, err := trend.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == trend.Domain:
			e.Kind = NoModule
		case e.Platform == filter.Domain && domain == sensor.Domain:
			pv, err := filter.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == filter.Domain:
			e.Kind = NoModule
		case e.Platform == tod.Domain && domain == binarysensor.Domain:
			pv, err := tod.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == tod.Domain:
			e.Kind = NoModule
		case e.Platform == genericthermostat.Domain && domain == climate.Domain:
			pv, err := genericthermostat.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == genericthermostat.Domain:
			e.Kind = NoModule
		case e.Platform == generichygrostat.Domain && domain == humidifier.Domain:
			pv, err := generichygrostat.ValidatePlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == generichygrostat.Domain:
			e.Kind = NoModule
		case e.Platform == switchcomp.Domain && switchcomp.HasPlatform(domain):
			pv, err := switchcomp.ValidateLightPlatform(e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == switchcomp.Domain:
			e.Kind = NoModule
		case e.Platform == group.Domain && group.HasPlatform(domain):
			pv, err := group.ValidatePlatform(domain, e.Config)
			if err != nil {
				e.Kind, e.Err = Invalid, err
			} else {
				e.Kind = Valid
				e.Config = pv
			}
		case e.Platform == group.Domain && group.IsLegacyPlatform(domain):
			e.Kind = Unsupported
		case e.Platform == group.Domain:
			e.Kind = NoModule
		case e.Platform != templateDomain:
			e.Kind = Unsupported
		case !templatePlatforms[domain]:
			e.Kind = NoModule
		}
		out = append(out, e)
	}
	return out
}

// NotFoundMsg is IntegrationNotFound's message.
func NotFoundMsg(p string) string { return "Integration '" + p + "' not found." }

// NoModuleMsg is the ModuleNotFoundError of a missing platform module.
func NoModuleMsg(p, domain string) string {
	return "No module named 'homeassistant.components." + p + "." + domain + "'"
}

// UnsupportedMsg is hago's message for a platform it lacks.
func UnsupportedMsg(p, domain string) string {
	return "hago does not support the " + domain + " platform of the " + p + " integration yet; its configuration is ignored"
}

// Options configure Setup.
type Options struct {
	Entities   *entity.Manager
	Auth       *auth.Manager
	Config     *config.Config
	CoreConfig *coreconfig.Config
	Load       func() (*config.Config, error)
	Issues     *registry.IssueRegistry
	// NotifySetupError is async_notify_setup_error.
	NotifySetupError func(component, link string)
	Log              *slog.Logger
	// Template sets the template integration up if it is not (a
	// platform's integration is set up before its platforms).
	Template func() error
	// Rest adds a validated rest platform entry, setting up rest if needed.
	Rest func(ctx context.Context, domain string, cfg *pyval.Dict) error
	// Statistics adds a validated statistics platform entry, setting up statistics if needed.
	Statistics func(ctx context.Context, cfg *pyval.Dict) error
	// Integration adds a validated integration platform entry, setting up integration if needed.
	Integration func(ctx context.Context, cfg *pyval.Dict) error
	// Derivative adds a validated derivative platform entry, setting up derivative if needed.
	Derivative func(ctx context.Context, cfg *pyval.Dict) error
	// MinMax adds a validated min_max platform entry, setting up min_max if needed.
	MinMax func(ctx context.Context, cfg *pyval.Dict) error
	// Trend adds a validated trend platform entry, setting up trend if needed.
	Trend func(ctx context.Context, cfg *pyval.Dict) error
	// Filter adds a validated filter platform entry, setting up filter if needed.
	Filter func(ctx context.Context, cfg *pyval.Dict) error
	// GenericThermostat adds a validated generic_thermostat platform entry, setting up generic_thermostat if needed.
	GenericThermostat func(ctx context.Context, cfg *pyval.Dict) error
}

// Setup sets up the entity domains with a section in the config, in
// config order, and their platform entries. It returns the components it
// set up (domains, and <integration>.<domain> per platform).
func Setup(o Options) ([]string, error) {
	var comps []string
	for i := range o.Config.Data.Len() {
		k, _ := o.Config.Data.At(i)
		s, ok := k.(string)
		if !ok {
			continue
		}
		domain := config.DomainOf(s)
		if Domains[domain] == nil || slices.Contains(comps, domain) {
			continue
		}
		if o.Entities.Component(domain) == nil {
			Domains[domain](o.Entities)
		}
		for _, d := range Dependencies[domain] {
			if !slices.Contains(comps, d) {
				comps = append(comps, d)
			}
		}
		comps = append(comps, domain)
		added, err := setupDomain(o, domain)
		if err != nil {
			return nil, err
		}
		for _, c := range added {
			if !slices.Contains(comps, c) {
				comps = append(comps, c)
			}
		}
	}
	return comps, nil
}

// setupDomain is the platform part of async_process_component_config and
// async_handle_component_errors, then EntityComponent.async_setup.
func setupDomain(o Options, domain string) ([]string, error) {
	var sc *scene.Integration
	if domain == scene.Domain {
		sc = scene.SetupIntegration(scene.IntegrationOptions{
			Entities:         o.Entities,
			Auth:             o.Auth,
			Load:             o.Load,
			NotifySetupError: o.NotifySetupError,
		})
	}
	docs := metadata.Documentation(domain)
	entries := Check(o.Config, domain)
	for _, e := range entries {
		switch e.Kind {
		case Invalid:
			o.Log.Error(o.Config.SchemaErrorAt(e.Err, e.Item.Path, domain, docs))
			if o.NotifySetupError != nil {
				o.NotifySetupError(domain, docs)
			}
		case NotFound:
			o.Log.Error("Platform error: " + domain + " - " + NotFoundMsg(e.Platform))
		case NoModule:
			o.Log.Error("Platform error: " + domain + " - " + NoModuleMsg(e.Platform, domain))
		}
	}
	var comps []string
	for _, e := range entries {
		switch e.Kind {
		case Valid:
			if domain == scene.Domain && e.Platform == scene.HassDomain {
				if err := sc.AddConfig(context.Background(), e.Config); err != nil {
					return nil, err
				}
				if full := scene.HassDomain + "." + scene.Domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == rest.Domain {
				if o.Rest != nil {
					if err := o.Rest(context.Background(), domain, e.Config); err != nil {
						return nil, err
					}
				}
				if full := rest.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == statistics.Domain {
				if o.Statistics != nil {
					if err := o.Statistics(context.Background(), e.Config); err != nil {
						return nil, err
					}
				}
				if full := statistics.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == integration.Domain {
				if o.Integration != nil {
					if err := o.Integration(context.Background(), e.Config); err != nil {
						return nil, err
					}
				}
				if full := integration.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == derivative.Domain {
				if o.Derivative != nil {
					if err := o.Derivative(context.Background(), e.Config); err != nil {
						return nil, err
					}
				}
				if full := derivative.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == minmax.Domain {
				if o.MinMax != nil {
					if err := o.MinMax(context.Background(), e.Config); err != nil {
						return nil, err
					}
				}
				if full := minmax.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == threshold.Domain {
				if err := threshold.SetupPlatform(context.Background(), o.Entities, e.Config, o.Log); err != nil {
					return nil, err
				}
				if !slices.Contains(comps, threshold.Domain) {
					comps = append(comps, threshold.Domain)
				}
				if full := threshold.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == trend.Domain {
				if o.Trend != nil {
					if err := o.Trend(context.Background(), e.Config); err != nil {
						return nil, err
					}
				}
				if full := trend.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == filter.Domain {
				if o.Filter != nil {
					if err := o.Filter(context.Background(), e.Config); err != nil {
						return nil, err
					}
				}
				if full := filter.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == tod.Domain {
				if err := tod.SetupPlatform(context.Background(), o.Entities, o.CoreConfig, e.Config, o.Log); err != nil {
					return nil, err
				}
				if !slices.Contains(comps, tod.Domain) {
					comps = append(comps, tod.Domain)
				}
				if full := tod.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == genericthermostat.Domain {
				if o.GenericThermostat != nil {
					if err := o.GenericThermostat(context.Background(), e.Config); err != nil {
						return nil, err
					}
				}
				if full := genericthermostat.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == generichygrostat.Domain {
				if err := generichygrostat.SetupPlatform(context.Background(), o.Entities, e.Config, o.Log); err != nil {
					return nil, err
				}
				if !slices.Contains(comps, generichygrostat.Domain) {
					comps = append(comps, generichygrostat.Domain)
				}
				if full := generichygrostat.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if domain == light.Domain && e.Platform == switchcomp.Domain {
				if o.Entities.Component(switchcomp.Domain) == nil {
					switchcomp.Setup(o.Entities)
					if !slices.Contains(comps, switchcomp.Domain) {
						comps = append(comps, switchcomp.Domain)
					}
				}
				if err := switchcomp.AddLightPlatform(context.Background(), o.Entities, e.Config); err != nil {
					return nil, err
				}
				if full := switchcomp.Domain + "." + light.Domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if e.Platform == group.Domain && group.HasPlatform(domain) {
				if err := group.AddPlatform(context.Background(), o.Entities, domain, e.Config); err != nil {
					return nil, err
				}
				if full := group.Domain + "." + domain; !slices.Contains(comps, full) {
					comps = append(comps, full)
				}
				continue
			}
			if err := o.Template(); err != nil {
				return nil, err
			}
			legacyTemplate(o, domain)
			if full := templateDomain + "." + domain; !slices.Contains(comps, full) {
				comps = append(comps, full)
			}
		case Unsupported:
			o.Log.Warn(UnsupportedMsg(e.Platform, domain))
		}
	}
	if domain == scene.Domain {
		if full := scene.HassDomain + "." + scene.Domain; !slices.Contains(comps, full) {
			comps = append(comps, full)
		}
	}
	return comps, nil
}

// legacyTemplate is the legacy branch of async_setup_template_platform:
// async_create_platform_template_not_supported_issue.
func legacyTemplate(o Options, domain string) {
	o.Log.Error("Configuring the " + templateDomain + " integration under the " + domain +
		" platform key is not supported, it must be configured under its own " + templateDomain + " key instead")
	if o.Issues == nil {
		return
	}
	platformKey := "platform: " + templateDomain
	_, _ = o.Issues.GetOrCreate("homeassistant", "platform_integration_no_support_"+domain+"_"+templateDomain, registry.IssueCreate{
		IssueDomain:    new(templateDomain),
		LearnMoreURL:   new("https://www.home-assistant.io/integrations/template/#" + strings.ReplaceAll(domain, "_", "-")),
		Severity:       registry.SeverityError,
		TranslationKey: "platform_config_not_supported",
		TranslationPlaceholders: pyval.DictOf("platform_domain", domain, "integration_domain", templateDomain,
			"platform_key", platformKey, "yaml_example", "```yaml\n"+domain+":\n  - "+platformKey+"\n```"),
	})
}
