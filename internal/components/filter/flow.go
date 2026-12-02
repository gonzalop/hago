package filter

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

// FlowOptions configures config-entry registration for filter.
type FlowOptions struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Log           *slog.Logger
}

func setupFields() []form.Field {
	return []form.Field{
		{
			Key:   schema.Default(ConfName, DefaultName),
			Value: form.Selector(selector.Must("text", pyval.NewDict())),
		},
		{
			Key: schema.Required(ConfEntityID),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"domain", pyval.StrList([]string{"sensor"}),
			))),
		},
		{
			Key: schema.Required(ConfFilterName),
			Value: form.Selector(selector.Must("select", pyval.DictOf(
				"options", pyval.StrList(filterNames),
				"mode", "dropdown",
				"translation_key", ConfFilterName,
			))),
		},
	}
}

func baseOptionsFields() []form.Field {
	return []form.Field{
		{
			Key: schema.Optional(ConfEntityID),
			Value: form.Selector(selector.Must("entity", pyval.DictOf(
				"read_only", true,
			))),
		},
		{
			Key: schema.Optional(ConfFilterName),
			Value: form.Selector(selector.Must("select", pyval.DictOf(
				"options", pyval.StrList(filterNames),
				"mode", "dropdown",
				"translation_key", ConfFilterName,
				"read_only", true,
			))),
		},
		{
			Key: schema.Default(ConfFilterPrecision, int64(DefaultPrecision)),
			Value: form.Selector(selector.Must("number", pyval.DictOf(
				"min", int64(0),
				"step", int64(1),
				"mode", "box",
			))),
		},
	}
}

func outlierFields() []form.Field {
	return append([]form.Field{
		{
			Key:   schema.Default(ConfFilterWindowSize, int64(DefaultWindowSize)),
			Value: form.Selector(selector.Must("number", pyval.DictOf("min", int64(0), "step", int64(1), "mode", "box"))),
		},
		{
			Key:   schema.Default(ConfFilterRadius, DefaultFilterRadius),
			Value: form.Selector(selector.Must("number", pyval.DictOf("min", int64(0), "step", "any", "mode", "box"))),
		},
	}, baseOptionsFields()...)
}

func lowpassFields() []form.Field {
	return append([]form.Field{
		{
			Key:   schema.Default(ConfFilterWindowSize, int64(DefaultWindowSize)),
			Value: form.Selector(selector.Must("number", pyval.DictOf("min", int64(0), "step", int64(1), "mode", "box"))),
		},
		{
			Key:   schema.Default(ConfFilterTimeConstant, int64(DefaultFilterTimeConstant)),
			Value: form.Selector(selector.Must("number", pyval.DictOf("min", int64(1), "step", int64(1), "mode", "box"))),
		},
	}, baseOptionsFields()...)
}

func rangeFields() []form.Field {
	return append([]form.Field{
		{
			Key:   schema.Optional(ConfFilterLowerBound),
			Value: form.Selector(selector.Must("number", pyval.DictOf("step", "any", "mode", "box"))),
		},
		{
			Key:   schema.Optional(ConfFilterUpperBound),
			Value: form.Selector(selector.Must("number", pyval.DictOf("step", "any", "mode", "box"))),
		},
	}, baseOptionsFields()...)
}

func timeSMAFields() []form.Field {
	return append([]form.Field{
		{
			Key: schema.Default(ConfTimeSMAType, TimeSMALast),
			Value: form.Selector(selector.Must("select", pyval.DictOf(
				"options", pyval.StrList([]string{TimeSMALast}),
				"mode", "dropdown",
				"translation_key", ConfTimeSMAType,
			))),
		},
		{
			Key:   schema.Required(ConfFilterWindowSize),
			Value: form.Selector(selector.Must("duration", pyval.DictOf("enable_day", false, "allow_negative", false))),
		},
	}, baseOptionsFields()...)
}

func throttleFields() []form.Field {
	return append([]form.Field{
		{
			Key:   schema.Default(ConfFilterWindowSize, int64(DefaultWindowSize)),
			Value: form.Selector(selector.Must("number", pyval.DictOf("min", int64(0), "step", int64(1), "mode", "box"))),
		},
	}, baseOptionsFields()...)
}

func timeThrottleFields() []form.Field {
	return append([]form.Field{
		{
			Key:   schema.Required(ConfFilterWindowSize),
			Value: form.Selector(selector.Must("duration", pyval.DictOf("enable_day", false, "allow_negative", false))),
		},
	}, baseOptionsFields()...)
}

func validateOptions(_ *configentries.SchemaCommon, input *pyval.Dict) (*pyval.Dict, error) {
	out := pyval.NewDict()
	for i := range input.Len() {
		k, val := input.At(i)
		if ks, ok := k.(string); ok {
			switch ks {
			case ConfFilterWindowSize:
				if f, ok := val.(float64); ok {
					val = int64(f)
				}
			case ConfFilterTimeConstant, ConfFilterPrecision:
				if n, ok := toInt(val); ok {
					val = int64(n)
				}
			}
		}
		out.Set(k, val)
	}
	return out, nil
}

func filterSteps() map[string]*configentries.SchemaStep {
	return map[string]*configentries.SchemaStep{
		FilterNameLowpass: {
			Schema:   func(_ *configentries.SchemaCommon) *form.Schema { return form.New(lowpassFields()...) },
			Validate: validateOptions,
		},
		FilterNameOutlier: {
			Schema:   func(_ *configentries.SchemaCommon) *form.Schema { return form.New(outlierFields()...) },
			Validate: validateOptions,
		},
		FilterNameRange: {
			Schema:   func(_ *configentries.SchemaCommon) *form.Schema { return form.New(rangeFields()...) },
			Validate: validateOptions,
		},
		FilterNameTimeSMA: {
			Schema:   func(_ *configentries.SchemaCommon) *form.Schema { return form.New(timeSMAFields()...) },
			Validate: validateOptions,
		},
		FilterNameThrottle: {
			Schema:   func(_ *configentries.SchemaCommon) *form.Schema { return form.New(throttleFields()...) },
			Validate: validateOptions,
		},
		FilterNameTimeThrottle: {
			Schema:   func(_ *configentries.SchemaCommon) *form.Schema { return form.New(timeThrottleFields()...) },
			Validate: validateOptions,
		},
	}
}

// Register registers the filter config/options flow and config-entry platform setup.
func Register(o FlowOptions) {
	if o.ConfigEntries == nil {
		return
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	ce := o.ConfigEntries

	cfgSteps := filterSteps()
	cfgSteps["user"] = &configentries.SchemaStep{
		Schema: func(_ *configentries.SchemaCommon) *form.Schema {
			return form.New(setupFields()...)
		},
		Next: func(input *pyval.Dict) string {
			return strFromDict(input, ConfFilterName)
		},
	}

	optSteps := filterSteps()
	optSteps["init"] = &configentries.SchemaStep{
		Next: func(input *pyval.Dict) string {
			return strFromDict(input, ConfFilterName)
		},
	}

	sf := &configentries.SchemaFlow{
		Class:         "FilterConfigFlowHandler",
		Version:       1,
		OptionsReload: true,
		Config:        cfgSteps,
		Options:       optSteps,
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
				srcID := strFromDict(opts, ConfEntityID)
				if o.Entities != nil && o.Entities.Registries() != nil && o.Entities.Registries().Entities != nil {
					if ent := o.Entities.Registries().Entities.Get(srcID); ent != nil {
						srcID = ent.EntityID
					}
				}
				f, err := buildFilter(opts)
				if err != nil {
					return err
				}
				s := NewSensor(SensorConfig{
					Name:     entry.Title(),
					UniqueID: entry.EntryID,
					EntityID: srcID,
					Filters:  []Filter{f},
					Log:      o.Log,
				})
				return p.AddEntities(ctx, []entity.Entity{s}, false, nil)
			},
		},
	})
}
