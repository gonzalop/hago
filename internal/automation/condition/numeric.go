package condition

// The numerical state of EntityNumericalConditionBase and
// EntityNumericalStateTriggerBase (helpers/condition/entity_condition.py,
// helpers/trigger/entity_trigger.py) and their WithUnit variants, and
// helpers/automation.ThresholdConfig.

import (
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/selector"
	"github.com/gonzalop/hago/internal/units"
)

// Numeric reads and compares an entity's numerical value.
type Numeric struct {
	Specs map[string]DomainSpec
	// ValidUnit is _valid_unit; "" is Undefined (any unit).
	ValidUnit string
	// Converter and BaseUnit are the WithUnit variants' _unit_converter
	// and _base_unit; Units is list(VALID_UNITS), the selector's units.
	Converter *units.Converter
	BaseUnit  string
	Units     []any
	// EntityUnit is _get_entity_unit; nil is unit_of_measurement.
	EntityUnit func(st *core.State) any
	// Scale maps a tracked value (light brightness to a percentage).
	Scale func(float64) float64
	// RequireAttr is the _should_include override that skips entities
	// lacking their value_source attribute.
	RequireAttr bool
}

// Selector is the options' NumericThresholdSelector for mode.
func (n *Numeric) Selector(mode string) schema.Validator {
	cfg := pyval.DictOf("mode", mode)
	if n.Units != nil {
		_ = cfg.Set("unit_of_measurement", pyval.NewList(n.Units...))
	}
	return selector.NumericThreshold(cfg)
}

// Include is the _should_include override: true when the base one is all.
func (n *Numeric) Include(st *core.State) bool {
	spec := n.Specs[st.Domain]
	if !n.RequireAttr || spec.ValueSource == "" {
		return true
	}
	v, _ := st.Attributes.GetStr(spec.ValueSource)
	return v != nil
}

func unitOf(st *core.State) any {
	v, _ := st.Attributes.GetStr("unit_of_measurement")
	return v
}

func (n *Numeric) validUnit(u any) bool {
	return n.ValidUnit == "" || pyval.Equal(u, n.ValidUnit)
}

// convert is _unit_converter.convert(value, unit, _base_unit); false when
// the unit is not one it converts.
func (n *Numeric) convert(v float64, unit any) (float64, bool) {
	var from *string
	if unit != nil {
		s, ok := pyval.AsStr(unit)
		if !ok {
			return 0, false
		}
		from = &s
	}
	out, err := n.Converter.Convert(v, from, &n.BaseUnit)
	return out, err == nil
}

// Tracked is _get_tracked_value as a float; false is None.
func (n *Numeric) Tracked(st *core.State) (float64, bool) {
	spec := n.Specs[st.Domain]
	var raw any = st.State
	if spec.ValueSource != "" {
		raw, _ = st.Attributes.GetStr(spec.ValueSource)
	} else if n.Converter == nil && !n.validUnit(unitOf(st)) {
		return 0, false
	}
	v, err := pyval.PyFloat(raw)
	if err != nil {
		return 0, false
	}
	if n.Converter != nil {
		unit := unitOf(st)
		if n.EntityUnit != nil {
			unit = n.EntityUnit(st)
		}
		if v, ok := n.convert(v, unit); ok {
			return v, true
		}
		return 0, false
	}
	if n.Scale != nil {
		v = n.Scale(v)
	}
	return v, true
}

// threshold is ThresholdConfig.
type threshold struct {
	numerical bool
	entity    string
	number    float64
	// unit is the number's unit_of_measurement; the WithUnit selectors
	// require one.
	unit any
}

func thresholdOf(v any) *threshold {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil
	}
	t := &threshold{}
	if n, ok := d.GetStr("number"); ok {
		t.numerical = true
		t.number, _ = n.(float64)
		t.unit, _ = d.GetStr("unit_of_measurement")
		return t
	}
	e, _ := d.GetStr("entity")
	t.entity = pyval.Str(e)
	return t
}

// Thresholds are a validated threshold option.
type Thresholds struct {
	typ                 string
	value, lower, upper *threshold
}

// ThresholdsOf reads options["threshold"].
func ThresholdsOf(options *pyval.Dict) *Thresholds {
	o, _ := options.GetStr("threshold")
	d, _ := o.(*pyval.Dict)
	if d == nil {
		d = pyval.NewDict()
	}
	get := func(k string) any { v, _ := d.GetStr(k); return v }
	return &Thresholds{typ: pyval.Str(get("type")), value: thresholdOf(get("value")),
		lower: thresholdOf(get("value_min")), upper: thresholdOf(get("value_max"))}
}

// limit is _get_threshold_value; false is None.
func (n *Numeric) limit(h *core.Hass, t *threshold) (float64, bool) {
	if t == nil {
		return 0, false
	}
	if t.numerical {
		if n.Converter == nil {
			return t.number, true
		}
		return n.convert(t.number, t.unit)
	}
	st := h.States.Get(t.entity)
	if st == nil {
		return 0, false
	}
	if n.Converter == nil && !n.validUnit(unitOf(st)) {
		return 0, false
	}
	v, err := pyval.PyFloat(st.State)
	if err != nil {
		return 0, false
	}
	if n.Converter != nil {
		return n.convert(v, unitOf(st))
	}
	return v, true
}

// Valid is is_valid_state.
func (n *Numeric) Valid(h *core.Hass, th *Thresholds, st *core.State) bool {
	v, ok := n.Tracked(st)
	if !ok {
		return false
	}
	switch th.typ {
	case "any":
		return true
	case "above", "below":
		limit, ok := n.limit(h, th.value)
		if !ok {
			return false
		}
		if th.typ == "above" {
			return v > limit
		}
		return v < limit
	}
	lo, ok := n.limit(h, th.lower)
	if !ok {
		return false
	}
	hi, ok := n.limit(h, th.upper)
	if !ok {
		return false
	}
	between := lo <= v && v <= hi
	if th.typ == "between" {
		return between
	}
	return !between
}

// numericCondition is make_entity_numerical_condition(_with_unit) and the
// EntityNumericalConditionBase subclasses.
func numericCondition(n *Numeric, allEntities bool) *platformCondition {
	c := &entityCondition{specs: n.Specs, allEntities: allEntities, required: true, include: n.Include,
		fields: []schema.Field{schema.F(schema.Required("threshold"), n.Selector("is"))}}
	c.configure = func(h *core.Hass, o *pyval.Dict) *entityCondition {
		th := ThresholdsOf(o)
		out := *c
		out.configure = nil
		out.validState = func(st *core.State) bool { return n.Valid(h, th, st) }
		return &out
	}
	return c.platform()
}

// BrightnessPercent converts a uint8 brightness to a percentage.
func BrightnessPercent(v float64) float64 { return v / 255.0 * 100.0 }

// HumiditySpecs are the humidity platform's domain specs.
func HumiditySpecs() map[string]DomainSpec {
	return map[string]DomainSpec{
		"climate":    {ValueSource: "current_humidity"},
		"humidifier": {ValueSource: "current_humidity"},
		"sensor":     {DeviceClass: "humidity"},
		"weather":    {ValueSource: "humidity"},
	}
}

// TemperatureSpecs are the temperature platform's domain specs.
func TemperatureSpecs() map[string]DomainSpec {
	return map[string]DomainSpec{
		"climate":      {ValueSource: "current_temperature"},
		"sensor":       {DeviceClass: "temperature"},
		"water_heater": {ValueSource: "current_temperature"},
		"weather":      {ValueSource: "temperature"},
	}
}

func unitEnums(class string, members ...string) []any {
	out := make([]any, 0, len(members)/2)
	for i := 0; i < len(members); i += 2 {
		out = append(out, pyval.StrEnum{Class: class, Name: members[i], Value: members[i+1]})
	}
	return out
}

// TemperatureUnits and PowerUnits are list(VALID_UNITS) of
// TemperatureConverter and PowerConverter.
//
// shortcut: HA lists a set, whose order changes with the hash seed; these
// are its order under the goldens' PYTHONHASHSEED=0.
var (
	TemperatureUnits = unitEnums("UnitOfTemperature", "CELSIUS", "°C", "KELVIN", "K", "FAHRENHEIT", "°F")
	PowerUnits       = unitEnums("UnitOfPower", "BTU_PER_HOUR", "BTU/h", "KILO_WATT", "kW", "GIGA_WATT", "GW",
		"TERA_WATT", "TW", "MILLIWATT", "mW", "WATT", "W", "MEGA_WATT", "MW")
)

// TemperatureNumeric is a temperature value over specs: a sensor's unit is
// its unit_of_measurement, another domain's its temperature_unit.
func TemperatureNumeric(specs map[string]DomainSpec) *Numeric {
	return &Numeric{Specs: specs, Converter: units.Temperature, BaseUnit: "°C", Units: TemperatureUnits,
		RequireAttr: true, EntityUnit: func(st *core.State) any {
			if st.Domain == "sensor" {
				return unitOf(st)
			}
			v, _ := st.Attributes.GetStr("temperature_unit")
			return v
		}}
}

// PowerNumeric is the power platform's value.
func PowerNumeric() *Numeric {
	return &Numeric{Specs: map[string]DomainSpec{"sensor": {DeviceClass: "power"}},
		Converter: units.Power, BaseUnit: "W", Units: PowerUnits}
}
