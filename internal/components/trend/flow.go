package trend

import (
	"context"
	"log/slog"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
)

// FlowOptions configures config-entry registration for trend.
type FlowOptions struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Log           *slog.Logger
}

func baseOptionsFields(c *configentries.SchemaCommon) []form.Field {
	entityID := strFromDict(c.Options, ConfEntityID)
	return []form.Field{
		{
			Key: schema.Optional(ConfEntityID),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"multiple", false,
				"read_only", true,
			))),
		},
		{
			Key: schema.Optional(ConfAttribute),
			Value: form.Selector(selector.Must("attribute", pyval.DictOf(
				"entity_id", entityID,
			))),
		},
		{
			Key:   schema.Default(ConfInvert, false),
			Value: form.Selector(selector.Must("boolean", pyval.NewDict())),
		},
	}
}

func extendedOptionsFields(c *configentries.SchemaCommon) []form.Field {
	fields := baseOptionsFields(c)
	return append(fields,
		form.Field{
			Key: schema.Default(ConfMaxSamples, int64(DefaultMaxSamples)),
			Value: form.Selector(selector.Must("number", pyval.DictOf(
				"min", int64(2),
				"mode", "box",
			))),
		},
		form.Field{
			Key: schema.Default(ConfMinSamples, int64(DefaultMinSamples)),
			Value: form.Selector(selector.Must("number", pyval.DictOf(
				"min", int64(2),
				"mode", "box",
			))),
		},
		form.Field{
			Key: schema.Default(ConfMinGradient, DefaultMinGradient),
			Value: form.Selector(selector.Must("number", pyval.DictOf(
				"step", "any",
				"mode", "box",
			))),
		},
		form.Field{
			Key: schema.Default(ConfSampleDuration, int64(DefaultSampleDuration)),
			Value: form.Selector(selector.Must("number", pyval.DictOf(
				"min", int64(0),
				"mode", "box",
				"unit_of_measurement", "s",
			))),
		},
	)
}

func configFields() []form.Field {
	return []form.Field{
		{
			Key:   schema.Required(ConfName),
			Value: form.Selector(selector.Must("text", pyval.NewDict())),
		},
		{
			Key: schema.Required(ConfEntityID),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"domain", pyval.StrList([]string{"counter", "sensor"}),
				"multiple", false,
			))),
		},
	}
}

// Register registers the trend config/options flow and config-entry platform setup.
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
				Next: func(_ *pyval.Dict) string { return "settings" },
			},
			"settings": {
				Schema: func(c *configentries.SchemaCommon) *form.Schema {
					return form.New(baseOptionsFields(c)...)
				},
			},
		},
		Options: map[string]*configentries.SchemaStep{
			"init": {
				Schema: func(c *configentries.SchemaCommon) *form.Schema {
					return form.New(extendedOptionsFields(c)...)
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
			return ce.ForwardSetups(ctx, entry, []string{binarysensor.Domain})
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			ce.UnloadPlatforms(ctx, entry, []string{binarysensor.Domain})
			return nil
		},
		Platforms: map[string]configentries.PlatformSetup{
			binarysensor.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				opts := entry.Options()
				srcID := strFromDict(opts, ConfEntityID)
				if o.Entities != nil && o.Entities.Registries() != nil && o.Entities.Registries().Entities != nil {
					if ent := o.Entities.Registries().Entities.Get(srcID); ent != nil {
						srcID = ent.EntityID
					}
				}
				invert := false
				if raw, ok := opts.GetStr(ConfInvert); ok {
					if b, ok := raw.(bool); ok {
						invert = b
					}
				}
				sampleDuration, ok := toIntFromDict(opts, ConfSampleDuration)
				if !ok {
					sampleDuration = DefaultSampleDuration
				}
				minSamples, ok := toIntFromDict(opts, ConfMinSamples)
				if !ok {
					minSamples = DefaultMinSamples
				}
				maxSamples, ok := toIntFromDict(opts, ConfMaxSamples)
				if !ok {
					maxSamples = DefaultMaxSamples
				}
				minGradient := DefaultMinGradient
				if raw, ok := opts.GetStr(ConfMinGradient); ok {
					if f, ok := toFloat(raw); ok {
						minGradient = f
					}
				}
				s := NewSensor(SensorConfig{
					Name:           entry.Title(),
					EntityID:       srcID,
					Attribute:      strFromDict(opts, ConfAttribute),
					Invert:         invert,
					SampleDuration: sampleDuration,
					MinGradient:    minGradient,
					MinSamples:     minSamples,
					MaxSamples:     maxSamples,
					UniqueID:       entry.EntryID,
					Log:            o.Log,
				})
				return p.AddEntities(ctx, []entity.Entity{s}, false, nil)
			},
		},
	})
}
