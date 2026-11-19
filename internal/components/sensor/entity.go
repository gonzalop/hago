package sensor

import (
	"context"
	"fmt"
	"math"
	"math/big"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
)

// Description is SensorEntityDescription.
type Description struct {
	entity.Description
	LastReset                  *pyval.DateTime
	NativeUnitOfMeasurement    *string
	Options                    []string // nil is None
	StateClass                 *string
	SuggestedDisplayPrecision  *int
	SuggestedUnitOfMeasurement *string
}

// Properties are the sensor properties an integration may override by
// defining the method on its own type.
type Properties interface {
	NativeValue() any
	NativeUnitOfMeasurement() *string
	StateClass() *string
	LastReset() *pyval.DateTime
	Options() []string
	SuggestedDisplayPrecision() *int
	SuggestedUnitOfMeasurement() *string
}

// PyClasser names an entity's Python class in log and error messages
// (type(self)); the default is the Go type.
type PyClasser interface{ PyClass() string }

// Entity is the base of sensor entities (SensorEntity). Set the Attr
// fields (or the description) or override the Properties methods.
//
// The native value is nil (unknown), a string, bool, int64, float64,
// Decimal, pyval.Date or pyval.DateTime. Integrations overriding
// PrepareToAddToHass, AddedToHass or RegistryEntryUpdated must call the
// Entity's method first (HA's super()).
type Entity struct {
	entity.Base
	// EntityDescription is the sensor description; set it with
	// SetDescription.
	EntityDescription *Description

	AttrLastReset                  entity.Opt[*pyval.DateTime]
	AttrNativeUnitOfMeasurement    entity.Opt[*string]
	AttrNativeValue                any
	AttrOptions                    entity.Opt[[]string]
	AttrStateClass                 entity.Opt[*string]
	AttrSuggestedDisplayPrecision  entity.Opt[*int]
	AttrSuggestedUnitOfMeasurement entity.Opt[*string]
	// AttrUptimeDriftTolerance is the uptime drift tolerance in seconds
	// (default UptimeDefaultToleranceSeconds).
	AttrUptimeDriftTolerance *int

	// Guarded by the attribute lock.
	invalidStateClassReported    bool
	invalidUnitReported          bool
	invalidSuggestedUnitReported bool
	optionDisplayPrecision       *int64
	optionUnit                   entity.Opt[*string] // unset is Undefined
	uptimeLast                   *time.Time
	prepRegistered               bool
}

// SetDescription sets the entity description.
func (e *Entity) SetDescription(d *Description) {
	e.EntityDescription = d
	e.Description = &d.Description
}

func (e *Entity) props() Properties {
	if s, ok := e.Self().(Properties); ok {
		return s
	}
	return e
}

func (e *Entity) self() entity.Entity {
	if s := e.Self(); s != nil {
		return s
	}
	return e
}

func (e *Entity) deviceClass() *string { return e.self().DeviceClass() }

// NativeValue implements Properties.
func (e *Entity) NativeValue() any { return e.AttrNativeValue }

// NativeUnitOfMeasurement implements Properties.
func (e *Entity) NativeUnitOfMeasurement() *string {
	if v, ok := e.AttrNativeUnitOfMeasurement.Get(); ok {
		return v
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.NativeUnitOfMeasurement
	}
	return nil
}

// StateClass implements Properties.
func (e *Entity) StateClass() *string {
	if v, ok := e.AttrStateClass.Get(); ok {
		return v
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.StateClass
	}
	return nil
}

// LastReset implements Properties.
func (e *Entity) LastReset() *pyval.DateTime {
	if v, ok := e.AttrLastReset.Get(); ok {
		return v
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.LastReset
	}
	return nil
}

// Options implements Properties.
func (e *Entity) Options() []string {
	if v, ok := e.AttrOptions.Get(); ok {
		return v
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.Options
	}
	return nil
}

// SuggestedDisplayPrecision implements Properties.
func (e *Entity) SuggestedDisplayPrecision() *int {
	if v, ok := e.AttrSuggestedDisplayPrecision.Get(); ok {
		return v
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.SuggestedDisplayPrecision
	}
	return nil
}

// SuggestedUnitOfMeasurement implements Properties.
func (e *Entity) SuggestedUnitOfMeasurement() *string {
	if v, ok := e.AttrSuggestedUnitOfMeasurement.Get(); ok {
		return v
	}
	if e.EntityDescription != nil {
		return e.EntityDescription.SuggestedUnitOfMeasurement
	}
	return nil
}

// DefaultToDeviceClassName implements entity.DeviceClassNamer: unnamed
// sensors with a device class other than enum are named after it.
func (e *Entity) DefaultToDeviceClassName() bool {
	dc := e.deviceClass()
	return dc != nil && *dc != DeviceClassEnum
}

// UnrecordedAttributes implements entity.UnrecordedAttributes.
func (e *Entity) UnrecordedAttributes() []string { return []string{AttrOptions} }

// CapabilityAttributes implements entity.Entity.
func (e *Entity) CapabilityAttributes() *pyval.Dict {
	p := e.props()
	if sc := p.StateClass(); sc != nil && *sc != "" {
		return pyval.DictOf(AttrStateClass, *sc)
	}
	if opts := p.Options(); len(opts) > 0 {
		l := pyval.NewList()
		for _, o := range opts {
			l.Items = append(l.Items, o)
		}
		return pyval.DictOf(AttrOptions, l)
	}
	return nil
}

// StateAttributes implements entity.Entity: last_reset for total sensors.
// (The ValueError HA raises for other state classes is raised by State,
// which runs just before.)
func (e *Entity) StateAttributes() *pyval.Dict {
	p := e.props()
	if lr := p.LastReset(); lr != nil {
		if sc := p.StateClass(); sc != nil && *sc == StateClassTotal {
			return pyval.DictOf(AttrLastReset, lr.IsoFormat("T"))
		}
	}
	return nil
}

func (e *Entity) lastResetError() error {
	p := e.props()
	if p.LastReset() == nil {
		return nil
	}
	sc := p.StateClass()
	if sc != nil && *sc == StateClassTotal {
		return nil
	}
	return pyval.ValueError("Entity %s (%s) with state_class %s has set last_reset. Setting last_reset for entities with state_class other than 'total' is not supported. Please update your configuration if state_class is manually configured.",
		e.EntityID(), e.pyClass(), units.Str(sc))
}

func (e *Entity) pyClass() string {
	s := e.self()
	if c, ok := s.(PyClasser); ok {
		return c.PyClass()
	}
	return fmt.Sprintf("<class '%T'>", s)
}

// nativeCompat is __native_unit_of_measurement_compat.
func (e *Entity) nativeCompat(p Properties) *string {
	n := p.NativeUnitOfMeasurement()
	if n != nil {
		if v, ok := AmbiguousUnits[*n]; ok {
			return &v
		}
	}
	return n
}

func (e *Entity) unitSystem() *units.System {
	if h := e.Hass(); h != nil {
		return units.For(h)
	}
	return units.Metric
}

// isValidSuggestedUnit is _is_valid_suggested_unit. The first invalid unit
// raises (once per entity); with raise false nothing is reported.
func (e *Entity) isValidSuggestedUnit(p Properties, suggested string, raise bool) (bool, error) {
	native := e.nativeCompat(p)
	if native != nil && *native == suggested {
		return true, nil
	}
	if c := converterFor(e.deviceClass()); c != nil && c.IsValid(native) && c.IsValid(&suggested) {
		return true, nil
	}
	if !e.invalidSuggestedUnitReported && raise {
		e.invalidSuggestedUnitReported = true
		return false, pyval.ValueError("Entity %s suggest an incorrect unit of measurement: %s.", e.pyClass(), suggested)
	}
	return false, nil
}

func converterFor(dc *string) *units.Converter {
	if dc == nil {
		return nil
	}
	return UnitConverters[*dc]
}

// initialSuggestedUnit is _get_initial_suggested_unit; unset is Undefined.
func (e *Entity) initialSuggestedUnit(raise bool) (entity.Opt[*string], error) {
	p := e.props()
	sug := p.SuggestedUnitOfMeasurement()
	sys := e.unitSystem()
	native := e.nativeCompat(p)
	dc := e.deviceClass()
	if sug == nil {
		sug = sys.ConvertedUnit(dc, native)
	}
	if c := converterFor(dc); sug == nil && c != nil {
		sug = sys.ConvertedUnit(&c.UnitClass, native)
	}
	if sug == nil {
		return entity.Opt[*string]{}, nil
	}
	ok, err := e.isValidSuggestedUnit(p, *sug, raise)
	if err != nil || !ok {
		return entity.Opt[*string]{}, err
	}
	return entity.Set(sug), nil
}

// InitialEntityOptions implements entity.InitialOptioner
// (get_initial_entity_options).
func (e *Entity) InitialEntityOptions() *pyval.Dict {
	u, _ := e.initialSuggestedUnit(true)
	v, ok := u.Get()
	if !ok {
		return nil
	}
	return pyval.DictOf(privateKey, pyval.DictOf(suggestedUnitKey, pyAny(v)))
}

func pyAny(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func (e *Entity) registered() bool { return e.prepRegistered || e.RegistryEntry() != nil }

// unitOfMeasurement is the unit_of_measurement property.
func (e *Entity) unitOfMeasurement(p Properties, raise bool) (*string, error) {
	if v, ok := e.optionUnit.Get(); ok {
		return v, nil
	}
	native := e.nativeCompat(p)
	if !e.registered() {
		if sug := p.SuggestedUnitOfMeasurement(); sug != nil && *sug != "" {
			ok, err := e.isValidSuggestedUnit(p, *sug, raise)
			if err != nil {
				return nil, err
			}
			if ok {
				return sug, nil
			}
		}
	}
	if native != nil && (*native == units.TemperatureCelsius || *native == units.TemperatureFahrenheit) {
		if dc := e.deviceClass(); dc != nil && *dc == DeviceClassTemperature {
			t := e.unitSystem().Temperature
			return &t, nil
		}
	}
	return native, nil
}

// UnitOfMeasurement implements entity.Entity: the unit after conversion.
func (e *Entity) UnitOfMeasurement() *string {
	// HA evaluates this property while adding only for entities with a
	// unique id, which never raise here; an invalid suggested unit is
	// reported by the first state write.
	u, _ := e.unitOfMeasurement(e.props(), e.Added())
	return u
}

// parseDeviceClass is try_parse_enum(SensorDeviceClass, device_class).
func parseDeviceClass(dc *string) *string {
	if dc == nil {
		return nil
	}
	if slices.Contains(DeviceClasses, *dc) {
		return dc
	}
	return nil
}

// numericStateExpected is _numeric_state_expected.
func numericStateExpected(dc, stateClass, native *string, precision *int) bool {
	if dc != nil && NonNumericDeviceClasses[*dc] {
		return false
	}
	if stateClass != nil || native != nil || precision != nil {
		return true
	}
	return dc != nil
}

// NumericStateExpected is the _numeric_state_expected property; call it
// with the attribute lock held.
func (e *Entity) NumericStateExpected() bool {
	p := e.props()
	return numericStateExpected(parseDeviceClass(e.deviceClass()), p.StateClass(), p.NativeUnitOfMeasurement(), p.SuggestedDisplayPrecision())
}

func truthy(s *string) bool { return s != nil && *s != "" }

// State implements entity.Entity: the native value validated and converted
// to the unit of measurement. Errors HA raises are returned as
// *entity.StateError.
func (e *Entity) State() any {
	v, err := e.state()
	if err == nil {
		err = e.lastResetError()
	}
	if err != nil {
		return &entity.StateError{Err: err}
	}
	return v
}

func (e *Entity) warn(msg string) {
	if h := e.Hass(); h != nil {
		h.Log.Warn(msg, "logger", "homeassistant.components."+Domain)
	}
}

// suggestReportIssue is Entity._suggest_report_issue for a built-in
// integration.
func (e *Entity) suggestReportIssue() string {
	tracker := "https://github.com/home-assistant/core/issues?q=is%3Aopen+is%3Aissue"
	if p := e.Platform(); p != nil {
		tracker += "+label%3A%22integration%3A+" + p.PlatformName() + "%22"
	}
	return "create a bug report at " + tracker
}

func (e *Entity) state() (any, error) {
	p := e.props()
	native := e.nativeCompat(p)
	unit, err := e.unitOfMeasurement(p, true)
	if err != nil {
		return nil, err
	}
	value := p.NativeValue()
	dc := parseDeviceClass(e.deviceClass())
	stateClass := p.StateClass()
	id := e.EntityID()

	if dc != nil && NonNumericDeviceClasses[*dc] && truthy(unit) {
		return nil, pyval.ValueError("Sensor %s has a unit of measurement and thus indicating it has a numeric value; however, it has the non-numeric device class: %s", id, *dc)
	}

	if truthy(stateClass) && !e.invalidStateClassReported && dc != nil {
		if classes, ok := DeviceClassStateClasses[*dc]; ok && !containsStr(classes, *stateClass) {
			e.invalidStateClassReported = true
			expected := "None"
			if len(classes) > 0 {
				expected = "None or one of "
			}
			quoted := make([]string, len(classes))
			for i, c := range classes {
				quoted[i] = "'" + c + "'"
			}
			e.warn(fmt.Sprintf("Entity %s (%s) is using state class '%s' which is impossible considering device class ('%s') it is using; expected %s%s; Please update your configuration if your entity is manually configured, otherwise %s",
				id, e.pyClass(), *stateClass, *dc, expected, strings.Join(quoted, ", "), e.suggestReportIssue()))
		}
	}

	if value == nil {
		if dc != nil && *dc == DeviceClassUptime {
			e.uptimeLast = nil
		}
		return nil, nil
	}

	if dc != nil && (*dc == DeviceClassTimestamp || *dc == DeviceClassUptime) {
		dt, ok := value.(pyval.DateTime)
		if !ok {
			return nil, pyval.ValueError("Invalid datetime: %s has %s device class but provides state %s:%s resulting in '%s'",
				id, *dc, pyval.Str(value), pyClassOf(value), noAttr(value, "tzinfo"))
		}
		if dt.Naive() {
			return nil, pyval.ValueError("Invalid datetime: %s provides state '%s', which is missing timezone information", id, dt.PyStr())
		}
		t := dt.Instant().UTC()
		if *dc == DeviceClassUptime {
			t = e.normalizeUptime(t)
		}
		return t.Format("2006-01-02T15:04:05") + "+00:00", nil
	}

	if dc != nil && *dc == DeviceClassDate {
		switch d := value.(type) {
		case pyval.Date:
			return d.PyStr(), nil
		case pyval.DateTime:
			return d.IsoFormat("T"), nil
		}
		return nil, pyval.ValueError("Invalid date: %s has date device class but provides state %s:%s resulting in '%s'",
			id, pyval.Str(value), pyClassOf(value), noAttr(value, "isoformat"))
	}

	options := p.Options()
	if options != nil || (dc != nil && *dc == DeviceClassEnum) {
		if dc == nil || *dc != DeviceClassEnum {
			reason := "is missing the enum device class"
			if dc != nil {
				reason = fmt.Sprintf("has device class '%s' instead of 'enum'", *dc)
			}
			return nil, pyval.ValueError("Sensor %s is providing enum options, but %s", id, reason)
		}
		if len(options) > 0 {
			found := false
			for _, o := range options {
				if pyval.Equal(value, o) {
					found = true
					break
				}
			}
			if !found {
				return nil, pyval.ValueError("Sensor %s provides state value '%s', which is not in the list of options provided", id, pyval.Str(value))
			}
		}
		return value, nil
	}

	precision := p.SuggestedDisplayPrecision()
	if !numericStateExpected(dc, stateClass, native, precision) {
		return value, nil
	}

	numeric, isNum := numericValue(value)
	if !isNum {
		return nil, pyval.ValueError("Sensor %s has device class '%s', state class '%s' unit '%s' and suggested precision '%s' thus indicating it has a numeric value; however, it has the non-numeric value: '%s' (%s)",
			id, units.Str(dc), units.Str(stateClass), units.Str(unit), precStr(precision), pyval.Str(value), pyClassOf(value))
	}
	if math.IsNaN(numeric.f) || math.IsInf(numeric.f, 0) {
		return nil, pyval.ValueError("Sensor %s has device class '%s', state class '%s' unit '%s' and suggested precision '%s' thus indicating it has a numeric value; however, it has the non-finite value: '%s'",
			id, units.Str(dc), units.Str(stateClass), units.Str(unit), precStr(precision), numeric.str)
	}

	if !eqStr(native, unit) {
		if c := converterFor(dc); c != nil {
			fn, err := c.FactoryAllowNone(native, unit)
			if err != nil {
				return nil, err
			}
			f := numeric.f
			if out := fn(&f); out != nil {
				value = *out
			} else {
				value = nil
			}
		}
	}

	if !e.invalidUnitReported && dc != nil {
		if us, ok := DeviceClassUnits[*dc]; ok && !containsUnit(us, native) {
			e.invalidUnitReported = true
			l := pyval.NewList()
			for _, u := range us {
				if u == nil || *u == "" {
					l.Items = append(l.Items, "no unit of measurement")
				} else {
					l.Items = append(l.Items, *u)
				}
			}
			e.warn(fmt.Sprintf("Entity %s (%s) is using native unit of measurement '%s' which is not a valid unit for the device class ('%s') it is using; expected one of %s; Please update your configuration if your entity is manually configured, otherwise %s",
				id, e.pyClass(), units.Str(native), *dc, pyval.Repr(l), e.suggestReportIssue()))
		}
	}

	if truthy(stateClass) {
		if us, ok := StateClassUnits[*stateClass]; ok && !containsUnit(us, native) {
			parts := make([]string, len(us))
			for i, u := range us {
				parts[i] = pyval.Repr(pyAny(u))
			}
			return nil, pyval.ValueError("Sensor %s (%s) is using native unit of measurement '%s' which is not a valid unit for the state class ('%s') it is using; expected one of {%s};",
				id, e.pyClass(), units.Str(native), *stateClass, strings.Join(parts, ", "))
		}
	}
	return value, nil
}

func precStr(p *int) string {
	if p == nil {
		return "None"
	}
	return strconv.Itoa(*p)
}

func eqStr(a, b *string) bool { return a == b || (a != nil && b != nil && *a == *b) }

func containsStr(l []string, s string) bool {
	return slices.Contains(l, s)
}

func containsUnit(l []*string, u *string) bool {
	for _, x := range l {
		if eqStr(x, u) {
			return true
		}
	}
	return false
}

// normalizeUptime is _normalize_uptime (ignore_variance).
func (e *Entity) normalizeUptime(t time.Time) time.Time {
	tol := UptimeDefaultToleranceSeconds
	if e.AttrUptimeDriftTolerance != nil {
		tol = *e.AttrUptimeDriftTolerance
	}
	tol = max(tol, UptimeMinToleranceSeconds)
	if last := e.uptimeLast; last != nil {
		d := t.Sub(*last)
		if d < 0 {
			d = -d
		}
		if d < time.Duration(tol)*time.Second {
			return *last
		}
	}
	e.uptimeLast = &t
	return t
}

type numeric struct {
	f   float64 // float(numerical_value)
	str string  // str(numerical_value)
}

// numericValue is the numerical value of the state: the value itself for
// numbers, int() or float() of a string. ok is false for a non-numeric
// value.
func numericValue(v any) (numeric, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return numeric{1, "True"}, true
		}
		return numeric{0, "False"}, true
	case int:
		return numeric{float64(x), strconv.Itoa(x)}, true
	case int64:
		return numeric{float64(x), strconv.FormatInt(x, 10)}, true
	case *big.Int:
		f, _ := new(big.Float).SetInt(x).Float64()
		return numeric{f, x.String()}, true
	case float64:
		return numeric{x, pyval.Str(x)}, true
	case Decimal:
		f, err := x.Float()
		if err != nil {
			return numeric{}, false
		}
		return numeric{f, string(x)}, true
	case string:
		if !strings.Contains(x, ".") && !strings.Contains(x, "e") {
			if n, ok := pyInt(x); ok {
				f, _ := new(big.Float).SetInt(n).Float64()
				return numeric{f, n.String()}, true
			}
		}
		f, err := pyval.ParseFloat(x)
		if err != nil {
			return numeric{}, false
		}
		return numeric{f, pyval.Str(f)}, true
	}
	return numeric{}, false
}

// pyInt is int(s) for a str: surrounding whitespace, a sign and digits
// with single underscores between them.
func pyInt(s string) (*big.Int, bool) {
	s = strings.TrimSpace(s)
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	if s == "" || s[0] == '_' || s[len(s)-1] == '_' || strings.Contains(s, "__") {
		return nil, false
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '_':
		case r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			return nil, false
		}
	}
	n, ok := new(big.Int).SetString(b.String(), 10)
	if ok && neg {
		n.Neg(n)
	}
	return n, ok
}

// pyClassOf is str(type(v)).
func pyClassOf(v any) string { return "<class '" + qualName(v) + "'>" }

func qualName(v any) string {
	switch v.(type) {
	case pyval.Date:
		return "datetime.date"
	case pyval.DateTime:
		return "datetime.datetime"
	case Decimal:
		return "decimal.Decimal"
	case int:
		return "int"
	}
	return pyval.TypeName(v)
}

// noAttr is the AttributeError message for a missing attribute.
func noAttr(v any, attr string) string {
	return fmt.Sprintf("'%s' object has no attribute '%s'", qualName(v), attr)
}

// Decimal is a decimal.Decimal native value, held as its str().
type Decimal string

// PyStr implements pyval.Stringer.
func (d Decimal) PyStr() string { return string(d) }

// PyRepr implements pyval.Reprer.
func (d Decimal) PyRepr() string { return "Decimal('" + string(d) + "')" }

// PyType implements pyval.Typer.
func (d Decimal) PyType() string { return "Decimal" }

// Float is float(Decimal).
func (d Decimal) Float() (float64, error) {
	s := strings.ReplaceAll(strings.TrimSpace(string(d)), "_", "")
	switch strings.ToLower(strings.TrimLeft(s, "+-")) {
	case "nan", "snan":
		return math.NaN(), nil
	case "inf", "infinity":
		if strings.HasPrefix(s, "-") {
			return math.Inf(-1), nil
		}
		return math.Inf(1), nil
	}
	return strconv.ParseFloat(s, 64)
}

// Registry handling.

func (e *Entity) entityRegistry() *registry.EntityRegistry {
	p := e.Platform()
	if p == nil {
		return nil
	}
	return p.Manager().Registries().Entities
}

// PrepareToAddToHass implements entity.PreparingToAdd
// (async_prepare_to_add_to_hass): primes the unit stored in the entity
// registry and, for a registered sensor whose unit changed, keeps the old
// unit as suggested unit so the state keeps being converted to it.
func (e *Entity) PrepareToAddToHass(context.Context) error {
	var uid, dc *string
	e.Mutate(func() {
		uid = e.self().UniqueID()
		dc = e.deviceClass()
	})
	if uid == nil || dc == nil {
		return nil
	}
	er := e.entityRegistry()
	p := e.Platform()
	entityID := er.GetEntityID(p.Domain(), p.PlatformName(), *uid)
	if entityID == "" {
		var err error
		e.Mutate(func() {
			var u entity.Opt[*string]
			u, err = e.initialSuggestedUnit(true)
			e.optionUnit = u
		})
		return err
	}
	entry := er.Get(entityID)
	e.Mutate(func() { e.prepRegistered = true })
	if err := e.readEntityOptions(entry); err != nil {
		return err
	}
	registryUnit := entry.UnitOfMeasurement
	skip := false
	if so, ok := entry.Options.GetStr(optionsKey); ok {
		if d, ok := so.(*pyval.Dict); ok && d.Len() > 0 {
			_, skip = d.GetStr(confUnit)
		}
	}
	if _, ok := entry.Options.GetStr(privateKey); ok {
		skip = true
	}
	var cur *string
	e.Mutate(func() { cur = e.UnitOfMeasurement() })
	if skip || eqStr(cur, registryUnit) {
		return nil
	}
	c := converterFor(dc)
	if c == nil || !c.IsValid(registryUnit) || !c.IsValid(cur) {
		return nil
	}
	ne, err := er.UpdateEntityOptions(entityID, privateKey, pyval.DictOf(suggestedUnitKey, pyAny(registryUnit)))
	if err != nil {
		return err
	}
	return e.readEntityOptions(ne)
}

// AddedToHass implements entity.AddedToHass (the sensor part of
// async_internal_added_to_hass).
func (e *Entity) AddedToHass(context.Context) error {
	var cat *string
	e.Mutate(func() { cat = e.self().EntityCategory() })
	if cat != nil && *cat == "config" {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Entity %s cannot be added as the entity category is set to config", e.EntityID())}
	}
	entry := e.RegistryEntry()
	if entry == nil {
		return nil
	}
	if err := e.readEntityOptions(entry); err != nil {
		return err
	}
	return e.updateSuggestedPrecision()
}

// RegistryEntryUpdated implements entity.RegistryEntryUpdated.
func (e *Entity) RegistryEntryUpdated() {
	entry := e.RegistryEntry()
	if entry == nil {
		return
	}
	if err := e.readEntityOptions(entry); err != nil {
		e.logError(err)
		return
	}
	if err := e.updateSuggestedPrecision(); err != nil {
		e.logError(err)
	}
}

func (e *Entity) logError(err error) {
	if h := e.Hass(); h != nil {
		h.Log.Error("Error handling entity registry update of "+e.EntityID(), "error", err)
	}
}

func optionDict(entry *registry.EntityEntry, k string) *pyval.Dict {
	if entry == nil || entry.Options == nil {
		return nil
	}
	v, _ := entry.Options.GetStr(k)
	d, _ := v.(*pyval.Dict)
	return d
}

// displayPrecisionOrNone is _display_precision_or_none.
func displayPrecisionOrNone(entry *registry.EntityEntry) *int64 {
	so := optionDict(entry, optionsKey)
	if so == nil || so.Len() == 0 {
		return nil
	}
	for _, k := range []string{displayPrecKey, suggestedPrecKey} {
		if v, ok := so.GetStr(k); ok && v != nil {
			if n, ok := v.(int64); ok {
				return &n
			}
		}
	}
	return nil
}

// customUnitOrUndef is _custom_unit_or_undef.
func (e *Entity) customUnitOrUndef(entry *registry.EntityEntry, primary, secondary string) entity.Opt[*string] {
	so := optionDict(entry, primary)
	if so == nil {
		return entity.Opt[*string]{}
	}
	raw, ok := so.GetStr(secondary)
	if !ok {
		return entity.Opt[*string]{}
	}
	c := converterFor(e.deviceClass())
	if c == nil || !c.IsValid(e.nativeCompat(e.props())) {
		return entity.Opt[*string]{}
	}
	var custom *string
	switch x := raw.(type) {
	case nil:
	case string:
		custom = &x
	default:
		return entity.Opt[*string]{}
	}
	if !c.IsValid(custom) {
		return entity.Opt[*string]{}
	}
	return entity.Set(custom)
}

// readEntityOptions is _async_read_entity_options for entry (HA reads the
// entity's registry_entry, which is the entry passed here).
func (e *Entity) readEntityOptions(entry *registry.EntityEntry) error {
	refresh := false
	var initial *pyval.Dict
	var err error
	e.Mutate(func() {
		e.optionDisplayPrecision = displayPrecisionOrNone(entry)
		if po := optionDict(entry, privateKey); po != nil && po.Len() > 0 {
			if _, ok := po.GetStr(refreshKey); ok {
				refresh = true
				var u entity.Opt[*string]
				u, err = e.initialSuggestedUnit(true)
				if v, ok := u.Get(); ok {
					initial = pyval.DictOf(suggestedUnitKey, pyAny(v))
				}
			}
		}
	})
	if err != nil {
		return err
	}
	if refresh {
		if _, err := e.entityRegistry().UpdateEntityOptions(entry.EntityID, privateKey, initial); err != nil {
			return err
		}
	}
	e.Mutate(func() {
		e.optionUnit = e.customUnitOrUndef(entry, optionsKey, confUnit)
		if !e.optionUnit.IsSet() {
			e.optionUnit = e.customUnitOrUndef(entry, privateKey, suggestedUnitKey)
		}
	})
	return nil
}

// calculatePrecisionFromRatio is _calculate_precision_from_ratio; ok is
// false for None.
func calculatePrecisionFromRatio(dc string, from, to *string, base int) (int, bool) {
	c := UnitConverters[dc]
	if c == nil || !c.IsValid(from) || !c.IsValid(to) {
		return 0, false
	}
	r, err := c.UnitRatio(from, to)
	if err != nil {
		return 0, false
	}
	l := units.Log10(r)
	if l > 0 {
		l = math.Floor(l)
	} else {
		l = math.Ceil(l)
	}
	return max(0, base+int(l)), true
}

// adjustedDisplayPrecision is _get_adjusted_display_precision.
func (e *Entity) adjustedDisplayPrecision() *int {
	p := e.props()
	dp := p.SuggestedDisplayPrecision()
	dc := e.deviceClass()
	if dc == nil {
		return dp
	}
	def := p.SuggestedUnitOfMeasurement()
	if !truthy(def) {
		def = e.nativeCompat(p)
	}
	if def == nil {
		return dp
	}
	unit := e.UnitOfMeasurement()
	if unit == nil {
		return dp
	}
	if dp != nil {
		if *def != *unit {
			if n, ok := calculatePrecisionFromRatio(*dc, def, unit, *dp); ok {
				return &n
			}
		}
		return dp
	}
	up, ok := UnitsPrecision[*dc]
	if !ok {
		return nil
	}
	prec := up.precision
	if up.unit != *unit {
		n, ok := calculatePrecisionFromRatio(*dc, &up.unit, unit, up.precision)
		if !ok {
			return nil
		}
		prec = n
	}
	prec = min(prec, up.precision+DefaultPrecisionLimit)
	return &prec
}

// updateSuggestedPrecision is _update_suggested_precision.
func (e *Entity) updateSuggestedPrecision() error {
	var dp *int
	e.Mutate(func() { dp = e.adjustedDisplayPrecision() })
	entry := e.RegistryEntry()
	so := optionDict(entry, optionsKey)
	if so == nil {
		so = pyval.NewDict()
	}
	var want any
	if dp != nil {
		want = int64(*dp)
	}
	if cur, ok := so.GetStr(suggestedPrecKey); !ok {
		if dp == nil {
			return nil
		}
	} else if pyval.Equal(cur, want) {
		return nil
	}
	n := so.Copy()
	n.Delete(suggestedPrecKey)
	if dp != nil {
		_ = n.Set(suggestedPrecKey, want)
	}
	if n.Len() == 0 {
		n = nil
	}
	_, err := e.entityRegistry().UpdateEntityOptions(e.EntityID(), optionsKey, n)
	return err
}
