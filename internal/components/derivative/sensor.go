package derivative

import (
	"context"
	"fmt"
	"log/slog"
	"math/big"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/units"
)

// HasPlatform reports whether derivative provides a YAML platform for domain.
func HasPlatform(domain string) bool { return domain == sensor.Domain }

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

// ValidatePlatform validates a `sensor: - platform: derivative` entry.
func ValidatePlatform(cfg *pyval.Dict) (*pyval.Dict, error) {
	validPrefixes := []any{nil, "n", "μ", "m", "k", "M", "G", "T"}
	validTimes := []any{units.TimeSeconds, units.TimeMinutes, units.TimeHours, units.TimeDays}

	base := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("platform"), schema.String),
		schema.F(schema.Optional("entity_namespace"), schema.String),
		schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
		schema.F(schema.Optional(ConfName), schema.String),
		schema.F(schema.Optional(ConfUniqueID), schema.String),
		schema.F(schema.Required(ConfSource), entityIDValidator),
		schema.F(schema.Default(ConfRoundDigits, int64(DefaultRound)), schema.CoerceInt),
		schema.F(schema.Default(ConfUnitPrefix, nil), schema.In(validPrefixes...)),
		schema.F(schema.Default(ConfUnitTime, units.TimeHours), schema.In(validTimes...)),
		schema.F(schema.Optional(ConfUnit), schema.String),
		schema.F(schema.Default(ConfTimeWindow, pyval.TimeDelta{}), schema.TimePeriod),
		schema.F(schema.Optional(ConfMaxSubInterval), schema.TimePeriod),
	)
	v, err := base.Validate(cfg)
	if err != nil {
		return nil, err
	}
	d := v.(*pyval.Dict)
	if raw, ok := d.GetStr(ConfMaxSubInterval); ok && raw != nil {
		if td, ok := raw.(pyval.TimeDelta); ok && td.Duration() <= 0 {
			return nil, schema.Errorf("'max_sub_interval' must be positive")
		}
	}
	return d, nil
}

type derivativeSegment struct {
	start time.Time
	end   time.Time
	value *big.Rat
}

// SensorConfig holds the resolved configuration for a DerivativeSensor.
type SensorConfig struct {
	Name              string
	HasName           bool
	RoundDigits       int
	SourceEntity      string
	TimeWindow        time.Duration
	UnitOfMeasurement *string // explicit YAML unit; nil means derive from source
	UnitPrefix        string
	UnitTime          string
	MaxSubInterval    time.Duration
	UniqueID          string
	Log               *slog.Logger
}

// Sensor implements Home Assistant's DerivativeSensor.
type Sensor struct {
	sensor.RestoreEntity

	cfg SensorConfig

	mu                   sync.Mutex
	nativeValue          any
	unitOfMeasurement    *string
	deviceClass          *string
	available            bool
	stateList            []derivativeSegment
	lastValidState       string
	lastValidTime        time.Time
	hasLastValid         bool
	cancelMaxSubInterval func()
	unsubChange          func()
	unsubReport          func()
	stopped              bool
}

// NewSensor constructs a new DerivativeSensor.
func NewSensor(cfg SensorConfig) *Sensor {
	if cfg.UnitTime == "" {
		cfg.UnitTime = units.TimeHours
	}
	if cfg.UnitPrefix == "\u00b5" {
		cfg.UnitPrefix = "μ"
	}
	name := cfg.Name
	if !cfg.HasName {
		name = cfg.SourceEntity + " derivative"
	}
	stateClass := sensor.StateClassMeasurement
	tkey := "derivative"
	zero := sensor.RoundRatHalfEven(big.NewRat(0, 1), cfg.RoundDigits)

	s := &Sensor{
		cfg:               cfg,
		nativeValue:       zero,
		unitOfMeasurement: cfg.UnitOfMeasurement,
		available:         true,
	}
	s.Attr.Name = entity.Set(&name)
	s.Attr.ShouldPoll = entity.Set(false)
	s.Attr.TranslationKey = entity.Set(&tkey)
	s.AttrStateClass = entity.Set(&stateClass)
	if cfg.UniqueID != "" {
		uid := cfg.UniqueID
		s.Attr.UniqueID = &uid
	}
	return s
}

// Available implements entity.Entity.
func (s *Sensor) Available() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.available
}

// DeviceClass implements entity.Entity.
func (s *Sensor) DeviceClass() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.deviceClass
}

// NativeValue implements sensor.Properties.
func (s *Sensor) NativeValue() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nativeValue
}

// NativeUnitOfMeasurement implements sensor.Properties.
func (s *Sensor) NativeUnitOfMeasurement() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unitOfMeasurement
}

// ExtraStateAttributes implements entity.Entity.
func (s *Sensor) ExtraStateAttributes() *pyval.Dict {
	return pyval.DictOf(AttrSource, s.cfg.SourceEntity)
}

// AddedToHass restores previous state and subscribes to source entity updates.
func (s *Sensor) AddedToHass(ctx context.Context) error {
	if err := s.RestoreEntity.AddedToHass(ctx); err != nil {
		return err
	}

	s.handleRestore()

	h := s.Hass()
	if h == nil {
		return nil
	}

	srcSt := h.States.Get(s.cfg.SourceEntity)
	s.mu.Lock()
	s.deriveAttributesLocked(srcSt)
	if srcSt == nil || srcSt.State == entity.StateUnavailable || srcSt.State == entity.StateUnknown {
		s.available = false
	}
	if s.cfg.MaxSubInterval > 0 {
		s.scheduleMaxSubIntervalLocked(srcSt)
	}
	s.mu.Unlock()

	filter := func(d *pyval.Dict) bool {
		id, _ := d.GetStr("entity_id")
		return strings.EqualFold(pyval.Str(id), s.cfg.SourceEntity)
	}

	unsubChange, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		var oldSt, newSt *core.State
		if v, ok := ev.Data.GetStr("old_state"); ok {
			oldSt, _ = v.(*core.State)
		}
		if v, ok := ev.Data.GetStr("new_state"); ok {
			newSt, _ = v.(*core.State)
		}
		s.onStateChanged(oldSt, newSt)
	}, filter)

	unsubReport, _ := h.Bus.Listen(core.EventStateReported, func(ev *core.Event) {
		var oldTS, newTS time.Time
		if v, ok := ev.Data.GetStr("old_last_reported"); ok {
			oldTS, _ = v.(time.Time)
		}
		if v, ok := ev.Data.GetStr("last_reported"); ok {
			newTS, _ = v.(time.Time)
		}
		var newSt *core.State
		if v, ok := ev.Data.GetStr("new_state"); ok {
			newSt, _ = v.(*core.State)
		}
		s.onStateReported(oldTS, newTS, newSt)
	}, filter)

	s.mu.Lock()
	s.unsubChange = unsubChange
	s.unsubReport = unsubReport
	s.mu.Unlock()
	return nil
}

// WillRemoveFromHass cleans up listeners and timers.
func (s *Sensor) WillRemoveFromHass(_ context.Context) error {
	s.stop()
	return nil
}

func (s *Sensor) stop() {
	s.mu.Lock()
	s.stopped = true
	cancelSub := s.cancelMaxSubInterval
	s.cancelMaxSubInterval = nil
	uc, ur := s.unsubChange, s.unsubReport
	s.unsubChange, s.unsubReport = nil, nil
	s.mu.Unlock()
	if cancelSub != nil {
		cancelSub()
	}
	if uc != nil {
		uc()
	}
	if ur != nil {
		ur()
	}
}

func (s *Sensor) handleRestore() {
	restored := s.LastSensorData()
	lastSt := s.LastState()
	s.mu.Lock()
	defer s.mu.Unlock()
	if restored != nil {
		if s.unitOfMeasurement == nil {
			s.unitOfMeasurement = restored.NativeUnitOfMeasurement
		}
		if restored.NativeValue != nil {
			if r, ok := sensor.ParseRat(pyval.Str(restored.NativeValue)); ok {
				s.nativeValue = sensor.RoundRatHalfEven(r, s.cfg.RoundDigits)
			} else {
				s.nativeValue = nil
			}
		} else {
			s.nativeValue = nil
		}
	}
	if lastSt != nil && lastSt.Attributes != nil {
		if v, ok := lastSt.Attributes.GetStr("device_class"); ok {
			if dc, ok := v.(string); ok {
				s.deviceClass = &dc
			}
		}
	}
}

func (s *Sensor) deriveAttributesLocked(sourceSt *core.State) {
	if sourceSt == nil {
		return
	}
	var sourceClass string
	if sourceSt.Attributes != nil {
		if v, ok := sourceSt.Attributes.GetStr("device_class"); ok {
			if str, ok := v.(string); ok && slices.Contains(sensor.DeviceClasses, str) {
				sourceClass = str
			}
		}
	}
	if s.cfg.UnitOfMeasurement == nil {
		originalUnit := s.unitOfMeasurement
		var sourceUnit string
		if sourceSt.Attributes != nil {
			if v, ok := sourceSt.Attributes.GetStr("unit_of_measurement"); ok {
				sourceUnit, _ = v.(string)
			}
		}
		var uom string
		if (sourceClass == sensor.DeviceClassEnergy || sourceClass == sensor.DeviceClassEnergyStorage) &&
			s.cfg.UnitTime == units.TimeHours && strings.HasSuffix(sourceUnit, "Wh") {
			uom = s.cfg.UnitPrefix + sourceUnit[:len(sourceUnit)-1]
		} else {
			uom = s.cfg.UnitPrefix + sourceUnit + "/" + s.cfg.UnitTime
		}
		s.unitOfMeasurement = &uom
		if !ptrStrEq(originalUnit, s.unitOfMeasurement) {
			s.stateList = nil
			s.nativeValue = sensor.RoundRatHalfEven(big.NewRat(0, 1), s.cfg.RoundDigits)
		}
	}

	s.deviceClass = nil
	if sourceClass != "" {
		if derived, ok := DerivedClass[sourceClass]; ok && s.unitOfMeasurement != nil {
			if allowed, ok := sensor.DeviceClassUnits[derived]; ok && unitAllowed(allowed, *s.unitOfMeasurement) {
				d := derived
				s.deviceClass = &d
			}
		}
	}
}

func unitAllowed(allowed []*string, uom string) bool {
	for _, u := range allowed {
		if u != nil && *u == uom {
			return true
		}
	}
	return false
}

func ptrStrEq(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func (s *Sensor) pruneStateListLocked(currentTime time.Time) {
	kept := s.stateList[:0]
	for _, seg := range s.stateList {
		if currentTime.Sub(seg.end) < s.cfg.TimeWindow {
			kept = append(kept, seg)
		}
	}
	s.stateList = kept
}

func (s *Sensor) calcDerivativeFromStateListLocked(currentTime time.Time) *big.Rat {
	total := big.NewRat(0, 1)
	if s.cfg.TimeWindow <= 0 {
		return total
	}
	winStart := currentTime.Add(-s.cfg.TimeWindow)
	winNS := s.cfg.TimeWindow.Nanoseconds()
	for _, seg := range s.stateList {
		start := seg.start
		if winStart.After(start) {
			start = winStart
		}
		weight := new(big.Rat).SetFrac64(seg.end.Sub(start).Nanoseconds(), winNS)
		term := new(big.Rat).Mul(seg.value, weight)
		total.Add(total, term)
	}
	return total
}

func (s *Sensor) handleInvalidSourceStateLocked(st *core.State) (valid bool, write bool) {
	if st == nil || st.State == entity.StateUnavailable {
		s.available = false
		return false, true
	}
	if _, ok := sensor.ParseRat(st.State); !ok {
		s.available = true
		s.nativeValue = nil
		return false, true
	}
	s.available = true
	return true, false
}

func (s *Sensor) isNativeValueZeroLocked() bool {
	if s.nativeValue == nil {
		return false
	}
	r, ok := sensor.ParseRat(pyval.Str(s.nativeValue))
	return ok && r.Sign() == 0
}

func (s *Sensor) onStateReported(oldTS, newTS time.Time, newSt *core.State) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	cancelSub := s.cancelMaxSubInterval
	s.cancelMaxSubInterval = nil
	s.mu.Unlock()
	if cancelSub != nil {
		cancelSub()
	}

	s.mu.Lock()
	valid, write := s.handleInvalidSourceStateLocked(newSt)
	if !valid {
		s.mu.Unlock()
		if write {
			entity.WriteState(s)
		}
		return
	}
	if s.isNativeValueZeroLocked() {
		s.mu.Unlock()
		return
	}
	s.scheduleMaxSubIntervalLocked(newSt)
	write = s.calcDerivativeLocked(newSt, newSt.State, newTS, oldTS)
	s.mu.Unlock()
	if write {
		entity.WriteState(s)
	}
}

func (s *Sensor) onStateChanged(oldSt, newSt *core.State) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	cancelSub := s.cancelMaxSubInterval
	s.cancelMaxSubInterval = nil
	s.mu.Unlock()
	if cancelSub != nil {
		cancelSub()
	}

	s.mu.Lock()
	valid, write := s.handleInvalidSourceStateLocked(newSt)
	if !valid {
		s.mu.Unlock()
		if write {
			entity.WriteState(s)
		}
		return
	}
	originalUnit := s.unitOfMeasurement
	s.deriveAttributesLocked(newSt)
	if !ptrStrEq(originalUnit, s.unitOfMeasurement) {
		s.mu.Unlock()
		entity.WriteState(s)
		return
	}
	s.scheduleMaxSubIntervalLocked(newSt)
	if oldSt != nil {
		write = s.calcDerivativeLocked(newSt, oldSt.State, newSt.LastUpdated, oldSt.LastReported())
	} else {
		write = true
	}
	s.mu.Unlock()
	if write {
		entity.WriteState(s)
	}
}

func (s *Sensor) calcDerivativeLocked(newSt *core.State, oldValue string, newTS, oldTS time.Time) bool {
	oldRat, ok := sensor.ParseRat(oldValue)
	recoveredFromInvalid := !ok
	if recoveredFromInvalid {
		if s.hasLastValid {
			oldValue = s.lastValidState
			oldTS = s.lastValidTime
			oldRat, ok = sensor.ParseRat(oldValue)
			if !ok {
				return true
			}
		} else {
			return true
		}
	}

	s.pruneStateListLocked(newTS)

	newRat, ok := sensor.ParseRat(newSt.State)
	if !ok {
		return false
	}
	elapsed := newTS.Sub(oldTS)
	if elapsed == 0 {
		return false
	}
	elapsedRat := new(big.Rat).SetFrac64(elapsed.Nanoseconds(), int64(time.Second))
	delta := new(big.Rat).Sub(newRat, oldRat)

	prefixScale := UnitPrefixes[s.cfg.UnitPrefix]
	if prefixScale == nil {
		prefixScale = big.NewRat(1, 1)
	}
	timeScale := UnitTime[s.cfg.UnitTime]
	if timeScale == 0 {
		timeScale = 3600
	}

	// new_derivative = delta / elapsed / unit_prefix * unit_time
	newDeriv := new(big.Rat).Quo(delta, elapsedRat)
	newDeriv.Quo(newDeriv, prefixScale)
	newDeriv.Mul(newDeriv, big.NewRat(timeScale, 1))

	// Drop negative samples for total_increasing sources.
	if newSt.Attributes != nil {
		if sc, ok := newSt.Attributes.GetStr("state_class"); ok && sc == sensor.StateClassTotalIncreasing && newDeriv.Sign() < 0 {
			if recoveredFromInvalid {
				s.stateList = nil
				s.lastValidState = newSt.State
				s.lastValidTime = newTS
				s.hasLastValid = true
				s.nativeValue = sensor.RoundRatHalfEven(big.NewRat(0, 1), s.cfg.RoundDigits)
				return true
			}
			return false
		}
	}

	s.stateList = append(s.stateList, derivativeSegment{
		start: oldTS,
		end:   newTS,
		value: newDeriv,
	})
	s.lastValidState = newSt.State
	s.lastValidTime = newTS
	s.hasLastValid = true

	var deriv *big.Rat
	if elapsed > s.cfg.TimeWindow {
		deriv = newDeriv
	} else {
		deriv = s.calcDerivativeFromStateListLocked(newTS)
	}
	s.nativeValue = sensor.RoundRatHalfEven(deriv, s.cfg.RoundDigits)
	return true
}

func (s *Sensor) scheduleMaxSubIntervalLocked(sourceSt *core.State) {
	if s.cfg.MaxSubInterval <= 0 || sourceSt == nil {
		return
	}
	if _, ok := sensor.ParseRat(sourceSt.State); !ok {
		return
	}
	h := s.Hass()
	if h == nil {
		return
	}
	stCopy := sourceSt
	s.cancelMaxSubInterval = h.CallLater(s.cfg.MaxSubInterval, func(fireTime time.Time) {
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			return
		}
		now := fireTime.UTC()
		s.pruneStateListLocked(now)
		deriv := s.calcDerivativeFromStateListLocked(now)
		s.nativeValue = sensor.RoundRatHalfEven(deriv, s.cfg.RoundDigits)
		if deriv.Sign() != 0 {
			s.scheduleMaxSubIntervalLocked(stCopy)
		}
		s.mu.Unlock()
		entity.WriteState(s)
	})
}

// Options configures the YAML Derivative manager.
type Options struct {
	Entities *entity.Manager
	Load     func() (*config.Config, error)
	Log      *slog.Logger
}

// Integration manages YAML `sensor: - platform: derivative` entities and derivative.reload.
type Integration struct {
	o          Options
	Components []string

	reloadMu sync.Mutex
	mu       sync.Mutex
	sensors  []*Sensor
	platform *entity.Platform
}

// Setup creates the YAML derivative manager and registers derivative.reload.
func Setup(o Options) *Integration {
	if o.Log == nil && o.Entities != nil && o.Entities.Hass() != nil {
		o.Log = o.Entities.Hass().Log
	}
	in := &Integration{o: o}
	if o.Entities != nil && o.Entities.Hass() != nil {
		reloadSchema := schema.NewDict(schema.PreventExtra)
		o.Entities.Hass().Services.Register(Domain, ServiceReload, &core.Service{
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
	}
	return in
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
		if !slices.Contains(in.Components, sensor.Domain) {
			in.Components = append(in.Components, sensor.Domain)
		}
	}
	if full := Domain + "." + sensor.Domain; !slices.Contains(in.Components, full) {
		in.Components = append(in.Components, full)
	}
	in.platform = c.YAMLPlatform(Domain, 0, nil, nil)
	return in.platform
}

// AddPlatform adds a validated `sensor: - platform: derivative` entry.
func (in *Integration) AddPlatform(ctx context.Context, conf *pyval.Dict) error {
	cfg := SensorConfig{
		SourceEntity: strFromDict(conf, ConfSource),
		UniqueID:     strFromDict(conf, ConfUniqueID),
		UnitPrefix:   strFromDict(conf, ConfUnitPrefix),
		UnitTime:     strFromDict(conf, ConfUnitTime),
		RoundDigits:  DefaultRound,
		Log:          in.o.Log,
	}
	if v, ok := conf.GetStr(ConfName); ok && v != nil {
		if str, ok := v.(string); ok {
			cfg.Name = str
			cfg.HasName = true
		}
	}
	if v, ok := conf.GetStr(ConfRoundDigits); ok && v != nil {
		if n, ok := toInt(v); ok {
			cfg.RoundDigits = n
		}
	}
	if v, ok := conf.GetStr(ConfUnit); ok && v != nil {
		if str, ok := v.(string); ok {
			cfg.UnitOfMeasurement = &str
		}
	}
	if v, ok := conf.GetStr(ConfTimeWindow); ok && v != nil {
		if td, ok := v.(pyval.TimeDelta); ok {
			cfg.TimeWindow = td.Duration()
		}
	}
	if v, ok := conf.GetStr(ConfMaxSubInterval); ok && v != nil {
		if td, ok := v.(pyval.TimeDelta); ok {
			cfg.MaxSubInterval = td.Duration()
		}
	}
	s := NewSensor(cfg)
	plat := in.sensorPlatform()
	if err := plat.AddEntities(ctx, []entity.Entity{s}, false, nil); err != nil {
		return err
	}
	in.mu.Lock()
	in.sensors = append(in.sensors, s)
	in.mu.Unlock()
	return nil
}

// Stop cancels all listeners and timers.
func (in *Integration) Stop() {
	in.mu.Lock()
	list := in.sensors
	in.sensors = nil
	in.mu.Unlock()
	for _, s := range list {
		s.stop()
	}
}

// Reload reloads `sensor: - platform: derivative` entries from configuration.yaml.
func (in *Integration) Reload(ctx context.Context) {
	if in.o.Load == nil {
		return
	}
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()
	cfg, err := in.o.Load()
	if err != nil {
		if in.o.Log != nil {
			in.o.Log.Error("derivative reload failed", "err", err)
		}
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
			if in.o.Log != nil {
				in.o.Log.Error(cfg.SchemaErrorAt(err, it.Path, sensor.Domain, ""))
			}
			continue
		}
		if err := in.AddPlatform(ctx, valid); err != nil && in.o.Log != nil {
			in.o.Log.Error("derivative reload add failed", "err", err)
		}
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
