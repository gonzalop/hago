package trend

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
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

var sensorDict = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required(ConfEntityID), entityIDValidator),
	schema.F(schema.Optional(ConfAttribute), schema.String),
	schema.F(schema.Optional(ConfDeviceClass), binarysensor.DeviceClassesSchema),
	schema.F(schema.Optional(ConfFriendlyName), schema.String),
	schema.F(schema.Default(ConfInvert, false), schema.Boolean),
	schema.F(schema.Default(ConfMaxSamples, int64(DefaultMaxSamples)), schema.PositiveInt),
	schema.F(schema.Default(ConfMinGradient, DefaultMinGradient), schema.CoerceFloat),
	schema.F(schema.Default(ConfSampleDuration, int64(DefaultSampleDuration)), schema.PositiveInt),
	schema.F(schema.Default(ConfMinSamples, int64(DefaultMinSamples)), schema.PositiveInt),
	schema.F(schema.Optional(ConfUniqueID), schema.String),
)

func sensorValidator(v any) (any, error) {
	res, err := sensorDict.Validate(v)
	if err != nil {
		return nil, err
	}
	d := res.(*pyval.Dict)
	minS, okMin := toIntFromDict(d, ConfMinSamples)
	maxS, okMax := toIntFromDict(d, ConfMaxSamples)
	if okMin && okMax && maxS < minS {
		return nil, schema.Errorf("min_samples must be smaller than or equal to max_samples")
	}
	return d, nil
}

var platformSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("platform"), schema.String),
	schema.F(schema.Optional("entity_namespace"), schema.String),
	schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
	schema.F(schema.Required(ConfSensors), schema.KeyedBy(schema.Slug, sensorValidator)),
)

// ValidatePlatform validates a YAML `binary_sensor: - platform: trend` block.
func ValidatePlatform(raw *pyval.Dict) (*pyval.Dict, error) {
	v, err := platformSchema.Validate(raw)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// SensorConfig configures a SensorTrend.
type SensorConfig struct {
	Name           string
	EntityID       string
	Attribute      string
	Invert         bool
	SampleDuration int
	MinGradient    float64
	MinSamples     int
	MaxSamples     int
	DeviceClass    string
	UniqueID       string
	SensorEntityID string
	Log            *slog.Logger
}

type sample struct {
	ts  float64
	val float64
}

// Sensor implements HA's SensorTrend binary sensor.
type Sensor struct {
	binarysensor.Entity
	entity.Restore

	entityID       string
	attribute      string
	invert         bool
	sampleDuration int
	minGradient    float64
	minSamples     int
	maxSamples     int
	log            *slog.Logger

	mu        sync.Mutex
	samples   []sample
	gradient  float64
	isOn      *bool
	available bool
	unsub     func()
}

// NewSensor constructs a SensorTrend.
func NewSensor(cfg SensorConfig) *Sensor {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.MaxSamples < 1 {
		cfg.MaxSamples = DefaultMaxSamples
	}
	s := &Sensor{
		entityID:       cfg.EntityID,
		attribute:      cfg.Attribute,
		invert:         cfg.Invert,
		sampleDuration: cfg.SampleDuration,
		minGradient:    cfg.MinGradient,
		minSamples:     cfg.MinSamples,
		maxSamples:     cfg.MaxSamples,
		log:            cfg.Log,
		available:      true,
	}
	s.Attr.ShouldPoll = entity.Set(false)
	name := cfg.Name
	s.Attr.Name = entity.Set(&name)
	if cfg.DeviceClass != "" {
		dc := cfg.DeviceClass
		s.Attr.DeviceClass = entity.Set(&dc)
	}
	if cfg.UniqueID != "" {
		uid := cfg.UniqueID
		s.Attr.UniqueID = &uid
	}
	if cfg.SensorEntityID != "" {
		s.SetEntityID(cfg.SensorEntityID)
	}
	return s
}

// AddedToHass subscribes to source entity state changes and restores previous state.
func (s *Sensor) AddedToHass(_ context.Context) error {
	h := s.Hass()
	if h == nil {
		return nil
	}

	unsub, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		if ev.Data == nil {
			return
		}
		var ns *core.State
		if raw, ok := ev.Data.GetStr("new_state"); ok {
			ns, _ = raw.(*core.State)
		}
		if ns == nil {
			return
		}
		s.onStateChange(h, ns)
	}, func(d *pyval.Dict) bool {
		if d == nil {
			return false
		}
		eid, _ := d.GetStr("entity_id")
		return eid == s.entityID
	})

	s.mu.Lock()
	s.unsub = unsub
	s.mu.Unlock()
	s.OnRemove(func() { s.stop() })

	if last := s.LastState(); last != nil {
		if last.State != entity.StateUnknown && last.State != entity.StateUnavailable {
			on := last.State == "on"
			s.mu.Lock()
			s.isOn = &on
			s.mu.Unlock()
		}
	}
	return nil
}

func (s *Sensor) stop() {
	s.mu.Lock()
	unsub := s.unsub
	s.unsub = nil
	s.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func (s *Sensor) onStateChange(h *core.Hass, ns *core.State) {
	var raw any
	if s.attribute != "" {
		if ns.Attributes != nil {
			raw, _ = ns.Attributes.GetStr(s.attribute)
		}
	} else {
		raw = ns.State
	}

	if str, ok := raw.(string); ok && (str == entity.StateUnknown || str == entity.StateUnavailable) {
		s.mu.Lock()
		s.available = false
		s.mu.Unlock()
		s.update(h)
		entity.WriteState(s)
		return
	}

	val, ok := parseNumeric(raw)
	if !ok {
		s.log.Error("Error processing sensor state change",
			"entity_id", s.entityID,
			"attribute", s.attribute,
			"state", ns.State)
		return
	}

	ts := float64(ns.LastUpdated.UTC().UnixNano()) / 1e9

	s.mu.Lock()
	s.available = true
	s.samples = append(s.samples, sample{ts: ts, val: val})
	if len(s.samples) > s.maxSamples {
		s.samples = s.samples[len(s.samples)-s.maxSamples:]
	}
	s.mu.Unlock()

	s.update(h)
	entity.WriteState(s)
}

func (s *Sensor) update(h *core.Hass) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.sampleDuration > 0 {
		cutoff := float64(h.Now().UTC().UnixNano())/1e9 - float64(s.sampleDuration)
		idx := 0
		for idx < len(s.samples) && s.samples[idx].ts < cutoff {
			idx++
		}
		if idx > 0 {
			s.samples = s.samples[idx:]
		}
	}

	if len(s.samples) < s.minSamples {
		return
	}

	s.gradient = calcGradient(s.samples)
	on := math.Abs(s.gradient) > math.Abs(s.minGradient) &&
		math.Copysign(s.gradient, s.minGradient) == s.gradient
	if s.invert {
		on = !on
	}
	s.isOn = &on
}

// calcGradient computes the linear regression slope (matching numpy.polyfit(t, v, 1)[0]).
func calcGradient(samples []sample) float64 {
	n := float64(len(samples))
	if n < 2 {
		return 0.0
	}
	var sumT, sumV float64
	for _, sm := range samples {
		sumT += sm.ts
		sumV += sm.val
	}
	meanT := sumT / n
	meanV := sumV / n
	var num, den float64
	for _, sm := range samples {
		dt := sm.ts - meanT
		dv := sm.val - meanV
		num += dt * dv
		den += dt * dt
	}
	if den == 0 {
		return 0.0
	}
	return num / den
}

// Available implements entity.Entity.
func (s *Sensor) Available() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.available
}

// IsOn implements binarysensor.Entity.
func (s *Sensor) IsOn() *bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.isOn == nil {
		return nil
	}
	v := *s.isOn
	return &v
}

// ExtraStateAttributes implements entity.Entity.
func (s *Sensor) ExtraStateAttributes() *pyval.Dict {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := pyval.NewDict()
	d.Set(AttrEntityID, s.entityID)
	d.Set(AttrGradient, s.gradient)
	d.Set(AttrInvert, s.invert)
	d.Set(AttrMinGradient, s.minGradient)
	d.Set(AttrSampleCount, int64(len(s.samples)))
	d.Set(AttrSampleDuration, int64(s.sampleDuration))
	return d
}

// Integration manages YAML-configured trend binary sensors and the trend.reload service.
type Integration struct {
	o        Options
	mu       sync.Mutex
	reloadMu sync.Mutex
	once     sync.Once
	platform *entity.Platform
	sensors  []*Sensor
}

// Options configures the trend YAML integration.
type Options struct {
	Hass     *core.Hass
	Entities *entity.Manager
	Load     func() (*config.Config, error)
	Log      *slog.Logger
}

// New constructs a trend Integration.
func New(o Options) *Integration {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Integration{o: o}
}

func (in *Integration) ensureReloadService() {
	in.once.Do(func() {
		if in.o.Hass == nil {
			return
		}
		reloadSchema := schema.NewDict(schema.PreventExtra)
		in.o.Hass.Services.Register(Domain, "reload", &core.Service{
			Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
				v, err := reloadSchema.Validate(data)
				if err != nil {
					return nil, err
				}
				return v.(*pyval.Dict), nil
			},
			Handler: func(ctx context.Context, _ *core.ServiceCall) (*pyval.Dict, error) {
				in.Reload(ctx)
				return nil, nil
			},
		})
	})
}

func (in *Integration) binarySensorPlatform() *entity.Platform {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.platform != nil {
		return in.platform
	}
	c := in.o.Entities.Component(binarysensor.Domain)
	if c == nil {
		c = binarysensor.Setup(in.o.Entities)
	}
	in.platform = c.YAMLPlatform(Domain, 0, nil, nil)
	return in.platform
}

// AddPlatform adds a validated YAML binary_sensor platform entry.
func (in *Integration) AddPlatform(ctx context.Context, valid *pyval.Dict) error {
	in.ensureReloadService()
	rawSensors, ok := valid.GetStr(ConfSensors)
	if !ok {
		return nil
	}
	sensorsDict, ok := rawSensors.(*pyval.Dict)
	if !ok {
		return nil
	}

	var added []entity.Entity
	var tracked []*Sensor
	for i := range sensorsDict.Len() {
		k, v := sensorsDict.At(i)
		slug, ok := k.(string)
		if !ok {
			continue
		}
		sc, ok := v.(*pyval.Dict)
		if !ok {
			continue
		}
		name := strFromDict(sc, ConfFriendlyName)
		if name == "" {
			name = slug
		}
		invert := false
		if raw, ok := sc.GetStr(ConfInvert); ok {
			if b, ok := raw.(bool); ok {
				invert = b
			}
		}
		sampleDuration, _ := toIntFromDict(sc, ConfSampleDuration)
		minSamples, ok := toIntFromDict(sc, ConfMinSamples)
		if !ok {
			minSamples = DefaultMinSamples
		}
		maxSamples, ok := toIntFromDict(sc, ConfMaxSamples)
		if !ok {
			maxSamples = DefaultMaxSamples
		}
		minGradient := DefaultMinGradient
		if raw, ok := sc.GetStr(ConfMinGradient); ok {
			if f, ok := toFloat(raw); ok {
				minGradient = f
			}
		}
		eid := generateEntityID(in.o.Hass, binarysensor.Domain, slug)
		s := NewSensor(SensorConfig{
			Name:           name,
			EntityID:       strFromDict(sc, ConfEntityID),
			Attribute:      strFromDict(sc, ConfAttribute),
			Invert:         invert,
			SampleDuration: sampleDuration,
			MinGradient:    minGradient,
			MinSamples:     minSamples,
			MaxSamples:     maxSamples,
			DeviceClass:    strFromDict(sc, ConfDeviceClass),
			UniqueID:       strFromDict(sc, ConfUniqueID),
			SensorEntityID: eid,
			Log:            in.o.Log,
		})
		added = append(added, s)
		tracked = append(tracked, s)
	}

	plat := in.binarySensorPlatform()
	if err := plat.AddEntities(ctx, added, false, nil); err != nil {
		return err
	}
	in.mu.Lock()
	in.sensors = append(in.sensors, tracked...)
	in.mu.Unlock()
	return nil
}

// Reload reloads YAML-configured trend binary sensors.
func (in *Integration) Reload(ctx context.Context) {
	if in.o.Load == nil {
		return
	}
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()
	cfg, err := in.o.Load()
	if err != nil {
		in.o.Log.Error("trend reload failed", "err", err)
		return
	}
	in.mu.Lock()
	old := in.sensors
	plat := in.platform
	in.sensors = nil
	in.mu.Unlock()

	for _, s := range old {
		s.stop()
		if plat != nil {
			if id := s.EntityBase().EntityID(); id != "" {
				plat.RemoveEntity(ctx, id)
			}
		}
	}

	for _, it := range cfg.PerPlatform(binarysensor.Domain) {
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
			in.o.Log.Error(cfg.SchemaErrorAt(err, it.Path, binarysensor.Domain, ""))
			continue
		}
		if err := in.AddPlatform(ctx, valid); err != nil {
			in.o.Log.Error("trend reload add failed", "err", err)
		}
	}
}

func generateEntityID(h *core.Hass, domain, slug string) string {
	base := domain + "." + slug
	if h == nil || h.States.Get(base) == nil {
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s_%d", base, i)
		if h.States.Get(cand) == nil {
			return cand
		}
	}
}

func parseNumeric(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	}
	return 0, false
}

func strFromDict(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func toIntFromDict(d *pyval.Dict, key string) (int, bool) {
	if d == nil {
		return 0, false
	}
	raw, ok := d.GetStr(key)
	if !ok || raw == nil {
		return 0, false
	}
	return toInt(raw)
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	}
	return 0, false
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}
