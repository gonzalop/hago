package zwavejs

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
)

// DiscoveryDataTemplate resolves platform-specific data and extra watched values
// for a matched discovery schema.
type DiscoveryDataTemplate interface {
	ResolveData(node *client.Node, val *client.Value) (any, error)
	ValuesToWatch(resolved any) []*client.Value
	StaticData() any
}

// StaticDataTemplate mirrors BaseDiscoverySchemaDataTemplate(static_data=...).
type StaticDataTemplate struct {
	Data any
}

// ResolveData returns an empty map for static data templates.
func (t StaticDataTemplate) ResolveData(_ *client.Node, _ *client.Value) (any, error) {
	return map[string]any{}, nil
}

// ValuesToWatch returns no extra values to watch.
func (t StaticDataTemplate) ValuesToWatch(_ any) []*client.Value { return nil }

// StaticData returns the configured static data payload.
func (t StaticDataTemplate) StaticData() any { return t.Data }

// DynamicCurrentTempClimateDataTemplate resolves dynamic current-temperature values
// for climate entities whose active sensor depends on a configuration/state value.
type DynamicCurrentTempClimateDataTemplate struct {
	Static         any
	LookupTable    map[string]ValueIDSpec
	DependentValue ValueIDSpec
}

// DynamicCurrentTempClimateData is the resolved data for DynamicCurrentTempClimateDataTemplate.
type DynamicCurrentTempClimateData struct {
	LookupTable    map[string]*client.Value
	DependentValue *client.Value
}

// ResolveData resolves the lookup table and dependent value on node.
func (t DynamicCurrentTempClimateDataTemplate) ResolveData(node *client.Node, _ *client.Value) (any, error) {
	if len(t.LookupTable) == 0 {
		return nil, fmt.Errorf("invalid discovery data template: empty lookup table")
	}
	res := DynamicCurrentTempClimateData{
		LookupTable:    make(map[string]*client.Value, len(t.LookupTable)),
		DependentValue: t.DependentValue.Lookup(node),
	}
	for k, spec := range t.LookupTable {
		res.LookupTable[k] = spec.Lookup(node)
	}
	return res, nil
}

// ValuesToWatch returns all resolved lookup-table values and the dependent value.
func (t DynamicCurrentTempClimateDataTemplate) ValuesToWatch(resolved any) []*client.Value {
	data, ok := resolved.(DynamicCurrentTempClimateData)
	if !ok {
		return nil
	}
	out := make([]*client.Value, 0, len(data.LookupTable)+1)
	for _, v := range data.LookupTable {
		if v != nil {
			out = append(out, v)
		}
	}
	if data.DependentValue != nil {
		out = append(out, data.DependentValue)
	}
	return out
}

// StaticData returns any static data attached to the template.
func (t DynamicCurrentTempClimateDataTemplate) StaticData() any { return t.Static }

// CurrentTemperatureValue returns the active current-temperature value for a climate entity.
func CurrentTemperatureValue(resolved any) *client.Value {
	data, ok := resolved.(DynamicCurrentTempClimateData)
	if !ok || data.DependentValue == nil || data.DependentValue.Value == nil {
		return nil
	}
	keyStr := fmt.Sprintf("%v", data.DependentValue.Value)
	if f, ok := toFloat64(data.DependentValue.Value); ok && f == float64(int64(f)) {
		keyStr = strconv.FormatInt(int64(f), 10)
	}
	stateLabel, ok := data.DependentValue.Metadata.States[keyStr]
	if !ok {
		return nil
	}
	lookupKey, _, _ := strings.Cut(stateLabel, "-")
	return data.LookupTable[lookupKey]
}

// NumericSensorData is the resolved output of NumericSensorDataTemplate.
type NumericSensorData struct {
	EntityDescriptionKey string
	UnitOfMeasurement    string
}

// NumericSensorDataTemplate resolves entity description keys and units for numeric sensors.
type NumericSensorDataTemplate struct {
	Static any
}

// ValuesToWatch returns no extra values to watch.
func (t NumericSensorDataTemplate) ValuesToWatch(_ any) []*client.Value { return nil }

// StaticData returns any static data attached to the template.
func (t NumericSensorDataTemplate) StaticData() any { return t.Static }

type ccScaleKey struct {
	kind  int
	scale int
}

// Lookup tables matching Home Assistant's NumericSensorDataTemplate + zwave-js-server-python 0.75.0.
var (
	meterNumericSensorMap = map[ccScaleKey]NumericSensorData{
		{1, 0}: {EntityDescriptionKey: "energy_total_increasing", UnitOfMeasurement: "kWh"},
		{1, 1}: {EntityDescriptionKey: "total_increasing"},
		{1, 2}: {EntityDescriptionKey: "power", UnitOfMeasurement: "W"},
		{1, 3}: {EntityDescriptionKey: "total_increasing"},
		{1, 4}: {EntityDescriptionKey: "voltage", UnitOfMeasurement: "V"},
		{1, 5}: {EntityDescriptionKey: "current", UnitOfMeasurement: "A"},
		{1, 6}: {EntityDescriptionKey: "power_factor"},
		{1, 7}: {EntityDescriptionKey: "measurement"},
		{1, 8}: {EntityDescriptionKey: "total_increasing"},
		{2, 0}: {UnitOfMeasurement: "m³"},
		{2, 1}: {EntityDescriptionKey: "total_increasing", UnitOfMeasurement: "ft³"},
		{2, 3}: {EntityDescriptionKey: "total_increasing"},
		{3, 0}: {UnitOfMeasurement: "m³"},
		{3, 1}: {EntityDescriptionKey: "total_increasing", UnitOfMeasurement: "ft³"},
		{3, 2}: {UnitOfMeasurement: "gal"},
		{3, 3}: {EntityDescriptionKey: "total_increasing"},
		{4, 0}: {EntityDescriptionKey: "energy_total_increasing", UnitOfMeasurement: "kWh"},
		{5, 0}: {EntityDescriptionKey: "energy_total_increasing", UnitOfMeasurement: "kWh"},
	}

	multilevelNumericSensorMap = map[ccScaleKey]NumericSensorData{
		{3, 0}:  {EntityDescriptionKey: "illuminance", UnitOfMeasurement: "%"},
		{3, 1}:  {EntityDescriptionKey: "illuminance", UnitOfMeasurement: "lx"},
		{4, 0}:  {EntityDescriptionKey: "power", UnitOfMeasurement: "W"},
		{4, 1}:  {EntityDescriptionKey: "power", UnitOfMeasurement: "BTU/h"},
		{5, 0}:  {EntityDescriptionKey: "humidity", UnitOfMeasurement: "%"},
		{5, 1}:  {EntityDescriptionKey: "humidity"},
		{8, 0}:  {EntityDescriptionKey: "pressure", UnitOfMeasurement: "kPa"},
		{8, 1}:  {EntityDescriptionKey: "pressure", UnitOfMeasurement: "inHg"},
		{9, 0}:  {EntityDescriptionKey: "pressure", UnitOfMeasurement: "kPa"},
		{9, 1}:  {EntityDescriptionKey: "pressure", UnitOfMeasurement: "inHg"},
		{15, 0}: {EntityDescriptionKey: "voltage", UnitOfMeasurement: "V"},
		{15, 1}: {EntityDescriptionKey: "voltage", UnitOfMeasurement: "mV"},
		{16, 0}: {EntityDescriptionKey: "current", UnitOfMeasurement: "A"},
		{16, 1}: {EntityDescriptionKey: "current", UnitOfMeasurement: "mA"},
		{17, 0}: {EntityDescriptionKey: "co2", UnitOfMeasurement: "ppm"},
		{27, 0}: {EntityDescriptionKey: "uv_index", UnitOfMeasurement: "UV index"},
		{34, 0}: {EntityDescriptionKey: "target_temperature", UnitOfMeasurement: "°C"},
		{34, 1}: {EntityDescriptionKey: "target_temperature", UnitOfMeasurement: "°F"},
		{40, 0}: {EntityDescriptionKey: "co"},
		{40, 1}: {EntityDescriptionKey: "co", UnitOfMeasurement: "ppm"},
		{45, 0}: {EntityDescriptionKey: "pressure", UnitOfMeasurement: "mmHg"},
		{45, 1}: {EntityDescriptionKey: "pressure"},
		{50, 0}: {EntityDescriptionKey: "energy_measurement"},
		{57, 0}: {EntityDescriptionKey: "pressure", UnitOfMeasurement: "kPa"},
		{58, 0}: {EntityDescriptionKey: "signal_strength", UnitOfMeasurement: "%"},
		{58, 1}: {EntityDescriptionKey: "signal_strength", UnitOfMeasurement: "dBm"},
		{68, 0}: {EntityDescriptionKey: "voltage", UnitOfMeasurement: "mV"},
		{78, 0}: {EntityDescriptionKey: "pressure", UnitOfMeasurement: "kPa"},
		{78, 1}: {EntityDescriptionKey: "pressure", UnitOfMeasurement: "psi"},
		{79, 0}: {EntityDescriptionKey: "pressure", UnitOfMeasurement: "kPa"},
		{79, 1}: {EntityDescriptionKey: "pressure", UnitOfMeasurement: "psi"},
	}

	// energyProductionNumericSensorMap maps valid (parameter, scale) pairs to resolved data.
	// Note: (0, 0) is valid (Power/Watts) with empty key; unknown pairs yield errUnknownValueData.
	energyProductionNumericSensorMap = map[ccScaleKey]NumericSensorData{
		{0, 0}: {},
		{1, 0}: {EntityDescriptionKey: "energy_production_total", UnitOfMeasurement: "Wh"},
		{2, 0}: {EntityDescriptionKey: "energy_production_today", UnitOfMeasurement: "Wh"},
		{3, 0}: {EntityDescriptionKey: "energy_production_time", UnitOfMeasurement: "s"},
		{3, 1}: {EntityDescriptionKey: "energy_production_time", UnitOfMeasurement: "h"},
	}
)

func ccSpecificInt(val *client.Value, key string) (int, bool) {
	if val.Metadata.CCSpecific == nil {
		return 0, false
	}
	raw, ok := val.Metadata.CCSpecific[key]
	if !ok {
		return 0, false
	}
	f, ok := toFloat64(raw)
	if !ok {
		return 0, false
	}
	return int(f), true
}

// ResolveData resolves entity description key and unit of measurement for val.
func (t NumericSensorDataTemplate) ResolveData(_ *client.Node, val *client.Value) (any, error) {
	if val.CommandClass == client.CCBattery {
		switch val.Property.String() {
		case "chargingStatus", "rechargeOrReplace":
			return NumericSensorData{EntityDescriptionKey: "battery_list_state"}, nil
		case "maximumCapacity":
			return NumericSensorData{EntityDescriptionKey: "battery_maximum_capacity", UnitOfMeasurement: "%"}, nil
		case "temperature":
			return NumericSensorData{EntityDescriptionKey: "battery_temperature", UnitOfMeasurement: "°C"}, nil
		}
	}

	if val.CommandClass == client.CCMeter {
		mt, ok1 := ccSpecificInt(val, "meterType")
		sc, ok2 := ccSpecificInt(val, "scale")
		if !ok1 || !ok2 {
			return NumericSensorData{}, nil
		}
		if res, ok := meterNumericSensorMap[ccScaleKey{mt, sc}]; ok {
			return res, nil
		}
		return NumericSensorData{}, nil
	}

	if val.CommandClass == client.CCSensorMultilevel {
		st, ok1 := ccSpecificInt(val, "sensorType")
		sc, ok2 := ccSpecificInt(val, "scale")
		if !ok1 || !ok2 {
			return NumericSensorData{}, nil
		}
		if res, ok := multilevelNumericSensorMap[ccScaleKey{st, sc}]; ok {
			return res, nil
		}
		return NumericSensorData{}, nil
	}

	if val.CommandClass == client.CCEnergyProduction {
		param, ok1 := ccSpecificInt(val, "parameter")
		sc, ok2 := ccSpecificInt(val, "scale")
		if !ok1 || !ok2 {
			return nil, fmt.Errorf("%w: energy production missing parameter/scale", errUnknownValueData)
		}
		res, ok := energyProductionNumericSensorMap[ccScaleKey{param, sc}]
		if !ok {
			return nil, fmt.Errorf("%w: energy production (%d, %d)", errUnknownValueData, param, sc)
		}
		return res, nil
	}

	return NumericSensorData{}, nil
}

// CoverTiltData is the resolved output of CoverTiltDataTemplate.
type CoverTiltData struct {
	CurrentTiltValue *client.Value
	TargetTiltValue  *client.Value
}

// CoverTiltDataTemplate resolves tilt values for cover entities.
type CoverTiltDataTemplate struct {
	Static           any
	CurrentTiltValue ValueIDSpec
	TargetTiltValue  ValueIDSpec
}

// ResolveData resolves the current and target tilt values on node.
func (t CoverTiltDataTemplate) ResolveData(node *client.Node, _ *client.Value) (any, error) {
	cur := t.CurrentTiltValue.Lookup(node)
	tgt := t.TargetTiltValue.Lookup(node)
	if cur == nil || tgt == nil {
		return nil, fmt.Errorf("missing cover tilt values")
	}
	return CoverTiltData{
		CurrentTiltValue: cur,
		TargetTiltValue:  tgt,
	}, nil
}

// ValuesToWatch returns the resolved current and target tilt values.
func (t CoverTiltDataTemplate) ValuesToWatch(resolved any) []*client.Value {
	data, ok := resolved.(CoverTiltData)
	if !ok {
		return nil
	}
	return []*client.Value{data.CurrentTiltValue, data.TargetTiltValue}
}

// StaticData returns any static data attached to the template.
func (t CoverTiltDataTemplate) StaticData() any { return t.Static }

// FanValueMapping maps Z-Wave multilevel values to fan speeds and preset modes.
type FanValueMapping struct {
	Presets map[int]string
	Speeds  [][2]int
}

// FanValueMappingProvider is implemented by fan value mapping data templates.
type FanValueMappingProvider interface {
	GetFanValueMapping(resolved any) *FanValueMapping
}

// ConfigurableFanValueMappingData is the resolved output of ConfigurableFanValueMappingDataTemplate.
type ConfigurableFanValueMappingData struct {
	Node               *client.Node
	ConfigurationValue *client.Value
}

// ConfigurableFanValueMappingDataTemplate selects a FanValueMapping based on a configuration parameter.
type ConfigurableFanValueMappingDataTemplate struct {
	Static                              any
	ConfigurationOption                 ValueIDSpec
	ConfigurationValueToFanValueMapping map[int]FanValueMapping
}

// ResolveData looks up the fan configuration option value on node.
func (t ConfigurableFanValueMappingDataTemplate) ResolveData(node *client.Node, _ *client.Value) (any, error) {
	return ConfigurableFanValueMappingData{
		Node:               node,
		ConfigurationValue: t.ConfigurationOption.Lookup(node),
	}, nil
}

// ValuesToWatch returns the fan configuration option value.
func (t ConfigurableFanValueMappingDataTemplate) ValuesToWatch(resolved any) []*client.Value {
	data, ok := resolved.(ConfigurableFanValueMappingData)
	if !ok || data.ConfigurationValue == nil {
		return nil
	}
	return []*client.Value{data.ConfigurationValue}
}

// StaticData returns any static data attached to the template.
func (t ConfigurableFanValueMappingDataTemplate) StaticData() any { return t.Static }

// GetFanValueMapping returns the FanValueMapping selected by the current configuration value.
func (t ConfigurableFanValueMappingDataTemplate) GetFanValueMapping(resolved any) *FanValueMapping {
	data, ok := resolved.(ConfigurableFanValueMappingData)
	if !ok || data.ConfigurationValue == nil {
		return nil
	}
	val := data.ConfigurationValue
	if data.Node != nil {
		if fresh, ok := data.Node.GetValue(val.ID); ok && fresh != nil {
			val = fresh
		}
	}
	if val.Value == nil {
		return nil
	}
	f, ok := toFloat64(val.Value)
	if !ok {
		return nil
	}
	m, ok := t.ConfigurationValueToFanValueMapping[int(f)]
	if !ok {
		return nil
	}
	return &m
}

// FixedFanValueMappingDataTemplate provides a static FanValueMapping.
type FixedFanValueMappingDataTemplate struct {
	Static          any
	FanValueMapping FanValueMapping
}

// ResolveData returns an empty map for fixed fan value mappings.
func (t FixedFanValueMappingDataTemplate) ResolveData(_ *client.Node, _ *client.Value) (any, error) {
	return map[string]any{}, nil
}

// ValuesToWatch returns no extra values to watch.
func (t FixedFanValueMappingDataTemplate) ValuesToWatch(_ any) []*client.Value { return nil }

// StaticData returns any static data attached to the template.
func (t FixedFanValueMappingDataTemplate) StaticData() any { return t.Static }

// GetFanValueMapping returns the fixed FanValueMapping.
func (t FixedFanValueMappingDataTemplate) GetFanValueMapping(_ any) *FanValueMapping {
	m := t.FanValueMapping
	return &m
}
