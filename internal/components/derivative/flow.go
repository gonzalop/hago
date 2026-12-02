package derivative

import (
	"context"
	"log/slog"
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

// FlowOptions configures Register for derivative config entries.
type FlowOptions struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Log           *slog.Logger
}

var allowedDomains = []string{"counter", "input_number", sensor.Domain}

func unitPrefixOptions() *pyval.List {
	return pyval.NewList(
		pyval.DictOf("value", "n", "label", "n (nano)"),
		pyval.DictOf("value", "μ", "label", "μ (micro)"),
		pyval.DictOf("value", "m", "label", "m (milli)"),
		pyval.DictOf("value", "k", "label", "k (kilo)"),
		pyval.DictOf("value", "M", "label", "M (mega)"),
		pyval.DictOf("value", "G", "label", "G (giga)"),
		pyval.DictOf("value", "T", "label", "T (tera)"),
		pyval.DictOf("value", "P", "label", "P (peta)"),
	)
}

func timeUnitOptions() *pyval.List {
	return pyval.NewList(units.TimeSeconds, units.TimeMinutes, units.TimeHours, units.TimeDays)
}

func entitySelectorFor(h *core.Hass, c *configentries.SchemaCommon) form.Value {
	if c == nil || c.OptionsFlow == nil || h == nil {
		return form.Selector(selector.Must("entity", pyval.DictOf("domain", pyval.StrList(allowedDomains))))
	}
	srcID := strFromDict(c.Options, ConfSource)
	cur := h.States.Get(srcID)
	var uom any
	if cur != nil && cur.Attributes != nil {
		uom, _ = cur.Attributes.GetStr("unit_of_measurement")
	}
	var compatible []string
	for _, st := range h.States.All(allowedDomains...) {
		var u any
		if st.Attributes != nil {
			u, _ = st.Attributes.GetStr("unit_of_measurement")
		}
		if u == uom {
			compatible = append(compatible, st.EntityID)
		}
	}
	return form.Selector(selector.Must("entity", pyval.DictOf("include_entities", pyval.StrList(compatible))))
}

func optionsFields(h *core.Hass, c *configentries.SchemaCommon) []form.Field {
	return []form.Field{
		{Key: schema.Required(ConfSource), Value: entitySelectorFor(h, c)},
		{Key: schema.Default(ConfRoundDigits, int64(2)), Value: form.Selector(selector.Must("number", pyval.DictOf(
			"min", int64(0),
			"max", int64(6),
			"mode", "box",
			"unit_of_measurement", "decimals",
			"translation_key", "round",
		)))},
		{Key: schema.Required(ConfTimeWindow), Value: form.Selector(selector.Must("duration", pyval.NewDict()))},
		{Key: schema.Optional(ConfUnitPrefix), Value: form.Selector(selector.Must("select", pyval.DictOf(
			"options", unitPrefixOptions(),
		)))},
		{Key: schema.Default(ConfUnitTime, units.TimeHours), Value: form.Selector(selector.Must("select", pyval.DictOf(
			"options", timeUnitOptions(),
			"translation_key", "time_unit",
		)))},
		{Key: schema.Optional(ConfMaxSubInterval), Value: form.Selector(selector.Must("duration", pyval.DictOf(
			"allow_negative", false,
		)))},
	}
}

func configSchema(h *core.Hass, c *configentries.SchemaCommon) *form.Schema {
	fields := []form.Field{
		{Key: schema.Required(ConfName), Value: form.Selector(selector.Must("text", pyval.NewDict()))},
	}
	fields = append(fields, optionsFields(h, c)...)
	return form.New(fields...)
}

// Register registers derivative's config/options flow and config-entry setup.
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
	fl.MinorVersion = 4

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
				srcID := strFromDict(opts, ConfSource)
				if o.Entities != nil && o.Entities.Registries() != nil && o.Entities.Registries().Entities != nil {
					if ent := o.Entities.Registries().Entities.Get(srcID); ent != nil {
						srcID = ent.EntityID
					}
				}
				var timeWindow time.Duration
				if raw, ok := opts.GetStr(ConfTimeWindow); ok && raw != nil {
					if v, err := schema.TimePeriod(raw); err == nil {
						if td, ok := v.(pyval.TimeDelta); ok {
							timeWindow = td.Duration()
						}
					}
				}
				var maxSub time.Duration
				if raw, ok := opts.GetStr(ConfMaxSubInterval); ok && raw != nil {
					if v, err := schema.TimePeriod(raw); err == nil {
						if td, ok := v.(pyval.TimeDelta); ok {
							maxSub = td.Duration()
						}
					}
				}
				roundDigits := 2
				if raw, ok := opts.GetStr(ConfRoundDigits); ok && raw != nil {
					if n, ok := toInt(raw); ok {
						roundDigits = n
					}
				}
				prefix := strFromDict(opts, ConfUnitPrefix)
				if prefix == "none" {
					prefix = ""
				}
				s := NewSensor(SensorConfig{
					Name:           entry.Title(),
					HasName:        true,
					RoundDigits:    roundDigits,
					SourceEntity:   srcID,
					TimeWindow:     timeWindow,
					UnitPrefix:     prefix,
					UnitTime:       strFromDict(opts, ConfUnitTime),
					MaxSubInterval: maxSub,
					UniqueID:       entry.EntryID,
					Log:            o.Log,
				})
				return p.AddEntities(ctx, []entity.Entity{s}, false, nil)
			},
		},
	})
}
