package integration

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
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/units"
)

// HasPlatform reports whether integration provides a YAML platform for domain.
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

// ValidatePlatform validates a `sensor: - platform: integration` entry.
func ValidatePlatform(cfg *pyval.Dict) (*pyval.Dict, error) {
	if cfg != nil {
		if _, hasRemoved := cfg.GetStr(ConfUnitOfMeasurement); hasRemoved {
			return nil, schema.Errorf("The 'unit' option has been removed, please remove it from your configuration")
		}
	}
	validPrefixes := []any{nil, "k", "M", "G", "T"}
	validTimes := []any{units.TimeSeconds, units.TimeMinutes, units.TimeHours, units.TimeDays}
	validMethods := []any{MethodTrapezoidal, MethodLeft, MethodRight}

	base := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("platform"), schema.String),
		schema.F(schema.Optional("entity_namespace"), schema.String),
		schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
		schema.F(schema.Optional(ConfName), schema.String),
		schema.F(schema.Optional(ConfUniqueID), schema.String),
		schema.F(schema.Required(ConfSourceSensor), entityIDValidator),
		schema.F(schema.Default(ConfRoundDigits, int64(DefaultRound)), schema.Any(func(v any) (any, error) {
			if v == nil {
				return nil, nil
			}
			return nil, schema.Errorf("expected None")
		}, schema.CoerceInt)),
		schema.F(schema.Optional(ConfUnitPrefix), schema.In(validPrefixes...)),
		schema.F(schema.Default(ConfUnitTime, units.TimeHours), schema.In(validTimes...)),
		schema.F(schema.Optional(ConfDeviceClass), sensor.DeviceClassesSchema),
		schema.F(schema.Optional(ConfMaxSubInterval), schema.TimePeriod),
		schema.F(schema.Default(ConfMethod, MethodTrapezoidal), schema.In(validMethods...)),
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

type triggerKind int

const (
	triggerStateEvent triggerKind = iota
	triggerTimeElapsed
)

// SensorConfig holds the resolved configuration for an IntegrationSensor.
type SensorConfig struct {
	Method         string
	Name           string
	HasName        bool
	RoundDigits    *int
	SourceEntity   string
	UniqueID       string
	DeviceClass    string
	UnitPrefix     string
	UnitTime       string
	MaxSubInterval time.Duration
	Now            func() time.Time
	Log            *slog.Logger
}

// ExtraStoredData extends sensor.ExtraStoredData with integration-specific fields.
type ExtraStoredData struct {
	sensor.ExtraStoredData
	SourceEntity   *string
	LastValidState *sensor.Decimal
}

// AsDict implements entity.ExtraStoredData.
func (d *ExtraStoredData) AsDict() *pyval.Dict {
	out := d.ExtraStoredData.AsDict()
	_ = out.Set("source_entity", pyval.Ptr(d.SourceEntity))
	if d.LastValidState != nil {
		_ = out.Set("last_valid_state", string(*d.LastValidState))
	} else {
		_ = out.Set("last_valid_state", nil)
	}
	return out
}

func extraStoredDataFromDict(restored *pyval.Dict) *ExtraStoredData {
	base := sensor.ExtraStoredDataFromDict(restored)
	if base == nil {
		return nil
	}
	var src *string
	if v, ok := restored.GetStr("source_entity"); ok {
		if s, ok := v.(string); ok {
			src = &s
		}
	}
	rawLVS, ok := restored.GetStr("last_valid_state")
	if !ok || rawLVS == nil || rawLVS == "" {
		return nil
	}
	lvsStr := pyval.Str(rawLVS)
	if _, ok := sensor.ParseRat(lvsStr); !ok {
		return nil
	}
	dec := sensor.Decimal(lvsStr)
	return &ExtraStoredData{
		ExtraStoredData: *base,
		SourceEntity:    src,
		LastValidState:  &dec,
	}
}

// Sensor implements Home Assistant's IntegrationSensor (Riemann sum integral).
type Sensor struct {
	sensor.RestoreEntity

	cfg SensorConfig

	mu                   sync.Mutex
	state                *big.Rat
	lastValidState       *big.Rat
	unitOfMeasurement    *string
	sourceDeviceClass    *string
	deviceClass          *string
	icon                 *string
	available            bool
	refreshDeviceClass   bool
	lastIntegrationTime  time.Time
	lastIntegrationTrig  triggerKind
	cancelMaxSubInterval func()
	unsubChange          func()
	unsubReport          func()
	stopped              bool
}

// NewSensor constructs a new IntegrationSensor.
func NewSensor(cfg SensorConfig) *Sensor {
	if cfg.Method == "" {
		cfg.Method = MethodTrapezoidal
	}
	if cfg.UnitTime == "" {
		cfg.UnitTime = units.TimeHours
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	name := cfg.Name
	if !cfg.HasName {
		name = cfg.SourceEntity + " integral"
	}
	icon := DefaultIcon
	stateClass := sensor.StateClassTotal
	suggPrec := 2
	if cfg.RoundDigits != nil && *cfg.RoundDigits != 0 {
		suggPrec = *cfg.RoundDigits
	}

	s := &Sensor{
		cfg:                 cfg,
		icon:                &icon,
		available:           true,
		refreshDeviceClass:  true,
		lastIntegrationTime: cfg.Now().UTC(),
		lastIntegrationTrig: triggerStateEvent,
	}
	s.Attr.Name = entity.Set(&name)
	s.Attr.ShouldPoll = entity.Set(false)
	s.AttrStateClass = entity.Set(&stateClass)
	s.AttrSuggestedDisplayPrecision = entity.Set(&suggPrec)
	if cfg.UniqueID != "" {
		uid := cfg.UniqueID
		s.Attr.UniqueID = &uid
	}
	return s
}

func (s *Sensor) nowUTC() time.Time {
	if h := s.Hass(); h != nil && h.Clock != nil {
		return h.Clock.Now().UTC()
	}
	return s.cfg.Now().UTC()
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

// Icon implements entity.Entity.
func (s *Sensor) Icon() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.icon
}

// NativeValue implements sensor.Properties.
func (s *Sensor) NativeValue() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nativeValueLocked()
}

func (s *Sensor) nativeValueLocked() any {
	if s.state == nil {
		return nil
	}
	if s.cfg.RoundDigits != nil && *s.cfg.RoundDigits != 0 {
		return sensor.RoundRatHalfEven(s.state, *s.cfg.RoundDigits)
	}
	return sensor.FormatRatDecimal(s.state)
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

// ExtraRestoreStateData implements entity.ExtraRestoreStater.
func (s *Sensor) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	src := s.cfg.SourceEntity
	var lvs *sensor.Decimal
	if s.lastValidState != nil {
		d := sensor.FormatRatDecimal(s.lastValidState)
		lvs = &d
	}
	return &ExtraStoredData{
		NativeValue:             s.nativeValueLocked(),
		NativeUnitOfMeasurement: s.unitOfMeasurement,
		SourceEntity:            &src,
		LastValidState:          lvs,
	}, nil
}

// AddedToHass restores previous state and subscribes to source entity updates.
func (s *Sensor) AddedToHass(ctx context.Context) error {
	if err := s.RestoreEntity.AddedToHass(ctx); err != nil {
		return err
	}
	if x := s.LastExtraData(); x != nil {
		if restored := extraStoredDataFromDict(x.AsDict()); restored != nil {
			s.mu.Lock()
			if restored.NativeValue != nil && pyval.Str(restored.NativeValue) != "" {
				if r, ok := sensor.ParseRat(pyval.Str(restored.NativeValue)); ok {
					s.state = r
				}
			} else if restored.LastValidState != nil {
				if r, ok := sensor.ParseRat(string(*restored.LastValidState)); ok {
					s.state = r
				}
			}
			if restored.LastValidState != nil {
				if r, ok := sensor.ParseRat(string(*restored.LastValidState)); ok {
					s.lastValidState = r
				}
			}
			s.unitOfMeasurement = restored.NativeUnitOfMeasurement
			s.mu.Unlock()
		}
	}

	h := s.Hass()
	if h == nil {
		return nil
	}

	s.mu.Lock()
	s.lastIntegrationTime = s.nowUTC()
	if st := h.States.Get(s.cfg.SourceEntity); st != nil && st.State != entity.StateUnavailable {
		s.deriveAttributesLocked(st)
	}
	if s.cfg.MaxSubInterval > 0 {
		s.scheduleMaxSubIntervalLocked(h.States.Get(s.cfg.SourceEntity))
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
		s.onStateUpdate(time.Time{}, time.Time{}, oldSt, newSt)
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
		s.onStateUpdate(oldTS, newTS, nil, newSt)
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

func (s *Sensor) onStateUpdate(oldTS, newTS time.Time, oldSt, newSt *core.State) {
	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	var cancelSub func()
	if s.cfg.MaxSubInterval > 0 {
		cancelSub = s.cancelMaxSubInterval
		s.cancelMaxSubInterval = nil
	}
	s.mu.Unlock()
	if cancelSub != nil {
		cancelSub()
	}

	write := s.integrateStateChange(oldTS, newTS, oldSt, newSt)

	if s.cfg.MaxSubInterval > 0 {
		s.mu.Lock()
		if !s.stopped {
			s.lastIntegrationTrig = triggerStateEvent
			s.lastIntegrationTime = s.nowUTC()
			s.scheduleMaxSubIntervalLocked(newSt)
		}
		s.mu.Unlock()
	}

	if write {
		entity.WriteState(s)
	}
}

func (s *Sensor) integrateStateChange(oldTS, newTS time.Time, oldSt, newSt *core.State) bool {
	if newSt == nil {
		return false
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if newSt.State == entity.StateUnavailable {
		s.available = false
		return true
	}

	var oldStateStr string
	if oldSt != nil {
		newTS = newSt.LastUpdated
		oldStateStr = oldSt.State
		oldTS = oldSt.LastReported()
	} else {
		oldStateStr = newSt.State
	}

	s.available = true
	s.deriveAttributesLocked(newSt)

	if oldTS.IsZero() && oldSt == nil {
		return true
	}

	left, right, ok := s.validateStates(oldStateStr, newSt.State)
	if !ok {
		return true
	}

	var elapsed time.Duration
	if s.lastIntegrationTrig == triggerStateEvent {
		elapsed = newTS.Sub(oldTS)
	} else {
		elapsed = newTS.Sub(s.lastIntegrationTime)
	}
	elapsedRat := new(big.Rat).SetFrac64(elapsed.Nanoseconds(), int64(time.Second))
	area := s.calculateAreaTwoStates(elapsedRat, left, right)
	s.updateIntegralLocked(area)
	return true
}

func (s *Sensor) validateStates(leftStr, rightStr string) (*big.Rat, *big.Rat, bool) {
	switch s.cfg.Method {
	case MethodLeft:
		l, ok := sensor.ParseRat(leftStr)
		if !ok {
			return nil, nil, false
		}
		return l, l, true
	case MethodRight:
		r, ok := sensor.ParseRat(rightStr)
		if !ok {
			return nil, nil, false
		}
		return r, r, true
	default: // trapezoidal
		l, ok1 := sensor.ParseRat(leftStr)
		r, ok2 := sensor.ParseRat(rightStr)
		if !ok1 || !ok2 {
			return nil, nil, false
		}
		return l, r, true
	}
}

func (s *Sensor) calculateAreaTwoStates(elapsed, left, right *big.Rat) *big.Rat {
	switch s.cfg.Method {
	case MethodLeft:
		return new(big.Rat).Mul(elapsed, left)
	case MethodRight:
		return new(big.Rat).Mul(elapsed, right)
	default: // trapezoidal: elapsed * (left + right) / 2
		sum := new(big.Rat).Add(left, right)
		sum.Mul(sum, elapsed)
		sum.Quo(sum, big.NewRat(2, 1))
		return sum
	}
}

func (s *Sensor) updateIntegralLocked(area *big.Rat) {
	if h := s.Hass(); h != nil && (h.State() == core.StateStopping || h.State() == core.StateFinalWrite) {
		// Restore data was dumped at homeassistant_stop; later increments
		// cannot be restored and would make the total step backwards.
		return
	}
	prefixScale := UnitPrefixes[s.cfg.UnitPrefix]
	if prefixScale == 0 {
		prefixScale = 1
	}
	timeScale := UnitTime[s.cfg.UnitTime]
	if timeScale == 0 {
		timeScale = 3600
	}
	denom := new(big.Int).Mul(big.NewInt(prefixScale), big.NewInt(timeScale))
	scaled := new(big.Rat).Quo(area, new(big.Rat).SetInt(denom))
	if s.state != nil {
		s.state = new(big.Rat).Add(s.state, scaled)
	} else {
		s.state = scaled
	}
	s.lastValidState = new(big.Rat).Set(s.state)
}

func (s *Sensor) scheduleMaxSubIntervalLocked(sourceSt *core.State) {
	if s.cfg.MaxSubInterval <= 0 || sourceSt == nil {
		return
	}
	valRat, ok := sensor.ParseRat(sourceSt.State)
	if !ok {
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
		elapsed := fireTime.UTC().Sub(s.lastIntegrationTime)
		elapsedRat := new(big.Rat).SetFrac64(elapsed.Nanoseconds(), int64(time.Second))
		s.deriveAttributesLocked(stCopy)
		area := new(big.Rat).Mul(valRat, elapsedRat)
		s.updateIntegralLocked(area)
		s.lastIntegrationTime = s.nowUTC()
		s.lastIntegrationTrig = triggerTimeElapsed
		s.scheduleMaxSubIntervalLocked(stCopy)
		s.mu.Unlock()
		entity.WriteState(s)
	})
}

func (s *Sensor) calculateUnit(sourceUnit string) string {
	suffix := "/" + s.cfg.UnitTime
	var integralUnit string
	if strings.HasSuffix(sourceUnit, suffix) {
		integralUnit = sourceUnit[:len(sourceUnit)-len(suffix)]
	} else {
		integralUnit = sourceUnit + s.cfg.UnitTime
	}
	return s.cfg.UnitPrefix + integralUnit
}

func (s *Sensor) calculateDeviceClass(sourceDC *string, uom *string) *string {
	if uom == nil {
		return nil
	}
	if s.cfg.DeviceClass != "" {
		dc := s.cfg.DeviceClass
		stateClasses := sensor.DeviceClassStateClasses[dc]
		allowedUnits, hasUnits := sensor.DeviceClassUnits[dc]
		if slices.Contains(stateClasses, sensor.StateClassTotal) && (!hasUnits || unitAllowed(allowedUnits, *uom)) {
			return &dc
		}
		if s.cfg.Log != nil {
			s.cfg.Log.Warn("Specified device class is not compatible with derived unit or state class",
				"entity_id", s.EntityID(), "device_class", dc, "unit", *uom)
		}
	}
	if sourceDC == nil || *sourceDC != sensor.DeviceClassPower {
		return nil
	}
	dc := sensor.DeviceClassEnergy
	if allowedUnits, ok := sensor.DeviceClassUnits[dc]; ok && !unitAllowed(allowedUnits, *uom) {
		return nil
	}
	return &dc
}

func unitAllowed(allowed []*string, uom string) bool {
	for _, u := range allowed {
		if u != nil && *u == uom {
			return true
		}
	}
	return false
}

func (s *Sensor) deriveAttributesLocked(sourceSt *core.State) {
	var uom *string
	if sourceSt.Attributes != nil {
		if v, ok := sourceSt.Attributes.GetStr("unit_of_measurement"); ok {
			if str, ok := v.(string); ok {
				u := s.calculateUnit(str)
				uom = &u
			}
		}
	}
	var sourceDC *string
	if sourceSt.Attributes != nil {
		if v, ok := sourceSt.Attributes.GetStr("device_class"); ok {
			if str, ok := v.(string); ok && slices.Contains(sensor.DeviceClasses, str) {
				sourceDC = &str
			}
		}
	}

	if s.refreshDeviceClass || !ptrStrEq(uom, s.unitOfMeasurement) || !ptrStrEq(sourceDC, s.sourceDeviceClass) {
		s.deviceClass = s.calculateDeviceClass(sourceDC, uom)
	}
	s.refreshDeviceClass = false
	s.unitOfMeasurement = uom
	s.sourceDeviceClass = sourceDC

	if s.deviceClass != nil {
		s.icon = nil
	} else {
		ic := DefaultIcon
		s.icon = &ic
	}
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

// Options configures the YAML Integration manager.
type Options struct {
	Entities *entity.Manager
	Log      *slog.Logger
	Now      func() time.Time
}

// Integration manages YAML `sensor: - platform: integration` entities.
type Integration struct {
	o          Options
	Components []string

	mu       sync.Mutex
	sensors  []*Sensor
	platform *entity.Platform
}

// Setup creates the YAML integration manager.
func Setup(o Options) *Integration {
	if o.Log == nil && o.Entities != nil && o.Entities.Hass() != nil {
		o.Log = o.Entities.Hass().Log
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Integration{o: o}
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

// AddPlatform adds a validated `sensor: - platform: integration` entry.
func (in *Integration) AddPlatform(ctx context.Context, conf *pyval.Dict) error {
	cfg := SensorConfig{
		Method:       strFromDict(conf, ConfMethod),
		SourceEntity: strFromDict(conf, ConfSourceSensor),
		UniqueID:     strFromDict(conf, ConfUniqueID),
		DeviceClass:  strFromDict(conf, ConfDeviceClass),
		UnitPrefix:   strFromDict(conf, ConfUnitPrefix),
		UnitTime:     strFromDict(conf, ConfUnitTime),
		Now:          in.o.Now,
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
			cfg.RoundDigits = &n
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
