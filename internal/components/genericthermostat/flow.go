package genericthermostat

import (
	"context"
	"log/slog"
	"sync"

	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
	"github.com/gonzalop/hago/internal/units"
)

// FlowOptions configures config-entry and reload registration for generic_thermostat.
type FlowOptions struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	CoreConfig    *coreconfig.Config
	Log           *slog.Logger
}

func optionsFields() []form.Field {
	degree := "°"
	precOpts := pyval.NewList("0.1", "0.5", "1")
	heaterDomains := pyval.NewList(fan.Domain, switchcomp.Domain)
	durSel := form.Selector(selector.Must("duration", pyval.DictOf("allow_negative", false)))
	tempSel := form.Selector(selector.Must("number", pyval.DictOf(
		"mode", "box",
		"unit_of_measurement", degree,
		"step", 0.1,
	)))
	precSel := form.Selector(selector.Must("select", pyval.DictOf(
		"options", precOpts,
		"mode", "dropdown",
	)))
	return []form.Field{
		{
			Key:   schema.Required(ConfACMode),
			Value: form.Selector(selector.Must("boolean", pyval.NewDict())),
		},
		{
			Key: schema.Required(ConfSensor),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"domain", sensor.Domain,
				"device_class", "temperature",
			))),
		},
		{
			Key: schema.Required(ConfHeater),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"domain", heaterDomains,
			))),
		},
		{
			Key:   schema.Default(ConfColdTolerance, DefaultTolerance),
			Value: tempSel,
		},
		{
			Key:   schema.Default(ConfHotTolerance, DefaultTolerance),
			Value: tempSel,
		},
		{Key: schema.Optional(ConfMinDur), Value: durSel},
		{Key: schema.Optional(ConfKeepAlive), Value: durSel},
		{Key: schema.Optional(ConfMaxDur), Value: durSel},
		{Key: schema.Optional(ConfDurCooldown), Value: durSel},
		{Key: schema.Optional(ConfMinTemp), Value: tempSel},
		{Key: schema.Optional(ConfMaxTemp), Value: tempSel},
		{Key: schema.Optional(ConfPrecision), Value: precSel},
		{Key: schema.Optional(ConfTempStep), Value: precSel},
	}
}

func configFields() []form.Field {
	fields := []form.Field{
		{
			Key:   schema.Required(ConfName),
			Value: form.Selector(selector.Must("text", pyval.NewDict())),
		},
	}
	return append(fields, optionsFields()...)
}

func presetsFields() []form.Field {
	tempSel := form.Selector(selector.Must("number", pyval.DictOf(
		"mode", "box",
		"unit_of_measurement", "°",
		"step", 0.1,
	)))
	fields := make([]form.Field, 0, len(Presets))
	for _, p := range Presets {
		fields = append(fields, form.Field{
			Key:   schema.Optional(p.Key),
			Value: tempSel,
		})
	}
	return fields
}

func makeValidator(coreCfg *coreconfig.Config) func(*configentries.SchemaCommon, *pyval.Dict) (*pyval.Dict, error) {
	return func(_ *configentries.SchemaCommon, input *pyval.Dict) (*pyval.Dict, error) {
		out := pyval.NewDict()
		for i := range input.Len() {
			k, v := input.At(i)
			ks, _ := k.(string)
			if v == nil {
				continue
			}
			switch ks {
			case ConfMinDur, ConfMaxDur, ConfDurCooldown, ConfKeepAlive:
				if optDuration(input, ks) <= 0 {
					continue
				}
			}
			_ = out.Set(k, v)
		}

		minDur := optDuration(out, ConfMinDur)
		maxDur := optDuration(out, ConfMaxDur)
		_, hasMinDur := out.GetStr(ConfMinDur)
		_, hasMaxDur := out.GetStr(ConfMaxDur)
		if hasMinDur && hasMaxDur && minDur >= maxDur {
			return nil, &configentries.SchemaFlowError{Msg: "min_max_runtime"}
		}

		minT, hasMinT := optFloat(out, ConfMinTemp)
		maxT, hasMaxT := optFloat(out, ConfMaxTemp)
		if hasMinT || hasMaxT {
			if !hasMinT {
				minT = climate.DefaultMinTemp
				if coreCfg != nil {
					if v, err := coreCfg.Units().ConvertTemperature(climate.DefaultMinTemp, units.TemperatureCelsius); err == nil {
						minT = v
					}
				}
			}
			if !hasMaxT {
				maxT = climate.DefaultMaxTemp
				if coreCfg != nil {
					if v, err := coreCfg.Units().ConvertTemperature(climate.DefaultMaxTemp, units.TemperatureCelsius); err == nil {
						maxT = v
					}
				}
			}
			if minT > maxT {
				return nil, &configentries.SchemaFlowError{Msg: "min_max_temp"}
			}
		}
		return out, nil
	}
}

// Register registers the generic_thermostat config/options flow and platform setup.
func Register(o FlowOptions) {
	if o.ConfigEntries == nil {
		return
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	ce := o.ConfigEntries
	validate := makeValidator(o.CoreConfig)

	sf := &configentries.SchemaFlow{
		Class:         "ConfigFlowHandler",
		Version:       1,
		OptionsReload: true,
		Config: map[string]*configentries.SchemaStep{
			"user": {
				Schema: func(_ *configentries.SchemaCommon) *form.Schema {
					return form.New(configFields()...)
				},
				Validate: validate,
				Next: func(_ *pyval.Dict) string {
					return "presets"
				},
			},
			"presets": {
				Schema: func(_ *configentries.SchemaCommon) *form.Schema {
					return form.New(presetsFields()...)
				},
			},
		},
		Options: map[string]*configentries.SchemaStep{
			"init": {
				Schema: func(_ *configentries.SchemaCommon) *form.Schema {
					return form.New(optionsFields()...)
				},
				Validate: validate,
				Next: func(_ *pyval.Dict) string {
					return "presets"
				},
			},
			"presets": {
				Schema: func(_ *configentries.SchemaCommon) *form.Schema {
					return form.New(presetsFields()...)
				},
			},
		},
		Title: func(options *pyval.Dict) string {
			return strVal(options, ConfName)
		},
	}
	fl := sf.Flow()
	fl.MinorVersion = 3

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow:   fl,
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			return ce.ForwardSetups(ctx, entry, []string{climate.Domain})
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			ce.UnloadPlatforms(ctx, entry, []string{climate.Domain})
			return nil
		},
		Platforms: map[string]configentries.PlatformSetup{
			climate.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				opts := entry.Options()
				raw, err := CommonSchema.Validate(opts)
				if err != nil {
					return err
				}
				validated := raw.(*pyval.Dict)
				unit := units.TemperatureCelsius
				if o.CoreConfig != nil {
					unit = o.CoreConfig.Units().Temperature
				}
				var dev *registry.DeviceEntry
				if o.Entities != nil && o.Entities.Registries() != nil {
					regs := o.Entities.Registries()
					if regs.Entities != nil && regs.Devices != nil {
						if ent := regs.Entities.Get(strVal(validated, ConfHeater)); ent != nil && ent.DeviceID != nil {
							dev = regs.Devices.Get(*ent.DeviceID)
						}
					}
				}
				t := NewThermostat(ConfigFromDict(validated, unit, entry.EntryID, dev, o.Log))
				return p.AddEntities(ctx, []entity.Entity{t}, false, nil)
			},
		},
	})
}

// ValidatePlatform validates a YAML `climate: - platform: generic_thermostat` dict.
func ValidatePlatform(raw any) (*pyval.Dict, error) {
	v, err := PlatformSchema.Validate(raw)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// Options configures the YAML generic_thermostat integration helper.
type Options struct {
	Hass       *core.Hass
	Entities   *entity.Manager
	CoreConfig *coreconfig.Config
	Load       func() (*config.Config, error)
	Log        *slog.Logger
}

// Integration manages YAML generic_thermostat entities and the lazy reload service.
type Integration struct {
	o        Options
	mu       sync.Mutex
	reloadMu sync.Mutex
	once     sync.Once
	platform *entity.Platform
	entities []*Thermostat
}

// New creates a new YAML generic_thermostat Integration.
func New(o Options) *Integration {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Integration{o: o}
}

// AddPlatform adds a validated YAML generic_thermostat entry and registers reload lazily.
func (in *Integration) AddPlatform(ctx context.Context, cfg *pyval.Dict) error {
	if in.o.Entities == nil {
		return nil
	}
	in.once.Do(func() {
		if in.o.Hass != nil {
			in.o.Hass.Services.Register(Domain, "reload", &core.Service{
				Handler: func(ctx context.Context, _ *core.ServiceCall) (*pyval.Dict, error) {
					in.Reload(ctx)
					return nil, nil
				},
			})
		}
	})

	comp := in.o.Entities.Component(climate.Domain)
	if comp == nil {
		comp = climate.Setup(in.o.Entities)
	}
	in.mu.Lock()
	plat := in.platform
	if plat == nil {
		plat = comp.YAMLPlatform(Domain, 0, nil, nil)
		in.platform = plat
	}
	in.mu.Unlock()

	unit := units.TemperatureCelsius
	if in.o.CoreConfig != nil {
		unit = in.o.CoreConfig.Units().Temperature
	}
	t := NewThermostat(ConfigFromDict(cfg, unit, "", nil, in.o.Log))
	if err := plat.AddEntities(ctx, []entity.Entity{t}, false, nil); err != nil {
		return err
	}
	in.mu.Lock()
	in.entities = append(in.entities, t)
	in.mu.Unlock()
	return nil
}

// Reload reloads all YAML generic_thermostat climate entities from configuration.yaml.
func (in *Integration) Reload(ctx context.Context) {
	if in.o.Load == nil {
		return
	}
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()
	cfg, err := in.o.Load()
	if err != nil {
		in.o.Log.Error("generic_thermostat reload failed", "err", err)
		return
	}
	in.mu.Lock()
	old := in.entities
	plat := in.platform
	in.entities = nil
	in.mu.Unlock()

	for _, t := range old {
		if plat != nil {
			if id := t.EntityBase().EntityID(); id != "" {
				plat.RemoveEntity(ctx, id)
			}
		}
	}

	for _, it := range cfg.PerPlatform(climate.Domain) {
		v, err := schema.PlatformSchemaBase.Validate(it.Config)
		if err != nil {
			continue
		}
		d := v.(*pyval.Dict)
		p, _ := d.GetStr("platform")
		if p != Domain {
			continue
		}
		valid, err := ValidatePlatform(d)
		if err != nil {
			in.o.Log.Error(cfg.SchemaErrorAt(err, it.Path, climate.Domain, ""))
			continue
		}
		if err := in.AddPlatform(ctx, valid); err != nil {
			in.o.Log.Error("generic_thermostat reload add failed", "err", err)
		}
	}
}
