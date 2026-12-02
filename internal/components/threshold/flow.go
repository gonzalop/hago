package threshold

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

// FlowOptions configures config-entry registration for threshold.
type FlowOptions struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Log           *slog.Logger
}

func optionsFields() []form.Field {
	return []form.Field{
		{
			Key: schema.Default(ConfHysteresis, DefaultHysteresis),
			Value: form.Selector(selector.Must("number", pyval.DictOf(
				"mode", "box",
				"step", "any",
			))),
		},
		{
			Key: schema.Optional(ConfLower),
			Value: form.Selector(selector.Must("number", pyval.DictOf(
				"mode", "box",
				"step", "any",
			))),
		},
		{
			Key: schema.Optional(ConfUpper),
			Value: form.Selector(selector.Must("number", pyval.DictOf(
				"mode", "box",
				"step", "any",
			))),
		},
		{
			Key: schema.Required(ConfEntityID),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"domain", "sensor",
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

func validateMode(_ *configentries.SchemaCommon, input *pyval.Dict) (*pyval.Dict, error) {
	lower, hasLower := input.GetStr(ConfLower)
	upper, hasUpper := input.GetStr(ConfUpper)
	if (!hasLower || lower == nil) && (!hasUpper || upper == nil) {
		return nil, &configentries.SchemaFlowError{Msg: "need_lower_upper"}
	}
	out := pyval.NewDict()
	out.Set(ConfLower, nil)
	out.Set(ConfUpper, nil)
	for i := range input.Len() {
		k, v := input.At(i)
		out.Set(k, v)
	}
	return out, nil
}

// Register registers the threshold config/options flow and config-entry platform setup.
// shortcut: threshold/start_preview websocket preview command is not implemented.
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
				Validate: validateMode,
			},
		},
		Options: map[string]*configentries.SchemaStep{
			"init": {
				Schema: func(_ *configentries.SchemaCommon) *form.Schema {
					return form.New(optionsFields()...)
				},
				Validate: validateMode,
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
				var lower, upper *float64
				if raw, ok := opts.GetStr(ConfLower); ok && raw != nil {
					if f, ok := toFloat(raw); ok {
						lower = &f
					}
				}
				if raw, ok := opts.GetStr(ConfUpper); ok && raw != nil {
					if f, ok := toFloat(raw); ok {
						upper = &f
					}
				}
				hyst := DefaultHysteresis
				if raw, ok := opts.GetStr(ConfHysteresis); ok && raw != nil {
					if f, ok := toFloat(raw); ok {
						hyst = f
					}
				}
				s := NewSensor(SensorConfig{
					EntityID:   srcID,
					Name:       entry.Title(),
					Lower:      lower,
					Upper:      upper,
					Hysteresis: hyst,
					UniqueID:   entry.EntryID,
					Log:        o.Log,
				})
				return p.AddEntities(ctx, []entity.Entity{s}, false, nil)
			},
		},
	})
}
