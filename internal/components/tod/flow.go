package tod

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

// FlowOptions configures config-entry registration for tod.
type FlowOptions struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Log           *slog.Logger
}

func optionsFields() []form.Field {
	return []form.Field{
		{
			Key:   schema.Required(ConfAfterTime),
			Value: form.Selector(selector.Must("time", pyval.NewDict())),
		},
		{
			Key:   schema.Required(ConfBeforeTime),
			Value: form.Selector(selector.Must("time", pyval.NewDict())),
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

// Register registers the tod config/options flow and config-entry platform setup.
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
			return ce.ForwardSetups(ctx, entry, []string{binarysensor.Domain})
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			ce.UnloadPlatforms(ctx, entry, []string{binarysensor.Domain})
			return nil
		},
		Platforms: map[string]configentries.PlatformSetup{
			binarysensor.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				opts := entry.Options()
				afterRaw, _ := opts.GetStr(ConfAfterTime)
				beforeRaw, _ := opts.GetStr(ConfBeforeTime)
				afterV, err := schema.Time(afterRaw)
				if err != nil {
					return err
				}
				beforeV, err := schema.Time(beforeRaw)
				if err != nil {
					return err
				}
				s := NewSensor(SensorConfig{
					Name:     entry.Title(),
					After:    parseBoundary(afterV),
					Before:   parseBoundary(beforeV),
					UniqueID: entry.EntryID,
					Log:      o.Log,
				})
				return p.AddEntities(ctx, []entity.Entity{s}, false, nil)
			},
		},
	})
}
