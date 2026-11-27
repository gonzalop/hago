package energy

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
)

const (
	storageVersion      = 1
	storageMinorVersion = 5
	storageKey          = Domain
	saveDelay           = 60 * time.Second
)

// direction is a BatteryDirection: an energy key and its power key.
type direction struct{ energy, power string }

// batteryChargeDirections is BATTERY_CHARGE_DIRECTIONS.
var batteryChargeDirections = []direction{
	{"stat_energy_from_grid", "stat_rate_from_grid"},
	{"stat_energy_from_solar", "stat_rate_from_solar"},
}

// batteryDischargeDirections is BATTERY_DISCHARGE_DIRECTIONS.
var batteryDischargeDirections = []direction{
	{"stat_energy_to_home", "stat_rate_to_home"},
	{"stat_energy_to_grid", "stat_rate_to_grid"},
}

// batteryDirections is BATTERY_DIRECTIONS.
var batteryDirections = append(slices.Clone(batteryChargeDirections), batteryDischargeDirections...)

func isCharge(d direction) bool { return slices.Contains(batteryChargeDirections, d) }

// prefKeys are the keys of EnergyPreferences, in their order.
var prefKeys = []string{"energy_sources", "device_consumption", "device_consumption_water", "device_consumption_gas"}

// defaultPreferences is EnergyManager.default_preferences.
func defaultPreferences() *pyval.Dict {
	d := pyval.NewDict()
	for _, k := range prefKeys {
		_ = d.Set(k, pyval.NewList())
	}
	return d
}

func get(d *pyval.Dict, k string) any {
	if d == nil {
		return nil
	}
	v, _ := d.GetStr(k)
	return v
}

func has(d *pyval.Dict, k string) bool {
	if d == nil {
		return false
	}
	_, ok := d.GetStr(k)
	return ok
}

// str is d.get(k) when it is a string.
func str(d *pyval.Dict, k string) (string, bool) {
	s, ok := get(d, k).(string)
	return s, ok
}

func dict(v any) *pyval.Dict {
	d, _ := v.(*pyval.Dict)
	return d
}

func dicts(v any) []*pyval.Dict {
	l, _ := v.(*pyval.List)
	if l == nil {
		return nil
	}
	out := make([]*pyval.Dict, 0, len(l.Items))
	for _, x := range l.Items {
		if d, ok := x.(*pyval.Dict); ok {
			out = append(out, d)
		}
	}
	return out
}

func invalid(msg string) error { return schema.Errorf(msg) }

// rejectPriceForExternalStat is _reject_price_for_external_stat.
func rejectPriceForExternalStat(statKey, entityPriceKey, numberPriceKey, costStatKey string) schema.Validator {
	return func(v any) (any, error) {
		d := dict(v)
		id, ok := str(d, statKey)
		if !ok || core.ValidEntityID(id) || get(d, costStatKey) != nil {
			return v, nil
		}
		if get(d, entityPriceKey) != nil || get(d, numberPriceKey) != nil {
			return nil, invalid("Entity or number price is not supported for external statistics. Use " + costStatKey + " instead")
		}
		return v, nil
	}
}

func rejectPrice(statKey string) schema.Validator {
	return rejectPriceForExternalStat(statKey, "entity_energy_price", "number_energy_price", "stat_cost")
}

// validatePowerConfig is _validate_power_config.
func validatePowerConfig(v any) (any, error) {
	d := dict(v)
	if d == nil || d.Len() == 0 {
		return nil, invalid("power_config must have at least one option")
	}
	n := 0
	for _, b := range []bool{has(d, "stat_rate"), has(d, "stat_rate_inverted"), has(d, "stat_rate_from"),
		slices.ContainsFunc(batteryDirections, func(dir direction) bool { return has(d, dir.power) })} {
		if b {
			n++
		}
	}
	if n > 1 {
		return nil, invalid("power_config must use only one configuration method: stat_rate, stat_rate_inverted, " +
			"stat_rate_from/stat_rate_to, or battery direction sensors")
	}
	return v, nil
}

// powerConfigMethods is _POWER_CONFIG_METHODS.
func powerConfigMethods() []schema.Field {
	return []schema.Field{
		schema.F(schema.Exclusive("stat_rate", "power_source"), schema.Str),
		schema.F(schema.Exclusive("stat_rate_inverted", "power_source"), schema.Str),
		schema.F(schema.Inclusive("stat_rate_from", "two_sensors"), schema.Str),
		schema.F(schema.Inclusive("stat_rate_to", "two_sensors"), schema.Str),
	}
}

// powerConfigSchema is POWER_CONFIG_SCHEMA.
var powerConfigSchema = schema.All(schema.NewDict(schema.PreventExtra, powerConfigMethods()...).Validate, validatePowerConfig)

// powerEntityID is _power_entity_id.
func powerEntityID(v any) (any, error) {
	if s, _ := v.(string); !core.ValidEntityID(s) {
		return nil, invalid("Battery direction power must be an entity")
	}
	return v, nil
}

// batteryPowerConfigSchema is BATTERY_POWER_CONFIG_SCHEMA.
var batteryPowerConfigSchema = func() schema.Validator {
	fs := powerConfigMethods()
	for _, d := range batteryDirections {
		fs = append(fs, schema.F(schema.Optional(d.power), schema.All(schema.Str, powerEntityID)))
	}
	return schema.All(schema.NewDict(schema.PreventExtra, fs...).Validate, validatePowerConfig)
}()

var strOrNone = schema.Any(schema.Str, schema.Literal(nil))

var floatOrNone = schema.Any(schema.CoerceFloat, schema.Literal(nil))

// ensureSinglePrice is _grid_ensure_single_price_import/_export.
func ensureSinglePrice(entityKey, numberKey, what string) schema.Validator {
	return func(v any) (any, error) {
		d := dict(v)
		if get(d, entityKey) != nil && get(d, numberKey) != nil {
			return nil, invalid("Define either an entity or a fixed number for " + what + " price")
		}
		return v, nil
	}
}

// gridEnsureAtLeastOneStat is _grid_ensure_at_least_one_stat.
func gridEnsureAtLeastOneStat(v any) (any, error) {
	d := dict(v)
	if get(d, "stat_energy_from") == nil && get(d, "stat_energy_to") == nil && get(d, "stat_rate") == nil &&
		get(d, "power_config") == nil {
		return nil, invalid("Grid must have at least one of: import meter, export meter, or power sensor")
	}
	return v, nil
}

// gridSourceSchema is GRID_SOURCE_SCHEMA.
var gridSourceSchema = schema.All(
	schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("type"), schema.Literal("grid")),
		schema.F(schema.Default("stat_energy_from", nil), strOrNone),
		schema.F(schema.Default("stat_energy_to", nil), strOrNone),
		schema.F(schema.Default("stat_cost", nil), strOrNone),
		schema.F(schema.Default("entity_energy_price", nil), strOrNone),
		schema.F(schema.Default("number_energy_price", nil), floatOrNone),
		schema.F(schema.Default("stat_compensation", nil), strOrNone),
		schema.F(schema.Default("entity_energy_price_export", nil), strOrNone),
		schema.F(schema.Default("number_energy_price_export", nil), floatOrNone),
		schema.F(schema.Optional("stat_rate"), schema.Str),
		schema.F(schema.Optional("power_config"), powerConfigSchema),
		// cost_adjustment_day was removed in HA Core 2026.12.
		schema.F(schema.Remove("cost_adjustment_day"), schema.CoerceFloat),
		schema.F(schema.Optional("name"), schema.Str),
	).Validate,
	rejectPrice("stat_energy_from"),
	rejectPriceForExternalStat("stat_energy_to", "entity_energy_price_export", "number_energy_price_export",
		"stat_compensation"),
	ensureSinglePrice("entity_energy_price", "number_energy_price", "import"),
	ensureSinglePrice("entity_energy_price_export", "number_energy_price_export", "export"),
	gridEnsureAtLeastOneStat,
)

// solarSourceSchema is SOLAR_SOURCE_SCHEMA.
var solarSourceSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("type"), schema.Literal("solar")),
	schema.F(schema.Required("stat_energy_from"), schema.Str),
	schema.F(schema.Optional("stat_rate"), schema.Str),
	schema.F(schema.Optional("config_entry_solar_forecast"), schema.Any(schema.ListOf(schema.Str), schema.Literal(nil))),
	schema.F(schema.Optional("name"), schema.Str),
).Validate

// homeSourceSchema is HOME_SOURCE_SCHEMA.
var homeSourceSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("type"), schema.Literal("home")),
	schema.F(schema.Required("stat_energy_to"), schema.Str),
	schema.F(schema.Optional("stat_rate"), schema.Str),
	schema.F(schema.Optional("name"), schema.Str),
).Validate

// validateBatteryMeasurement is _validate_battery_measurement.
func validateBatteryMeasurement(v any) (any, error) {
	d := dict(v)
	pc := dict(get(d, "power_config"))
	var powerDirections []string
	for _, dir := range batteryDirections {
		if has(pc, dir.power) {
			powerDirections = append(powerDirections, dir.power)
		}
	}
	anyEnergy := func(dirs []direction) bool {
		return slices.ContainsFunc(dirs, func(dir direction) bool { return has(d, dir.energy) })
	}
	if has(d, "stat_energy_from") {
		if anyEnergy(batteryDirections) {
			return nil, invalid("Battery must be measured either in total or per direction")
		}
		if len(powerDirections) > 0 {
			return nil, invalid("Battery direction power sensors need energy per direction")
		}
		return v, nil
	}
	if !anyEnergy(batteryChargeDirections) || !anyEnergy(batteryDischargeDirections) {
		return nil, invalid("Battery needs stat_energy_from and stat_energy_to, or at least one charge and one " +
			"discharge direction")
	}
	pcSet := pc != nil && pc.Len() > 0
	if pcSet && len(powerDirections) == 0 {
		return nil, invalid("Battery measured per direction needs direction power")
	}
	if has(d, "stat_rate") && !pcSet {
		return nil, invalid("Battery measured per direction needs its power sensors in power_config")
	}
	for _, dir := range batteryDirections {
		if has(pc, dir.power) && !has(d, dir.energy) {
			return nil, invalid(dir.power + " needs " + dir.energy)
		}
	}
	seen := map[any]bool{}
	n := 0
	add := func(x any) {
		seen[hashable(x)] = true
		n++
	}
	for _, dir := range batteryDirections {
		if has(d, dir.energy) {
			add(get(d, dir.energy))
		}
	}
	for _, k := range powerDirections {
		add(get(pc, k))
	}
	if n != len(seen) {
		return nil, invalid("A statistic can only be used once in a battery")
	}
	return v, nil
}

// hashable is a value as a map key (the statistics are strings).
func hashable(x any) any {
	if s, ok := x.(string); ok {
		return s
	}
	return pyval.Repr(x)
}

// batterySourceSchema is BATTERY_SOURCE_SCHEMA.
var batterySourceSchema = func() schema.Validator {
	fs := []schema.Field{
		schema.F(schema.Required("type"), schema.Literal("battery")),
		schema.F(schema.Inclusive("stat_energy_from", "total_energy"), schema.Str),
		schema.F(schema.Inclusive("stat_energy_to", "total_energy"), schema.Str),
	}
	for _, d := range batteryDirections {
		fs = append(fs, schema.F(schema.Optional(d.energy), schema.Str))
	}
	fs = append(fs,
		schema.F(schema.Optional("stat_rate"), schema.Str),
		schema.F(schema.Optional("power_config"), batteryPowerConfigSchema),
		schema.F(schema.Optional("stat_soc"), schema.Str),
		schema.F(schema.Optional("capacity"), schema.All(schema.CoerceFloat,
			schema.Range(schema.RangeOpts{Min: int64(0), MinExcluded: true}))),
		schema.F(schema.Optional("name"), schema.Str),
	)
	return schema.All(schema.NewDict(schema.PreventExtra, fs...).Validate, validateBatteryMeasurement)
}()

// gasSourceSchema is GAS_SOURCE_SCHEMA.
var gasSourceSchema = schema.All(schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("type"), schema.Literal("gas")),
	schema.F(schema.Required("stat_energy_from"), schema.Str),
	schema.F(schema.Optional("stat_rate"), schema.Str),
	schema.F(schema.Optional("stat_cost"), strOrNone),
	// entity_energy_from was removed in HA Core 2022.10.
	schema.F(schema.Remove("entity_energy_from"), strOrNone),
	schema.F(schema.Optional("entity_energy_price"), strOrNone),
	schema.F(schema.Optional("number_energy_price"), floatOrNone),
	schema.F(schema.Optional("name"), schema.Str),
).Validate, rejectPrice("stat_energy_from"))

// waterSourceSchema is WATER_SOURCE_SCHEMA.
var waterSourceSchema = schema.All(schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("type"), schema.Literal("water")),
	schema.F(schema.Required("stat_energy_from"), schema.Str),
	schema.F(schema.Optional("stat_rate"), schema.Str),
	schema.F(schema.Optional("stat_cost"), strOrNone),
	schema.F(schema.Optional("entity_energy_price"), strOrNone),
	schema.F(schema.Optional("number_energy_price"), floatOrNone),
	schema.F(schema.Optional("name"), schema.Str),
).Validate, rejectPrice("stat_energy_from"))

// sourceTypes are the TaggedUnion's tags, in their order.
var sourceTypes = []string{"grid", "solar", "home", "battery", "gas", "water"}

var sourceSchemas = map[string]schema.Validator{
	"grid": gridSourceSchema, "solar": solarSourceSchema, "home": homeSourceSchema,
	"battery": batterySourceSchema, "gas": gasSourceSchema, "water": waterSourceSchema,
}

// sourceSchema is the TaggedUnion("type", ...) of a source.
func sourceSchema(v any) (any, error) {
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, invalid("expected a dictionary")
	}
	if t, ok := get(d, "type").(string); ok {
		if sch, ok := sourceSchemas[t]; ok {
			return sch(v)
		}
	}
	tags := make([]any, len(sourceTypes))
	for i, t := range sourceTypes {
		tags[i] = t
	}
	return nil, &schema.Invalid{Msg: "expected type to be one of " + pyval.Repr(pyval.NewList(tags...)), Path: []any{"type"}}
}

// checkTypeLimits is check_type_limits.
func checkTypeLimits(v any) (any, error) {
	n := 0
	for _, s := range dicts(v) {
		if get(s, "type") == "home" {
			n++
		}
	}
	if n > 1 {
		return nil, invalid("Only one home source is allowed")
	}
	return v, nil
}

// validateGridStatUniqueness is _validate_grid_stat_uniqueness.
func validateGridStatUniqueness(v any) (any, error) {
	seen := map[string]map[any]bool{"import": {}, "export": {}, "rate": {}}
	for _, s := range dicts(v) {
		if get(s, "type") != "grid" {
			continue
		}
		for _, c := range []struct{ key, set, msg string }{
			{"stat_energy_from", "import", "Import meter %s is used in multiple grid connections"},
			{"stat_energy_to", "export", "Export meter %s is used in multiple grid connections"},
			{"stat_rate", "rate", "Power stat %s is used in multiple grid connections"},
		} {
			x := get(s, c.key)
			if x == nil {
				continue
			}
			if seen[c.set][hashable(x)] {
				return nil, invalid(fmt.Sprintf(c.msg, pyval.Str(x)))
			}
			seen[c.set][hashable(x)] = true
		}
	}
	return v, nil
}

// batteryDirectionStats is _battery_direction_stats.
func batteryDirectionStats(s *pyval.Dict) map[string]bool {
	pc := dict(get(s, "power_config"))
	out := map[string]bool{}
	for _, d := range batteryDirections {
		for _, x := range []any{get(s, d.energy), get(pc, d.power)} {
			if x != nil {
				out[pyval.Str(x)] = true
			}
		}
	}
	return out
}

// batteryStats is _battery_stats.
func batteryStats(s *pyval.Dict) map[string]bool {
	pc := dict(get(s, "power_config"))
	out := batteryDirectionStats(s)
	for _, x := range []any{get(s, "stat_energy_from"), get(s, "stat_energy_to"), get(s, "stat_rate"),
		get(pc, "stat_rate"), get(pc, "stat_rate_inverted"), get(pc, "stat_rate_from"), get(pc, "stat_rate_to")} {
		if x != nil {
			out[pyval.Str(x)] = true
		}
	}
	return out
}

// validateBatteryStatUniqueness is _validate_battery_stat_uniqueness.
func validateBatteryStatUniqueness(v any) (any, error) {
	var batteries []*pyval.Dict
	for _, s := range dicts(v) {
		if get(s, "type") == "battery" {
			batteries = append(batteries, s)
		}
	}
	for i, b := range batteries {
		ds := batteryDirectionStats(b)
		if len(ds) == 0 {
			continue
		}
		for j, other := range batteries {
			if i == j {
				continue
			}
			os := batteryStats(other)
			var dup []string
			for s := range ds {
				if os[s] {
					dup = append(dup, s)
				}
			}
			if len(dup) > 0 {
				return nil, invalid("Battery statistic " + slices.Min(dup) + " is used in multiple batteries")
			}
		}
	}
	return v, nil
}

// energySourceSchema is ENERGY_SOURCE_SCHEMA.
var energySourceSchema = schema.All(schema.ListOf(sourceSchema), checkTypeLimits, validateGridStatUniqueness,
	validateBatteryStatUniqueness)

// deviceConsumptionSchema is DEVICE_CONSUMPTION_SCHEMA.
var deviceConsumptionSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("stat_consumption"), schema.Str),
	schema.F(schema.Optional("stat_rate"), schema.Str),
	schema.F(schema.Optional("name"), schema.Str),
	schema.F(schema.Optional("included_in_stat"), schema.Str),
).Validate

// Manager is EnergyManager: the instance's energy preferences.
type Manager struct {
	h     *core.Hass
	store *storage.Store
	ents  *registry.EntityRegistry

	mu        sync.Mutex
	data      *pyval.Dict
	listeners []func()
}

// newManager is async_get_manager: the preferences loaded, and the power
// sensors' stat_rate kept on their entity ids.
func newManager(h *core.Hass, ents *registry.EntityRegistry) (*Manager, error) {
	m := &Manager{h: h, ents: ents, store: storage.New(h, storageVersion, storageMinorVersion, storageKey, storage.Options{
		Migrate: migrateEnergyData,
	})}
	v, err := m.store.Load()
	if err != nil {
		return nil, err
	}
	m.data = dict(v)
	m.refreshPowerStatRates()
	if ents != nil {
		_, _ = h.Bus.Listen(registry.EventEntityRegistryUpdated, func(e *core.Event) {
			if m.powerSensorUpdated(e.Data) {
				m.refreshPowerStatRates()
			}
		}, nil)
	}
	return m, nil
}

// migrateEnergyData is _EnergyPreferencesStore._async_migrate_func: upgrades
// older minor versions of .storage/energy (1.1 -> 1.5).
func migrateEnergyData(oldMajor, oldMinor int, oldData any) (any, error) {
	d := dict(oldData)
	if d == nil {
		return oldData, nil
	}
	if oldMajor == 1 && oldMinor < 2 {
		if !has(d, "device_consumption_water") {
			_ = d.Set("device_consumption_water", pyval.NewList())
		}
	}
	if oldMajor == 1 && oldMinor < 3 {
		if srcs := list(get(d, "energy_sources")); srcs != nil {
			migrated := pyval.NewList()
			for _, item := range srcs.Items {
				src := dict(item)
				if src != nil && isLegacyGridFormat(src) {
					for _, unified := range migrateLegacyGridToUnified(src) {
						migrated.Items = append(migrated.Items, unified)
					}
				} else {
					migrated.Items = append(migrated.Items, item)
				}
			}
			_ = d.Set("energy_sources", migrated)
		}
	}
	if oldMajor == 1 && oldMinor < 4 {
		if !has(d, "device_consumption_gas") {
			_ = d.Set("device_consumption_gas", pyval.NewList())
		}
	}
	if oldMajor == 1 && oldMinor < 5 {
		if srcs := list(get(d, "energy_sources")); srcs != nil {
			for _, item := range srcs.Items {
				if src := dict(item); src != nil {
					src.Delete("cost_adjustment_day")
				}
			}
		}
	}
	return d, nil
}

func isLegacyGridFormat(src *pyval.Dict) bool {
	t, _ := str(src, "type")
	return t == "grid" && has(src, "flow_from")
}

func list(v any) *pyval.List {
	l, _ := v.(*pyval.List)
	return l
}

func migrateLegacyGridToUnified(oldGrid *pyval.Dict) []*pyval.Dict {
	var flowFrom, flowTo, powerList []any
	if l := list(get(oldGrid, "flow_from")); l != nil {
		flowFrom = l.Items
	}
	if l := list(get(oldGrid, "flow_to")); l != nil {
		flowTo = l.Items
	}
	if l := list(get(oldGrid, "power")); l != nil {
		powerList = l.Items
	}
	maxLen := max(len(flowFrom), len(flowTo), len(powerList))
	if maxLen == 0 {
		return nil
	}
	out := make([]*pyval.Dict, 0, maxLen)
	for i := range maxLen {
		src := pyval.DictOf("type", "grid")
		if i < len(flowFrom) {
			ff := dict(flowFrom[i])
			var statFrom any
			if ff != nil {
				if v := get(ff, "stat_energy_from"); v != nil && v != "" {
					statFrom = v
				}
				_ = src.Set("stat_energy_from", statFrom)
				_ = src.Set("stat_cost", get(ff, "stat_cost"))
				_ = src.Set("entity_energy_price", get(ff, "entity_energy_price"))
				_ = src.Set("number_energy_price", get(ff, "number_energy_price"))
			}
		} else {
			_ = src.Set("stat_energy_from", nil)
			_ = src.Set("stat_cost", nil)
			_ = src.Set("entity_energy_price", nil)
			_ = src.Set("number_energy_price", nil)
		}
		if i < len(flowTo) {
			ft := dict(flowTo[i])
			if ft != nil {
				_ = src.Set("stat_energy_to", get(ft, "stat_energy_to"))
				_ = src.Set("stat_compensation", get(ft, "stat_compensation"))
				_ = src.Set("entity_energy_price_export", get(ft, "entity_energy_price"))
				_ = src.Set("number_energy_price_export", get(ft, "number_energy_price"))
			}
		} else {
			_ = src.Set("stat_energy_to", nil)
			_ = src.Set("stat_compensation", nil)
			_ = src.Set("entity_energy_price_export", nil)
			_ = src.Set("number_energy_price_export", nil)
		}
		if i < len(powerList) {
			if p := dict(powerList[i]); p != nil {
				if has(p, "power_config") {
					_ = src.Set("power_config", get(p, "power_config"))
				}
				if has(p, "stat_rate") {
					_ = src.Set("stat_rate", get(p, "stat_rate"))
				}
			}
		}
		out = append(out, src)
	}
	return out
}

// Data is manager.data: nil when nothing was saved. It is not modified.
func (m *Manager) Data() *pyval.Dict {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.data
}

// powerSensorUpdated is _async_filter_power_sensor_registry_updated.
func (m *Manager) powerSensorUpdated(data *pyval.Dict) bool {
	switch get(data, "action") {
	case "update":
		if !has(dict(get(data, "changes")), "entity_id") {
			return false
		}
	case "create":
	default:
		return false
	}
	id, _ := str(data, "entity_id")
	e := m.ents.Get(id)
	return e != nil && e.Platform == Domain
}

// refreshPowerStatRates is _async_refresh_power_stat_rates.
func (m *Manager) refreshPowerStatRates() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		return
	}
	cur, _ := m.data.GetStr("energy_sources")
	sources := m.processEnergySources(cur)
	if pyval.Equal(sources, cur) {
		return
	}
	data := m.data.Copy()
	_ = data.Set("energy_sources", sources)
	m.data = data
	m.store.DelaySave(func() any { return data }, saveDelay)
}

// Update is async_update: the keys of the update replace those of the
// preferences, then the listeners run.
func (m *Manager) Update(update *pyval.Dict) {
	m.mu.Lock()
	var data *pyval.Dict
	if m.data == nil {
		data = defaultPreferences()
	} else {
		data = m.data.Copy()
	}
	for _, k := range prefKeys {
		if v, ok := update.GetStr(k); ok {
			_ = data.Set(k, v)
		}
	}
	if has(update, "energy_sources") {
		v, _ := data.GetStr("energy_sources")
		_ = data.Set("energy_sources", m.processEnergySources(v))
	}
	m.data = data
	m.store.DelaySave(func() any { return data }, saveDelay)
	listeners := slices.Clone(m.listeners)
	m.mu.Unlock()
	for _, l := range listeners {
		l()
	}
}

// listenUpdates is async_listen_updates.
func (m *Manager) listenUpdates(fn func()) {
	m.mu.Lock()
	m.listeners = append(m.listeners, fn)
	m.mu.Unlock()
}

// powerSensorEntityID is _power_sensor_entity_id.
func (m *Manager) powerSensorEntityID(sourceType string, pc *pyval.Dict) string {
	if m.ents != nil {
		if id := m.ents.GetEntityID("sensor", Domain, powerSensorUniqueID(sourceType, pc)); id != "" {
			return id
		}
	}
	return powerSensorEntityID(sourceType, pc)
}

// processEnergySources is _process_energy_sources.
func (m *Manager) processEnergySources(v any) any {
	l, _ := v.(*pyval.List)
	if l == nil {
		return v
	}
	out := pyval.NewList()
	for _, x := range l.Items {
		s := dict(x)
		if t := get(s, "type"); t == "battery" || t == "grid" {
			x = m.processPower(pyval.Str(t), s)
		}
		out.Items = append(out.Items, x)
	}
	return out
}

// processPower is _process_battery_power and _process_grid_power.
func (m *Manager) processPower(sourceType string, s *pyval.Dict) *pyval.Dict {
	pc := dict(get(s, "power_config"))
	if !has(s, "power_config") {
		return s
	}
	out := s.Copy()
	if r, ok := pc.GetStr("stat_rate"); ok {
		_ = out.Set("stat_rate", r)
		return out
	}
	_ = out.Set("stat_rate", m.powerSensorEntityID(sourceType, pc))
	return out
}

// isConfigured is is_configured.
func (m *Manager) isConfigured() bool {
	d := m.Data()
	return d != nil && !pyval.Equal(d, defaultPreferences())
}
