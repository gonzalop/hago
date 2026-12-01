package esphome

import (
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/units"
	"google.golang.org/protobuf/proto"
)

const (
	climateFeatCurrentTemp      uint32 = 1 << 0
	climateFeatTwoPointTemp     uint32 = 1 << 1
	climateFeatRequiresTwoPoint uint32 = 1 << 2
	climateFeatCurrentHumidity  uint32 = 1 << 3
	climateFeatTargetHumidity   uint32 = 1 << 4
	climateFeatAction           uint32 = 1 << 5
)

var (
	climateModesToHA = map[pb.ClimateMode]string{
		pb.ClimateMode_CLIMATE_MODE_OFF:       climate.HVACOff,
		pb.ClimateMode_CLIMATE_MODE_HEAT_COOL: climate.HVACHeatCool,
		pb.ClimateMode_CLIMATE_MODE_COOL:      climate.HVACCool,
		pb.ClimateMode_CLIMATE_MODE_HEAT:      climate.HVACHeat,
		pb.ClimateMode_CLIMATE_MODE_FAN_ONLY:  climate.HVACFanOnly,
		pb.ClimateMode_CLIMATE_MODE_DRY:       climate.HVACDry,
		pb.ClimateMode_CLIMATE_MODE_AUTO:      climate.HVACAuto,
	}
	haToClimateModes = invertMap(climateModesToHA)

	climateActionsToHA = map[pb.ClimateAction]string{
		pb.ClimateAction_CLIMATE_ACTION_OFF:        "off",
		pb.ClimateAction_CLIMATE_ACTION_COOLING:    "cooling",
		pb.ClimateAction_CLIMATE_ACTION_HEATING:    "heating",
		pb.ClimateAction_CLIMATE_ACTION_IDLE:       "idle",
		pb.ClimateAction_CLIMATE_ACTION_DRYING:     "drying",
		pb.ClimateAction_CLIMATE_ACTION_FAN:        "fan",
		pb.ClimateAction_CLIMATE_ACTION_DEFROSTING: "defrosting",
	}

	climateFanModesToHA = map[pb.ClimateFanMode]string{
		pb.ClimateFanMode_CLIMATE_FAN_ON:      "on",
		pb.ClimateFanMode_CLIMATE_FAN_OFF:     "off",
		pb.ClimateFanMode_CLIMATE_FAN_AUTO:    climate.FanAuto,
		pb.ClimateFanMode_CLIMATE_FAN_LOW:     climate.FanLow,
		pb.ClimateFanMode_CLIMATE_FAN_MEDIUM:  climate.FanMedium,
		pb.ClimateFanMode_CLIMATE_FAN_HIGH:    climate.FanHigh,
		pb.ClimateFanMode_CLIMATE_FAN_MIDDLE:  "middle",
		pb.ClimateFanMode_CLIMATE_FAN_FOCUS:   "focus",
		pb.ClimateFanMode_CLIMATE_FAN_DIFFUSE: "diffuse",
		pb.ClimateFanMode_CLIMATE_FAN_QUIET:   "quiet",
	}
	haToClimateFanModes = invertMap(climateFanModesToHA)

	climateSwingModesToHA = map[pb.ClimateSwingMode]string{
		pb.ClimateSwingMode_CLIMATE_SWING_OFF:        climate.SwingOff,
		pb.ClimateSwingMode_CLIMATE_SWING_BOTH:       "both",
		pb.ClimateSwingMode_CLIMATE_SWING_VERTICAL:   "vertical",
		pb.ClimateSwingMode_CLIMATE_SWING_HORIZONTAL: "horizontal",
	}
	haToClimateSwingModes = invertMap(climateSwingModesToHA)

	climatePresetsToHA = map[pb.ClimatePreset]string{
		pb.ClimatePreset_CLIMATE_PRESET_NONE:     climate.PresetNone,
		pb.ClimatePreset_CLIMATE_PRESET_HOME:     "home",
		pb.ClimatePreset_CLIMATE_PRESET_AWAY:     "away",
		pb.ClimatePreset_CLIMATE_PRESET_BOOST:    "boost",
		pb.ClimatePreset_CLIMATE_PRESET_COMFORT:  "comfort",
		pb.ClimatePreset_CLIMATE_PRESET_ECO:      "eco",
		pb.ClimatePreset_CLIMATE_PRESET_SLEEP:    "sleep",
		pb.ClimatePreset_CLIMATE_PRESET_ACTIVITY: "activity",
	}
	haToClimatePresets = invertMap(climatePresetsToHA)
)

func invertMap[K comparable, V comparable](m map[K]V) map[V]K {
	out := make(map[V]K, len(m))
	for k, v := range m {
		out[v] = k
	}
	return out
}

func mapTemperatureUnit(u pb.TemperatureUnit) string {
	switch u {
	case pb.TemperatureUnit_TEMPERATURE_UNIT_FAHRENHEIT:
		return units.TemperatureFahrenheit
	case pb.TemperatureUnit_TEMPERATURE_UNIT_KELVIN:
		return units.TemperatureKelvin
	default:
		return units.TemperatureCelsius
	}
}

type esphomeClimate struct {
	climate.Entity
	esp           *esphomeEntity
	featureFlags  uint32
	customFans    []string
	customPresets []string
}

func newClimate(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeClimate{}
	initEsphomeEntity(e, &e.esp, esp, rd, climate.Domain, info)
	return e
}

func climateFeaturesCompat(info *pb.ListEntitiesClimateResponse, av api.Version) uint32 {
	if apiVersionLessThan(av, 1, 13) {
		var flags uint32
		if info.SupportsCurrentTemperature {
			flags |= climateFeatCurrentTemp
		}
		if info.SupportsTwoPointTargetTemperature {
			flags |= climateFeatRequiresTwoPoint
		}
		if info.SupportsCurrentHumidity {
			flags |= climateFeatCurrentHumidity
		}
		if info.SupportsTargetHumidity {
			flags |= climateFeatTargetHumidity
		}
		if info.SupportsAction {
			flags |= climateFeatAction
		}
		return flags
	}
	return info.FeatureFlags
}

func (e *esphomeClimate) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesClimateResponse)
	e.esp.rd.mu.RLock()
	av := e.esp.rd.APIVersion
	e.esp.rd.mu.RUnlock()

	e.featureFlags = climateFeaturesCompat(info, av)
	e.Attr.TranslationKey = entity.Set(new("climate"))
	e.AttrNativeTemperatureUnit = mapTemperatureUnit(info.TemperatureUnit)
	e.AttrPrecision = entity.Set(climatePrecision(info))

	hvacModes := make([]string, 0, len(info.SupportedModes))
	for _, m := range info.SupportedModes {
		if ha, ok := climateModesToHA[m]; ok {
			hvacModes = append(hvacModes, ha)
		}
	}
	e.AttrHVACModes = hvacModes

	e.customFans = append([]string(nil), info.SupportedCustomFanModes...)
	fanModes := make([]string, 0, len(info.SupportedFanModes)+len(e.customFans))
	for _, m := range info.SupportedFanModes {
		if ha, ok := climateFanModesToHA[m]; ok {
			fanModes = append(fanModes, ha)
		}
	}
	fanModes = append(fanModes, e.customFans...)
	e.AttrFanModes = fanModes

	e.customPresets = append([]string(nil), info.SupportedCustomPresets...)
	var presets []string
	if apiVersionLessThan(av, 1, 5) {
		//lint:ignore SA1019 legacy pre-1.5 away compat
		if info.LegacySupportsAway {
			presets = append(presets, "home", "away")
		}
	} else {
		for _, p := range info.SupportedPresets {
			if ha, ok := climatePresetsToHA[p]; ok {
				presets = append(presets, ha)
			}
		}
	}
	presets = append(presets, e.customPresets...)
	e.AttrPresetModes = presets

	swingModes := make([]string, 0, len(info.SupportedSwingModes))
	for _, m := range info.SupportedSwingModes {
		if ha, ok := climateSwingModesToHA[m]; ok {
			swingModes = append(swingModes, ha)
		}
	}
	e.AttrSwingModes = swingModes

	step := math.Round(float64(info.VisualTargetTemperatureStep)*10) / 10
	e.AttrTargetTemperatureStep = &step
	e.AttrMinTemp = entity.Set(float64(info.VisualMinTemperature))
	e.AttrMaxTemp = entity.Set(float64(info.VisualMaxTemperature))
	e.AttrMinHumidity = entity.Set(math.Round(float64(info.VisualMinHumidity)))
	e.AttrMaxHumidity = entity.Set(math.Round(float64(info.VisualMaxHumidity)))

	var sf int64
	if e.featureFlags&climateFeatTargetHumidity != 0 {
		sf |= climate.FeatureTargetHumidity
	}
	if e.featureFlags&climateFeatRequiresTwoPoint != 0 {
		sf |= climate.FeatureTargetTemperatureRange
	} else {
		sf |= climate.FeatureTargetTemperature
		if e.featureFlags&climateFeatTwoPointTemp != 0 {
			sf |= climate.FeatureTargetTemperatureRange
		}
	}
	if len(e.AttrPresetModes) > 0 {
		sf |= climate.FeaturePresetMode
	}
	if len(e.AttrFanModes) > 0 {
		sf |= climate.FeatureFanMode
	}
	if len(e.AttrSwingModes) > 0 {
		sf |= climate.FeatureSwingMode
	}
	if len(hvacModes) > 1 && slices.Contains(hvacModes, climate.HVACOff) {
		sf |= climate.FeatureTurnOff | climate.FeatureTurnOn
	}
	e.Attr.SupportedFeatures = &sf
}

func climatePrecision(info *pb.ListEntitiesClimateResponse) float64 {
	step := float64(info.VisualCurrentTemperatureStep)
	if step == 0 {
		step = float64(info.VisualTargetTemperatureStep)
	}
	for _, p := range []float64{climate.PrecisionWhole, climate.PrecisionHalves, climate.PrecisionTenths} {
		if step >= p {
			return p
		}
	}
	return climate.PrecisionTenths
}

func finitePtr(v float32) *float64 {
	f := float64(v)
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return &f
}

func (e *esphomeClimate) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrHVACMode = nil
		e.AttrHVACAction = nil
		e.AttrFanMode = nil
		e.AttrPresetMode = nil
		e.AttrSwingMode = nil
		e.AttrNativeCurrentTemperature = nil
		e.AttrCurrentHumidity = nil
		e.AttrNativeTargetTemperature = nil
		e.AttrNativeTargetTemperatureLow = nil
		e.AttrNativeTargetTemperatureHigh = nil
		e.AttrTargetHumidity = nil
		return
	}
	st := msg.(*pb.ClimateStateResponse)
	if st.MissingState {
		e.applyState(nil, false)
		return
	}
	e.esp.rd.mu.RLock()
	av := e.esp.rd.APIVersion
	e.esp.rd.mu.RUnlock()

	if m, ok := climateModesToHA[st.Mode]; ok {
		e.AttrHVACMode = &m
	} else {
		e.AttrHVACMode = nil
	}
	if e.featureFlags&climateFeatAction != 0 {
		if a, ok := climateActionsToHA[st.Action]; ok {
			e.AttrHVACAction = &a
		} else {
			e.AttrHVACAction = nil
		}
	} else {
		e.AttrHVACAction = nil
	}
	if st.CustomFanMode != "" {
		cf := st.CustomFanMode
		e.AttrFanMode = &cf
	} else if fm, ok := climateFanModesToHA[st.FanMode]; ok {
		e.AttrFanMode = &fm
	} else {
		e.AttrFanMode = nil
	}
	if st.CustomPreset != "" {
		cp := st.CustomPreset
		e.AttrPresetMode = &cp
	} else if apiVersionLessThan(av, 1, 5) {
		p := "home"
		//lint:ignore SA1019 legacy pre-1.5 away compat
		if st.UnusedLegacyAway {
			p = "away"
		}
		e.AttrPresetMode = &p
	} else if pm, ok := climatePresetsToHA[st.Preset]; ok {
		e.AttrPresetMode = &pm
	} else {
		e.AttrPresetMode = nil
	}
	if sm, ok := climateSwingModesToHA[st.SwingMode]; ok {
		e.AttrSwingMode = &sm
	} else {
		e.AttrSwingMode = nil
	}

	if e.featureFlags&climateFeatCurrentTemp != 0 {
		e.AttrNativeCurrentTemperature = finitePtr(st.CurrentTemperature)
	} else {
		e.AttrNativeCurrentTemperature = nil
	}
	if e.featureFlags&climateFeatCurrentHumidity != 0 && !math.IsNaN(float64(st.CurrentHumidity)) && !math.IsInf(float64(st.CurrentHumidity), 0) {
		e.AttrCurrentHumidity = int64(math.Round(float64(st.CurrentHumidity)))
	} else {
		e.AttrCurrentHumidity = nil
	}

	if e.featureFlags&(climateFeatRequiresTwoPoint|climateFeatTwoPointTemp) == 0 {
		e.AttrNativeTargetTemperature = finitePtr(st.TargetTemperature)
	} else if e.AttrHVACMode != nil && *e.AttrHVACMode == climate.HVACHeat {
		e.AttrNativeTargetTemperature = finitePtr(st.TargetTemperatureLow)
	} else if e.AttrHVACMode != nil && *e.AttrHVACMode == climate.HVACCool {
		e.AttrNativeTargetTemperature = finitePtr(st.TargetTemperatureHigh)
	} else {
		e.AttrNativeTargetTemperature = nil
	}
	e.AttrNativeTargetTemperatureLow = finitePtr(st.TargetTemperatureLow)
	e.AttrNativeTargetTemperatureHigh = finitePtr(st.TargetTemperatureHigh)
	if e.featureFlags&climateFeatTargetHumidity != 0 && !math.IsNaN(float64(st.TargetHumidity)) && !math.IsInf(float64(st.TargetHumidity), 0) {
		e.AttrTargetHumidity = int64(math.Round(float64(st.TargetHumidity)))
	} else {
		e.AttrTargetHumidity = nil
	}
}

func (e *esphomeClimate) writeOnDeviceUpdate() bool { return false }

func (e *esphomeClimate) AddedToHass(context.Context) error {
	e.esp.addedToHass()
	return nil
}

func (e *esphomeClimate) SetTemperature(_ context.Context, kwargs *pyval.Dict) error {
	var (
		key          uint32
		featureFlags uint32
		curHVACMode  string
	)
	e.Mutate(func() {
		key = e.esp.key
		featureFlags = e.featureFlags
		if e.AttrHVACMode != nil {
			curHVACMode = *e.AttrHVACMode
		}
	})
	req := &pb.ClimateCommandRequest{
		Key:      key,
		DeviceId: e.esp.deviceID,
	}
	if kwargs != nil {
		var argMode *string
		if v, ok := kwargs.GetStr(climate.AttrHVACMode); ok && v != nil {
			ms := pyval.Str(v)
			argMode = &ms
			if cm, ok := haToClimateModes[ms]; ok {
				req.HasMode = true
				req.Mode = cm
			}
		}
		if v, ok := kwargs.GetStr(climate.AttrTemperature); ok && v != nil {
			temp, _ := pyval.AsFloat(v)
			if featureFlags&(climateFeatRequiresTwoPoint|climateFeatTwoPointTemp) == 0 {
				req.HasTargetTemperature = true
				req.TargetTemperature = float32(temp)
			} else {
				mode := curHVACMode
				if argMode != nil {
					mode = *argMode
				}
				switch mode {
				case climate.HVACHeat:
					req.HasTargetTemperatureLow = true
					req.TargetTemperatureLow = float32(temp)
				case climate.HVACCool:
					req.HasTargetTemperatureHigh = true
					req.TargetTemperatureHigh = float32(temp)
				default:
					return &core.ServiceValidationError{
						TranslationDomain: Domain,
						TranslationKey:    "action_call_failed",
						Placeholders: map[string]string{
							"call_name":   "climate.set_temperature",
							"device_name": e.esp.rd.Title,
							"error":       fmt.Sprintf("Setting target_temperature is only supported in %s or %s modes", climate.HVACHeat, climate.HVACCool),
						},
					}
				}
			}
		}
		if v, ok := kwargs.GetStr(climate.AttrTargetTempLow); ok && v != nil {
			lo, _ := pyval.AsFloat(v)
			req.HasTargetTemperatureLow = true
			req.TargetTemperatureLow = float32(lo)
		}
		if v, ok := kwargs.GetStr(climate.AttrTargetTempHigh); ok && v != nil {
			hi, _ := pyval.AsFloat(v)
			req.HasTargetTemperatureHigh = true
			req.TargetTemperatureHigh = float32(hi)
		}
	}
	return e.esp.sendCommand(req)
}

func (e *esphomeClimate) SetHumidity(_ context.Context, humidity int64) error {
	return e.esp.sendCommand(&pb.ClimateCommandRequest{
		Key:               e.esp.currentKey(),
		DeviceId:          e.esp.deviceID,
		HasTargetHumidity: true,
		TargetHumidity:    float32(humidity),
	})
}

func (e *esphomeClimate) SetHVACMode(_ context.Context, mode string) error {
	cm, ok := haToClimateModes[mode]
	if !ok {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Unsupported HVAC mode %q", mode)}
	}
	return e.esp.sendCommand(&pb.ClimateCommandRequest{
		Key:      e.esp.currentKey(),
		DeviceId: e.esp.deviceID,
		HasMode:  true,
		Mode:     cm,
	})
}

func (e *esphomeClimate) SetPresetMode(_ context.Context, mode string) error {
	var (
		key      uint32
		isCustom bool
	)
	e.Mutate(func() {
		key = e.esp.key
		isCustom = slices.Contains(e.customPresets, mode)
	})
	req := &pb.ClimateCommandRequest{
		Key:      key,
		DeviceId: e.esp.deviceID,
	}
	if isCustom {
		req.HasCustomPreset = true
		req.CustomPreset = mode
	} else if p, ok := haToClimatePresets[mode]; ok {
		req.HasPreset = true
		req.Preset = p
	}
	return e.esp.sendCommand(req)
}

func (e *esphomeClimate) SetFanMode(_ context.Context, mode string) error {
	var (
		key      uint32
		isCustom bool
	)
	e.Mutate(func() {
		key = e.esp.key
		isCustom = slices.Contains(e.customFans, mode)
	})
	req := &pb.ClimateCommandRequest{
		Key:      key,
		DeviceId: e.esp.deviceID,
	}
	if isCustom {
		req.HasCustomFanMode = true
		req.CustomFanMode = mode
	} else if fm, ok := haToClimateFanModes[mode]; ok {
		req.HasFanMode = true
		req.FanMode = fm
	}
	return e.esp.sendCommand(req)
}

func (e *esphomeClimate) SetSwingMode(_ context.Context, mode string) error {
	sm, ok := haToClimateSwingModes[mode]
	if !ok {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Unsupported swing mode %q", mode)}
	}
	return e.esp.sendCommand(&pb.ClimateCommandRequest{
		Key:          e.esp.currentKey(),
		DeviceId:     e.esp.deviceID,
		HasSwingMode: true,
		SwingMode:    sm,
	})
}
