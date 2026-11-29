package energy

import (
	"context"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
)

// The units of UnitOfEnergy, UnitOfPower and UnitOfVolumeFlowRate, in
// their order.
var (
	energyUnits   = []string{"J", "kJ", "MJ", "GJ", "mWh", "Wh", "kWh", "MWh", "GWh", "TWh", "cal", "kcal", "Mcal", "Gcal", "thm"}
	powerUnits    = []string{"mW", "W", "kW", "MW", "GW", "TW", "BTU/h"}
	flowRateUnits = []string{"m³/h", "m³/min", "m³/s", "ft³/min", "L/h", "L/min", "L/s", "gal/h", "gal/min", "gal/d", "mL/s"}
	gasVolume     = []string{"CCF", "ft³", "m³", "L", "MCF"}
	waterVolume   = []string{"CCF", "ft³", "m³", "gal", "L", "MCF"}
)

// usage are a statistic's allowed device classes and their units.
type usage struct {
	deviceClasses []string
	units         map[string][]string
	unitError     string
}

var (
	energyUsage = usage{[]string{sensor.DeviceClassEnergy}, map[string][]string{sensor.DeviceClassEnergy: energyUnits},
		"entity_unexpected_unit_energy"}
	powerUsage = usage{[]string{sensor.DeviceClassPower}, map[string][]string{sensor.DeviceClassPower: powerUnits},
		"entity_unexpected_unit_power"}
	flowRateUsage = usage{[]string{sensor.DeviceClassVolumeFlowRate},
		map[string][]string{sensor.DeviceClassVolumeFlowRate: flowRateUnits}, "entity_unexpected_unit_volume_flow_rate"}
	gasUsage = usage{[]string{sensor.DeviceClassEnergy, sensor.DeviceClassGas},
		map[string][]string{sensor.DeviceClassEnergy: energyUnits, sensor.DeviceClassGas: gasVolume}, "entity_unexpected_unit_gas"}
	waterUsage = usage{[]string{sensor.DeviceClassWater}, map[string][]string{sensor.DeviceClassWater: waterVolume},
		"entity_unexpected_unit_water"}
)

func priceUnits(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		for _, u := range l {
			out = append(out, "/"+u)
		}
	}
	return out
}

// The ENERGY_PRICE_UNITS and the other price units.
var (
	energyPriceUnits = priceUnits(energyUnits)
	gasPriceUnits    = priceUnits(energyUnits, gasVolume)
	waterPriceUnits  = priceUnits(waterVolume)
)

const (
	energyPriceUnitError = "entity_unexpected_unit_energy_price"
	gasPriceUnitError    = "entity_unexpected_unit_gas_price"
	waterPriceUnitError  = "entity_unexpected_unit_water_price"
)

// placeholders is _get_placeholders.
func (e *Energy) placeholders(issueType string) any {
	cur := e.currency()
	join := func(l []string) string { return strings.Join(l, ", ") }
	prices := func(l []string) string {
		out := make([]string, len(l))
		for i, u := range l {
			out[i] = cur + u
		}
		return join(out)
	}
	switch issueType {
	case energyUsage.unitError:
		return pyval.DictOf("energy_units", join(energyUnits))
	case energyPriceUnitError:
		return pyval.DictOf("price_units", prices(energyPriceUnits))
	case powerUsage.unitError:
		return pyval.DictOf("power_units", join(powerUnits))
	case gasUsage.unitError:
		return pyval.DictOf("energy_units", join(energyUnits), "gas_units", join(gasVolume))
	case gasPriceUnitError:
		return pyval.DictOf("price_units", prices(gasPriceUnits))
	case waterUsage.unitError:
		return pyval.DictOf("water_units", join(waterVolume))
	case waterPriceUnitError:
		return pyval.DictOf("price_units", prices(waterPriceUnits))
	case flowRateUsage.unitError:
		return pyval.DictOf("flow_rate_units", join(flowRateUnits))
	}
	return nil
}

// issue is a ValidationIssue.
type issue struct {
	typ          string
	affected     []*pyval.List
	keys         map[string]bool
	placeholders any
}

// issues is ValidationIssues: the issues of a source or a device.
type issues struct {
	e     *Energy
	order []*issue
	byTyp map[string]*issue
}

func (e *Energy) newIssues() *issues { return &issues{e: e, byTyp: map[string]*issue{}} }

// add is add_issue: the affected entities are a set.
func (is *issues) add(typ, entityID string, detail any) {
	x := is.byTyp[typ]
	if x == nil {
		x = &issue{typ: typ, keys: map[string]bool{}, placeholders: is.e.placeholders(typ)}
		is.byTyp[typ] = x
		is.order = append(is.order, x)
	}
	k := entityID + "\x00" + pyval.Repr(detail)
	if x.keys[k] {
		return
	}
	x.keys[k] = true
	x.affected = append(x.affected, pyval.NewList(entityID, detail))
}

func (is *issues) asList() *pyval.List {
	out := pyval.NewList()
	for _, x := range is.order {
		aff := pyval.NewList()
		for _, a := range x.affected {
			aff.Items = append(aff.Items, a)
		}
		out.Items = append(out.Items, pyval.DictOf("type", x.typ, "affected_entities", aff,
			"translation_placeholders", x.placeholders))
	}
	return out
}

// validator collects the checks of async_validate, run once the
// statistics' metadata is fetched.
type validator struct {
	e      *Energy
	meta   map[string]recorder.MetaEntry
	wanted []string
	calls  []func()
}

func (v *validator) want(id string) {
	if !slices.Contains(v.wanted, id) {
		v.wanted = append(v.wanted, id)
	}
}

func (v *validator) state(id string) *core.State { return v.e.h.States.Get(id) }

func attr(s *core.State, k string) any {
	if s == nil || s.Attributes == nil {
		return nil
	}
	x, _ := s.Attributes.GetStr(k)
	return x
}

func hasAttr(s *core.State, k string) bool {
	if s == nil || s.Attributes == nil {
		return false
	}
	_, ok := s.Attributes.GetStr(k)
	return ok
}

// pyFloat is float() of a state (ok false: ValueError).
func pyFloat(s string) (float64, bool) {
	f, err := pyval.ParseFloat(s)
	return f, err == nil
}

func inStrs(x any, l []string) bool {
	s, ok := x.(string)
	return ok && slices.Contains(l, s)
}

// statCommon is _async_validate_stat_common: the entity id when the
// checks went on.
func (v *validator) statCommon(id string, u usage, is *issues, checkNegative bool) (string, bool) {
	if _, ok := v.meta[id]; !ok {
		is.add("statistics_not_defined", id, nil)
	}
	if !core.ValidEntityID(id) {
		return "", false
	}
	if !v.e.r.IsEntityRecorded(id) {
		is.add("recorder_untracked", id, nil)
		return "", false
	}
	st := v.state(id)
	if st == nil {
		is.add("entity_not_defined", id, nil)
		return "", false
	}
	if st.State == entity.StateUnavailable || st.State == entity.StateUnknown {
		is.add("entity_unavailable", id, st.State)
		return "", false
	}
	f, ok := pyFloat(st.State)
	if !ok {
		is.add("entity_state_non_numeric", id, st.State)
		return "", false
	}
	if checkNegative && f < 0 {
		is.add("entity_negative_state", id, f)
	}
	dc := attr(st, "device_class")
	if !inStrs(dc, u.deviceClasses) {
		is.add("entity_unexpected_device_class", id, dc)
	} else if unit := attr(st, "unit_of_measurement"); !inStrs(unit, u.units[dc.(string)]) {
		is.add(u.unitError, id, unit)
	}
	return id, true
}

var allowedStateClasses = []string{sensor.StateClassMeasurement, sensor.StateClassTotal, sensor.StateClassTotalIncreasing}

// usageStat is _async_validate_usage_stat.
func (v *validator) usageStat(id string, u usage, is *issues) {
	v.want(id)
	v.calls = append(v.calls, func() {
		eid, ok := v.statCommon(id, u, is, true)
		if !ok {
			return
		}
		st := v.state(eid)
		sc := attr(st, "state_class")
		if !inStrs(sc, allowedStateClasses) {
			is.add("entity_unexpected_state_class", eid, sc)
		}
		if sc == sensor.StateClassMeasurement && !hasAttr(st, "last_reset") {
			is.add("entity_state_class_measurement_no_last_reset", eid, nil)
		}
	})
}

// powerStat is _async_validate_power_stat.
func (v *validator) powerStat(id string, u usage, is *issues, checkNegative bool) {
	v.want(id)
	v.calls = append(v.calls, func() {
		eid, ok := v.statCommon(id, u, is, checkNegative)
		if !ok {
			return
		}
		if sc := attr(v.state(eid), "state_class"); sc != sensor.StateClassMeasurement {
			is.add("entity_unexpected_state_class", eid, sc)
		}
	})
}

// priceEntity is _async_validate_price_entity.
func (v *validator) priceEntity(id string, is *issues, allowed []string, unitError string) {
	v.calls = append(v.calls, func() {
		st := v.state(id)
		if st == nil {
			is.add("entity_not_defined", id, nil)
			return
		}
		if _, ok := pyFloat(st.State); !ok {
			is.add("entity_state_non_numeric", id, st.State)
			return
		}
		unit := attr(st, "unit_of_measurement")
		s, isStr := unit.(string)
		if !isStr || !slices.ContainsFunc(allowed, func(suffix string) bool { return strings.HasSuffix(s, suffix) }) {
			is.add(unitError, id, unit)
		}
	})
}

// gasPriceUnitMismatch is _async_validate_gas_price_unit_mismatch.
func (v *validator) gasPriceUnitMismatch(usageID, priceID string, is *issues) {
	v.calls = append(v.calls, func() {
		us, ps := v.state(usageID), v.state(priceID)
		if us == nil || ps == nil {
			return
		}
		usageUnit := attr(us, "unit_of_measurement")
		priceUnit, _ := attr(ps, "unit_of_measurement").(string)
		_, perUnit, _ := strings.Cut(priceUnit, "/")
		if (inStrs(usageUnit, energyUnits) && slices.Contains(gasVolume, perUnit)) ||
			(inStrs(usageUnit, gasVolume) && slices.Contains(energyUnits, perUnit)) {
			is.add("entity_gas_price_unit_mismatch", priceID, priceUnit)
		}
	})
}

// costStat is _async_validate_cost_stat.
func (v *validator) costStat(id string, is *issues) {
	v.want(id)
	v.calls = append(v.calls, func() {
		if _, ok := v.meta[id]; !ok {
			is.add("statistics_not_defined", id, nil)
		}
		if !core.ValidEntityID(id) {
			return
		}
		if !v.e.r.IsEntityRecorded(id) {
			is.add("recorder_untracked", id, nil)
		}
		st := v.state(id)
		if st == nil {
			is.add("entity_not_defined", id, nil)
			return
		}
		sc := attr(st, "state_class")
		if !inStrs(sc, allowedStateClasses) {
			is.add("entity_unexpected_state_class", id, sc)
		}
		if sc == sensor.StateClassMeasurement && !hasAttr(st, "last_reset") {
			is.add("entity_state_class_measurement_no_last_reset", id, nil)
		}
	})
}

// autoCostEntity is _async_validate_auto_generated_cost_entity.
func (v *validator) autoCostEntity(energyID string, is *issues) {
	v.calls = append(v.calls, func() {
		cost, ok := v.e.costSensor(energyID)
		if !ok {
			return
		}
		if !v.e.r.IsEntityRecorded(cost) {
			is.add("recorder_untracked", cost, nil)
		}
	})
}

// meter is the usage statistic of a source, its cost and its price.
type meter struct {
	stat, cost, entityPrice, numberPrice string
	u                                    usage
	priceUnits                           []string
	priceError                           string
	gas                                  bool
}

// costed is the cost part of the grid, gas and water validations.
func (v *validator) costed(s *pyval.Dict, m meter, is *issues) {
	id, _ := s.StrOK(m.stat)
	v.usageStat(id, m.u, is)
	if c := s.Value(m.cost); c != nil {
		v.costStat(pyval.Str(c), is)
	} else if p := s.Value(m.entityPrice); p != nil {
		v.priceEntity(pyval.Str(p), is, m.priceUnits, m.priceError)
		if m.gas {
			v.gasPriceUnitMismatch(id, pyval.Str(p), is)
		}
	}
	if s.Value(m.entityPrice) != nil || s.Value(m.numberPrice) != nil {
		v.autoCostEntity(id, is)
	}
}

func truthy(s *pyval.Dict, k string) (string, bool) {
	x, ok := s.StrOK(k)
	return x, ok && x != ""
}

// gridSource is _validate_grid_source.
func (v *validator) gridSource(s *pyval.Dict, is *issues) {
	if _, ok := truthy(s, "stat_energy_from"); ok {
		v.costed(s, meter{stat: "stat_energy_from", cost: "stat_cost", entityPrice: "entity_energy_price",
			numberPrice: "number_energy_price", u: energyUsage, priceUnits: energyPriceUnits, priceError: energyPriceUnitError}, is)
	}
	if _, ok := truthy(s, "stat_energy_to"); ok {
		v.costed(s, meter{stat: "stat_energy_to", cost: "stat_compensation", entityPrice: "entity_energy_price_export",
			numberPrice: "number_energy_price_export", u: energyUsage, priceUnits: energyPriceUnits,
			priceError: energyPriceUnitError}, is)
	}
	if r, ok := truthy(s, "stat_rate"); ok {
		v.powerStat(r, powerUsage, is, false)
	}
}

// gasWaterSource is _validate_gas_source and _validate_water_source.
func (v *validator) gasWaterSource(s *pyval.Dict, is *issues, gas bool) {
	m := meter{stat: "stat_energy_from", cost: "stat_cost", entityPrice: "entity_energy_price",
		numberPrice: "number_energy_price", u: waterUsage, priceUnits: waterPriceUnits, priceError: waterPriceUnitError, gas: gas}
	if gas {
		m.u, m.priceUnits, m.priceError = gasUsage, gasPriceUnits, gasPriceUnitError
	}
	v.costed(s, m, is)
	if r, ok := truthy(s, "stat_rate"); ok {
		v.powerStat(r, flowRateUsage, is, false)
	}
}

// batterySource is _validate_battery_source.
func (v *validator) batterySource(s *pyval.Dict, sources []*pyval.Dict, is *issues) {
	keys := []string{"stat_energy_from", "stat_energy_to"}
	for _, d := range batteryDirections {
		keys = append(keys, d.energy)
	}
	for _, k := range keys {
		if x := s.Value(k); x != nil {
			v.usageStat(pyval.Str(x), energyUsage, is)
		}
	}
	if pc := dict(s.Value("power_config")); pc != nil && pc.Len() > 0 {
		for _, d := range batteryDirections {
			if x := pc.Value(d.power); x != nil {
				v.powerStat(pyval.Str(x), powerUsage, is, true)
			}
		}
	}
	gridHas := func(k string) bool {
		return slices.ContainsFunc(sources, func(g *pyval.Dict) bool { return g.Value("type") == "grid" && g.Value(k) != nil })
	}
	solar := slices.ContainsFunc(sources, func(x *pyval.Dict) bool { return x.Value("type") == "solar" })
	// The dashboard has nowhere to draw a flow from or to a missing source.
	for _, c := range []struct {
		key       string
		hasSource bool
		typ       string
	}{
		{"stat_energy_from_grid", gridHas("stat_energy_from"), "battery_from_grid_without_grid_import"},
		{"stat_energy_to_grid", gridHas("stat_energy_to"), "battery_to_grid_without_grid_export"},
		{"stat_energy_from_solar", solar, "battery_from_solar_without_solar"},
	} {
		if x := s.Value(c.key); x != nil && !c.hasSource {
			is.add(c.typ, pyval.Str(x), nil)
		}
	}
}

// validate is async_validate: the issues of each source and device.
func (e *Energy) validate(ctx context.Context) (*pyval.Dict, error) {
	v := &validator{e: e}
	lists := map[string][]*issues{}
	data := e.m.Data()
	if data != nil {
		sources := dicts(data.Value("energy_sources"))
		for _, s := range sources {
			is := e.newIssues()
			lists["energy_sources"] = append(lists["energy_sources"], is)
			switch s.Value("type") {
			case "grid":
				v.gridSource(s, is)
			case "gas":
				v.gasWaterSource(s, is, true)
			case "water":
				v.gasWaterSource(s, is, false)
			case "solar":
				id, _ := s.StrOK("stat_energy_from")
				v.usageStat(id, energyUsage, is)
			case "home":
				id, _ := s.StrOK("stat_energy_to")
				v.usageStat(id, energyUsage, is)
				if r, ok := truthy(s, "stat_rate"); ok {
					v.powerStat(r, powerUsage, is, false)
				}
			case "battery":
				v.batterySource(s, sources, is)
			}
		}
		for _, c := range []struct {
			key string
			u   usage
		}{{"device_consumption", energyUsage}, {"device_consumption_water", waterUsage}, {"device_consumption_gas", gasUsage}} {
			for _, d := range dicts(data.Value(c.key)) {
				is := e.newIssues()
				lists[c.key] = append(lists[c.key], is)
				id, _ := d.StrOK("stat_consumption")
				v.usageStat(id, c.u, is)
			}
		}
		meta, err := e.r.Metadata(ctx, append([]string{}, v.wanted...), "", nil)
		if err != nil {
			return nil, err
		}
		v.meta = meta
		for _, c := range v.calls {
			c()
		}
	}
	out := pyval.NewDict()
	for _, k := range prefKeys {
		l := pyval.NewList()
		for _, is := range lists[k] {
			l.Items = append(l.Items, is.asList())
		}
		_ = out.Set(k, l)
	}
	return out, nil
}
