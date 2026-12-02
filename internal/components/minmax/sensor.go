package minmax

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

func entityIDsValidator(v any) (any, error) {
	list, err := schema.EnsureList(v)
	if err != nil {
		return nil, err
	}
	l, ok := list.(*pyval.List)
	if !ok {
		return nil, schema.Errorf("expected a list of entity IDs")
	}
	out := make([]any, 0, len(l.Items))
	for _, it := range l.Items {
		s, err := schema.String(it)
		if err != nil {
			return nil, err
		}
		for part := range strings.SplitSeq(s.(string), ",") {
			id := strings.ToLower(strings.TrimSpace(part))
			if !core.ValidEntityID(id) {
				return nil, schema.Errorf(fmt.Sprintf("Entity ID %s is an invalid entity ID", id))
			}
			out = append(out, id)
		}
	}
	return pyval.NewList(out...), nil
}

var platformSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("platform"), schema.String),
	schema.F(schema.Optional("entity_namespace"), schema.String),
	schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
	schema.F(schema.Default(ConfType, DefaultType), schema.All(schema.String, schema.InStr(sensorTypes...))),
	schema.F(schema.Optional(ConfName), schema.String),
	schema.F(schema.Required(ConfEntityIDs), entityIDsValidator),
	schema.F(schema.Default(ConfRoundDigits, int64(DefaultRoundDigits)), schema.CoerceInt),
	schema.F(schema.Optional(ConfUniqueID), schema.String),
)

// ValidatePlatform validates a YAML `sensor: - platform: min_max` block.
func ValidatePlatform(raw *pyval.Dict) (*pyval.Dict, error) {
	v, err := platformSchema.Validate(raw)
	if err != nil {
		return nil, err
	}
	return v.(*pyval.Dict), nil
}

// SensorConfig configures a MinMaxSensor.
type SensorConfig struct {
	EntityIDs   []string
	Name        string
	SensorType  string
	RoundDigits int
	UniqueID    string
	Log         *slog.Logger
}

type sampleVal struct {
	known bool
	val   float64
}

// Sensor implements HA's MinMaxSensor.
type Sensor struct {
	sensor.Entity

	entityIDs   []string
	sensorType  string
	roundDigits int
	log         *slog.Logger

	mu                sync.Mutex
	unitOfMeasurement *string
	unitMismatch      bool
	minValue          *float64
	maxValue          *float64
	mean              *float64
	last              *float64
	median            *float64
	rangeVal          *float64
	sum               *float64
	minEntityID       *string
	maxEntityID       *string
	lastEntityID      *string
	states            map[string]sampleVal
	unsub             func()
}

// NewSensor builds a MinMaxSensor.
func NewSensor(cfg SensorConfig) *Sensor {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	s := &Sensor{
		entityIDs:   slices.Clone(cfg.EntityIDs),
		sensorType:  cfg.SensorType,
		roundDigits: cfg.RoundDigits,
		log:         cfg.Log,
		states:      make(map[string]sampleVal, len(cfg.EntityIDs)),
	}
	ic := Icon
	s.Attr.Icon = entity.Set(&ic)
	s.Attr.ShouldPoll = entity.Set(false)
	sc := sensor.StateClassMeasurement
	s.AttrStateClass = entity.Set(&sc)
	name := cfg.Name
	if name == "" {
		name = capitalize(cfg.SensorType + " sensor")
	}
	s.Attr.Name = entity.Set(&name)
	if cfg.UniqueID != "" {
		uid := cfg.UniqueID
		s.Attr.UniqueID = &uid
	}
	return s
}

func capitalize(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + strings.ToLower(s[1:])
}

// AddedToHass subscribes to source entity state changes and replays initial states.
func (s *Sensor) AddedToHass(_ context.Context) error {
	h := s.Hass()
	if h == nil {
		return nil
	}

	watched := make(map[string]struct{}, len(s.entityIDs))
	for _, id := range s.entityIDs {
		watched[id] = struct{}{}
	}

	unsub, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		if ev.Data == nil {
			return
		}
		eid, ok := ev.Data.GetStr("entity_id")
		if !ok {
			return
		}
		id, ok := eid.(string)
		if !ok {
			return
		}
		var ns *core.State
		if raw, ok := ev.Data.GetStr("new_state"); ok {
			ns, _ = raw.(*core.State)
		}
		s.onStateChange(id, ns, true)
	}, func(d *pyval.Dict) bool {
		if d == nil {
			return false
		}
		eid, _ := d.GetStr("entity_id")
		id, _ := eid.(string)
		_, ok := watched[id]
		return ok
	})

	s.mu.Lock()
	s.unsub = unsub
	s.mu.Unlock()
	s.OnRemove(func() { s.stop() })

	// Replay current states of source entities.
	for _, id := range s.entityIDs {
		st := h.States.Get(id)
		s.onStateChange(id, st, false)
	}
	s.updateDeviceClass(h)
	s.mu.Lock()
	s.calcValuesLocked()
	s.mu.Unlock()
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

func (s *Sensor) onStateChange(entityID string, ns *core.State, updateState bool) {
	s.mu.Lock()
	if ns == nil || ns.State == "" || ns.State == entity.StateUnknown || ns.State == entity.StateUnavailable {
		s.states[entityID] = sampleVal{known: false}
		if !updateState {
			s.mu.Unlock()
			return
		}
		s.calcValuesLocked()
		s.mu.Unlock()
		entity.WriteState(s)
		return
	}

	var uom *string
	if ns.Attributes != nil {
		if raw, ok := ns.Attributes.GetStr("unit_of_measurement"); ok {
			if str, ok := raw.(string); ok {
				uom = &str
			}
		}
	}
	if s.unitOfMeasurement == nil && uom != nil {
		u := *uom
		s.unitOfMeasurement = &u
	}
	if !strPtrEqual(s.unitOfMeasurement, uom) {
		s.log.Warn("Units of measurement do not match", "entity_id", s.EntityID())
		s.unitMismatch = true
	}

	if v, err := strconv.ParseFloat(ns.State, 64); err == nil && !math.IsNaN(v) && !math.IsInf(v, 0) {
		s.states[entityID] = sampleVal{known: true, val: v}
		lv := v
		s.last = &lv
		idCopy := entityID
		s.lastEntityID = &idCopy
	} else {
		s.log.Warn("Unable to store state. Only numerical states are supported", "entity_id", entityID, "state", ns.State)
	}

	if !updateState {
		s.mu.Unlock()
		return
	}
	s.calcValuesLocked()
	s.mu.Unlock()
	entity.WriteState(s)
}

func (s *Sensor) updateDeviceClass(h *core.Hass) {
	if len(s.entityIDs) == 0 {
		return
	}
	var first string
	for i, id := range s.entityIDs {
		dc := getDeviceClass(h, id)
		if dc == "" {
			return
		}
		if i == 0 {
			first = dc
		} else if dc != first {
			return
		}
	}
	if !slices.Contains(sensor.DeviceClasses, first) {
		return
	}
	if allowed, ok := sensor.DeviceClassStateClasses[first]; ok {
		if !slices.Contains(allowed, sensor.StateClassMeasurement) {
			return
		}
	}
	dc := first
	s.Attr.DeviceClass = entity.Set(&dc)
}

func getDeviceClass(h *core.Hass, entityID string) string {
	if st := h.States.Get(entityID); st != nil && st.Attributes != nil {
		if raw, ok := st.Attributes.GetStr("device_class"); ok {
			if s, ok := raw.(string); ok && s != "" {
				return s
			}
		}
	}
	return ""
}

func (s *Sensor) calcValuesLocked() {
	type entry struct {
		id  string
		val sampleVal
	}
	vals := make([]entry, 0, len(s.entityIDs))
	for _, id := range s.entityIDs {
		if sv, ok := s.states[id]; ok {
			vals = append(vals, entry{id: id, val: sv})
		}
	}

	var minV, maxV *float64
	var minID, maxID *string
	known := make([]float64, 0, len(vals))
	for _, e := range vals {
		if !e.val.known {
			continue
		}
		known = append(known, e.val.val)
		if minV == nil || *minV > e.val.val {
			v := e.val.val
			id := e.id
			minV, minID = &v, &id
		}
		if maxV == nil || *maxV < e.val.val {
			v := e.val.val
			id := e.id
			maxV, maxID = &v, &id
		}
	}
	s.minValue, s.minEntityID = minV, minID
	s.maxValue, s.maxEntityID = maxV, maxID

	if len(known) == 0 {
		s.mean = nil
		s.median = nil
		s.rangeVal = nil
	} else {
		var total float64
		for _, v := range known {
			total += v
		}
		mean := roundFloatHalfEven(total/float64(len(known)), s.roundDigits)
		s.mean = &mean

		sorted := slices.Clone(known)
		slices.Sort(sorted)
		var med float64
		mid := len(sorted) / 2
		if len(sorted)%2 == 1 {
			med = sorted[mid]
		} else {
			med = (sorted[mid-1] + sorted[mid]) / 2.0
		}
		med = roundFloatHalfEven(med, s.roundDigits)
		s.median = &med

		rng := roundFloatHalfEven(sorted[len(sorted)-1]-sorted[0], s.roundDigits)
		s.rangeVal = &rng
	}

	var sumTotal float64
	sumValid := true
	for _, e := range vals {
		if !e.val.known {
			sumValid = false
			break
		}
		sumTotal += e.val.val
	}
	if sumValid {
		sv := roundFloatHalfEven(sumTotal, s.roundDigits)
		s.sum = &sv
	} else {
		s.sum = nil
	}
}

func roundFloatHalfEven(v float64, digits int) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return v
	}
	scale := math.Pow10(digits)
	if math.IsInf(scale, 0) || scale == 0 {
		return v
	}
	return math.RoundToEven(v*scale) / scale
}

func strPtrEqual(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// NativeValue implements sensor.Entity.
func (s *Sensor) NativeValue() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unitMismatch {
		return nil
	}
	var p *float64
	switch s.sensorType {
	case TypeMin:
		p = s.minValue
	case TypeMax:
		p = s.maxValue
	case TypeMean:
		p = s.mean
	case TypeMedian:
		p = s.median
	case TypeLast:
		p = s.last
	case TypeRange:
		p = s.rangeVal
	case TypeSum:
		p = s.sum
	}
	if p == nil {
		return nil
	}
	return *p
}

// NativeUnitOfMeasurement implements sensor.Entity.
func (s *Sensor) NativeUnitOfMeasurement() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.unitMismatch {
		errUnit := "ERR"
		return &errUnit
	}
	if s.unitOfMeasurement == nil {
		return nil
	}
	u := *s.unitOfMeasurement
	return &u
}

// ExtraStateAttributes implements entity.Entity.
func (s *Sensor) ExtraStateAttributes() *pyval.Dict {
	s.mu.Lock()
	defer s.mu.Unlock()
	ids := make([]any, len(s.entityIDs))
	for i, id := range s.entityIDs {
		ids[i] = id
	}
	d := pyval.NewDict()
	d.Set(AttrEntityID, pyval.NewList(ids...))
	switch s.sensorType {
	case TypeMin:
		if s.minEntityID != nil {
			d.Set(AttrMinEntityID, *s.minEntityID)
		} else {
			d.Set(AttrMinEntityID, nil)
		}
	case TypeMax:
		if s.maxEntityID != nil {
			d.Set(AttrMaxEntityID, *s.maxEntityID)
		} else {
			d.Set(AttrMaxEntityID, nil)
		}
	case TypeLast:
		if s.lastEntityID != nil {
			d.Set(AttrLastEntityID, *s.lastEntityID)
		} else {
			d.Set(AttrLastEntityID, nil)
		}
	}
	return d
}

// Integration manages YAML-configured min_max sensors and the min_max.reload service.
type Integration struct {
	o        Options
	mu       sync.Mutex
	reloadMu sync.Mutex
	once     sync.Once
	platform *entity.Platform
	sensors  []*Sensor
}

// Options configures the min_max YAML integration.
type Options struct {
	Hass     *core.Hass
	Entities *entity.Manager
	Load     func() (*config.Config, error)
	Log      *slog.Logger
}

// New constructs a min_max Integration.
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

func (in *Integration) sensorPlatform() *entity.Platform {
	in.mu.Lock()
	defer in.mu.Unlock()
	if in.platform != nil {
		return in.platform
	}
	c := in.o.Entities.Component(sensor.Domain)
	if c == nil {
		c = sensor.Setup(in.o.Entities)
	}
	in.platform = c.YAMLPlatform(Domain, 0, nil, nil)
	return in.platform
}

// AddPlatform adds a validated YAML sensor platform entry.
func (in *Integration) AddPlatform(ctx context.Context, valid *pyval.Dict) error {
	in.ensureReloadService()
	var entityIDs []string
	if raw, ok := valid.GetStr(ConfEntityIDs); ok {
		if list, ok := raw.(*pyval.List); ok {
			for _, it := range list.Items {
				if s, ok := it.(string); ok {
					entityIDs = append(entityIDs, s)
				}
			}
		}
	}
	roundDigits := DefaultRoundDigits
	if raw, ok := valid.GetStr(ConfRoundDigits); ok {
		if n, ok := toInt(raw); ok {
			roundDigits = n
		}
	}
	s := NewSensor(SensorConfig{
		EntityIDs:   entityIDs,
		Name:        strFromDict(valid, ConfName),
		SensorType:  strFromDict(valid, ConfType),
		RoundDigits: roundDigits,
		UniqueID:    strFromDict(valid, ConfUniqueID),
		Log:         in.o.Log,
	})

	plat := in.sensorPlatform()
	if err := plat.AddEntities(ctx, []entity.Entity{s}, false, nil); err != nil {
		return err
	}
	in.mu.Lock()
	in.sensors = append(in.sensors, s)
	in.mu.Unlock()
	return nil
}

// Reload reloads YAML-configured min_max sensors.
func (in *Integration) Reload(ctx context.Context) {
	if in.o.Load == nil {
		return
	}
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()
	cfg, err := in.o.Load()
	if err != nil {
		in.o.Log.Error("min_max reload failed", "err", err)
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

	for _, it := range cfg.PerPlatform(sensor.Domain) {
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
			in.o.Log.Error(cfg.SchemaErrorAt(err, it.Path, sensor.Domain, ""))
			continue
		}
		if err := in.AddPlatform(ctx, valid); err != nil {
			in.o.Log.Error("min_max reload add failed", "err", err)
		}
	}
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
