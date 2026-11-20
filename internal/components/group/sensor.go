package group

import (
	"context"
	"math"
	"math/big"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	er "github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
)

// Option keys of a sensor group.
const (
	confType             = "type"
	confIgnoreNonNumeric = "ignore_non_numeric"
)

// sensorTypes are _STATISTIC_MEASURES, in the flow's order.
var sensorTypes = []string{"last", "first_available", "max", "mean", "median", "min", "product", "range", "stdev", "sum"}

// sensorValue is a member's numeric state.
type sensorValue struct {
	id    string
	value float64
	state *core.State
}

// calcTypes are CALC_TYPES: the extra attributes and the value (nil:
// None) of the members' values.
var calcTypes = map[string]func([]sensorValue) (*pyval.Dict, *float64){
	"min": func(vs []sensorValue) (*pyval.Dict, *float64) {
		return extreme(vs, "min_entity_id", func(a, b float64) bool { return a > b })
	},
	"max": func(vs []sensorValue) (*pyval.Dict, *float64) {
		return extreme(vs, "max_entity_id", func(a, b float64) bool { return a < b })
	},
	"mean": func(vs []sensorValue) (*pyval.Dict, *float64) {
		return pyval.NewDict(), new(statMean(vs))
	},
	"median": func(vs []sensorValue) (*pyval.Dict, *float64) {
		xs := values(vs)
		slices.Sort(xs)
		n := len(xs)
		if n%2 == 1 {
			return pyval.NewDict(), &xs[n/2]
		}
		return pyval.NewDict(), new((xs[n/2-1] + xs[n/2]) / 2)
	},
	"last": func(vs []sensorValue) (*pyval.Dict, *float64) {
		var last *sensorValue
		for i := range vs {
			if last == nil || vs[i].state.LastUpdated.After(last.state.LastUpdated) {
				last = &vs[i]
			}
		}
		return pyval.DictOf("last_entity_id", last.id), &last.value
	},
	"first_available": func(vs []sensorValue) (*pyval.Dict, *float64) {
		return pyval.DictOf("first_available_entity_id", vs[0].id), &vs[0].value
	},
	"range": func(vs []sensorValue) (*pyval.Dict, *float64) {
		xs := values(vs)
		hi, lo := xs[0], xs[0]
		for _, x := range xs[1:] {
			if x > hi {
				hi = x
			}
			if x < lo {
				lo = x
			}
		}
		return pyval.NewDict(), new(hi - lo)
	},
	"stdev": func(vs []sensorValue) (*pyval.Dict, *float64) {
		if len(vs) < 2 {
			return pyval.NewDict(), nil
		}
		return pyval.NewDict(), new(statStdev(vs))
	},
	"sum": func(vs []sensorValue) (*pyval.Dict, *float64) {
		r := 0.0
		for _, v := range vs {
			r += v.value
		}
		return pyval.NewDict(), &r
	},
	"product": func(vs []sensorValue) (*pyval.Dict, *float64) {
		r := 1.0
		for _, v := range vs {
			r *= v.value
		}
		return pyval.NewDict(), &r
	},
}

// extreme is calc_min and calc_max: the first value replaced is
// replaced by any later one.
func extreme(vs []sensorValue, attr string, replace func(cur, v float64) bool) (*pyval.Dict, *float64) {
	best := vs[0]
	for _, v := range vs[1:] {
		if replace(best.value, v.value) {
			best = v
		}
	}
	return pyval.DictOf(attr, best.id), &best.value
}

func values(vs []sensorValue) []float64 {
	out := make([]float64, len(vs))
	for i, v := range vs {
		out[i] = v.value
	}
	return out
}

func finite(xs []float64) bool {
	for _, x := range xs {
		if math.IsInf(x, 0) || math.IsNaN(x) {
			return false
		}
	}
	return true
}

func exactSum(xs []float64) *big.Rat {
	sum := new(big.Rat)
	for _, x := range xs {
		sum.Add(sum, new(big.Rat).SetFloat64(x))
	}
	return sum
}

// statMean is statistics.mean: the exact mean, rounded once.
//
// shortcut: with infinities or NaNs, plain float arithmetic.
func statMean(vs []sensorValue) float64 {
	xs := values(vs)
	if !finite(xs) {
		return pySum(xs) / float64(len(xs))
	}
	f, _ := exactSum(xs).Quo(exactSum(xs), new(big.Rat).SetInt64(int64(len(xs)))).Float64()
	return f
}

// statStdev is statistics.stdev: the square root of the exact sample
// variance.
func statStdev(vs []sensorValue) float64 {
	xs := values(vs)
	n := int64(len(xs))
	if !finite(xs) {
		return math.NaN()
	}
	// ss = Σx² - (Σx)²/n, exactly.
	sx, sxx := exactSum(xs), new(big.Rat)
	for _, x := range xs {
		r := new(big.Rat).SetFloat64(x)
		sxx.Add(sxx, r.Mul(r, r))
	}
	sq := new(big.Rat).Mul(sx, sx)
	ss := new(big.Rat).Sub(sxx, sq.Quo(sq, new(big.Rat).SetInt64(n)))
	mss := ss.Quo(ss, new(big.Rat).SetInt64(n-1))
	const prec = 256
	num := new(big.Float).SetPrec(prec).SetInt(mss.Num())
	den := new(big.Float).SetPrec(prec).SetInt(mss.Denom())
	f, _ := new(big.Float).SetPrec(prec).Sqrt(num.Quo(num, den)).Float64()
	return f
}

// SensorGroup is group/sensor.py's SensorGroup.
type SensorGroup struct {
	sensor.Entity
	member
	typ              string
	ignoreNonNumeric bool
	// validUnits is _valid_units; canConvert is _can_convert.
	validUnits     []*string
	canConvert     bool
	stateIncorrect map[string]bool
	extra          *pyval.Dict
	issues         *er.IssueRegistry
}

func newSensorGroup(h *core.Hass, issues *er.IssueRegistry, uid *string, name string, ids []string,
	ignoreNonNumeric bool, typ string) *SensorGroup {
	e := &SensorGroup{typ: typ, ignoreNonNumeric: ignoreNonNumeric, stateIncorrect: map[string]bool{},
		extra: pyval.NewDict(), issues: issues}
	e.init(h, e, ids, e.updateGroup)
	if name == "Sensor Group" { // DEFAULT_NAME, capitalized with the type
		name = "Sensor group " + strings.ToLower(typ)
	}
	named(&e.Base, uid, name)
	return e
}

// AddedToHass implements entity.AddedToHass.
func (e *SensorGroup) AddedToHass(ctx context.Context) error {
	if err := e.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	e.added()
	return nil
}

// ExtraStateAttributes implements entity.Entity.
func (e *SensorGroup) ExtraStateAttributes() *pyval.Dict {
	d := pyval.DictOf("entity_id", strList(e.ids))
	for i := range e.extra.Len() {
		k, v := e.extra.At(i)
		_ = d.Set(k, v)
	}
	return d
}

// Icon implements entity.Entity: a calculator without a device class.
func (e *SensorGroup) Icon() *string {
	if dc := e.DeviceClass(); dc == nil || *dc == "" {
		return new("mdi:calculator")
	}
	return nil
}

func (e *SensorGroup) issueID(suffix string) string { return e.EntityID() + "_" + suffix }

// createIssue is _async_create_issue: a warning, linked to the config
// entry, unless previewing.
func (e *SensorGroup) createIssue(suffix, key string, placeholders ...any) {
	if e.preview {
		return
	}
	var entryID *string
	if r := e.RegistryEntry(); r != nil {
		entryID = r.ConfigEntryID
	}
	ph := pyval.DictOf(append([]any{"entity_id", e.EntityID()}, placeholders...)...)
	_, _ = e.issues.GetOrCreate(Domain, e.issueID(suffix), er.IssueCreate{
		ConfigEntryID: entryID, Severity: er.SeverityWarning, TranslationKey: key, TranslationPlaceholders: ph,
	})
}

// deleteIssue is _async_delete_issue.
func (e *SensorGroup) deleteIssue(suffix string) {
	if !e.preview {
		e.issues.Delete(Domain, e.issueID(suffix))
	}
}

func (e *SensorGroup) sources() string { return strings.Join(e.ids, ", ") }

// memberAttr is get_capability (the member's state attribute): "" when
// unset or falsy.
//
// shortcut: HA raises (failing the update) on a device class that is not
// a SensorDeviceClass; hago compares it as it is.
func (e *SensorGroup) memberAttr(id, key string) string {
	st := e.hass.States.Get(id)
	if st == nil {
		return ""
	}
	v, _ := st.Attributes.GetStr(key)
	if !pyval.Truthy(v) {
		return ""
	}
	return pyval.Str(v)
}

// sameAcross is the state/device class calculation: the members' common
// value of key; on a mismatch the issue is raised.
func (e *SensorGroup) sameAcross(valid []string, key, suffix, placeholder string) *string {
	if len(valid) == 0 || (!e.ignoreNonNumeric && len(valid) < len(e.ids)) {
		return nil
	}
	var vals []string
	for _, id := range valid {
		v := e.memberAttr(id, key)
		if v == "" {
			return nil
		}
		vals = append(vals, v)
	}
	if !slices.ContainsFunc(vals, func(v string) bool { return v != vals[0] }) {
		e.deleteIssue(suffix)
		return &vals[0]
	}
	e.createIssue(suffix, suffix, "source_entities", e.sources(), placeholder, strings.Join(vals, ", "))
	return nil
}

func hasUnit(l []*string, u *string) bool {
	return slices.ContainsFunc(l, func(x *string) bool { return x == u || (x != nil && u != nil && *x == *u) })
}

// unit is _calculate_unit_of_measurement without a configured unit.
func (e *SensorGroup) unit(valid []string) *string {
	if len(valid) == 0 || (!e.ignoreNonNumeric && len(valid) < len(e.ids)) {
		return nil
	}
	var uoms []string
	for _, id := range valid {
		u := e.memberAttr(id, "unit_of_measurement")
		if u == "" {
			return nil
		}
		uoms = append(uoms, u)
	}
	dc := e.DeviceClass()
	all := func(ok func(u string) bool) bool {
		return !slices.ContainsFunc(uoms, func(u string) bool { return !ok(u) })
	}
	var matches bool
	if dc != nil && sensor.UnitConverters[*dc] != nil {
		c := sensor.UnitConverters[*dc]
		matches = all(func(u string) bool { return c.IsValid(&u) })
	} else if dc != nil && *dc != "" {
		if us, ok := sensor.DeviceClassUnits[*dc]; ok {
			matches = all(func(u string) bool { return hasUnit(us, &u) })
		}
	} else if dc == nil {
		matches = all(func(u string) bool { return u == uoms[0] })
	}
	if matches {
		e.deleteIssue("uoms_not_matching_device_class")
		e.deleteIssue("uoms_not_matching_no_device_class")
		return &uoms[0]
	}
	if dc != nil && *dc != "" {
		e.createIssue("uoms_not_matching_device_class", "uoms_not_matching_device_class", "device_class", *dc,
			"source_entities", e.sources(), "uoms", strings.Join(uoms, ", "))
	} else {
		e.createIssue("uoms_not_matching_no_device_class", "uoms_not_matching_no_device_class",
			"source_entities", e.sources(), "uoms", strings.Join(uoms, ", "))
	}
	return nil
}

// getValidUnits is _get_valid_units.
func (e *SensorGroup) getValidUnits() []*string {
	if len(e.validUnits) > 0 && !e.ignoreNonNumeric {
		return e.validUnits
	}
	native := e.NativeUnitOfMeasurement()
	dc := e.DeviceClass()
	hasNative := native != nil && *native != ""
	if dc != nil && sensor.UnitConverters[*dc] != nil && hasNative {
		e.canConvert = true
		return sensor.UnitConverters[*dc].ValidUnits
	}
	if dc != nil && *dc != "" && hasNative {
		if us, ok := sensor.DeviceClassUnits[*dc]; ok {
			return us
		}
	}
	if dc == nil && hasNative {
		return []*string{native}
	}
	return nil
}

// numeric is _has_numeric_state.
func (e *SensorGroup) numeric(id string) bool {
	st := e.hass.States.Get(id)
	if st == nil {
		return false
	}
	_, err := pyval.ParseFloat(st.State)
	return err == nil
}

func (e *SensorGroup) warn(msg string, args ...any) {
	e.hass.Log.Warn(msg, append(args, "logger", "homeassistant.components.group.sensor")...)
}

func (e *SensorGroup) updateGroup() {
	var valid []string
	for _, id := range e.ids {
		if e.numeric(id) {
			valid = append(valid, id)
		}
	}
	// calculate_state_attributes
	e.AttrStateClass = entity.Set(e.sameAcross(valid, "state_class", "state_classes_not_matching", "state_classes"))
	e.Attr.DeviceClass = entity.Set(e.sameAcross(valid, "device_class", "device_classes_not_matching", "device_classes"))
	e.AttrNativeUnitOfMeasurement = entity.Set(e.unit(valid))
	e.validUnits = e.getValidUnits()

	dc := e.DeviceClass()
	native := e.NativeUnitOfMeasurement()
	var states []*string
	var validStates []bool
	var vals []sensorValue
	for _, id := range e.ids {
		st := e.hass.States.Get(id)
		if st == nil {
			states, validStates = append(states, nil), append(validStates, false)
			continue
		}
		states = append(states, &st.State)
		f, err := pyval.ParseFloat(st.State)
		if err != nil {
			validStates = append(validStates, false)
			if !e.ignoreNonNumeric && !e.stateIncorrect[id] {
				e.stateIncorrect[id] = true
				e.warn("Unable to use state. Only numerical states are supported, entity " + id + " with value " +
					st.State + " excluded from calculation in " + e.EntityID())
			}
			continue
		}
		u, _ := st.Attributes.GetStr("unit_of_measurement")
		var uom *string
		if s, ok := u.(string); ok {
			uom = &s
		}
		bad := false
		if len(e.validUnits) > 0 && hasUnit(e.validUnits, uom) && e.canConvert {
			var c *units.Converter
			if dc != nil {
				c = sensor.UnitConverters[*dc]
			}
			if c == nil {
				bad = true // KeyError
			} else if f, err = c.Convert(f, uom, native); err != nil {
				bad = true
			}
		}
		if bad || (len(e.validUnits) > 0 && !hasUnit(e.validUnits, uom)) {
			validStates = append(validStates, false)
			if !e.stateIncorrect[id] {
				e.stateIncorrect[id] = true
				e.warn("Unable to use state. Only entities with correct unit of measurement is supported, entity "+id+
					", value "+st.State+" excluded from calculation in "+e.EntityID(),
					"device_class", pyval.Str(nstr(dc)), "unit_of_measurement", pyval.Str(u))
			}
			continue
		}
		vals = append(vals, sensorValue{id, f, st})
		delete(e.stateIncorrect, id)
		validStates = append(validStates, true)
	}

	unavailable := true
	for _, s := range states {
		if s != nil && *s != entity.StateUnavailable {
			unavailable = false
		}
	}
	e.Attr.Available = entity.Set(!unavailable)
	all := !e.ignoreNonNumeric
	known := func(s *string) bool {
		return s == nil || (*s != entity.StateUnknown && *s != entity.StateUnavailable)
	}
	validState := mode(states, all, known)
	validNumeric := mode(validStates, all, func(b bool) bool { return b })
	if len(vals) == 0 || !validState || !validNumeric {
		e.AttrNativeValue = nil
		e.extra = pyval.NewDict()
		return
	}
	attrs, v := calcTypes[e.typ](vals)
	e.extra = attrs
	e.AttrNativeValue = nil
	if v != nil {
		e.AttrNativeValue = *v
	}
}

func nstr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}
