package utilitymeter

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// SensorConfig configures a UtilityMeterSensor.
type SensorConfig struct {
	CronPattern           string
	DeltaValues           bool
	MeterOffset           time.Duration
	MeterType             string
	Name                  string
	NetConsumption        bool
	ParentMeter           string
	PeriodicallyResetting bool
	SourceEntity          string
	TariffEntity          string
	Tariff                string
	HasTariff             bool
	UniqueID              string
	SuggestedEntityID     string
	AlwaysAvailable       bool
	Log                   *slog.Logger
	Siblings              func() []*Sensor
}

// ExtraStoredData extends sensor.ExtraStoredData for UtilityMeterSensor.
type ExtraStoredData struct {
	sensor.ExtraStoredData
	LastPeriod       string
	LastReset        *pyval.DateTime
	LastValidState   *string
	Status           string
	InputDeviceClass *string
}

// AsDict implements entity.ExtraStoredData.
func (d *ExtraStoredData) AsDict() *pyval.Dict {
	out := d.ExtraStoredData.AsDict()
	_ = out.Set("last_period", d.LastPeriod)
	if d.LastReset != nil {
		_ = out.Set("last_reset", d.LastReset.IsoFormat("T"))
	} else {
		_ = out.Set("last_reset", nil)
	}
	if d.LastValidState != nil {
		_ = out.Set("last_valid_state", *d.LastValidState)
	} else {
		_ = out.Set("last_valid_state", nil)
	}
	_ = out.Set("status", d.Status)
	if d.InputDeviceClass != nil {
		_ = out.Set("input_device_class", *d.InputDeviceClass)
	} else {
		_ = out.Set("input_device_class", "None")
	}
	return out
}

func extraStoredDataFromDict(restored *pyval.Dict) *ExtraStoredData {
	base := sensor.ExtraStoredDataFromDict(restored)
	if base == nil {
		return nil
	}
	rawLP, ok1 := restored.GetStr("last_period")
	rawLR, ok2 := restored.GetStr("last_reset")
	rawSt, ok3 := restored.GetStr("status")
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	lpStr, ok := rawLP.(string)
	if !ok {
		return nil
	}
	if _, ok := parseDec(lpStr); !ok {
		return nil
	}
	var lastReset *pyval.DateTime
	if s, ok := rawLR.(string); ok {
		if dt, ok := dtutil.ParseDatetime(s); ok {
			lastReset = &dt
		}
	}
	var lvs *string
	if v, ok := restored.GetStr("last_valid_state"); ok && v != nil && v != "" {
		s := pyval.Str(v)
		if _, ok := parseDec(s); !ok {
			return nil
		}
		lvs = &s
	}
	status, _ := rawSt.(string)
	var inputDC *string
	if v, ok := restored.GetStr("input_device_class"); ok {
		if s, ok := v.(string); ok && slices.Contains(sensor.DeviceClasses, s) {
			inputDC = &s
		}
	}
	return &ExtraStoredData{
		ExtraStoredData:  *base,
		LastPeriod:       lpStr,
		LastReset:        lastReset,
		LastValidState:   lvs,
		Status:           status,
		InputDeviceClass: inputDC,
	}
}

// Sensor implements Home Assistant's UtilityMeterSensor.
type Sensor struct {
	sensor.RestoreEntity

	cfg  SensorConfig
	cron *cronExpr

	mu               sync.Mutex
	nativeValue      *dec
	nativeValueIsInt bool // initial 0 before first decimal addition
	unitOfMeas       *string
	inputDeviceClass *string
	lastPeriod       dec
	lastReset        time.Time
	hasLastReset     bool
	lastValidState   *dec
	nextReset        *time.Time
	available        bool
	collecting       bool
	unsubCollecting  func()
	unsubTariff      func()
	unsubResetTimer  func()
	unsubStart       func()
	unsubConfig      func()
	currentTZ        string
	stopped          bool
}

// NewSensor constructs a UtilityMeterSensor.
func NewSensor(cfg SensorConfig) *Sensor {
	cronStr := cfg.CronPattern
	if cfg.MeterType != "" {
		cronStr = periodToCron(cfg.MeterType, cfg.MeterOffset)
	}
	var ce *cronExpr
	if cronStr != "" {
		ce, _ = parseCron(cronStr)
	}
	tkey := "utility_meter"
	s := &Sensor{
		cfg:          cfg,
		cron:         ce,
		lastPeriod:   decZero(),
		lastReset:    time.Now().UTC(),
		hasLastReset: true,
		available:    true,
	}
	name := cfg.Name
	s.Attr.Name = entity.Set(&name)
	s.Attr.TranslationKey = entity.Set(&tkey)
	s.Attr.ShouldPoll = entity.Set(false)
	if cfg.UniqueID != "" {
		uid := cfg.UniqueID
		s.Attr.UniqueID = &uid
	}
	if cfg.SuggestedEntityID != "" {
		s.SetEntityID(cfg.SuggestedEntityID)
	}
	return s
}

func (s *Sensor) nowUTC() time.Time {
	if h := s.Hass(); h != nil && h.Clock != nil {
		return h.Clock.Now().UTC()
	}
	return time.Now().UTC()
}

func toPyDateTime(t time.Time) pyval.DateTime {
	if t.Location() == time.UTC {
		return pyval.NewDateTime(t, pyval.UTC)
	}
	_, off := t.Zone()
	return pyval.NewDateTime(
		time.Date(t.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.UTC),
		&pyval.TZInfo{Kind: pyval.TZFixed, Offset: off},
	)
}

func (s *Sensor) nowLocal() time.Time {
	t := s.nowUTC()
	if h := s.Hass(); h != nil {
		if loc := h.TimeZone(); loc != nil {
			return t.In(loc)
		}
	}
	return t.Local()
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (s *Sensor) UnrecordedAttributes() []string {
	return []string{AttrNextReset}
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
	if s.inputDeviceClass != nil {
		dc := *s.inputDeviceClass
		return &dc
	}
	if s.unitOfMeas != nil {
		for _, u := range sensor.DeviceClassUnits[sensor.DeviceClassEnergy] {
			if u != nil && *u == *s.unitOfMeas {
				dc := sensor.DeviceClassEnergy
				return &dc
			}
		}
	}
	return nil
}

// StateClass implements sensor.Properties.
func (s *Sensor) StateClass() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.cfg.NetConsumption {
		sc := sensor.StateClassTotal
		return &sc
	}
	if s.inputDeviceClass != nil {
		if allowed, ok := sensor.DeviceClassStateClasses[*s.inputDeviceClass]; ok {
			if !slices.Contains(allowed, sensor.StateClassTotalIncreasing) {
				sc := sensor.StateClassTotal
				return &sc
			}
		}
	}
	sc := sensor.StateClassTotalIncreasing
	return &sc
}

// NativeValue implements sensor.Properties.
func (s *Sensor) NativeValue() any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.nativeValueLocked()
}

func (s *Sensor) nativeValueLocked() any {
	if s.nativeValue == nil {
		return nil
	}
	if s.nativeValueIsInt && s.nativeValue.scale == 0 && s.nativeValue.val.IsInt64() {
		return s.nativeValue.val.Int64()
	}
	return sensor.Decimal(s.nativeValue.String())
}

// NativeUnitOfMeasurement implements sensor.Properties.
func (s *Sensor) NativeUnitOfMeasurement() *string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.unitOfMeas
}

// ExtraStateAttributes implements entity.Entity.
func (s *Sensor) ExtraStateAttributes() *pyval.Dict {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := StatusPaused
	if s.collecting {
		status = StatusCollecting
	}
	lvs := "None"
	if s.lastValidState != nil {
		lvs = s.lastValidState.String()
	}
	attrs := pyval.DictOf(
		AttrStatus, status,
		AttrLastPeriod, s.lastPeriod.String(),
		AttrLastValidState, lvs,
	)
	if s.cfg.HasTariff {
		_ = attrs.Set(AttrTariff, s.cfg.Tariff)
	}
	if s.hasLastReset {
		_ = attrs.Set(AttrLastReset, toPyDateTime(s.lastReset.UTC()).IsoFormat("T"))
	}
	if s.nextReset != nil {
		_ = attrs.Set(AttrNextReset, toPyDateTime(*s.nextReset).IsoFormat("T"))
	}
	return attrs
}

// ExtraRestoreStateData implements entity.ExtraRestoreStater.
func (s *Sensor) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := StatusPaused
	if s.collecting {
		status = StatusCollecting
	}
	var lr *pyval.DateTime
	if s.hasLastReset {
		dt := toPyDateTime(s.lastReset.UTC())
		lr = &dt
	}
	var lvs *string
	if s.lastValidState != nil {
		str := s.lastValidState.String()
		lvs = &str
	}
	return &ExtraStoredData{
		NativeValue:             s.nativeValueLocked(),
		NativeUnitOfMeasurement: s.unitOfMeas,
		LastPeriod:              s.lastPeriod.String(),
		LastReset:               lr,
		LastValidState:          lvs,
		Status:                  status,
		InputDeviceClass:        s.inputDeviceClass,
	}, nil
}

// Start initializes unit, device class, and native_value=0 on first source update.
func (s *Sensor) Start(attrs *pyval.Dict) {
	s.mu.Lock()
	if attrs != nil {
		if v, ok := attrs.GetStr("device_class"); ok {
			if dc, ok := v.(string); ok {
				s.inputDeviceClass = &dc
			}
		}
		if v, ok := attrs.GetStr("unit_of_measurement"); ok {
			if u, ok := v.(string); ok {
				s.unitOfMeas = &u
			}
		}
	}
	z := decZero()
	s.nativeValue = &z
	s.nativeValueIsInt = true
	s.mu.Unlock()
	entity.WriteState(s)
}

// Calibrate sets the sensor's native value directly (utility_meter.calibrate).
func (s *Sensor) Calibrate(value string) {
	d, ok := parseDec(value)
	if !ok {
		return
	}
	s.mu.Lock()
	s.nativeValue = &d
	s.nativeValueIsInt = false
	s.mu.Unlock()
	entity.WriteState(s)
}

// Reset resets the meter (utility_meter.reset or scheduled cycle reset).
func (s *Sensor) Reset(targetEntityID string) {
	s.mu.Lock()
	if s.cfg.TariffEntity != "" && targetEntityID != "" && s.cfg.TariffEntity != targetEntityID {
		s.mu.Unlock()
		return
	}
	if s.cfg.TariffEntity == "" && targetEntityID != "" && s.EntityID() != targetEntityID {
		s.mu.Unlock()
		return
	}
	s.lastReset = s.nowUTC()
	s.hasLastReset = true
	if s.nativeValue != nil {
		s.lastPeriod = *s.nativeValue
	} else {
		s.lastPeriod = decZero()
	}
	z := decZero()
	s.nativeValue = &z
	s.nativeValueIsInt = true
	s.mu.Unlock()
	entity.WriteState(s)
}

// AddedToHass restores state, schedules resets, and attaches source/tariff tracking.
func (s *Sensor) AddedToHass(ctx context.Context) error {
	if err := s.RestoreEntity.AddedToHass(ctx); err != nil {
		return err
	}

	h := s.Hass()
	if h == nil {
		return nil
	}

	s.mu.Lock()
	s.lastReset = s.nowUTC()
	s.hasLastReset = true
	s.currentTZ = h.TimeZone().String()
	var schedulerBase *time.Time
	s.mu.Unlock()

	if x := s.LastExtraData(); x != nil {
		if restored := extraStoredDataFromDict(x.AsDict()); restored != nil {
			s.mu.Lock()
			if restored.NativeValue != nil {
				if d, ok := parseDec(pyval.Str(restored.NativeValue)); ok {
					s.nativeValue = &d
					s.nativeValueIsInt = false
				}
			}
			s.inputDeviceClass = restored.InputDeviceClass
			s.unitOfMeas = restored.NativeUnitOfMeasurement
			if lp, ok := parseDec(restored.LastPeriod); ok {
				s.lastPeriod = lp
			}
			if restored.LastReset != nil {
				t := restored.LastReset.Instant()
				s.lastReset = t.UTC()
				s.hasLastReset = true
				loc := h.TimeZone()
				if loc == nil {
					loc = time.Local
				}
				localT := t.In(loc)
				schedulerBase = &localT
			} else {
				s.hasLastReset = false
			}
			if restored.LastValidState != nil {
				if d, ok := parseDec(*restored.LastValidState); ok {
					s.lastValidState = &d
				}
			}
			if restored.Status == StatusCollecting {
				s.collecting = true
			}
			s.mu.Unlock()
		}
	}

	s.programReset(schedulerBase)

	startTracking := func() {
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			return
		}
		tariffEnt := s.cfg.TariffEntity
		s.mu.Unlock()

		if tariffEnt != "" {
			filter := func(d *pyval.Dict) bool {
				id, _ := d.GetStr("entity_id")
				return strings.EqualFold(pyval.Str(id), tariffEnt)
			}
			unsub, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
				v, ok := ev.Data.GetStr("new_state")
				if !ok {
					return
				}
				newSt, ok := v.(*core.State)
				if !ok || newSt == nil {
					return
				}
				if ov, ok := ev.Data.GetStr("old_state"); ok {
					if oldSt, ok := ov.(*core.State); ok && oldSt != nil && oldSt.State == newSt.State {
						return
					}
				}
				s.changeStatus(newSt.State)
			}, filter)
			s.mu.Lock()
			s.unsubTariff = unsub
			s.mu.Unlock()

			if st := h.States.Get(tariffEnt); st != nil {
				s.changeStatus(st.State)
			}
			return
		}
		s.startCollecting()
	}

	if h.State() == core.StateRunning {
		startTracking()
	} else {
		unsub := h.Bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
			startTracking()
		})
		s.mu.Lock()
		s.unsubStart = unsub
		s.mu.Unlock()
	}

	unsubCfg, _ := h.Bus.Listen(core.EventCoreConfigUpdate, func(*core.Event) {
		tz := h.TimeZone().String()
		s.mu.Lock()
		if s.stopped || s.currentTZ == tz {
			s.mu.Unlock()
			return
		}
		s.currentTZ = tz
		s.mu.Unlock()
		s.programReset(nil)
	}, nil)
	s.mu.Lock()
	s.unsubConfig = unsubCfg
	s.mu.Unlock()
	return nil
}

// WillRemoveFromHass cleans up all listeners and timers.
func (s *Sensor) WillRemoveFromHass(_ context.Context) error {
	s.stop()
	return nil
}

func (s *Sensor) stop() {
	s.mu.Lock()
	s.stopped = true
	s.collecting = false
	unsubs := []func(){s.unsubCollecting, s.unsubTariff, s.unsubResetTimer, s.unsubStart, s.unsubConfig}
	s.unsubCollecting = nil
	s.unsubTariff = nil
	s.unsubResetTimer = nil
	s.unsubStart = nil
	s.unsubConfig = nil
	s.mu.Unlock()
	for _, fn := range unsubs {
		if fn != nil {
			fn()
		}
	}
}

func (s *Sensor) startCollecting() {
	h := s.Hass()
	if h == nil {
		return
	}
	filter := func(d *pyval.Dict) bool {
		id, _ := d.GetStr("entity_id")
		return strings.EqualFold(pyval.Str(id), s.cfg.SourceEntity)
	}
	unsub, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		var oldSt, newSt *core.State
		if v, ok := ev.Data.GetStr("old_state"); ok {
			oldSt, _ = v.(*core.State)
		}
		if v, ok := ev.Data.GetStr("new_state"); ok {
			newSt, _ = v.(*core.State)
		}
		s.onReading(oldSt, newSt)
	}, filter)

	s.mu.Lock()
	old := s.unsubCollecting
	if s.stopped {
		s.mu.Unlock()
		unsub()
		if old != nil {
			old()
		}
		return
	}
	s.unsubCollecting = unsub
	s.collecting = true
	s.mu.Unlock()
	if old != nil {
		old()
	}
}

func (s *Sensor) changeStatus(tariff string) {
	if s.cfg.HasTariff && s.cfg.Tariff == tariff {
		s.startCollecting()
	} else {
		s.mu.Lock()
		old := s.unsubCollecting
		s.unsubCollecting = nil
		s.collecting = false
		s.mu.Unlock()
		if old != nil {
			old()
		}
	}
	s.mu.Lock()
	s.lastValidState = nil
	s.mu.Unlock()
	entity.WriteState(s)
}

func (s *Sensor) programReset(base *time.Time) {
	if s.cron == nil {
		return
	}
	h := s.Hass()
	if h == nil {
		return
	}
	after := s.nowLocal()
	if base != nil {
		after = *base
	}
	next := s.cron.next(after)
	if next.IsZero() {
		return
	}

	s.mu.Lock()
	if s.stopped {
		s.mu.Unlock()
		return
	}
	oldTimer := s.unsubResetTimer
	s.nextReset = &next
	s.unsubResetTimer = h.TrackPointInUTCTime(next.UTC(), func(time.Time) {
		s.Reset(s.cfg.TariffEntity)
		s.programReset(nil)
	})
	s.mu.Unlock()

	if oldTimer != nil {
		oldTimer()
	}
	entity.WriteState(s)
}

func validateStateDec(st *core.State) (dec, bool) {
	if st == nil || st.State == entity.StateUnavailable || st.State == entity.StateUnknown {
		return dec{}, false
	}
	return parseDec(st.State)
}

func (s *Sensor) calculateAdjustmentLocked(oldSt, newSt *core.State) (dec, bool) {
	newVal, ok := validateStateDec(newSt)
	if !ok {
		return dec{}, false
	}
	if s.cfg.DeltaValues {
		return newVal, true
	}
	if !s.cfg.PeriodicallyResetting && s.lastValidState != nil {
		return newVal.sub(*s.lastValidState), true
	}
	if oldVal, ok := validateStateDec(oldSt); ok {
		return newVal.sub(oldVal), true
	}
	return dec{}, false
}

func (s *Sensor) onReading(oldSt, newSt *core.State) {
	h := s.Hass()
	if h == nil {
		return
	}
	curSrc := h.States.Get(s.cfg.SourceEntity)
	if curSrc == nil || curSrc.State == entity.StateUnavailable {
		if !s.cfg.AlwaysAvailable {
			s.mu.Lock()
			s.available = false
			s.mu.Unlock()
			entity.WriteState(s)
		}
		return
	}

	s.mu.Lock()
	s.available = true
	s.mu.Unlock()

	if newSt == nil {
		return
	}
	newVal, ok := validateStateDec(newSt)
	if !ok {
		return
	}

	s.mu.Lock()
	needsStart := s.nativeValue == nil
	s.mu.Unlock()
	if needsStart {
		if s.cfg.Siblings != nil {
			for _, sib := range s.cfg.Siblings() {
				sib.Start(newSt.Attributes)
			}
		} else {
			s.Start(newSt.Attributes)
		}
	}

	s.mu.Lock()
	if adj, ok := s.calculateAdjustmentLocked(oldSt, newSt); ok && (s.cfg.NetConsumption || adj.sign() >= 0) {
		cur := decZero()
		if s.nativeValue != nil {
			cur = *s.nativeValue
		}
		sum := cur.add(adj)
		s.nativeValue = &sum
		s.nativeValueIsInt = false
	}
	if newSt.Attributes != nil {
		if v, ok := newSt.Attributes.GetStr("device_class"); ok {
			if dc, ok := v.(string); ok {
				s.inputDeviceClass = &dc
			} else {
				s.inputDeviceClass = nil
			}
		} else {
			s.inputDeviceClass = nil
		}
		if v, ok := newSt.Attributes.GetStr("unit_of_measurement"); ok {
			if u, ok := v.(string); ok {
				s.unitOfMeas = &u
			} else {
				s.unitOfMeas = nil
			}
		} else {
			s.unitOfMeas = nil
		}
	} else {
		s.inputDeviceClass = nil
		s.unitOfMeas = nil
	}
	s.lastValidState = &newVal
	s.mu.Unlock()

	entity.WriteState(s)
}
