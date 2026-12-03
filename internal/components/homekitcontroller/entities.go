package homekitcontroller

import (
	"context"
	"fmt"
	"math"
	"strings"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/climate"
	selectent "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type hkEntity interface {
	entity.Entity
	platform() string
	watchIDs() []CharID
	pollIDs() []CharID
	applyValues(vals map[CharID]any)
	setAvailable(avail bool)
}

const (
	categoryConfig     = "config"
	categoryDiagnostic = "diagnostic"
)

func optStrPtr(s string) entity.Opt[*string] {
	if s == "" {
		return entity.Opt[*string]{}
	}
	v := s
	return entity.Set(&v)
}

func regStrPtr(s string) registry.Opt[*string] {
	if s == "" {
		return registry.Opt[*string]{}
	}
	v := s
	return registry.Set(&v)
}

func deviceInfoForAccessory(d *hkDevice, acc Accessory, viaDeviceID string) *registry.DeviceInfo {
	hkid := d.uniqueID
	name := acc.infoString(CharName)
	if name == "" {
		name = fmt.Sprintf("HomeKit %s (%d)", hkid, acc.AID)
	}
	info := &registry.DeviceInfo{
		Identifiers:  [][2]string{{IdentifierAccessoryID, fmt.Sprintf("%s:aid:%d", hkid, acc.AID)}},
		Name:         regStrPtr(name),
		Manufacturer: regStrPtr(acc.infoString(CharManufacturer)),
		Model:        regStrPtr(acc.infoString(CharModel)),
		SWVersion:    regStrPtr(acc.infoString(CharFirmwareRevision)),
		HWVersion:    regStrPtr(acc.infoString(CharHardwareRevision)),
		SerialNumber: regStrPtr(acc.infoString(CharSerialNumber)),
	}
	if viaDeviceID != "" && acc.AID != 1 {
		info.ViaDeviceID = regStrPtr(viaDeviceID)
	}
	return info
}

func serviceName(acc Accessory, svc Service, fallback string) string {
	accName := acc.infoString(CharName)
	svcName := ""
	if ch := svc.findChar(CharName); ch != nil {
		if s, ok := ch.Value.(string); ok {
			svcName = strings.TrimSpace(s)
		}
	}
	if svcName == "" {
		svcName = fallback
	}
	if accName == "" {
		return svcName
	}
	if svcName == "" {
		return accName
	}
	lowAcc := strings.ToLower(accName)
	lowSvc := strings.ToLower(svcName)
	if strings.HasPrefix(lowSvc, lowAcc) {
		return svcName
	}
	if !strings.Contains(lowSvc, lowAcc) && !strings.Contains(lowAcc, lowSvc) {
		return accName + " " + svcName
	}
	return accName
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	default:
		return 0, false
	}
}

func toInt(v any) (int, bool) {
	f, ok := toFloat64(v)
	if !ok {
		return 0, false
	}
	return int(math.Round(f)), true
}

func toBool(v any) (bool, bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case float64:
		return x != 0, true
	case int:
		return x != 0, true
	default:
		return false, false
	}
}

func collectPerms(aid int, chars ...*Characteristic) (watch, poll []CharID) {
	for _, ch := range chars {
		if ch == nil {
			continue
		}
		id := CharID{AID: aid, IID: ch.IID}
		if ch.hasPerm("ev") {
			watch = append(watch, id)
		}
		if ch.hasPerm("pr") {
			poll = append(poll, id)
		}
	}
	return watch, poll
}

// buildEntities inspects all accessories returned by GET /accessories and builds
// HA-compatible entities for each supported service and characteristic.
func buildEntities(d *hkDevice, accessories []Accessory) []hkEntity {
	var out []hkEntity
	var bridgeDevID string

	// Ensure aid:1 is registered first so bridged child accessories (aid != 1)
	// can populate ViaDeviceID with its device registry ID.
	if len(accessories) > 1 && d.in.o.Reg != nil && d.entry != nil {
		for _, acc := range accessories {
			if acc.AID == 1 {
				if dev, err := d.in.o.Reg.Devices.GetOrCreate(d.entry.EntryID, *deviceInfoForAccessory(d, acc, "")); err == nil && dev != nil {
					bridgeDevID = dev.ID
				}
				break
			}
		}
	}

	for _, acc := range accessories {
		devInfo := deviceInfoForAccessory(d, acc, bridgeDevID)
		seenLowBatt := false

		// Track which (aid, iid) characteristics are already exposed by primary
		// sensor/binary_sensor services so we don't duplicate them.
		for _, svc := range acc.Services {
			svcType := normalizeUUID(svc.Type)
			switch svcType {
			case SvcThermostat:
				out = append(out, newHKThermostat(d, acc, svc, devInfo))
				// HA also exposes CurrentTemperature and CurrentRelativeHumidity on
				// Thermostat services as characteristic sensor entities.
				if ch := svc.findChar(CharCurrentTemperature); ch != nil {
					out = append(out, newHKCharSensor(d, acc, svc, *ch, devInfo, "Current temperature", "temperature", "°C", "measurement"))
				}
				if ch := svc.findChar(CharCurrentRelativeHumidity); ch != nil {
					out = append(out, newHKCharSensor(d, acc, svc, *ch, devInfo, "Current humidity", "humidity", "%", "measurement"))
				}
			case SvcLightbulb:
				out = append(out, newHKLight(d, acc, svc, devInfo))
			case SvcSwitch, SvcOutlet, SvcFaucet, SvcValve:
				out = append(out, newHKSwitch(d, acc, svc, devInfo, svcType))
			case SvcLockMechanism:
				out = append(out, newHKLock(d, acc, svc, devInfo))
			case SvcGarageDoorOpener:
				out = append(out, newHKGarageDoorCover(d, acc, svc, devInfo))
			case SvcWindowCovering:
				out = append(out, newHKWindowCover(d, acc, svc, devInfo, ""))
			case SvcWindow:
				out = append(out, newHKWindowCover(d, acc, svc, devInfo, "window"))
			case SvcFan, SvcFanV2, SvcAirPurifier:
				out = append(out, newHKFan(d, acc, svc, devInfo, svcType))
			case SvcTemperatureSensor:
				if ch := svc.findChar(CharCurrentTemperature); ch != nil {
					out = append(out, newHKServiceSensor(d, acc, svc, *ch, devInfo, "Temperature", "temperature", "°C", "measurement"))
				}
			case SvcHumiditySensor:
				if ch := svc.findChar(CharCurrentRelativeHumidity); ch != nil {
					out = append(out, newHKServiceSensor(d, acc, svc, *ch, devInfo, "Humidity", "humidity", "%", "measurement"))
				}
			case SvcBatteryService:
				if ch := svc.findChar(CharBatteryLevel); ch != nil {
					batt := newHKServiceSensor(d, acc, svc, *ch, devInfo, "Battery", "battery", "%", "measurement")
					batt.Attr.EntityCategory = optStrPtr(categoryDiagnostic)
					out = append(out, batt)
				}
			case SvcOccupancySensor:
				if ch := svc.findChar(CharOccupancyDetected); ch != nil {
					out = append(out, newHKServiceBinarySensor(d, acc, svc, *ch, devInfo, "Occupancy", "occupancy", ""))
				}
			case SvcMotionSensor:
				if ch := svc.findChar(CharMotionDetected); ch != nil {
					out = append(out, newHKServiceBinarySensor(d, acc, svc, *ch, devInfo, "Motion", "motion", ""))
				}
			case SvcContactSensor:
				if ch := svc.findChar(CharContactSensorState); ch != nil {
					out = append(out, newHKServiceBinarySensor(d, acc, svc, *ch, devInfo, "Contact", "opening", ""))
				}
			}

			// Characteristic-level entities across any service (matching HA's
			// CHARACTERISTIC_PLATFORMS dispatch).
			for i := range svc.Characteristics {
				ch := svc.Characteristics[i]
				switch normalizeUUID(ch.Type) {
				case CharStatusLowBattery:
					if svcType == SvcBatteryService || seenLowBatt {
						continue
					}
					seenLowBatt = true
					out = append(out, newHKCharBinarySensor(d, acc, svc, ch, devInfo, "Battery low", "battery", categoryDiagnostic))
				case CharStatusFault:
					out = append(out, newHKCharBinarySensor(d, acc, svc, ch, devInfo, "Fault", "problem", categoryDiagnostic))
				case CharTemperatureDisplayUnits:
					out = append(out, newHKTempUnitsSelect(d, acc, svc, ch, devInfo))
				case CharVendorEcobeeCurrentMode:
					if writeCh := svc.findChar(CharVendorEcobeeSetHoldSched); writeCh != nil {
						out = append(out, newHKEcobeeModeSelect(d, acc, svc, ch, *writeCh, devInfo))
					}
				case CharIdentify:
					out = append(out, newHKButton(d, acc, svc, ch, devInfo, "Identify", "identify", categoryDiagnostic, false))
				case CharVendorEcobeeClearHold:
					out = append(out, newHKButton(d, acc, svc, ch, devInfo, "Clear hold", "", "", true))
				}
			}
		}
	}
	return out
}

// --- Climate (Thermostat) ---

var (
	hkModeToHA = map[int]string{
		0: climate.HVACOff,
		1: climate.HVACHeat,
		2: climate.HVACCool,
		3: climate.HVACHeatCool,
	}
	haModeToHK = map[string]int{
		climate.HVACOff:      0,
		climate.HVACHeat:     1,
		climate.HVACCool:     2,
		climate.HVACHeatCool: 3,
	}
	hkActionToHA = map[int]string{
		0: "idle",
		1: "heating",
		2: "cooling",
	}
)

type hkThermostat struct {
	climate.Entity
	dev     *hkDevice
	aid     int
	svcIID  int
	watch   []CharID
	poll    []CharID
	curTemp *CharID
	tgtTemp *CharID
	coolThr *CharID
	heatThr *CharID
	curMode *CharID
	tgtMode *CharID
	curHum  *CharID
	tgtHum  *CharID
	tgtFan  *CharID
	curFan  *CharID

	// Characteristic limits; the exposed min/max_temp depend on the mode.
	tgtMin, tgtMax, heatMin, coolMax *float64

	// Raw values; derive maps them to the exposed attributes.
	tgtV, heatV, coolV  *float64
	modeV, actV, fanStV *int
}

func newHKThermostat(d *hkDevice, acc Accessory, svc Service, devInfo *registry.DeviceInfo) *hkThermostat {
	e := &hkThermostat{
		dev:    d,
		aid:    acc.AID,
		svcIID: svc.IID,
	}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d", d.uniqueID, acc.AID, svc.IID))
	e.Attr.Name = optStrPtr(serviceName(acc, svc, ""))
	e.Attr.DeviceInfo = devInfo
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)
	e.AttrNativeTemperatureUnit = "°C"

	curTemp := svc.findChar(CharCurrentTemperature)
	tgtTemp := svc.findChar(CharTargetTemperature)
	coolThr := svc.findChar(CharCoolingThresholdTemp)
	heatThr := svc.findChar(CharHeatingThresholdTemp)
	curMode := svc.findChar(CharCurrentHeatingCooling)
	tgtMode := svc.findChar(CharTargetHeatingCooling)
	curHum := svc.findChar(CharCurrentRelativeHumidity)
	tgtHum := svc.findChar(CharTargetRelativeHumidity)
	tgtFan := svc.findChar(CharTargetFanState)
	curFan := svc.findChar(CharCurrentFanState)

	if curTemp != nil {
		id := CharID{AID: acc.AID, IID: curTemp.IID}
		e.curTemp = &id
	}
	if tgtTemp != nil {
		id := CharID{AID: acc.AID, IID: tgtTemp.IID}
		e.tgtTemp = &id
		// No target_temperature_step: HomeKitClimateEntity keeps the
		// precision default (whole degrees on a °F system).
		e.tgtMin, e.tgtMax = tgtTemp.MinValue, tgtTemp.MaxValue
	}
	if coolThr != nil {
		id := CharID{AID: acc.AID, IID: coolThr.IID}
		e.coolThr = &id
		e.coolMax = coolThr.MaxValue
	}
	if heatThr != nil {
		id := CharID{AID: acc.AID, IID: heatThr.IID}
		e.heatThr = &id
		e.heatMin = heatThr.MinValue
	}
	if curMode != nil {
		id := CharID{AID: acc.AID, IID: curMode.IID}
		e.curMode = &id
	}
	if tgtMode != nil {
		id := CharID{AID: acc.AID, IID: tgtMode.IID}
		e.tgtMode = &id
	}
	if curHum != nil {
		id := CharID{AID: acc.AID, IID: curHum.IID}
		e.curHum = &id
	}
	if tgtHum != nil {
		id := CharID{AID: acc.AID, IID: tgtHum.IID}
		e.tgtHum = &id
		// min/max_humidity are int(minValue/maxValue), as in HA.
		if tgtHum.MinValue != nil {
			e.AttrMinHumidity = entity.Set(math.Trunc(*tgtHum.MinValue))
		}
		if tgtHum.MaxValue != nil {
			e.AttrMaxHumidity = entity.Set(math.Trunc(*tgtHum.MaxValue))
		}
	}
	if tgtFan != nil {
		id := CharID{AID: acc.AID, IID: tgtFan.IID}
		e.tgtFan = &id
	}
	if curFan != nil {
		id := CharID{AID: acc.AID, IID: curFan.IID}
		e.curFan = &id
	}

	// Build supported HVAC modes from valid-values if present, otherwise standard 4.
	var modes []string
	if tgtMode != nil && len(tgtMode.ValidValues) > 0 {
		for _, v := range tgtMode.ValidValues {
			if m, ok := hkModeToHA[v]; ok {
				modes = append(modes, m)
			}
		}
	}
	if len(modes) == 0 {
		modes = []string{climate.HVACOff, climate.HVACHeat, climate.HVACCool, climate.HVACHeatCool}
	}
	e.AttrHVACModes = modes

	var feat int64
	if e.tgtTemp != nil {
		feat |= climate.FeatureTargetTemperature
	}
	if e.heatThr != nil && e.coolThr != nil {
		feat |= climate.FeatureTargetTemperatureRange
	}
	if e.tgtHum != nil {
		feat |= climate.FeatureTargetHumidity
	}
	if e.tgtFan != nil {
		feat |= climate.FeatureFanMode
		e.AttrFanModes = []string{"on", climate.FanAuto}
	}
	feat |= climate.FeatureTurnOn | climate.FeatureTurnOff
	e.Attr.SupportedFeatures = &feat

	e.watch, e.poll = collectPerms(acc.AID, curTemp, tgtTemp, coolThr, heatThr, curMode, tgtMode, curHum, tgtHum, tgtFan, curFan)

	// Seed initial values from /accessories snapshot.
	initVals := make(map[CharID]any)
	for _, ch := range []*Characteristic{curTemp, tgtTemp, coolThr, heatThr, curMode, tgtMode, curHum, tgtHum, tgtFan, curFan} {
		if ch != nil && ch.Value != nil {
			initVals[CharID{AID: acc.AID, IID: ch.IID}] = ch.Value
		}
	}
	e.applyValuesLocked(initVals)
	return e
}

func (e *hkThermostat) platform() string   { return climate.Domain }
func (e *hkThermostat) watchIDs() []CharID { return e.watch }
func (e *hkThermostat) pollIDs() []CharID  { return e.poll }

func (e *hkThermostat) setAvailable(avail bool) {
	e.Mutate(func() {
		e.Attr.Available = entity.Set(avail)
	})
	e.writeState()
}

func (e *hkThermostat) applyValues(vals map[CharID]any) {
	var changed bool
	e.Mutate(func() {
		changed = e.applyValuesLocked(vals)
	})
	if changed {
		e.writeState()
	}
}

func (e *hkThermostat) applyValuesLocked(vals map[CharID]any) bool {
	changed := false
	setF := func(id *CharID, dst **float64) {
		if id == nil {
			return
		}
		if v, ok := vals[*id]; ok {
			if f, ok := toFloat64(v); ok {
				*dst = &f
				changed = true
			}
		}
	}
	setI := func(id *CharID, dst **int) {
		if id == nil {
			return
		}
		if v, ok := vals[*id]; ok {
			if i, ok := toInt(v); ok {
				*dst = &i
				changed = true
			}
		}
	}
	setF(e.curTemp, &e.AttrNativeCurrentTemperature)
	setF(e.tgtTemp, &e.tgtV)
	setF(e.heatThr, &e.heatV)
	setF(e.coolThr, &e.coolV)
	setI(e.tgtMode, &e.modeV)
	setI(e.curMode, &e.actV)
	setI(e.curFan, &e.fanStV)
	if e.curHum != nil {
		if v, ok := vals[*e.curHum]; ok {
			if f, ok := toFloat64(v); ok {
				e.AttrCurrentHumidity = f
				changed = true
			}
		}
	}
	if e.tgtHum != nil {
		if v, ok := vals[*e.tgtHum]; ok {
			if f, ok := toFloat64(v); ok {
				e.AttrTargetHumidity = f
				changed = true
			}
		}
	}
	if e.tgtFan != nil {
		if v, ok := vals[*e.tgtFan]; ok {
			if i, ok := toInt(v); ok {
				fm := "on"
				if i == 1 {
					fm = climate.FanAuto
				}
				e.AttrFanMode = &fm
				changed = true
			}
		}
	}
	if changed {
		e.derive()
	}
	return changed
}

// hasRange is TARGET_TEMPERATURE_RANGE in supported_features.
func (e *hkThermostat) hasRange() bool { return e.heatThr != nil && e.coolThr != nil }

// mode is hvac_mode ("" when the target state is unknown).
func (e *hkThermostat) mode() string {
	if e.modeV == nil {
		return ""
	}
	return hkModeToHA[*e.modeV]
}

// derive is HomeKitClimateEntity's mode-dependent properties: the single
// target in heat/cool (or heat_cool without a range), the thresholds in
// heat_cool, min/max_temp from the characteristic in use, and hvac_action.
func (e *hkThermostat) derive() {
	mode := e.mode()
	rangeMode := mode == climate.HVACHeatCool && e.hasRange()
	e.AttrNativeTargetTemperature = nil
	e.AttrNativeTargetTemperatureLow = nil
	e.AttrNativeTargetTemperatureHigh = nil
	if mode != "" {
		e.AttrHVACMode = &mode
	}
	switch {
	case rangeMode:
		e.AttrNativeTargetTemperatureLow = e.heatV
		e.AttrNativeTargetTemperatureHigh = e.coolV
	case mode == climate.HVACHeat || mode == climate.HVACCool || mode == climate.HVACHeatCool:
		e.AttrNativeTargetTemperature = e.tgtV
	}
	minT, maxT := e.tgtMin, e.tgtMax
	if rangeMode {
		minT, maxT = e.heatMin, e.coolMax
	} else if mode != climate.HVACHeat && mode != climate.HVACCool && mode != climate.HVACHeatCool {
		minT, maxT = nil, nil
	}
	e.AttrMinTemp, e.AttrMaxTemp = entity.Opt[float64]{}, entity.Opt[float64]{}
	if minT != nil {
		e.AttrMinTemp = entity.Set(*minT)
	}
	if maxT != nil {
		e.AttrMaxTemp = entity.Set(*maxT)
	}

	var act *string
	if e.actV != nil {
		if a, ok := hkActionToHA[*e.actV]; ok {
			act = &a
		}
	}
	switch {
	case act != nil && *act == "idle" && e.curFan != nil && e.fanStV != nil && *e.fanStV == 2:
		// An idle device with an active fan (ecobee) shows the fan.
		fan := "fan"
		act = &fan
	case mode == climate.HVACOff:
		// Off must be idle (Eve radiator valves report heating).
		idle := "idle"
		act = &idle
	}
	e.AttrHVACAction = act
}

func (e *hkThermostat) writeState() {
	if e.Hass() != nil && e.EntityID() != "" {
		entity.WriteState(e)
	}
}

func (e *hkThermostat) SetHVACMode(ctx context.Context, mode string) error {
	if e.tgtMode == nil {
		return nil
	}
	hkVal, ok := haModeToHK[mode]
	if !ok {
		return fmt.Errorf("unsupported hvac_mode %q", mode)
	}
	if err := e.dev.putCharacteristics(ctx, []CharValue{{AID: e.tgtMode.AID, IID: e.tgtMode.IID, Value: hkVal}}); err != nil {
		return err
	}
	e.applyValues(map[CharID]any{*e.tgtMode: hkVal})
	return nil
}

func (e *hkThermostat) SetTemperature(ctx context.Context, kw *pyval.Dict) error {
	updates := e.temperatureUpdates(kw)
	if len(updates) == 0 {
		return nil
	}
	if err := e.dev.putCharacteristics(ctx, updates); err != nil {
		return err
	}
	// putCharacteristics converted the values in place (clamp, minStep).
	local := make(map[CharID]any, len(updates))
	for _, u := range updates {
		local[CharID{AID: u.AID, IID: u.IID}] = u.Value
	}
	e.applyValues(local)
	return nil
}

// temperatureUpdates is async_set_temperature's characteristic payload: an
// hvac_mode change, then the thresholds and target in heat_cool (target
// defaulting to their midpoint), else the target alone.
func (e *hkThermostat) temperatureUpdates(kw *pyval.Dict) []CharValue {
	var mode string
	e.Mutate(func() {
		mode = e.mode()
	})
	var updates []CharValue
	if v, ok := kw.GetStr(climate.AttrHVACMode); ok && e.tgtMode != nil {
		if m, ok := v.(string); ok && m != mode {
			if hkVal, ok := haModeToHK[m]; ok {
				mode = m
				updates = append(updates, CharValue{AID: e.tgtMode.AID, IID: e.tgtMode.IID, Value: hkVal})
			}
		}
	}
	num := func(key string) *float64 {
		if v, ok := kw.Get(key); ok {
			if f, ok := toFloat64(v); ok {
				return &f
			}
		}
		return nil
	}
	temp, low, high := num(climate.AttrTemperature), num(climate.AttrTargetTempLow), num(climate.AttrTargetTempHigh)
	put := func(id *CharID, f *float64) {
		if id != nil && f != nil {
			updates = append(updates, CharValue{AID: id.AID, IID: id.IID, Value: *f})
		}
	}
	// As in HA, a 0 threshold is falsy and falls to the target branch.
	if mode == climate.HVACHeatCool && e.hasRange() && low != nil && *low != 0 && high != nil && *high != 0 {
		if temp == nil {
			mid := (*low + *high) / 2
			temp = &mid
		}
		put(e.heatThr, low)
		put(e.coolThr, high)
		put(e.tgtTemp, temp)
	} else {
		put(e.tgtTemp, temp)
	}
	return updates
}

// SetHumidity is async_set_humidity.
func (e *hkThermostat) SetHumidity(ctx context.Context, humidity int64) error {
	if e.tgtHum == nil {
		return nil
	}
	upd := []CharValue{{AID: e.tgtHum.AID, IID: e.tgtHum.IID, Value: humidity}}
	if err := e.dev.putCharacteristics(ctx, upd); err != nil {
		return err
	}
	e.applyValues(map[CharID]any{*e.tgtHum: upd[0].Value})
	return nil
}

func (e *hkThermostat) SetFanMode(ctx context.Context, mode string) error {
	if e.tgtFan == nil {
		return nil
	}
	val := 0
	if mode == climate.FanAuto {
		val = 1
	}
	if err := e.dev.putCharacteristics(ctx, []CharValue{{AID: e.tgtFan.AID, IID: e.tgtFan.IID, Value: val}}); err != nil {
		return err
	}
	e.applyValues(map[CharID]any{*e.tgtFan: val})
	return nil
}

func (e *hkThermostat) TurnOn(ctx context.Context) error {
	for _, m := range e.AttrHVACModes {
		if m != climate.HVACOff {
			return e.SetHVACMode(ctx, m)
		}
	}
	return nil
}

func (e *hkThermostat) TurnOff(ctx context.Context) error {
	return e.SetHVACMode(ctx, climate.HVACOff)
}

// --- Sensor ---

type hkSensor struct {
	sensor.Entity
	charID CharID
	isInt  bool
	watch  []CharID
	poll   []CharID
}

func isIntFormat(format string) bool {
	switch format {
	case "uint8", "uint16", "uint32", "uint64", "int":
		return true
	default:
		return false
	}
}

func newHKServiceSensor(d *hkDevice, acc Accessory, svc Service, ch Characteristic, devInfo *registry.DeviceInfo, fallbackName, devClass, unit, stateClass string) *hkSensor {
	e := &hkSensor{charID: CharID{AID: acc.AID, IID: ch.IID}, isInt: isIntFormat(ch.Format)}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d", d.uniqueID, acc.AID, svc.IID))
	e.Attr.Name = optStrPtr(serviceName(acc, svc, fallbackName))
	e.Attr.DeviceInfo = devInfo
	e.Attr.DeviceClass = optStrPtr(devClass)
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)
	e.AttrNativeUnitOfMeasurement = optStrPtr(unit)
	e.AttrStateClass = optStrPtr(stateClass)
	e.watch, e.poll = collectPerms(acc.AID, &ch)
	if ch.Value != nil {
		e.applyValuesLocked(map[CharID]any{e.charID: ch.Value})
	}
	return e
}

func newHKCharSensor(d *hkDevice, acc Accessory, svc Service, ch Characteristic, devInfo *registry.DeviceInfo, name, devClass, unit, stateClass string) *hkSensor {
	e := &hkSensor{charID: CharID{AID: acc.AID, IID: ch.IID}, isInt: isIntFormat(ch.Format)}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d_%d", d.uniqueID, acc.AID, svc.IID, ch.IID))
	e.Attr.HasEntityName = entity.Set(true)
	e.Attr.Name = optStrPtr(name)
	e.Attr.DeviceInfo = devInfo
	e.Attr.DeviceClass = optStrPtr(devClass)
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)
	e.AttrNativeUnitOfMeasurement = optStrPtr(unit)
	e.AttrStateClass = optStrPtr(stateClass)
	e.watch, e.poll = collectPerms(acc.AID, &ch)
	if ch.Value != nil {
		e.applyValuesLocked(map[CharID]any{e.charID: ch.Value})
	}
	return e
}

func (e *hkSensor) platform() string   { return sensor.Domain }
func (e *hkSensor) watchIDs() []CharID { return e.watch }
func (e *hkSensor) pollIDs() []CharID  { return e.poll }

func (e *hkSensor) setAvailable(avail bool) {
	e.Mutate(func() {
		e.Attr.Available = entity.Set(avail)
	})
	if e.Hass() != nil && e.EntityID() != "" {
		entity.WriteState(e)
	}
}

func (e *hkSensor) applyValues(vals map[CharID]any) {
	var changed bool
	e.Mutate(func() {
		changed = e.applyValuesLocked(vals)
	})
	if changed && e.Hass() != nil && e.EntityID() != "" {
		entity.WriteState(e)
	}
}

func (e *hkSensor) applyValuesLocked(vals map[CharID]any) bool {
	v, ok := vals[e.charID]
	if !ok {
		return false
	}
	if e.isInt {
		if i, ok := toInt(v); ok {
			e.AttrNativeValue = int64(i)
			return true
		}
	}
	if f, ok := toFloat64(v); ok {
		e.AttrNativeValue = f
		return true
	}
	e.AttrNativeValue = v
	return true
}

// --- Binary Sensor ---

type hkBinarySensor struct {
	binarysensor.Entity
	charID CharID
	watch  []CharID
	poll   []CharID
}

func newHKServiceBinarySensor(d *hkDevice, acc Accessory, svc Service, ch Characteristic, devInfo *registry.DeviceInfo, fallbackName, devClass, cat string) *hkBinarySensor {
	e := &hkBinarySensor{charID: CharID{AID: acc.AID, IID: ch.IID}}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d", d.uniqueID, acc.AID, svc.IID))
	e.Attr.Name = optStrPtr(serviceName(acc, svc, fallbackName))
	e.Attr.DeviceInfo = devInfo
	e.Attr.DeviceClass = optStrPtr(devClass)
	e.Attr.EntityCategory = optStrPtr(cat)
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)
	e.watch, e.poll = collectPerms(acc.AID, &ch)
	if ch.Value != nil {
		e.applyValuesLocked(map[CharID]any{e.charID: ch.Value})
	}
	return e
}

func newHKCharBinarySensor(d *hkDevice, acc Accessory, svc Service, ch Characteristic, devInfo *registry.DeviceInfo, name, devClass, cat string) *hkBinarySensor {
	e := &hkBinarySensor{charID: CharID{AID: acc.AID, IID: ch.IID}}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d_%d", d.uniqueID, acc.AID, svc.IID, ch.IID))
	e.Attr.HasEntityName = entity.Set(true)
	e.Attr.Name = optStrPtr(name)
	e.Attr.DeviceInfo = devInfo
	e.Attr.DeviceClass = optStrPtr(devClass)
	e.Attr.EntityCategory = optStrPtr(cat)
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)
	e.watch, e.poll = collectPerms(acc.AID, &ch)
	if ch.Value != nil {
		e.applyValuesLocked(map[CharID]any{e.charID: ch.Value})
	}
	return e
}

func (e *hkBinarySensor) platform() string   { return binarysensor.Domain }
func (e *hkBinarySensor) watchIDs() []CharID { return e.watch }
func (e *hkBinarySensor) pollIDs() []CharID  { return e.poll }

func (e *hkBinarySensor) setAvailable(avail bool) {
	e.Mutate(func() {
		e.Attr.Available = entity.Set(avail)
	})
	if e.Hass() != nil && e.EntityID() != "" {
		entity.WriteState(e)
	}
}

func (e *hkBinarySensor) applyValues(vals map[CharID]any) {
	var changed bool
	e.Mutate(func() {
		changed = e.applyValuesLocked(vals)
	})
	if changed && e.Hass() != nil && e.EntityID() != "" {
		entity.WriteState(e)
	}
}

func (e *hkBinarySensor) applyValuesLocked(vals map[CharID]any) bool {
	v, ok := vals[e.charID]
	if !ok {
		return false
	}
	if b, ok := toBool(v); ok {
		e.AttrIsOn = &b
		return true
	}
	return false
}

// --- Select ---

type hkSelect struct {
	selectent.Entity
	dev      *hkDevice
	readID   CharID
	writeID  CharID
	watch    []CharID
	poll     []CharID
	intToOpt map[int]string
	optToInt map[string]int
}

func newHKTempUnitsSelect(d *hkDevice, acc Accessory, svc Service, ch Characteristic, devInfo *registry.DeviceInfo) *hkSelect {
	id := CharID{AID: acc.AID, IID: ch.IID}
	e := &hkSelect{
		dev:      d,
		readID:   id,
		writeID:  id,
		intToOpt: map[int]string{0: "celsius", 1: "fahrenheit"},
		optToInt: map[string]int{"celsius": 0, "fahrenheit": 1},
	}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d_%d", d.uniqueID, acc.AID, svc.IID, ch.IID))
	e.Attr.HasEntityName = entity.Set(true)
	e.Attr.Name = optStrPtr("Temperature display units")
	e.Attr.EntityCategory = optStrPtr(categoryConfig)
	e.Attr.DeviceInfo = devInfo
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)
	e.AttrOptions = []string{"celsius", "fahrenheit"}
	e.watch, e.poll = collectPerms(acc.AID, &ch)
	if ch.Value != nil {
		e.applyValuesLocked(map[CharID]any{id: ch.Value})
	}
	return e
}

func newHKEcobeeModeSelect(d *hkDevice, acc Accessory, svc Service, readCh, writeCh Characteristic, devInfo *registry.DeviceInfo) *hkSelect {
	readID := CharID{AID: acc.AID, IID: readCh.IID}
	writeID := CharID{AID: acc.AID, IID: writeCh.IID}
	e := &hkSelect{
		dev:      d,
		readID:   readID,
		writeID:  writeID,
		intToOpt: map[int]string{0: "home", 1: "sleep", 2: "away"},
		optToInt: map[string]int{"home": 0, "sleep": 1, "away": 2},
	}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d_%d", d.uniqueID, acc.AID, svc.IID, readCh.IID))
	e.Attr.HasEntityName = entity.Set(true)
	e.Attr.Name = optStrPtr("Current mode")
	e.Attr.DeviceInfo = devInfo
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)
	e.AttrOptions = []string{"home", "sleep", "away"}
	e.watch, e.poll = collectPerms(acc.AID, &readCh)
	if readCh.Value != nil {
		e.applyValuesLocked(map[CharID]any{readID: readCh.Value})
	}
	return e
}

func (e *hkSelect) platform() string   { return selectent.Domain }
func (e *hkSelect) watchIDs() []CharID { return e.watch }
func (e *hkSelect) pollIDs() []CharID  { return e.poll }

func (e *hkSelect) setAvailable(avail bool) {
	e.Mutate(func() {
		e.Attr.Available = entity.Set(avail)
	})
	if e.Hass() != nil && e.EntityID() != "" {
		entity.WriteState(e)
	}
}

func (e *hkSelect) applyValues(vals map[CharID]any) {
	var changed bool
	e.Mutate(func() {
		changed = e.applyValuesLocked(vals)
	})
	if changed && e.Hass() != nil && e.EntityID() != "" {
		entity.WriteState(e)
	}
}

func (e *hkSelect) applyValuesLocked(vals map[CharID]any) bool {
	v, ok := vals[e.readID]
	if !ok {
		return false
	}
	if i, ok := toInt(v); ok {
		if opt, ok := e.intToOpt[i]; ok {
			e.AttrCurrentOption = &opt
			return true
		}
	}
	return false
}

func (e *hkSelect) SelectOption(ctx context.Context, option string) error {
	val, ok := e.optToInt[option]
	if !ok {
		return fmt.Errorf("unsupported option %q", option)
	}
	if err := e.dev.putCharacteristics(ctx, []CharValue{{AID: e.writeID.AID, IID: e.writeID.IID, Value: val}}); err != nil {
		return err
	}
	e.applyValues(map[CharID]any{e.readID: val})
	return nil
}

// --- Button ---

type hkButton struct {
	button.Entity
	dev           *hkDevice
	charID        CharID
	ecobeeClearFn bool
}

func newHKButton(d *hkDevice, acc Accessory, svc Service, ch Characteristic, devInfo *registry.DeviceInfo, name, devClass, cat string, ecobeeClear bool) *hkButton {
	e := &hkButton{
		dev:           d,
		charID:        CharID{AID: acc.AID, IID: ch.IID},
		ecobeeClearFn: ecobeeClear,
	}
	e.Attr.UniqueID = new(fmt.Sprintf("%s_%d_%d_%d", d.uniqueID, acc.AID, svc.IID, ch.IID))
	e.Attr.HasEntityName = entity.Set(true)
	e.Attr.Name = optStrPtr(name)
	e.Attr.DeviceClass = optStrPtr(devClass)
	e.Attr.EntityCategory = optStrPtr(cat)
	e.Attr.DeviceInfo = devInfo
	e.Attr.Available = entity.Set(true)
	e.Attr.ShouldPoll = entity.Set(false)
	return e
}

func (e *hkButton) platform() string   { return button.Domain }
func (e *hkButton) watchIDs() []CharID { return nil }
func (e *hkButton) pollIDs() []CharID  { return nil }
func (e *hkButton) applyValues(map[CharID]any) {
}

func (e *hkButton) setAvailable(avail bool) {
	e.Mutate(func() {
		e.Attr.Available = entity.Set(avail)
	})
	if e.Hass() != nil && e.EntityID() != "" {
		entity.WriteState(e)
	}
}

func (e *hkButton) Press(ctx context.Context) error {
	if e.ecobeeClearFn {
		// Matching HA's HomeKitEcobeeClearHoldButton: write false then true.
		if err := e.dev.putCharacteristics(ctx, []CharValue{{AID: e.charID.AID, IID: e.charID.IID, Value: false}}); err != nil {
			return err
		}
	}
	return e.dev.putCharacteristics(ctx, []CharValue{{AID: e.charID.AID, IID: e.charID.IID, Value: true}})
}
