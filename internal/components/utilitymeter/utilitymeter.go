package utilitymeter

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	selectcomp "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
	"github.com/gonzalop/hago/internal/slug"
)

func entityIDValidator(v any) (any, error) {
	s, err := schema.String(v)
	if err != nil {
		return nil, err
	}
	id := strings.ToLower(s.(string))
	if !core.ValidEntityID(id) {
		return nil, schema.Errorf(fmt.Sprintf("Entity ID %s is an invalid entity ID", id))
	}
	return id, nil
}

func uniqueStringList(v any) (any, error) {
	items, err := schema.EnsureList(v)
	if err != nil {
		return nil, err
	}
	list := items.(*pyval.List)
	seen := make(map[string]bool, len(list.Items))
	out := make([]any, 0, len(list.Items))
	for _, it := range list.Items {
		s, err := schema.String(it)
		if err != nil {
			return nil, err
		}
		str := s.(string)
		if seen[str] {
			return nil, schema.Errorf(fmt.Sprintf("duplicate tariff %q", str))
		}
		seen[str] = true
		out = append(out, str)
	}
	return pyval.NewList(out...), nil
}

func validateMeterConfig(v any) (any, error) {
	validTypes := make([]any, len(MeterTypes))
	for i, mt := range MeterTypes {
		validTypes[i] = mt
	}
	meterSchema := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required(ConfSourceSensor), entityIDValidator),
		schema.F(schema.Optional(ConfName), schema.String),
		schema.F(schema.Optional(ConfUniqueID), schema.String),
		schema.F(schema.Optional(ConfMeterType), schema.In(validTypes...)),
		schema.F(schema.Default(ConfMeterOffset, pyval.TimeDelta{}), func(raw any) (any, error) {
			pv, err := schema.TimePeriod(raw)
			if err != nil {
				return nil, err
			}
			td := pv.(pyval.TimeDelta)
			if td.Duration() < 0 {
				return nil, schema.Errorf("offset must not be negative")
			}
			if int(td.Duration()/(24*time.Hour)) > MaxMeterOffsetDays {
				return nil, schema.Errorf("Unsupported offset of more than 27 days, please use a cron pattern.")
			}
			return td, nil
		}),
		schema.F(schema.Default(ConfMeterDeltaValues, false), schema.Boolean),
		schema.F(schema.Default(ConfMeterNetConsumption, false), schema.Boolean),
		schema.F(schema.Default(ConfMeterPeriodicallyResetting, true), schema.Boolean),
		schema.F(schema.Default(ConfTariffs, pyval.NewList()), uniqueStringList),
		schema.F(schema.Optional(ConfCronPattern), func(raw any) (any, error) {
			s, err := schema.String(raw)
			if err != nil {
				return nil, err
			}
			if err := validateCron(s.(string)); err != nil {
				return nil, schema.Errorf("Invalid pattern")
			}
			return s, nil
		}),
		schema.F(schema.Default(ConfSensorAlwaysAvailable, false), schema.Boolean),
	)
	res, err := meterSchema.Validate(v)
	if err != nil {
		return nil, err
	}
	d := res.(*pyval.Dict)
	_, hasCron := d.GetStr(ConfCronPattern)
	_, hasType := d.GetStr(ConfMeterType)
	if hasCron && hasType {
		return nil, schema.Errorf("Use <cron> or <cycle>")
	}
	if hasCron {
		if off, ok := d.GetStr(ConfMeterOffset); ok {
			if td, ok := off.(pyval.TimeDelta); ok && td.Duration() != 0 {
				return nil, schema.Errorf("When <cron> is used <offset> has no meaning")
			}
		}
	}
	return d, nil
}

// Check validates the `utility_meter:` section for checkconfig.
func Check(raw any) (any, error) {
	if raw == nil {
		return pyval.NewDict(), nil
	}
	mv, err := schema.Mapping(raw)
	if err != nil {
		return nil, err
	}
	d := mv.(*pyval.Dict)
	out := pyval.NewDict()
	for _, k := range d.Keys() {
		ks, err := schema.Slug(k)
		if err != nil {
			return nil, err
		}
		val, _ := d.Get(k)
		mv, err := validateMeterConfig(val)
		if err != nil {
			return nil, err
		}
		_ = out.Set(ks, mv)
	}
	return out, nil
}

// HasConfig reports whether configuration.yaml contains a `utility_meter:` section.
func HasConfig(cfg *config.Config) bool {
	return cfg != nil && cfg.Data.HasStr(Domain)
}

// Options configures Setup and Register for utility_meter.
type Options struct {
	Hass          *core.Hass
	Entities      *entity.Manager
	ConfigEntries *configentries.Manager
	Config        *config.Config
	Log           *slog.Logger
}

type meterGroup struct {
	tariffEntity string
	sensors      []*Sensor
}

// Integration holds running utility_meter YAML and config-entry meters and
// registers the utility_meter.reset and utility_meter.calibrate services.
type Integration struct {
	o Options

	servicesOnce sync.Once
	mu           sync.Mutex
	groups       map[string]*meterGroup
}

// New creates a utility_meter Integration. Services are registered lazily
// when YAML or a config entry is set up (matching HA's async_setup).
func New(o Options) *Integration {
	if o.Log == nil && o.Hass != nil {
		o.Log = o.Hass.Log
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Integration{
		o:      o,
		groups: map[string]*meterGroup{},
	}
}

func (in *Integration) ensureServices() {
	in.servicesOnce.Do(in.registerServices)
}

func validateFiniteNumber(v any) (any, error) {
	switch x := v.(type) {
	case int:
		return strconv.Itoa(x), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, schema.Errorf("Value is not a number")
		}
		return strconv.FormatFloat(x, 'f', -1, 64), nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return nil, schema.Errorf("Value is not a number")
		}
		return x, nil
	default:
		return nil, schema.Errorf("Value is not a number")
	}
}

func (in *Integration) registerServices() {
	if in.o.Hass == nil {
		return
	}
	resetSchema := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("entity_id"), schema.All(schema.EnsureList, schema.ListOf(entityIDValidator))),
	)
	in.o.Hass.Services.Register(Domain, ServiceReset, &core.Service{
		Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
			v, err := resetSchema.Validate(data)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			raw, _ := call.Data.GetStr("entity_id")
			list, _ := raw.(*pyval.List)
			if list == nil {
				return nil, nil
			}
			for _, it := range list.Items {
				eid, _ := it.(string)
				dom, obj, err := core.SplitEntityID(eid)
				if err != nil {
					continue
				}
				target := eid
				if dom == Domain {
					target = selectcomp.Domain + "." + obj
				}
				in.resetTarget(target)
			}
			return nil, nil
		},
	})

	calibrateSchema := schema.NewDict(schema.AllowExtra,
		schema.F(schema.Required(ArgValue), validateFiniteNumber),
	)
	in.o.Hass.Services.Register(Domain, ServiceCalibrate, &core.Service{
		Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
			v, err := calibrateSchema.Validate(data)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			val := strFromDict(call.Data, ArgValue)
			targets := in.resolveCalibrateTargets(call)
			for _, s := range targets {
				s.Calibrate(val)
			}
			return nil, nil
		},
	})
}

func (in *Integration) resolveCalibrateTargets(call *core.ServiceCall) []*Sensor {
	in.mu.Lock()
	var all []*Sensor
	for _, g := range in.groups {
		all = append(all, g.sensors...)
	}
	in.mu.Unlock()

	if raw, ok := call.Data.GetStr("entity_id"); ok {
		if s, ok := raw.(string); ok && strings.EqualFold(s, "all") {
			return all
		}
	}

	var matched map[string]struct{}
	if in.o.Entities != nil {
		sel := entity.NewTargetSelection(call.Data)
		if sel.HasAnyTarget() {
			matched = in.o.Entities.ExtractReferenced(sel, true, false).All()
		}
	}
	if len(matched) == 0 {
		return nil
	}
	var out []*Sensor
	for _, s := range all {
		if _, ok := matched[s.EntityID()]; ok {
			out = append(out, s)
		}
	}
	return out
}

func (in *Integration) resetTarget(target string) {
	in.mu.Lock()
	var all []*Sensor
	for _, g := range in.groups {
		all = append(all, g.sensors...)
	}
	in.mu.Unlock()
	for _, s := range all {
		s.Reset(target)
	}
}

func (in *Integration) getSiblings(parentID string) []*Sensor {
	in.mu.Lock()
	defer in.mu.Unlock()
	g := in.groups[parentID]
	if g == nil {
		return nil
	}
	return slices.Clone(g.sensors)
}

func (in *Integration) ensureComponent(domain string, setupFn func(*entity.Manager) *entity.Component) *entity.Component {
	c := in.o.Entities.Component(domain)
	if c == nil {
		c = setupFn(in.o.Entities)
	}
	return c
}

// SetupYAML sets up all meters defined in `utility_meter:` in configuration.yaml.
func (in *Integration) SetupYAML(ctx context.Context) error {
	if in.o.Config == nil || !HasConfig(in.o.Config) {
		return nil
	}
	in.ensureServices()
	raw, _ := in.o.Config.Data.GetStr(Domain)
	validated, err := Check(raw)
	if err != nil {
		return err
	}
	metersDict := validated.(*pyval.Dict)
	if metersDict.Len() == 0 {
		return nil
	}

	sensorComp := in.ensureComponent(sensor.Domain, sensor.Setup)
	sensorPlat := sensorComp.YAMLPlatform(Domain, 0, nil, nil)
	var selectPlat *entity.Platform

	for _, k := range metersDict.Keys() {
		meterSlug, _ := k.(string)
		val, _ := metersDict.Get(k)
		conf := val.(*pyval.Dict)

		tariffs := strListFromDict(conf, ConfTariffs)
		meterName := strFromDict(conf, ConfName)
		if meterName == "" {
			meterName = meterSlug
		}
		meterUID := strFromDict(conf, ConfUniqueID)

		var tariffEntity string
		if len(tariffs) > 0 {
			if selectPlat == nil {
				selComp := in.ensureComponent(selectcomp.Domain, selectcomp.Setup)
				selectPlat = selComp.YAMLPlatform(Domain, 0, nil, nil)
			}
			sel := NewTariffSelect(meterName, tariffs, meterSlug, meterUID)
			if err := selectPlat.AddEntities(ctx, []entity.Entity{sel}, false, nil); err != nil {
				return err
			}
			tariffEntity = selectcomp.Domain + "." + meterSlug
		}

		var offset time.Duration
		if rawOff, ok := conf.GetStr(ConfMeterOffset); ok {
			if td, ok := rawOff.(pyval.TimeDelta); ok {
				offset = td.Duration()
			}
		}

		group := &meterGroup{tariffEntity: tariffEntity}
		in.mu.Lock()
		in.groups[meterSlug] = group
		in.mu.Unlock()

		var ents []entity.Entity
		if len(tariffs) == 0 {
			uid := ""
			if meterUID != "" {
				uid = meterUID + "_single_tariff"
			}
			s := NewSensor(SensorConfig{
				CronPattern:           strFromDict(conf, ConfCronPattern),
				DeltaValues:           boolFromDict(conf, ConfMeterDeltaValues),
				MeterOffset:           offset,
				MeterType:             strFromDict(conf, ConfMeterType),
				Name:                  meterName,
				NetConsumption:        boolFromDict(conf, ConfMeterNetConsumption),
				ParentMeter:           meterSlug,
				PeriodicallyResetting: boolFromDict(conf, ConfMeterPeriodicallyResetting),
				SourceEntity:          strFromDict(conf, ConfSourceSensor),
				UniqueID:              uid,
				AlwaysAvailable:       boolFromDict(conf, ConfSensorAlwaysAvailable),
				Log:                   in.o.Log,
				Siblings:              func() []*Sensor { return in.getSiblings(meterSlug) },
			})
			group.sensors = append(group.sensors, s)
			ents = append(ents, s)
		} else {
			for _, tariff := range tariffs {
				uid := ""
				if meterUID != "" {
					uid = meterUID + "_" + tariff
				}
				sugID := sensor.Domain + "." + slug.Slugify(meterSlug+" "+tariff, "_")
				s := NewSensor(SensorConfig{
					CronPattern:           strFromDict(conf, ConfCronPattern),
					DeltaValues:           boolFromDict(conf, ConfMeterDeltaValues),
					MeterOffset:           offset,
					MeterType:             strFromDict(conf, ConfMeterType),
					Name:                  meterName + " " + tariff,
					NetConsumption:        boolFromDict(conf, ConfMeterNetConsumption),
					ParentMeter:           meterSlug,
					PeriodicallyResetting: boolFromDict(conf, ConfMeterPeriodicallyResetting),
					SourceEntity:          strFromDict(conf, ConfSourceSensor),
					TariffEntity:          tariffEntity,
					Tariff:                tariff,
					HasTariff:             true,
					UniqueID:              uid,
					SuggestedEntityID:     sugID,
					AlwaysAvailable:       boolFromDict(conf, ConfSensorAlwaysAvailable),
					Log:                   in.o.Log,
					Siblings:              func() []*Sensor { return in.getSiblings(meterSlug) },
				})
				group.sensors = append(group.sensors, s)
				ents = append(ents, s)
			}
		}
		if err := sensorPlat.AddEntities(ctx, ents, false, nil); err != nil {
			return err
		}
	}
	return nil
}

// Register registers utility_meter's config/options flow and config-entry setup.
func (in *Integration) Register() {
	ce := in.o.ConfigEntries
	if ce == nil {
		return
	}

	flowMeterTypes := append([]any{"none"}, toAnySlice(MeterTypes)...)

	configSchema := func(_ *configentries.SchemaCommon) *form.Schema {
		return form.New(
			form.Field{Key: schema.Required(ConfName), Value: form.Selector(selector.Must("text", pyval.NewDict()))},
			form.Field{Key: schema.Required(ConfSourceSensor), Value: form.Selector(selector.Must("entity", pyval.DictOf("domain", sensor.Domain)))},
			form.Field{Key: schema.Required(ConfMeterType), Value: form.Selector(selector.Must("select", pyval.DictOf(
				"options", pyval.NewList(flowMeterTypes...),
				"translation_key", ConfMeterType,
			)))},
			form.Field{Key: schema.Default(ConfMeterOffset, int64(0)), Value: form.Selector(selector.Must("number", pyval.DictOf(
				"min", int64(0),
				"max", int64(MaxMeterOffsetDays),
				"mode", "box",
				"unit_of_measurement", "days",
				"translation_key", ConfMeterOffset,
			)))},
			form.Field{Key: schema.Default(ConfTariffs, pyval.NewList()), Value: form.Selector(selector.Must("select", pyval.DictOf(
				"options", pyval.NewList(),
				"custom_value", true,
				"multiple", true,
			)))},
			form.Field{Key: schema.Default(ConfMeterNetConsumption, false), Value: form.Selector(selector.Must("boolean", pyval.NewDict()))},
			form.Field{Key: schema.Default(ConfMeterDeltaValues, false), Value: form.Selector(selector.Must("boolean", pyval.NewDict()))},
			form.Field{Key: schema.Default(ConfMeterPeriodicallyResetting, true), Value: form.Selector(selector.Must("boolean", pyval.NewDict()))},
			form.Field{Key: schema.Default(ConfSensorAlwaysAvailable, false), Value: form.Selector(selector.Must("boolean", pyval.NewDict()))},
		)
	}

	optionsSchema := func(_ *configentries.SchemaCommon) *form.Schema {
		return form.New(
			form.Field{Key: schema.Required(ConfSourceSensor), Value: form.Selector(selector.Must("entity", pyval.DictOf("domain", sensor.Domain)))},
			form.Field{Key: schema.Required(ConfMeterPeriodicallyResetting), Value: form.Selector(selector.Must("boolean", pyval.NewDict()))},
			form.Field{Key: schema.Default(ConfSensorAlwaysAvailable, false), Value: form.Selector(selector.Must("boolean", pyval.NewDict()))},
		)
	}

	sf := &configentries.SchemaFlow{
		Class:         "ConfigFlowHandler",
		Version:       2,
		OptionsReload: true,
		Config: map[string]*configentries.SchemaStep{
			"user": {
				Schema: configSchema,
				Validate: func(_ *configentries.SchemaCommon, input *pyval.Dict) (*pyval.Dict, error) {
					tariffs := strListFromDict(input, ConfTariffs)
					seen := make(map[string]bool, len(tariffs))
					for _, t := range tariffs {
						if seen[t] {
							return nil, &configentries.SchemaFlowError{Msg: "tariffs_not_unique"}
						}
						seen[t] = true
					}
					return input, nil
				},
			},
		},
		Options: map[string]*configentries.SchemaStep{
			"init": {
				Schema: optionsSchema,
			},
		},
		Title: func(options *pyval.Dict) string {
			return strFromDict(options, ConfName)
		},
	}
	fl := sf.Flow()
	fl.MinorVersion = 3

	ce.Register(&configentries.Integration{
		Domain: Domain,
		Flow:   fl,
		Setup: func(ctx context.Context, entry *configentries.Entry) error {
			in.ensureServices()
			tariffs := strListFromDict(entry.Options(), ConfTariffs)
			group := &meterGroup{}
			if len(tariffs) > 0 {
				var tariffEntID string
				if in.o.Entities != nil && in.o.Entities.Registries() != nil && in.o.Entities.Registries().Entities != nil {
					title := entry.Title()
					ent, err := in.o.Entities.Registries().Entities.GetOrCreate(selectcomp.Domain, Domain, entry.EntryID, registry.EntityCreate{
						ObjectIDBase: registry.Set(&title),
					})
					if err == nil && ent != nil {
						tariffEntID = ent.EntityID
					}
				}
				if tariffEntID == "" {
					tariffEntID = selectcomp.Domain + "." + slug.Slugify(entry.Title(), "_")
				}
				group.tariffEntity = tariffEntID
			}
			in.mu.Lock()
			in.groups[entry.EntryID] = group
			in.mu.Unlock()

			if len(tariffs) == 0 {
				return ce.ForwardSetups(ctx, entry, []string{sensor.Domain})
			}
			return ce.ForwardSetups(ctx, entry, []string{selectcomp.Domain, sensor.Domain})
		},
		Unload: func(ctx context.Context, entry *configentries.Entry) error {
			tariffs := strListFromDict(entry.Options(), ConfTariffs)
			plats := []string{sensor.Domain}
			if len(tariffs) > 0 {
				plats = append(plats, selectcomp.Domain)
			}
			ce.UnloadPlatforms(ctx, entry, plats)
			in.mu.Lock()
			delete(in.groups, entry.EntryID)
			in.mu.Unlock()
			return nil
		},
		Platforms: map[string]configentries.PlatformSetup{
			selectcomp.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				tariffs := strListFromDict(entry.Options(), ConfTariffs)
				sel := NewTariffSelect(entry.Title(), tariffs, "", entry.EntryID)
				return p.AddEntities(ctx, []entity.Entity{sel}, false, nil)
			},
			sensor.Domain: func(ctx context.Context, entry *configentries.Entry, p *entity.Platform) error {
				opts := entry.Options()
				srcID := strFromDict(opts, ConfSourceSensor)
				if in.o.Entities != nil && in.o.Entities.Registries() != nil && in.o.Entities.Registries().Entities != nil {
					if ent := in.o.Entities.Registries().Entities.Get(srcID); ent != nil {
						srcID = ent.EntityID
					}
				}
				meterType := strFromDict(opts, ConfMeterType)
				if meterType == "none" {
					meterType = ""
				}
				offsetDays := intFromDict(opts, ConfMeterOffset)
				offset := time.Duration(offsetDays) * 24 * time.Hour
				tariffs := strListFromDict(opts, ConfTariffs)
				entryID := entry.EntryID

				in.mu.Lock()
				group := in.groups[entryID]
				if group == nil {
					group = &meterGroup{}
					in.groups[entryID] = group
				}
				tariffEnt := group.tariffEntity
				group.sensors = nil
				in.mu.Unlock()

				var ents []entity.Entity
				var created []*Sensor
				if len(tariffs) == 0 {
					s := NewSensor(SensorConfig{
						DeltaValues:           boolFromDict(opts, ConfMeterDeltaValues),
						MeterOffset:           offset,
						MeterType:             meterType,
						Name:                  entry.Title(),
						NetConsumption:        boolFromDict(opts, ConfMeterNetConsumption),
						ParentMeter:           entryID,
						PeriodicallyResetting: boolFromDict(opts, ConfMeterPeriodicallyResetting),
						SourceEntity:          srcID,
						TariffEntity:          tariffEnt,
						UniqueID:              entryID,
						AlwaysAvailable:       boolFromDict(opts, ConfSensorAlwaysAvailable),
						Log:                   in.o.Log,
						Siblings:              func() []*Sensor { return in.getSiblings(entryID) },
					})
					created = append(created, s)
					ents = append(ents, s)
				} else {
					for _, tariff := range tariffs {
						s := NewSensor(SensorConfig{
							DeltaValues:           boolFromDict(opts, ConfMeterDeltaValues),
							MeterOffset:           offset,
							MeterType:             meterType,
							Name:                  entry.Title() + " " + tariff,
							NetConsumption:        boolFromDict(opts, ConfMeterNetConsumption),
							ParentMeter:           entryID,
							PeriodicallyResetting: boolFromDict(opts, ConfMeterPeriodicallyResetting),
							SourceEntity:          srcID,
							TariffEntity:          tariffEnt,
							Tariff:                tariff,
							HasTariff:             true,
							UniqueID:              entryID + "_" + tariff,
							AlwaysAvailable:       boolFromDict(opts, ConfSensorAlwaysAvailable),
							Log:                   in.o.Log,
							Siblings:              func() []*Sensor { return in.getSiblings(entryID) },
						})
						created = append(created, s)
						ents = append(ents, s)
					}
				}
				in.mu.Lock()
				group.sensors = created
				in.mu.Unlock()
				return p.AddEntities(ctx, ents, false, nil)
			},
		},
	})
}

// Stop stops all running utility meter sensors.
func (in *Integration) Stop() {
	in.mu.Lock()
	var all []*Sensor
	for _, g := range in.groups {
		all = append(all, g.sensors...)
	}
	in.groups = map[string]*meterGroup{}
	in.mu.Unlock()
	for _, s := range all {
		s.stop()
	}
}

func strFromDict(d *pyval.Dict, key string) string {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func boolFromDict(d *pyval.Dict, key string) bool {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return false
	}
	b, _ := v.(bool)
	return b
}

func intFromDict(d *pyval.Dict, key string) int {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return 0
	}
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	}
	return 0
}

func strListFromDict(d *pyval.Dict, key string) []string {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	list, ok := v.(*pyval.List)
	if !ok {
		return nil
	}
	out := make([]string, 0, len(list.Items))
	for _, it := range list.Items {
		if s, ok := it.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func toAnySlice(ss []string) []any {
	out := make([]any, len(ss))
	for i, s := range ss {
		out[i] = s
	}
	return out
}
