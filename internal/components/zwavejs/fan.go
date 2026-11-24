package zwavejs

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strconv"
	"sync"

	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	fanDefaultLow        = 1
	fanDefaultHigh       = 99
	multilevelSetPrevVal = 255
)

func buildFanEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	switch info.PlatformHint {
	case "has_fan_value_mapping":
		return []entity.Entity{newValueMappingZWaveFan(rt, info)}
	case "thermostat_fan":
		return []entity.Entity{newZWaveThermostatFan(rt, info)}
	default:
		return []entity.Entity{newZWaveFan(rt, info)}
	}
}

func percentageToRangedValue(low, high int, pct int64) float64 {
	return float64(high-low+1) * float64(pct) / 100.0
}

func rangedValueToPercentage(low, high, val int) int64 {
	if val <= 0 {
		return 0
	}
	return int64(float64(val-low+1) * 100.0 / float64(high-low+1))
}

// zwaveFan represents a standard multilevel Z-Wave fan.
type zwaveFan struct {
	fan.Entity
	zwaveBase
	targetValue *client.Value

	optMu              sync.Mutex
	useOptimisticState bool
}

func newZWaveFan(rt *EntryRuntime, info *DiscoveryInfo) *zwaveFan {
	e := &zwaveFan{}
	e.initBase(&e.Base, rt, info)
	e.targetValue = e.getZWaveValue(client.StringKey("targetValue"), nil, nil, nil, false, false)
	sf := fan.FeatureSetSpeed | fan.FeatureTurnOff | fan.FeatureTurnOn
	e.Attr.SupportedFeatures = &sf
	e.AttrSpeedCount = 100
	return e
}

func (e *zwaveFan) Available() bool { return e.available() }

func (e *zwaveFan) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveFan) IsOn() *bool {
	e.optMu.Lock()
	if e.useOptimisticState {
		e.useOptimisticState = false
		e.optMu.Unlock()
		t := true
		return &t
	}
	e.optMu.Unlock()
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	v, ok := toInt(pv.Value)
	if !ok {
		return nil
	}
	on := v > 0
	return &on
}

func (e *zwaveFan) Percentage() *int64 {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	v, ok := toInt(pv.Value)
	if !ok {
		return nil
	}
	pct := rangedValueToPercentage(fanDefaultLow, fanDefaultHigh, v)
	return &pct
}

func (e *zwaveFan) SetPercentage(ctx context.Context, pct int64) error {
	if e.targetValue == nil {
		return nil
	}
	var zwaveSpeed int
	if pct > 0 {
		zwaveSpeed = int(math.Ceil(percentageToRangedValue(fanDefaultLow, fanDefaultHigh, pct)))
	}
	return e.setValue(ctx, e.targetValue, zwaveSpeed, nil)
}

func (e *zwaveFan) TurnOn(ctx context.Context, params *pyval.Dict) error {
	if params != nil {
		if p, ok := params.Get(fan.AttrPercentage); ok && p != nil {
			if pi, ok := toInt(p); ok {
				return e.SetPercentage(ctx, int64(pi))
			}
		}
	}
	pv := e.primaryValue()
	if pv == nil || pv.CommandClass != client.CCSwitchMultilevel {
		return fmt.Errorf("`percentage` or `preset_mode` must be provided")
	}
	if e.targetValue == nil {
		return nil
	}
	if err := e.setValue(ctx, e.targetValue, multilevelSetPrevVal, nil); err != nil {
		return err
	}
	e.optMu.Lock()
	e.useOptimisticState = true
	e.optMu.Unlock()
	entity.WriteState(e)
	return nil
}

func (e *zwaveFan) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if e.targetValue == nil {
		return nil
	}
	return e.setValue(ctx, e.targetValue, 0, nil)
}

// valueMappingZWaveFan represents a Z-Wave fan with discrete speed ranges and optional presets.
type valueMappingZWaveFan struct {
	zwaveFan
	provider FanValueMappingProvider
}

func newValueMappingZWaveFan(rt *EntryRuntime, info *DiscoveryInfo) *valueMappingZWaveFan {
	e := &valueMappingZWaveFan{}
	e.initBase(&e.Base, rt, info)
	e.targetValue = e.getZWaveValue(client.StringKey("targetValue"), nil, nil, nil, false, false)
	if p, ok := info.PlatformDataTemplate.(FanValueMappingProvider); ok {
		e.provider = p
	}
	return e
}

func (e *valueMappingZWaveFan) mapping() *FanValueMapping {
	if e.provider == nil {
		return nil
	}
	return e.provider.GetFanValueMapping(e.info.PlatformData)
}

func (e *valueMappingZWaveFan) Available() bool {
	return e.available() && e.mapping() != nil
}

func (e *valueMappingZWaveFan) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *valueMappingZWaveFan) SupportedFeatures() *int64 {
	flags := fan.FeatureSetSpeed | fan.FeatureTurnOff | fan.FeatureTurnOn
	if m := e.mapping(); m != nil && len(m.Presets) > 0 {
		flags |= fan.FeaturePresetMode
	}
	return &flags
}

func (e *valueMappingZWaveFan) SpeedCount() int64 {
	if m := e.mapping(); m != nil && len(m.Speeds) > 0 {
		return int64(len(m.Speeds))
	}
	return 100
}

func (e *valueMappingZWaveFan) PresetModes() []string {
	m := e.mapping()
	if m == nil || len(m.Presets) == 0 {
		return nil
	}
	keys := make([]int, 0, len(m.Presets))
	for k := range m.Presets {
		keys = append(keys, k)
	}
	sort.Ints(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, m.Presets[k])
	}
	return out
}

func (e *valueMappingZWaveFan) PresetMode() *string {
	m := e.mapping()
	pv := e.primaryValue()
	if m == nil || pv == nil || pv.Value == nil {
		return nil
	}
	v, ok := toInt(pv.Value)
	if !ok {
		return nil
	}
	if p, ok := m.Presets[v]; ok {
		return &p
	}
	return nil
}

func (e *valueMappingZWaveFan) Percentage() *int64 {
	m := e.mapping()
	pv := e.primaryValue()
	if m == nil || pv == nil || pv.Value == nil {
		return nil
	}
	if e.PresetMode() != nil {
		return nil
	}
	v, ok := toInt(pv.Value)
	if !ok {
		return nil
	}
	if v == 0 {
		var z int64
		return &z
	}
	for idx, rng := range m.Speeds {
		if rng[0] <= v && v <= rng[1] {
			pct := rangedValueToPercentage(1, len(m.Speeds), idx+1)
			return &pct
		}
	}
	return nil
}

func (e *valueMappingZWaveFan) SetPercentage(ctx context.Context, pct int64) error {
	m := e.mapping()
	if m == nil || e.targetValue == nil {
		return nil
	}
	var zwaveSpeed int
	if pct > 0 && len(m.Speeds) > 0 {
		level := min(max(int(math.Ceil(percentageToRangedValue(1, len(m.Speeds), pct))), 1), len(m.Speeds))
		rng := m.Speeds[level-1]
		zwaveSpeed = (rng[0] + rng[1]) / 2
	}
	return e.setValue(ctx, e.targetValue, zwaveSpeed, nil)
}

func (e *valueMappingZWaveFan) SetPresetMode(ctx context.Context, mode string) error {
	m := e.mapping()
	if m == nil || e.targetValue == nil {
		return nil
	}
	for val, mapped := range m.Presets {
		if mapped == mode {
			return e.setValue(ctx, e.targetValue, val, nil)
		}
	}
	return nil
}

func (e *valueMappingZWaveFan) TurnOn(ctx context.Context, params *pyval.Dict) error {
	if params != nil {
		if p, ok := params.Get(fan.AttrPercentage); ok && p != nil {
			if pi, ok := toInt(p); ok {
				return e.SetPercentage(ctx, int64(pi))
			}
		}
		if pm, ok := params.Get(fan.AttrPresetMode); ok && pm != nil {
			if ps, ok := pm.(string); ok {
				return e.SetPresetMode(ctx, ps)
			}
		}
	}
	pv := e.primaryValue()
	if pv == nil || pv.CommandClass != client.CCSwitchMultilevel {
		return fmt.Errorf("`percentage` or `preset_mode` must be provided")
	}
	if e.targetValue == nil {
		return nil
	}
	if err := e.setValue(ctx, e.targetValue, multilevelSetPrevVal, nil); err != nil {
		return err
	}
	e.optMu.Lock()
	e.useOptimisticState = true
	e.optMu.Unlock()
	entity.WriteState(e)
	return nil
}

// zwaveThermostatFan represents a Z-Wave thermostat fan entity.
type zwaveThermostatFan struct {
	fan.Entity
	zwaveBase
	fanOff   *client.Value
	fanState *client.Value
}

func newZWaveThermostatFan(rt *EntryRuntime, info *DiscoveryInfo) *zwaveThermostatFan {
	e := &zwaveThermostatFan{}
	e.initBase(&e.Base, rt, info)

	ccFanMode := client.CCThermostatFanMode
	e.fanOff = e.getZWaveValue(client.StringKey("off"), &ccFanMode, nil, nil, true, false)

	ccFanState := client.CCThermostatFanState
	e.fanState = e.getZWaveValue(client.StringKey("state"), &ccFanState, nil, nil, true, false)
	return e
}

func (e *zwaveThermostatFan) Available() bool { return e.available() }

func (e *zwaveThermostatFan) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveThermostatFan) SupportedFeatures() *int64 {
	sf := fan.FeaturePresetMode
	if e.fanOff != nil {
		sf |= fan.FeatureTurnOn | fan.FeatureTurnOff
	}
	return &sf
}

func (e *zwaveThermostatFan) IsOn() *bool {
	v := e.freshValue(e.fanOff)
	if v == nil || v.Value == nil {
		return nil
	}
	b, ok := v.Value.(bool)
	if !ok {
		return nil
	}
	on := !b
	return &on
}

func (e *zwaveThermostatFan) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	if e.fanOff == nil {
		return fmt.Errorf("unhandled action turn_on")
	}
	return e.setValue(ctx, e.fanOff, false, nil)
}

func (e *zwaveThermostatFan) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	if e.fanOff == nil {
		return fmt.Errorf("unhandled action turn_off")
	}
	return e.setValue(ctx, e.fanOff, true, nil)
}

func (e *zwaveThermostatFan) PresetModes() []string {
	pv := e.primaryValue()
	if pv == nil || len(pv.Metadata.States) == 0 {
		return nil
	}
	keys := sortedNumericStateKeys(pv.Metadata.States)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, pv.Metadata.States[k])
	}
	return out
}

func (e *zwaveThermostatFan) PresetMode() *string {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	key := formatStateKey(pv.Value)
	if label, ok := pv.Metadata.States[key]; ok {
		return &label
	}
	return nil
}

func (e *zwaveThermostatFan) SetPresetMode(ctx context.Context, mode string) error {
	pv := e.primaryValue()
	if pv == nil {
		return nil
	}
	for k, label := range pv.Metadata.States {
		if label == mode {
			if id, err := strconv.Atoi(k); err == nil {
				return e.setValue(ctx, pv, id, nil)
			}
		}
	}
	return fmt.Errorf("received an invalid fan mode: %s", mode)
}

func (e *zwaveThermostatFan) ExtraStateAttributes() *pyval.Dict {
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
