package zwavejs

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	thermostatModeOff            = 0
	thermostatModeHeat           = 1
	thermostatModeCool           = 2
	thermostatModeAuto           = 3
	thermostatModeAuxiliary      = 4
	thermostatModeResumeOn       = 5
	thermostatModeFan            = 6
	thermostatModeFurnace        = 7
	thermostatModeDry            = 8
	thermostatModeMoist          = 9
	thermostatModeAutoChangeOver = 10
	thermostatModeHeatingEcon    = 11
	thermostatModeCoolingEcon    = 12
	thermostatModeAway           = 13
	thermostatModeFullPower      = 15

	thermostatOpStateIdle               = 0
	thermostatOpStateHeating            = 1
	thermostatOpStateCooling            = 2
	thermostatOpStateFanOnly            = 3
	thermostatOpStatePendingHeat        = 4
	thermostatOpStatePendingCool        = 5
	thermostatOpStateVentEconomizer     = 6
	thermostatOpStateAuxHeating         = 7
	thermostatOpStateSecondStageHeating = 8
	thermostatOpStateSecondStageCooling = 9
	thermostatOpStateSecondStageAuxHeat = 10
	thermostatOpStateThirdStageAuxHeat  = 11

	thermostatSetpointNA                = 0
	thermostatSetpointHeating           = 1
	thermostatSetpointCooling           = 2
	thermostatSetpointFurnace           = 7
	thermostatSetpointDryAir            = 8
	thermostatSetpointMoistAir          = 9
	thermostatSetpointAutoChangeover    = 10
	thermostatSetpointEnergySaveHeating = 11
	thermostatSetpointEnergySaveCooling = 12
	thermostatSetpointAwayHeating       = 13
	thermostatSetpointAwayCooling       = 14
	thermostatSetpointFullPower         = 15
)

var (
	allThermostatSetpointTypes = []int{
		thermostatSetpointNA,
		thermostatSetpointHeating,
		thermostatSetpointCooling,
		thermostatSetpointFurnace,
		thermostatSetpointDryAir,
		thermostatSetpointMoistAir,
		thermostatSetpointAutoChangeover,
		thermostatSetpointEnergySaveHeating,
		thermostatSetpointEnergySaveCooling,
		thermostatSetpointAwayHeating,
		thermostatSetpointAwayCooling,
		thermostatSetpointFullPower,
	}

	zwThermostatModes = map[int]bool{
		thermostatModeOff:            true,
		thermostatModeHeat:           true,
		thermostatModeCool:           true,
		thermostatModeAuto:           true,
		thermostatModeAutoChangeOver: true,
		thermostatModeFan:            true,
		thermostatModeDry:            true,
	}

	zwHVACModeMap = map[int]string{
		thermostatModeOff:            climate.HVACOff,
		thermostatModeHeat:           climate.HVACHeat,
		thermostatModeCool:           climate.HVACCool,
		thermostatModeAuto:           climate.HVACHeatCool,
		thermostatModeAuxiliary:      climate.HVACHeat,
		thermostatModeFan:            climate.HVACFanOnly,
		thermostatModeFurnace:        climate.HVACHeat,
		thermostatModeDry:            climate.HVACDry,
		thermostatModeAutoChangeOver: climate.HVACHeatCool,
		thermostatModeHeatingEcon:    climate.HVACHeat,
		thermostatModeCoolingEcon:    climate.HVACCool,
		thermostatModeAway:           climate.HVACHeatCool,
		thermostatModeFullPower:      climate.HVACHeat,
	}

	zwHVACActionMap = map[int]string{
		thermostatOpStateIdle:               "idle",
		thermostatOpStatePendingHeat:        "idle",
		thermostatOpStateHeating:            "heating",
		thermostatOpStatePendingCool:        "idle",
		thermostatOpStateCooling:            "cooling",
		thermostatOpStateFanOnly:            "fan",
		thermostatOpStateVentEconomizer:     "fan",
		thermostatOpStateAuxHeating:         "heating",
		thermostatOpStateSecondStageHeating: "heating",
		thermostatOpStateSecondStageCooling: "cooling",
		thermostatOpStateSecondStageAuxHeat: "heating",
		thermostatOpStateThirdStageAuxHeat:  "heating",
	}

	zwModeSetpointMap = map[int][]int{
		thermostatModeOff:            {},
		thermostatModeHeat:           {thermostatSetpointHeating},
		thermostatModeCool:           {thermostatSetpointCooling},
		thermostatModeAuto:           {thermostatSetpointHeating, thermostatSetpointCooling},
		thermostatModeAuxiliary:      {thermostatSetpointHeating},
		thermostatModeFurnace:        {thermostatSetpointFurnace},
		thermostatModeDry:            {thermostatSetpointDryAir},
		thermostatModeMoist:          {thermostatSetpointMoistAir},
		thermostatModeAutoChangeOver: {thermostatSetpointAutoChangeover},
		thermostatModeHeatingEcon:    {thermostatSetpointEnergySaveHeating},
		thermostatModeCoolingEcon:    {thermostatSetpointEnergySaveCooling},
		thermostatModeAway:           {thermostatSetpointAwayHeating, thermostatSetpointAwayCooling},
		thermostatModeFullPower:      {thermostatSetpointFullPower},
	}
)

func buildClimateEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	if info.PlatformHint == "dynamic_current_temp" {
		return []entity.Entity{newDynamicCurrentTempClimate(rt, info)}
	}
	return []entity.Entity{newZWaveClimate(rt, info)}
}

type zwaveClimate struct {
	climate.Entity
	zwaveBase

	hvacModes   map[string]int
	hvacModeOrd []string
	hvacPresets map[string]*int
	presetOrd   []string

	unitValue      *client.Value
	currentMode    *client.Value
	supportsResume bool
	setpoints      map[int]*client.Value
	operatingState *client.Value
	currentTemp    *client.Value
	currentHum     *client.Value
	fanMode        *client.Value
	fanState       *client.Value

	lastModeMu        sync.Mutex
	lastModeBeforeOff *int
}

func newZWaveClimate(rt *EntryRuntime, info *DiscoveryInfo) *zwaveClimate {
	e := &zwaveClimate{}
	e.initClimate(rt, info)
	return e
}

func (e *zwaveClimate) initClimate(rt *EntryRuntime, info *DiscoveryInfo) {
	e.initBase(&e.Base, rt, info)
	e.AttrPrecision = entity.Set(0.1)

	ccMode := client.CCThermostatMode
	e.currentMode = e.getZWaveValue(client.StringKey("mode"), &ccMode, nil, nil, true, false)
	if e.currentMode != nil {
		_, e.supportsResume = e.currentMode.Metadata.States[strconv.Itoa(thermostatModeResumeOn)]
	}

	e.setpoints = make(map[int]*client.Value, len(allThermostatSetpointTypes))
	ccSP := client.CCThermostatSetpoint
	for _, st := range allThermostatSetpointTypes {
		pk := client.IntKey(st)
		val := e.getZWaveValue(client.StringKey("setpoint"), &ccSP, nil, &pk, true, false)
		e.setpoints[st] = val
		if e.unitValue == nil && st != thermostatSetpointNA && val != nil {
			e.unitValue = val
		}
	}

	ccOp := client.CCThermostatOperatingState
	e.operatingState = e.getZWaveValue(client.StringKey("state"), &ccOp, nil, nil, true, true)

	ccSensor := client.CCSensorMultilevel
	e.currentTemp = e.getZWaveValue(client.StringKey("Air temperature"), &ccSensor, nil, nil, true, true)
	if e.unitValue == nil {
		e.unitValue = e.currentTemp
	}
	e.currentHum = e.getZWaveValue(client.StringKey("Humidity"), &ccSensor, nil, nil, true, true)

	ccFanMode := client.CCThermostatFanMode
	e.fanMode = e.getZWaveValue(client.StringKey("mode"), &ccFanMode, nil, nil, true, true)

	ccFanState := client.CCThermostatFanState
	e.fanState = e.getZWaveValue(client.StringKey("state"), &ccFanState, nil, nil, true, true)

	e.setModesAndPresets()

	var sf int64
	if e.currentMode != nil && len(e.hvacPresets) > 1 {
		sf |= climate.FeaturePresetMode
	}
	if _, hasOff := e.hvacModes[climate.HVACOff]; hasOff {
		sf |= climate.FeatureTurnOff
		if len(e.hvacModes) > 1 {
			sf |= climate.FeatureTurnOn
		}
	}
	for _, v := range e.setpoints {
		if v != nil {
			sf |= climate.FeatureTargetTemperature
			break
		}
	}
	if _, hasHC := e.hvacModes[climate.HVACHeatCool]; hasHC {
		sf |= climate.FeatureTargetTemperatureRange
	}
	if e.fanMode != nil {
		sf |= climate.FeatureFanMode
	}
	e.Attr.SupportedFeatures = &sf
}

func (e *zwaveClimate) setModesAndPresets() {
	e.hvacModes = make(map[string]int)
	e.hvacModeOrd = nil
	e.hvacPresets = map[string]*int{climate.PresetNone: nil}
	e.presetOrd = []string{climate.PresetNone}

	if e.currentMode == nil {
		e.hvacModes[climate.HVACHeat] = thermostatModeHeat
		e.hvacModeOrd = []string{climate.HVACHeat}
		return
	}

	for _, key := range sortedNumericStateKeys(e.currentMode.Metadata.States) {
		modeID, err := strconv.Atoi(key)
		if err != nil {
			continue
		}
		modeName := e.currentMode.Metadata.States[key]
		if zwThermostatModes[modeID] {
			if haMode, ok := zwHVACModeMap[modeID]; ok {
				if _, exists := e.hvacModes[haMode]; !exists {
					e.hvacModeOrd = append(e.hvacModeOrd, haMode)
				}
				e.hvacModes[haMode] = modeID
			}
		} else {
			idCopy := modeID
			if _, exists := e.hvacPresets[modeName]; !exists {
				e.presetOrd = append(e.presetOrd, modeName)
			}
			e.hvacPresets[modeName] = &idCopy
		}
	}
}

func (e *zwaveClimate) Available() bool { return e.available() }

func (e *zwaveClimate) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveClimate) currentModeVal() *client.Value {
	return e.freshValue(e.currentMode)
}

func (e *zwaveClimate) currentModeSetpoints() []int {
	cm := e.currentModeVal()
	if cm == nil || cm.Value == nil {
		return []int{thermostatSetpointHeating}
	}
	modeID, ok := toInt(cm.Value)
	if !ok {
		return nil
	}
	return zwModeSetpointMap[modeID]
}

func (e *zwaveClimate) setpointTemp(st int) *float64 {
	v := e.freshValue(e.setpoints[st])
	if v == nil || v.Value == nil {
		return nil
	}
	f, ok := toFloat64(v.Value)
	if !ok {
		return nil
	}
	return &f
}

func (e *zwaveClimate) NativeTemperatureUnit() string {
	u := e.freshValue(e.unitValue)
	if u != nil && strings.Contains(strings.ToLower(u.Metadata.Unit), "f") {
		return "°F"
	}
	return "°C"
}

func (e *zwaveClimate) HVACMode() *string {
	cm := e.currentModeVal()
	if cm == nil || cm.Value == nil {
		m := climate.HVACHeat
		return &m
	}
	modeID, ok := toInt(cm.Value)
	if !ok {
		return nil
	}
	mode, ok := zwHVACModeMap[modeID]
	if !ok {
		return nil
	}
	if _, supported := e.hvacModes[mode]; !supported {
		return nil
	}
	return &mode
}

func (e *zwaveClimate) HVACModes() []string {
	return e.hvacModeOrd
}

func (e *zwaveClimate) HVACAction() *string {
	op := e.freshValue(e.operatingState)
	if op == nil || op.Value == nil {
		return nil
	}
	id, ok := toInt(op.Value)
	if !ok {
		return nil
	}
	if act, ok := zwHVACActionMap[id]; ok {
		return &act
	}
	return nil
}

func (e *zwaveClimate) CurrentHumidity() any {
	h := e.freshValue(e.currentHum)
	if h == nil || h.Value == nil {
		return nil
	}
	if f, ok := toFloat64(h.Value); ok {
		return f
	}
	return nil
}

func (e *zwaveClimate) NativeCurrentTemperature() *float64 {
	t := e.freshValue(e.currentTemp)
	if t == nil || t.Value == nil {
		return nil
	}
	f, ok := toFloat64(t.Value)
	if !ok {
		return nil
	}
	return &f
}

func (e *zwaveClimate) NativeTargetTemperature() *float64 {
	cm := e.currentModeVal()
	if cm != nil && cm.Value == nil {
		return nil
	}
	sps := e.currentModeSetpoints()
	if len(sps) != 1 {
		return nil
	}
	return e.setpointTemp(sps[0])
}

func (e *zwaveClimate) NativeTargetTemperatureHigh() *float64 {
	cm := e.currentModeVal()
	if cm != nil && cm.Value == nil {
		return nil
	}
	sps := e.currentModeSetpoints()
	if len(sps) < 2 {
		return nil
	}
	return e.setpointTemp(sps[1])
}

func (e *zwaveClimate) NativeTargetTemperatureLow() *float64 {
	cm := e.currentModeVal()
	if cm != nil && cm.Value == nil {
		return nil
	}
	sps := e.currentModeSetpoints()
	if len(sps) < 2 {
		return nil
	}
	return e.setpointTemp(sps[0])
}

func (e *zwaveClimate) PresetMode() *string {
	cm := e.currentModeVal()
	if cm == nil || cm.Value == nil {
		return nil
	}
	modeID, ok := toInt(cm.Value)
	if !ok {
		return nil
	}
	if !zwThermostatModes[modeID] {
		if label, ok := cm.Metadata.States[strconv.Itoa(modeID)]; ok {
			return &label
		}
		return nil
	}
	none := climate.PresetNone
	return &none
}

func (e *zwaveClimate) PresetModes() []string {
	return e.presetOrd
}

func (e *zwaveClimate) FanMode() *string {
	fm := e.freshValue(e.fanMode)
	if fm == nil || fm.Value == nil {
		return nil
	}
	key := formatStateKey(fm.Value)
	if label, ok := fm.Metadata.States[key]; ok {
		return &label
	}
	return nil
}

func (e *zwaveClimate) FanModes() []string {
	fm := e.freshValue(e.fanMode)
	if fm == nil || len(fm.Metadata.States) == 0 {
		return nil
	}
	keys := sortedNumericStateKeys(fm.Metadata.States)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, fm.Metadata.States[k])
	}
	return out
}

func (e *zwaveClimate) ExtraStateAttributes() *pyval.Dict {
	fs := e.freshValue(e.fanState)
	if fs == nil || fs.Value == nil {
		return nil
	}
	key := formatStateKey(fs.Value)
	if label, ok := fs.Metadata.States[key]; ok {
		d := pyval.NewDict()
		_ = d.Set("fan_state", label)
		return d
	}
	return nil
}

func (e *zwaveClimate) MinTemp() float64 {
	minTemp := 0.0
	isNative := false
	if sps := e.currentModeSetpoints(); len(sps) > 0 {
		if sp := e.freshValue(e.setpoints[sps[0]]); sp != nil && sp.Metadata.Min != nil && *sp.Metadata.Min != 0 {
			minTemp = *sp.Metadata.Min
			isNative = true
		}
	}
	if !isNative && e.NativeTemperatureUnit() == "°F" {
		return minTemp*9.0/5.0 + 32.0
	}
	return minTemp
}

func (e *zwaveClimate) MaxTemp() float64 {
	maxTemp := 50.0
	isNative := false
	if sps := e.currentModeSetpoints(); len(sps) > 0 {
		if sp := e.freshValue(e.setpoints[sps[0]]); sp != nil && sp.Metadata.Max != nil && *sp.Metadata.Max != 0 {
			maxTemp = *sp.Metadata.Max
			isNative = true
		}
	}
	if !isNative && e.NativeTemperatureUnit() == "°F" {
		return maxTemp*9.0/5.0 + 32.0
	}
	return maxTemp
}

func (e *zwaveClimate) roundSetpoint(temp float64) float64 {
	if e.NativeTemperatureUnit() != "°F" {
		return temp
	}
	rounded := math.Round(temp*2.0) / 2.0
	return math.Min(math.Max(rounded, e.MinTemp()), e.MaxTemp())
}

func (e *zwaveClimate) SetFanMode(ctx context.Context, mode string) error {
	fm := e.freshValue(e.fanMode)
	if fm == nil {
		return fmt.Errorf("fan mode not supported")
	}
	for k, label := range fm.Metadata.States {
		if label == mode {
			if id, err := strconv.Atoi(k); err == nil {
				return e.setValue(ctx, fm, id, nil)
			}
		}
	}
	return fmt.Errorf("received an invalid fan mode: %s", mode)
}

func (e *zwaveClimate) SetHVACMode(ctx context.Context, mode string) error {
	cm := e.currentModeVal()
	if cm == nil {
		return nil
	}
	if mode == climate.HVACOff && cm.Value != nil {
		if curID, ok := toInt(cm.Value); ok && curID != thermostatModeOff {
			e.lastModeMu.Lock()
			e.lastModeBeforeOff = &curID
			e.lastModeMu.Unlock()
		}
	}
	targetID, ok := e.hvacModes[mode]
	if !ok {
		return fmt.Errorf("unsupported hvac mode: %s", mode)
	}
	return e.setValue(ctx, cm, targetID, nil)
}

func (e *zwaveClimate) SetTemperature(ctx context.Context, kwargs *pyval.Dict) error {
	if kwargs == nil {
		return nil
	}
	if m, ok := kwargs.GetStr(climate.AttrHVACMode); ok && m != nil {
		if ms, ok := m.(string); ok {
			if err := e.SetHVACMode(ctx, ms); err != nil {
				return err
			}
		}
	}
	sps := e.currentModeSetpoints()
	switch len(sps) {
	case 1:
		sp := e.freshValue(e.setpoints[sps[0]])
		if sp == nil {
			return fmt.Errorf("setpoint value not available")
		}
		if temp, ok := extractFloatParam(kwargs, climate.AttrTemperature); ok {
			return e.setValue(ctx, sp, e.roundSetpoint(temp), nil)
		}
	case 2:
		spLow := e.freshValue(e.setpoints[sps[0]])
		spHigh := e.freshValue(e.setpoints[sps[1]])
		if spLow == nil || spHigh == nil {
			return fmt.Errorf("setpoint values not available")
		}
		if tLow, ok := extractFloatParam(kwargs, climate.AttrTargetTempLow); ok {
			if err := e.setValue(ctx, spLow, e.roundSetpoint(tLow), nil); err != nil {
				return err
			}
		}
		if tHigh, ok := extractFloatParam(kwargs, climate.AttrTargetTempHigh); ok {
			if err := e.setValue(ctx, spHigh, e.roundSetpoint(tHigh), nil); err != nil {
				return err
			}
		}
	}
	return nil
}

func (e *zwaveClimate) TurnOff(ctx context.Context) error {
	return e.SetHVACMode(ctx, climate.HVACOff)
}

func (e *zwaveClimate) TurnOn(ctx context.Context) error {
	if m := e.HVACMode(); m == nil || *m != climate.HVACOff {
		return nil
	}
	cm := e.currentModeVal()
	if cm == nil {
		return nil
	}
	if e.supportsResume {
		return e.setValue(ctx, cm, thermostatModeResumeOn, nil)
	}
	e.lastModeMu.Lock()
	prev := e.lastModeBeforeOff
	e.lastModeBeforeOff = nil
	e.lastModeMu.Unlock()
	if prev != nil {
		return e.setValue(ctx, cm, *prev, nil)
	}
	for _, candidate := range []string{climate.HVACHeatCool, climate.HVACHeat, climate.HVACCool} {
		if _, ok := e.hvacModes[candidate]; ok {
			return e.SetHVACMode(ctx, candidate)
		}
	}
	for _, mode := range e.hvacModeOrd {
		if mode != climate.HVACOff {
			return e.SetHVACMode(ctx, mode)
		}
	}
	return nil
}

func (e *zwaveClimate) SetPresetMode(ctx context.Context, preset string) error {
	cm := e.currentModeVal()
	if cm == nil {
		return nil
	}
	if preset == climate.PresetNone {
		if m := e.HVACMode(); m != nil {
			return e.SetHVACMode(ctx, *m)
		}
		for _, mode := range e.hvacModeOrd {
			if mode != climate.HVACOff {
				return e.SetHVACMode(ctx, mode)
			}
		}
		return nil
	}
	presetID, ok := e.hvacPresets[preset]
	if !ok || presetID == nil {
		return fmt.Errorf("unsupported preset mode: %s", preset)
	}
	return e.setValue(ctx, cm, *presetID, nil)
}

// dynamicCurrentTempClimate resolves its current temperature via DynamicCurrentTempClimateDataTemplate.
type dynamicCurrentTempClimate struct {
	zwaveClimate
}

func newDynamicCurrentTempClimate(rt *EntryRuntime, info *DiscoveryInfo) *dynamicCurrentTempClimate {
	e := &dynamicCurrentTempClimate{}
	e.initClimate(rt, info)
	return e
}

func (e *dynamicCurrentTempClimate) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *dynamicCurrentTempClimate) NativeCurrentTemperature() *float64 {
	if data, ok := e.info.PlatformData.(DynamicCurrentTempClimateData); ok {
		fresh := data
		fresh.DependentValue = e.freshValue(data.DependentValue)
		if val := e.freshValue(CurrentTemperatureValue(fresh)); val != nil && val.Value != nil {
			if f, ok := toFloat64(val.Value); ok {
				return &f
			}
		}
	}
	return e.zwaveClimate.NativeCurrentTemperature()
}
