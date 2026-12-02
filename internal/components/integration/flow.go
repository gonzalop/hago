package integration

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
	"github.com/gonzalop/hago/internal/units"
)

// FlowOptions configures Register for integration config entries.
type FlowOptions struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Log           *slog.Logger
	Now           func() time.Time
}

var allowedDomains = []string{"counter", "input_number", sensor.Domain}

func unitPrefixOptions() *pyval.List {
	return pyval.NewList(
		pyval.DictOf("value", "k", "label", "k (kilo)"),
		pyval.DictOf("value", "M", "label", "M (mega)"),
		pyval.DictOf("value", "G", "label", "G (giga)"),
		pyval.DictOf("value", "T", "label", "T (tera)"),
	)
}

func timeUnitOptions() *pyval.List {
	return pyval.NewList(units.TimeSeconds, units.TimeMinutes, units.TimeHours, units.TimeDays)
}

func methodOptions() *pyval.List {
	return pyval.NewList(MethodTrapezoidal, MethodLeft, MethodRight)
}

func totalDeviceClassOptions() *pyval.List {
	var opts []any
	for _, cls := range sensor.DeviceClasses {
		if cls == sensor.DeviceClassEnum {
			continue
		}
		if slices.Contains(sensor.DeviceClassStateClasses[cls], sensor.StateClassTotal) {
			opts = append(opts, cls)
		}
	}
	return pyval.NewList(opts...)
}

func entitySelectorFor(h *core.Hass, c *configentries.SchemaCommon) form.Value {
	if c == nil || c.OptionsFlow == nil || h == nil {
		return form.Selector(selector.Must("entity", pyval.DictOf("domain", pyval.StrList(allowedDomains))))
	}
	srcID := strFromDict(c.Options, ConfSourceSensor)
	cur := h.States.Get(srcID)
	if cur == nil || cur.Attributes == nil {
		return form.Selector(selector.Must("entity", pyval.DictOf("domain", pyval.StrList(allowedDomains))))
	}
	uom, hasUOM := cur.Attributes.GetStr("unit_of_measurement")
	if !hasUOM || uom == nil {
		return form.Selector(selector.Must("entity", pyval.DictOf("domain", pyval.StrList(allowedDomains))))
	}
	var compatible []string
	for _, st := range h.States.All(allowedDomains...) {
		if st.Attributes != nil {
			if u, ok := st.Attributes.GetStr("unit_of_measurement"); ok && u == uom {
				compatible = append(compatible, st.EntityID)
			}
		}
	}
	return form.Selector(selector.Must("entity", pyval.DictOf("include_entities", pyval.StrList(compatible))))
}

func optionsFields(h *core.Hass, c *configentries.SchemaCommon) []form.Field {
	return []form.Field{
		{Key: schema.Required(ConfSourceSensor), Value: entitySelectorFor(h, c)},
		{Key: schema.Default(ConfMethod, MethodTrapezoidal), Value: form.Selector(selector.Must("select", pyval.DictOf(
			"options", methodOptions(),
			"translation_key", ConfMethod,
		)))},
		{Key: schema.Optional(ConfRoundDigits), Value: form.Selector(selector.Must("number", pyval.DictOf(
			"min", int64(0),
			"max", int64(6),
			"mode", "box",
		)))},
		{Key: schema.Optional(ConfMaxSubInterval), Value: form.Selector(selector.Must("duration", pyval.DictOf(
			"allow_negative", false,
		)))},
		{Key: schema.Optional(ConfDeviceClass), Value: form.Selector(selector.Must("select", pyval.DictOf(
			"options", totalDeviceClassOptions(),
			"mode", "dropdown",
			"translation_key", ConfDeviceClass,
			"sort", true,
		)))},
	}
}

func configSchema(h *core.Hass, c *configentries.SchemaCommon) *form.Schema {
	fields := []form.Field{
		{Key: schema.Required(ConfName), Value: form.Selector(selector.Must("text", pyval.NewDict()))},
		{Key: schema.Optional(ConfUnitPrefix), Value: form.Selector(selector.Must("select", pyval.DictOf(
			"options", unitPrefixOptions(),
			"mode", "dropdown",
		)))},
		{Key: schema.Default(ConfUnitTime, units.TimeHours), Value: form.Selector(selector.Must("select", pyval.DictOf(
			"options", timeUnitOptions(),
			"mode", "dropdown",
			"translation_key", ConfUnitTime,
		)))},
	}
	fields = append(fields, optionsFields(h, c)...)
	return form.New(fields...)
}

// Register registers integration's config/options flow and config-entry setup.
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
				Schema: func(c *configentries.SchemaCommon) *form.Schema {
					return configSchema(o.Hass, c)
				},
			},
		},
		Options: map[string]*configentries.SchemaStep{
			"init": {
				Schema: func(c *configentries.SchemaCommon) *form.Schema {
					return form.New(optionsFields(o.Hass, c)...)
				},
			},
		},
		Title: func(options *pyval.Dict) string {
			return strFromDict(options, ConfName)
		},
	}
	fl := sf.Flow()
	fl.MinorVersion = 2

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow:   fl,
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			return ce.ForwardSetups(ctx, entry, []string{sensor.Domain})
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			ce.UnloadPlatforms(ctx, entry, []string{sensor.Domain})
			return nil
		},
		Platforms: map[string]configentries.PlatformSetup{
			sensor.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				opts := entry.Options()
				srcID := strFromDict(opts, ConfSourceSensor)
				if o.Entities != nil && o.Entities.Registries() != nil && o.Entities.Registries().Entities != nil {
					if ent := o.Entities.Registries().Entities.Get(srcID); ent != nil {
						srcID = ent.EntityID
					}
				}
				prefix := strFromDict(opts, ConfUnitPrefix)
				if prefix == "none" {
					prefix = ""
				}
				var maxSub time.Duration
				if raw, ok := opts.GetStr(ConfMaxSubInterval); ok && raw != nil {
					if v, err := schema.TimePeriod(raw); err == nil {
						if td, ok := v.(pyval.TimeDelta); ok {
							maxSub = td.Duration()
						}
					}
				}
				var roundDigits *int
				if raw, ok := opts.GetStr(ConfRoundDigits); ok && raw != nil {
					if n, ok := toInt(raw); ok && n != 0 {
						roundDigits = &n
					}
				}
				s := NewSensor(SensorConfig{
					Method:         strFromDict(opts, ConfMethod),
					Name:           entry.Title(),
					HasName:        true,
					RoundDigits:    roundDigits,
					SourceEntity:   srcID,
					UniqueID:       entry.EntryID,
					DeviceClass:    strFromDict(opts, ConfDeviceClass),
					UnitPrefix:     prefix,
					UnitTime:       strFromDict(opts, ConfUnitTime),
					MaxSubInterval: maxSub,
					Now:            o.Now,
					Log:            o.Log,
				})
				return p.AddEntities(ctx, []entity.Entity{s}, false, nil)
			},
		},
	})
}
