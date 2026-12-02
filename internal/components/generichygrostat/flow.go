package generichygrostat

import (
	"context"
	"log/slog"

	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/humidifier"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
)

// FlowOptions configures config-entry registration for generic_hygrostat.
type FlowOptions struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Log           *slog.Logger
}

func optionsFields() []form.Field {
	tolSel := form.Selector(selector.Must("number", pyval.DictOf(
		"min", int64(0),
		"max", int64(100),
		"step", 0.5,
		"unit_of_measurement", "%",
		"mode", "box",
	)))
	humDomains := pyval.NewList(switchcomp.Domain, fan.Domain)
	return []form.Field{
		{
			Key: schema.Required(ConfDeviceClass),
			Value: form.Selector(selector.Must("device_class", pyval.DictOf(
				"domain", humidifier.Domain,
			))),
		},
		{
			Key: schema.Required(ConfSensor),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"domain", sensor.Domain,
				"device_class", "humidity",
			))),
		},
		{
			Key: schema.Required(ConfHumidifier),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"domain", humDomains,
			))),
		},
		{
			Key:   schema.Default(ConfDryTolerance, DefaultTolerance),
			Value: tolSel,
		},
		{
			Key:   schema.Default(ConfWetTolerance, DefaultTolerance),
			Value: tolSel,
		},
		{
			Key:   schema.Optional(ConfMinDur),
			Value: form.Selector(selector.Must("duration", pyval.DictOf("allow_negative", false))),
		},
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

// Register registers the generic_hygrostat config/options flow and platform setup.
func Register(o FlowOptions) {
	if o.ConfigEntries == nil {
		return
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	ce := o.ConfigEntries

	sf := &configentries.SchemaFlow{
		Class:         "ConfigFlowHandler",
		Version:       1,
		OptionsReload: true,
		Config: map[string]*configentries.SchemaStep{
			"user": {
				Schema: func(_ *configentries.SchemaCommon) *form.Schema {
					return form.New(configFields()...)
				},
			},
		},
		Options: map[string]*configentries.SchemaStep{
			"init": {
				Schema: func(_ *configentries.SchemaCommon) *form.Schema {
					return form.New(optionsFields()...)
				},
			},
		},
		Title: func(options *pyval.Dict) string {
			return strVal(options, ConfName)
		},
	}
	fl := sf.Flow()
	fl.MinorVersion = 2

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow:   fl,
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			return ce.ForwardSetups(ctx, entry, []string{humidifier.Domain})
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			ce.UnloadPlatforms(ctx, entry, []string{humidifier.Domain})
			return nil
		},
		Platforms: map[string]configentries.PlatformSetup{
			humidifier.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				opts := entry.Options()
				var dev *registry.DeviceEntry
				if o.Entities != nil && o.Entities.Registries() != nil {
					regs := o.Entities.Registries()
					if regs.Entities != nil && regs.Devices != nil {
						if ent := regs.Entities.Get(strVal(opts, ConfHumidifier)); ent != nil && ent.DeviceID != nil {
							dev = regs.Devices.Get(*ent.DeviceID)
						}
					}
				}
				g := NewHygrostat(ConfigFromDict(opts, entry.EntryID, dev, o.Log))
				return p.AddEntities(ctx, []entity.Entity{g}, false, nil)
			},
		},
	})
}

// SetupTopLevel sets up the top-level `generic_hygrostat:` YAML section.
func SetupTopLevel(ctx context.Context, entities *entity.Manager, raw any, log *slog.Logger) error {
	if entities == nil || raw == nil {
		return nil
	}
	validated, err := ConfigSchema(raw)
	if err != nil {
		return err
	}
	list, ok := validated.(*pyval.List)
	if !ok || len(list.Items) == 0 {
		return nil
	}
	configs := make([]*pyval.Dict, 0, len(list.Items))
	for _, elem := range list.Items {
		if d, ok := elem.(*pyval.Dict); ok {
			configs = append(configs, d)
		}
	}
	if len(configs) == 0 {
		return nil
	}
	comp := entities.Component(humidifier.Domain)
	if comp == nil {
		comp = humidifier.Setup(entities)
	}
	p := comp.YAMLPlatform(Domain, 0, nil, nil)
	return SetupYAML(ctx, p, configs, log)
}
