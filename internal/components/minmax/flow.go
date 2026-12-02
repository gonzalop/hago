package minmax

import (
	"context"
	"log/slog"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
)

// FlowOptions configures config-entry registration for min_max.
type FlowOptions struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Log           *slog.Logger
}

func optionsFields() []form.Field {
	return []form.Field{
		{
			Key: schema.Required(ConfEntityIDs),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"domain", pyval.StrList([]string{"sensor", "number", "input_number"}),
				"multiple", true,
			))),
		},
		{
			Key: schema.Required(ConfType),
			Value: form.Selector(selector.Must("select", pyval.DictOf(
				"options", pyval.StrList(sensorTypes),
				"translation_key", ConfType,
			))),
		},
		{
			Key: schema.Default(ConfRoundDigits, int64(DefaultRoundDigits)),
			Value: form.Selector(selector.Must("number", pyval.DictOf(
				"min", int64(0),
				"max", int64(6),
				"mode", "box",
			))),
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

// Register registers the min_max config/options flow and config-entry platform setup.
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
			return strFromDict(options, ConfName)
		},
	}

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow:   sf.Flow(),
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
				var entityIDs []string
				if raw, ok := opts.GetStr(ConfEntityIDs); ok {
					if list, ok := raw.(*pyval.List); ok {
						for _, it := range list.Items {
							if id, ok := it.(string); ok {
								if o.Entities != nil && o.Entities.Registries() != nil && o.Entities.Registries().Entities != nil {
									if ent := o.Entities.Registries().Entities.Get(id); ent != nil {
										id = ent.EntityID
									}
								}
								entityIDs = append(entityIDs, id)
							}
						}
					}
				}
				roundDigits := DefaultRoundDigits
				if raw, ok := opts.GetStr(ConfRoundDigits); ok {
					if n, ok := toInt(raw); ok {
						roundDigits = n
					}
				}
				s := NewSensor(SensorConfig{
					EntityIDs:   entityIDs,
					Name:        entry.Title(),
					SensorType:  strFromDict(opts, ConfType),
					RoundDigits: roundDigits,
					UniqueID:    entry.EntryID,
					Log:         o.Log,
				})
				return p.AddEntities(ctx, []entity.Entity{s}, false, nil)
			},
		},
	})
}
