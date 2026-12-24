package genericthermostat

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

	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/units"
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

func positiveTimePeriod(v any) (any, error) {
	res, err := schema.TimePeriod(v)
	if err != nil {
		return nil, err
	}
	td, ok := res.(pyval.TimeDelta)
	if !ok || tdDuration(td) <= 0 {
		return nil, schema.Errorf("time period must be positive")
	}
	return td, nil
}

func tdDuration(td pyval.TimeDelta) time.Duration {
	return time.Duration(td.Days)*24*time.Hour +
		time.Duration(td.Seconds)*time.Second +
		time.Duration(td.Microseconds)*time.Microsecond
}

func commonFields() []schema.Field {
	fields := []schema.Field{
		schema.F(schema.Required(ConfHeater), entityIDValidator),
		schema.F(schema.Required(ConfSensor), entityIDValidator),
		schema.F(schema.Optional(ConfACMode), schema.Boolean),
		schema.F(schema.Optional(ConfMaxTemp), schema.CoerceFloat),
		schema.F(schema.Optional(ConfMinDur), positiveTimePeriod),
		schema.F(schema.Optional(ConfMaxDur), positiveTimePeriod),
		schema.F(schema.Optional(ConfDurCooldown), positiveTimePeriod),
		schema.F(schema.Optional(ConfMinTemp), schema.CoerceFloat),
		schema.F(schema.Default(ConfName, DefaultName), schema.String),
		schema.F(schema.Default(ConfColdTolerance, DefaultTolerance), schema.CoerceFloat),
		schema.F(schema.Default(ConfHotTolerance, DefaultTolerance), schema.CoerceFloat),
		schema.F(schema.Optional(ConfTargetTemp), schema.CoerceFloat),
		schema.F(schema.Optional(ConfKeepAlive), positiveTimePeriod),
		schema.F(schema.Optional(ConfInitialHVACMode), schema.In(validInitialHVACModes...)),
		schema.F(schema.Optional(ConfPrecision), schema.All(schema.CoerceFloat, schema.In(validPrecisions...))),
		schema.F(schema.Optional(ConfTempStep), schema.All(schema.CoerceFloat, schema.In(validPrecisions...))),
		schema.F(schema.Optional(ConfUniqueID), schema.String),
	}
	for _, p := range Presets {
		fields = append(fields, schema.F(schema.Optional(p.Key), schema.CoerceFloat))
	}
	return fields
}

// CommonSchema validates generic_thermostat options shared by YAML and config entries.
var CommonSchema = schema.NewDict(schema.PreventExtra, commonFields()...)

// PlatformSchema validates YAML `climate: - platform: generic_thermostat` entries.
var PlatformSchema = schema.NewDict(schema.PreventExtra, append([]schema.Field{
	schema.F(schema.Required("platform"), schema.String),
	schema.F(schema.Optional("entity_namespace"), schema.String),
	schema.F(schema.Optional("scan_interval"), schema.TimePeriod),
}, commonFields()...)...)

// Config holds the parsed parameters for a GenericThermostat entity.
type Config struct {
	Name             string
	HeaterEntityID   string
	SensorEntityID   string
	MinTemp          *float64
	MaxTemp          *float64
	TargetTemp       *float64
	ACMode           bool
	MinCycleDuration time.Duration
	MaxCycleDuration time.Duration
	CycleCooldown    time.Duration
	ColdTolerance    float64
	HotTolerance     float64
	KeepAlive        time.Duration
	InitialHVACMode  string
	Presets          map[string]float64
	PresetOrder      []string
	Precision        *float64
	TempStep         *float64
	Unit             string
	UniqueID         string
	Device           *registry.DeviceEntry
	Log              *slog.Logger
}

// ConfigFromDict extracts a Config from a validated YAML or config-entry options dict.
func ConfigFromDict(d *pyval.Dict, unit, uniqueID string, dev *registry.DeviceEntry, log *slog.Logger) Config {
	name := DefaultName
	if s, ok := d.Value(ConfName).(string); ok && s != "" {
		name = s
	}
	if uniqueID == "" {
		if s, ok := d.Value(ConfUniqueID).(string); ok {
			uniqueID = s
		}
	}
	if unit == "" {
		unit = units.TemperatureCelsius
	}
	coldTol := DefaultTolerance
	if f, ok := optFloat(d, ConfColdTolerance); ok {
		coldTol = f
	}
	hotTol := DefaultTolerance
	if f, ok := optFloat(d, ConfHotTolerance); ok {
		hotTol = f
	}
	acMode, _ := d.Value(ConfACMode).(bool)
	initialMode, _ := d.Value(ConfInitialHVACMode).(string)

	presets := make(map[string]float64)
	var presetOrder []string
	for _, p := range Presets {
		if f, ok := optFloat(d, p.Key); ok {
			presets[p.Mode] = f
			presetOrder = append(presetOrder, p.Mode)
		}
	}

	return Config{
		Name:             name,
		HeaterEntityID:   strVal(d, ConfHeater),
		SensorEntityID:   strVal(d, ConfSensor),
		MinTemp:          optFloatPtr(d, ConfMinTemp),
		MaxTemp:          optFloatPtr(d, ConfMaxTemp),
		TargetTemp:       optFloatPtr(d, ConfTargetTemp),
		ACMode:           acMode,
		MinCycleDuration: optDuration(d, ConfMinDur),
		MaxCycleDuration: optDuration(d, ConfMaxDur),
		CycleCooldown:    optDuration(d, ConfDurCooldown),
		ColdTolerance:    coldTol,
		HotTolerance:     hotTol,
		KeepAlive:        optDuration(d, ConfKeepAlive),
		InitialHVACMode:  initialMode,
		Presets:          presets,
		PresetOrder:      presetOrder,
		Precision:        optFloatPtr(d, ConfPrecision),
		TempStep:         optFloatPtr(d, ConfTempStep),
		Unit:             unit,
		UniqueID:         uniqueID,
		Device:           dev,
		Log:              log,
	}
}

// Thermostat is a generic_thermostat climate entity.
type Thermostat struct {
	climate.Entity
	entity.Restore

	cfg        Config
	presetsInv map[float64]string
	log        *slog.Logger

	controlMu sync.Mutex
	mu        sync.Mutex

	active          bool
	curTemp         *float64
	targetTemp      *float64
	savedTargetTemp *float64
	hvacMode        string
	presetMode      string
	lastToggledTime time.Time
	lastContextID   string

	stopped         bool
	checkCancel     func()
	cycleCancel     func()
	keepAliveCancel func()
	unsubSensor     func()
	unsubSwitch     func()
	unsubStart      func()
}

// NewThermostat constructs a GenericThermostat climate entity.
func NewThermostat(cfg Config) *Thermostat {
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	t := &Thermostat{
		cfg:        cfg,
		presetsInv: make(map[float64]string, len(cfg.Presets)),
		log:        cfg.Log,
		hvacMode:   cfg.InitialHVACMode,
		presetMode: climate.PresetNone,
	}
	if cfg.TargetTemp != nil {
		v := *cfg.TargetTemp
		t.targetTemp = &v
		v2 := *cfg.TargetTemp
		t.savedTargetTemp = &v2
	} else if len(cfg.PresetOrder) > 0 {
		v := cfg.Presets[cfg.PresetOrder[0]]
		t.savedTargetTemp = &v
	}
	for _, m := range cfg.PresetOrder {
		t.presetsInv[cfg.Presets[m]] = m
	}

	t.Attr.ShouldPoll = entity.Set(false)
	name := cfg.Name
	t.Attr.Name = entity.Set(&name)
	if cfg.UniqueID != "" {
		uid := cfg.UniqueID
		t.Attr.UniqueID = &uid
	}
	if cfg.Device != nil {
		t.SetDeviceEntry(cfg.Device)
	}
	t.AttrNativeTemperatureUnit = cfg.Unit
	if cfg.MinTemp != nil {
		t.AttrMinTemp = entity.Set(*cfg.MinTemp)
	}
	if cfg.MaxTemp != nil {
		t.AttrMaxTemp = entity.Set(*cfg.MaxTemp)
	}
	if cfg.Precision != nil {
		t.AttrPrecision = entity.Set(*cfg.Precision)
	}
	if cfg.TempStep != nil {
		v := *cfg.TempStep
		t.AttrTargetTemperatureStep = &v
	}
	if cfg.ACMode {
		t.AttrHVACModes = []string{climate.HVACCool, climate.HVACOff}
	} else {
		t.AttrHVACModes = []string{climate.HVACHeat, climate.HVACOff}
	}

	sf := climate.FeatureTargetTemperature | climate.FeatureTurnOff | climate.FeatureTurnOn
	if len(cfg.PresetOrder) > 0 {
		sf |= climate.FeaturePresetMode
		modes := make([]string, 0, len(cfg.PresetOrder)+1)
		modes = append(modes, climate.PresetNone)
		modes = append(modes, cfg.PresetOrder...)
		t.AttrPresetModes = modes
	} else {
		t.AttrPresetModes = []string{climate.PresetNone}
	}
	t.Attr.SupportedFeatures = &sf
	return t
}

// NativeCurrentTemperature returns the sensor temperature.
func (t *Thermostat) NativeCurrentTemperature() *float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.curTemp == nil {
		return nil
	}
	v := *t.curTemp
	return &v
}

// NativeTargetTemperature returns the target temperature.
func (t *Thermostat) NativeTargetTemperature() *float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.targetTemp == nil {
		return nil
	}
	v := *t.targetTemp
	return &v
}

// TargetTemperatureStep returns the supported step of target temperature.
func (t *Thermostat) TargetTemperatureStep() *float64 {
	if t.cfg.TempStep != nil {
		v := *t.cfg.TempStep
		return &v
	}
	p := t.Precision()
	return &p
}

// HVACMode returns the current HVAC mode.
func (t *Thermostat) HVACMode() *string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.hvacMode == "" {
		return nil
	}
	m := t.hvacMode
	return &m
}

// HVACAction returns the current running HVAC action.
func (t *Thermostat) HVACAction() *string {
	t.mu.Lock()
	mode := t.hvacMode
	t.mu.Unlock()
	var act string
	switch {
	case mode == climate.HVACOff:
		act = HVACActionOff
	case !t.isDeviceActive():
		act = HVACActionIdle
	case t.cfg.ACMode:
		act = HVACActionCooling
	default:
		act = HVACActionHeating
	}
	return &act
}

// PresetMode returns the active preset mode.
func (t *Thermostat) PresetMode() *string {
	t.mu.Lock()
	defer t.mu.Unlock()
	m := t.presetMode
	return &m
}

type climateExtraData struct {
	targetTemp *float64
}

func (d climateExtraData) AsDict() *pyval.Dict {
	out := pyval.NewDict()
	if d.targetTemp != nil {
		out.Set("native_target_temperature", *d.targetTemp)
	}
	return out
}

var _ entity.ExtraRestoreStater = (*Thermostat)(nil)

// ExtraRestoreStateData persists the native target temperature for restore_state.
func (t *Thermostat) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.targetTemp == nil {
		return nil, nil
	}
	v := *t.targetTemp
	return climateExtraData{targetTemp: &v}, nil
}

// AddedToHass restores state and subscribes to sensor and heater updates.
func (t *Thermostat) AddedToHass(ctx context.Context) error {
	h := t.Hass()
	if h == nil {
		return nil
	}

	now := h.Clock.Now()
	t.mu.Lock()
	t.lastToggledTime = now.Add(-t.cfg.CycleCooldown)
	t.mu.Unlock()

	// Restore previous state if present.
	t.restoreState(ctx)

	unsubSensor, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		if ev.Data == nil {
			return
		}
		eid, _ := ev.Data.Value("entity_id").(string)
		if eid != t.cfg.SensorEntityID {
			return
		}
		newState, _ := ev.Data.Value("new_state").(*core.State)
		if newState == nil || newState.State == "unavailable" || newState.State == "unknown" {
			return
		}
		t.mu.Lock()
		if t.stopped {
			t.mu.Unlock()
			return
		}
		t.mu.Unlock()
		t.updateTemp(newState)
		t.controlHeating(context.Background(), false, false)
		entity.WriteState(t)
	}, nil)

	unsubSwitch, _ := h.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		if ev.Data == nil {
			return
		}
		eid, _ := ev.Data.Value("entity_id").(string)
		if eid != t.cfg.HeaterEntityID {
			return
		}
		newState, _ := ev.Data.Value("new_state").(*core.State)
		oldState, _ := ev.Data.Value("old_state").(*core.State)
		if newState == nil {
			return
		}
		t.mu.Lock()
		if t.stopped {
			t.mu.Unlock()
			return
		}
		t.lastToggledTime = newState.LastChanged
		ctxID := ""
		if newState.Context != nil {
			ctxID = newState.Context.ID
		}
		if ctxID != t.lastContextID {
			t.lastContextID = ""
			t.cancelTimersLocked()
		}
		t.mu.Unlock()

		if oldState == nil {
			t.checkSwitchInitialState(context.Background())
		}
		entity.WriteState(t)
	}, nil)

	var keepAliveCancel func()
	if t.cfg.KeepAlive > 0 {
		keepAliveCancel = h.TrackTimeInterval(t.cfg.KeepAlive, func(_ time.Time) {
			t.controlHeating(context.Background(), true, false)
		})
	}

	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		if unsubSensor != nil {
			unsubSensor()
		}
		if unsubSwitch != nil {
			unsubSwitch()
		}
		if keepAliveCancel != nil {
			keepAliveCancel()
		}
		return nil
	}
	t.unsubSensor = unsubSensor
	t.unsubSwitch = unsubSwitch
	t.keepAliveCancel = keepAliveCancel
	t.mu.Unlock()

	startup := func() {
		t.mu.Lock()
		if t.stopped {
			t.mu.Unlock()
			return
		}
		t.mu.Unlock()
		if st := h.States.Get(t.cfg.SensorEntityID); st != nil && st.State != "unavailable" && st.State != "unknown" {
			t.updateTemp(st)
			entity.WriteState(t)
		}
		if st := h.States.Get(t.cfg.HeaterEntityID); st != nil && st.State != "unavailable" && st.State != "unknown" {
			t.checkSwitchInitialState(context.Background())
		}
	}

	if h.State() == core.StateRunning {
		startup()
	} else {
		unsubStart := h.Bus.ListenOnce(core.EventHomeAssistantStart, func(_ *core.Event) {
			startup()
		})
		t.mu.Lock()
		if t.stopped {
			t.mu.Unlock()
			if unsubStart != nil {
				unsubStart()
			}
			return nil
		}
		t.unsubStart = unsubStart
		t.mu.Unlock()
	}
	return nil
}

func (t *Thermostat) restoreState(_ context.Context) {
	oldState := t.LastState()
	minT := t.MinTemp()
	maxT := t.MaxTemp()

	t.mu.Lock()
	defer t.mu.Unlock()

	if oldState != nil {
		targetTempConfigured := t.targetTemp != nil
		if t.targetTemp == nil {
			var restored *float64
			if extra := t.LastExtraData(); extra != nil {
				if f, ok := optFloat(extra.AsDict(), "native_target_temperature"); ok && f >= minT && f <= maxT {
					restored = &f
				}
			}
			if restored == nil && oldState.Attributes != nil {
				if f, ok := optFloat(oldState.Attributes, climate.AttrTemperature); ok && f >= minT && f <= maxT {
					restored = &f
				}
			}
			if restored != nil {
				t.targetTemp = restored
			} else {
				def := minT
				if t.cfg.ACMode {
					def = maxT
				}
				t.targetTemp = &def
			}
		}
		if oldState.Attributes != nil {
			if pm, ok := oldState.Attributes.Value(climate.AttrPresetMode).(string); ok {
				if slices.Contains(t.AttrPresetModes, pm) {
					t.presetMode = pm
					if targetTempConfigured {
						if temp, ok := t.cfg.Presets[pm]; ok {
							v := temp
							t.targetTemp = &v
						}
					}
				}
			}
		}
		if t.hvacMode == "" && oldState.State != "" {
			if slices.Contains(t.AttrHVACModes, oldState.State) {
				t.hvacMode = oldState.State
			}
		}
	} else if t.targetTemp == nil {
		def := minT
		if t.cfg.ACMode {
			def = maxT
		}
		t.targetTemp = &def
	}

	if t.hvacMode == "" {
		t.hvacMode = climate.HVACOff
	}
}

// WillRemoveFromHass unsubscribes listeners and cancels pending timers.
func (t *Thermostat) WillRemoveFromHass(_ context.Context) error {
	t.mu.Lock()
	t.stopped = true
	unsubSensor := t.unsubSensor
	unsubSwitch := t.unsubSwitch
	unsubStart := t.unsubStart
	keepAlive := t.keepAliveCancel
	t.unsubSensor = nil
	t.unsubSwitch = nil
	t.unsubStart = nil
	t.keepAliveCancel = nil
	t.cancelTimersLocked()
	t.mu.Unlock()

	if unsubSensor != nil {
		unsubSensor()
	}
	if unsubSwitch != nil {
		unsubSwitch()
	}
	if unsubStart != nil {
		unsubStart()
	}
	if keepAlive != nil {
		keepAlive()
	}
	return nil
}

// SetHVACMode sets the thermostat HVAC mode.
func (t *Thermostat) SetHVACMode(ctx context.Context, mode string) error {
	switch mode {
	case climate.HVACHeat, climate.HVACCool:
		t.mu.Lock()
		t.hvacMode = mode
		t.mu.Unlock()
		t.controlHeating(ctx, false, true)
	case climate.HVACOff:
		t.mu.Lock()
		t.hvacMode = climate.HVACOff
		t.mu.Unlock()
		if t.isDeviceActive() {
			t.heaterTurnOff(ctx, false)
		}
	default:
		t.log.Error("generic_thermostat: unrecognized hvac mode", "mode", mode)
		return nil
	}
	entity.WriteState(t)
	return nil
}

// SetTemperature sets a new target temperature (and optional HVAC mode).
func (t *Thermostat) SetTemperature(ctx context.Context, kwargs *pyval.Dict) error {
	if kwargs == nil {
		return nil
	}
	temp, ok := optFloat(kwargs, climate.AttrTemperature)
	if !ok {
		return nil
	}
	t.mu.Lock()
	if pm, exists := t.presetsInv[temp]; exists {
		t.presetMode = pm
	} else {
		t.presetMode = climate.PresetNone
	}
	t.targetTemp = &temp
	t.mu.Unlock()

	if rawMode, ok := kwargs.GetStr(climate.AttrHVACMode); ok && rawMode != nil {
		var mode string
		switch m := rawMode.(type) {
		case string:
			mode = m
		case pyval.StrEnum:
			mode = m.Value
		}
		if mode != "" {
			return t.SetHVACMode(ctx, mode)
		}
	}
	t.controlHeating(ctx, false, true)
	entity.WriteState(t)
	return nil
}

// SetPresetMode sets a new preset mode.
func (t *Thermostat) SetPresetMode(ctx context.Context, mode string) error {
	valid := slices.Contains(t.AttrPresetModes, mode)
	if !valid {
		return fmt.Errorf("got unsupported preset_mode %s; must be one of %v", mode, t.AttrPresetModes)
	}

	t.mu.Lock()
	if mode == t.presetMode {
		t.mu.Unlock()
		return nil
	}
	if mode == climate.PresetNone {
		t.presetMode = climate.PresetNone
		if t.savedTargetTemp != nil {
			v := *t.savedTargetTemp
			t.targetTemp = &v
		} else {
			t.targetTemp = nil
		}
	} else {
		if t.presetMode == climate.PresetNone {
			if t.targetTemp != nil {
				v := *t.targetTemp
				t.savedTargetTemp = &v
			} else {
				t.savedTargetTemp = nil
			}
		}
		t.presetMode = mode
		v := t.cfg.Presets[mode]
		t.targetTemp = &v
	}
	t.mu.Unlock()

	t.controlHeating(ctx, false, true)
	entity.WriteState(t)
	return nil
}

func (t *Thermostat) updateTemp(st *core.State) {
	f, err := strconv.ParseFloat(st.State, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		t.log.Error("generic_thermostat: unable to update from sensor", "state", st.State)
		return
	}
	t.mu.Lock()
	t.curTemp = &f
	t.mu.Unlock()
}

func (t *Thermostat) checkSwitchInitialState(ctx context.Context) {
	t.mu.Lock()
	mode := t.hvacMode
	t.mu.Unlock()
	if mode == climate.HVACOff && t.isDeviceActive() {
		t.log.Warn("generic_thermostat: mode is off, turning off heater", "heater", t.cfg.HeaterEntityID)
		t.heaterTurnOff(ctx, false)
	}
}

func (t *Thermostat) isDeviceActive() bool {
	h := t.Hass()
	if h == nil {
		return false
	}
	st := h.States.Get(t.cfg.HeaterEntityID)
	return st != nil && st.State == "on"
}

func (t *Thermostat) controlHeating(ctx context.Context, calledByTimer, force bool) {
	t.controlMu.Lock()
	defer t.controlMu.Unlock()

	h := t.Hass()
	if h == nil {
		return
	}

	t.mu.Lock()
	if t.stopped {
		t.mu.Unlock()
		return
	}
	if !t.active && t.curTemp != nil && t.targetTemp != nil {
		t.active = true
	}
	if !t.active || t.hvacMode == climate.HVACOff {
		t.mu.Unlock()
		return
	}
	if force && calledByTimer && t.cfg.MaxCycleDuration > 0 {
		t.cancelCycleTimerLocked()
		t.mu.Unlock()
		t.heaterTurnOff(ctx, false)
		return
	}
	curTemp := *t.curTemp
	targetTemp := *t.targetTemp
	lastToggled := t.lastToggledTime
	hasCheckTimer := t.checkCancel != nil
	t.mu.Unlock()

	tooCold := targetTemp > curTemp+t.cfg.ColdTolerance
	tooHot := targetTemp < curTemp-t.cfg.HotTolerance
	now := h.Clock.Now()
	deviceActive := t.isDeviceActive()

	if deviceActive {
		if (t.cfg.ACMode && tooCold) || (!t.cfg.ACMode && tooHot) {
			if !lastToggled.Add(t.cfg.MinCycleDuration).After(now) || force {
				t.heaterTurnOff(ctx, false)
			} else if !hasCheckTimer {
				t.scheduleCheckTimer(lastToggled.Add(t.cfg.MinCycleDuration).Sub(now))
			}
		} else if calledByTimer {
			t.heaterTurnOn(ctx, true)
		}
	} else if (t.cfg.ACMode && tooHot) || (!t.cfg.ACMode && tooCold) {
		if !lastToggled.Add(t.cfg.CycleCooldown).After(now) || force {
			t.heaterTurnOn(ctx, false)
		} else if !hasCheckTimer {
			t.scheduleCheckTimer(lastToggled.Add(t.cfg.CycleCooldown).Sub(now))
		}
	} else if calledByTimer {
		t.heaterTurnOff(ctx, true)
	}
}

func (t *Thermostat) scheduleCheckTimer(delay time.Duration) {
	h := t.Hass()
	if h == nil {
		return
	}
	t.mu.Lock()
	if t.stopped || t.checkCancel != nil {
		t.mu.Unlock()
		return
	}
	t.checkCancel = h.CallLater(delay, func(_ time.Time) {
		t.mu.Lock()
		t.checkCancel = nil
		stopped := t.stopped
		t.mu.Unlock()
		if !stopped {
			t.controlHeating(context.Background(), false, false)
		}
	})
	t.mu.Unlock()
}

func (t *Thermostat) heaterTurnOn(ctx context.Context, keepalive bool) {
	h := t.Hass()
	if h == nil {
		return
	}
	newCtx := core.NewContext("", "")
	t.mu.Lock()
	t.lastContextID = newCtx.ID
	t.mu.Unlock()

	_, _ = h.Services.Call(
		ctx,
		"homeassistant",
		"turn_on",
		pyval.DictOf("entity_id", t.cfg.HeaterEntityID),
		core.CallOptions{Blocking: true, Context: newCtx},
	)
	if !keepalive {
		t.mu.Lock()
		t.lastToggledTime = h.Clock.Now()
		t.cancelCheckTimerLocked()
		if t.cfg.MaxCycleDuration > 0 && !t.stopped {
			t.cancelCycleTimerLocked()
			t.cycleCancel = h.CallLater(t.cfg.MaxCycleDuration, func(_ time.Time) {
				t.controlHeating(context.Background(), true, true)
			})
		}
		t.mu.Unlock()
	}
}

func (t *Thermostat) heaterTurnOff(ctx context.Context, keepalive bool) {
	h := t.Hass()
	if h == nil {
		return
	}
	newCtx := core.NewContext("", "")
	t.mu.Lock()
	t.lastContextID = newCtx.ID
	t.mu.Unlock()

	_, _ = h.Services.Call(
		ctx,
		"homeassistant",
		"turn_off",
		pyval.DictOf("entity_id", t.cfg.HeaterEntityID),
		core.CallOptions{Blocking: true, Context: newCtx},
	)
	if !keepalive {
		t.mu.Lock()
		t.lastToggledTime = h.Clock.Now()
		t.cancelTimersLocked()
		t.mu.Unlock()
	}
}

func (t *Thermostat) cancelCheckTimerLocked() {
	if t.checkCancel != nil {
		t.checkCancel()
		t.checkCancel = nil
	}
}

func (t *Thermostat) cancelCycleTimerLocked() {
	if t.cycleCancel != nil {
		t.cycleCancel()
		t.cycleCancel = nil
	}
}

func (t *Thermostat) cancelTimersLocked() {
	t.cancelCheckTimerLocked()
	t.cancelCycleTimerLocked()
}

func strVal(d *pyval.Dict, key string) string {
	s, _ := d.Value(key).(string)
	return s
}

func optFloat(d *pyval.Dict, key string) (float64, bool) {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return 0, false
	}
	switch n := v.(type) {
	case float64:
		return n, true
	case int64:
		return float64(n), true
	case int:
		return float64(n), true
	case string:
		f, err := strconv.ParseFloat(n, 64)
		return f, err == nil
	default:
		return 0, false
	}
}

func optFloatPtr(d *pyval.Dict, key string) *float64 {
	f, ok := optFloat(d, key)
	if !ok {
		return nil
	}
	return &f
}

func optDuration(d *pyval.Dict, key string) time.Duration {
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return 0
	}
	if td, ok := v.(pyval.TimeDelta); ok {
		return tdDuration(td)
	}
	if dur, err := schema.TimePeriod(v); err == nil {
		if td, ok := dur.(pyval.TimeDelta); ok {
			return tdDuration(td)
		}
	}
	return 0
}
