package energy

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
)

const sensorLogger = "homeassistant.components.energy.sensor"

// The units of VALID_ENERGY_UNITS_GAS and VALID_VOLUME_UNITS_WATER.
var (
	validEnergyUnitsGas   = append(slices.Clone(gasVolume), energyUnits...)
	validVolumeUnitsWater = waterVolume
)

// sourceAdapter is SourceAdapter.
type sourceAdapter struct {
	sourceType, statEnergyKey, totalMoneyKey, translationKey, entityIDSuffix string
}

// sourceAdapters is SOURCE_ADAPTERS.
var sourceAdapters = []sourceAdapter{
	{"grid", "stat_energy_from", "stat_cost", "cost", "cost"},
	{"gas", "stat_energy_from", "stat_cost", "cost", "cost"},
	{"water", "stat_energy_from", "stat_cost", "cost", "cost"},
}

// gridExportAdapter is GRID_EXPORT_ADAPTER.
var gridExportAdapter = sourceAdapter{"grid", "stat_energy_to", "stat_compensation", "compensation", "compensation"}

// sensorManager is SensorManager: the cost and power sensors of the
// preferences.
type sensorManager struct {
	e     *Energy
	m     *entity.Manager
	reg   *registry.EntityRegistry
	stats *sensor.RecorderPlatform
	log   *slog.Logger

	mu       sync.Mutex // serializes the processing of the preferences
	current  map[string]*costSensor
	currentP map[string]*powerSensor
}

func newSensorManager(e *Energy, m *entity.Manager, reg *registry.EntityRegistry, stats *sensor.RecorderPlatform) *sensorManager {
	return &sensorManager{e: e, m: m, reg: reg, stats: stats, log: e.log.With("logger", sensorLogger),
		current: map[string]*costSensor{}, currentP: map[string]*powerSensor{}}
}

// start is async_start.
func (sm *sensorManager) start() {
	sm.e.m.listenUpdates(sm.process)
	if d := sm.e.m.Data(); d != nil && d.Len() > 0 {
		sm.process()
	}
}

// platform is the sensor platform of the energy integration
// (discovery.async_load_platform).
func (sm *sensorManager) platform() *entity.Platform {
	c := sm.m.Component(sensor.Domain)
	if c == nil {
		c = sensor.Setup(sm.m)
	}
	return c.YAMLPlatform(Domain, 0, nil, nil)
}

func costKey(sourceType, stat string) string { return sourceType + "\x00\x00" + stat }

// process is _process_manager_data.
func (sm *sensorManager) process() {
	sm.mu.Lock()
	defer sm.mu.Unlock()
	ctx := context.Background()
	var toAdd []entity.Entity
	toRemove := map[string]*costSensor{}
	var removeOrder []string
	maps.Copy(toRemove, sm.current)
	powerToRemove := map[string]*powerSensor{}
	maps.Copy(powerToRemove, sm.currentP)
	if d := sm.e.m.Data(); d != nil && d.Len() > 0 {
		for _, s := range dicts(d.Value("energy_sources")) {
			for _, a := range sourceAdapters {
				if a.sourceType != s.Value("type") {
					continue
				}
				if c := sm.processSensorData(a, s, toRemove); c != nil {
					toAdd = append(toAdd, c)
				}
			}
			if s.Value("type") == "grid" {
				if c := sm.processGridExport(s, toRemove); c != nil {
					toAdd = append(toAdd, c)
				}
			}
			if p := sm.processPowerSensor(s, powerToRemove); p != nil {
				toAdd = append(toAdd, p)
			}
		}
	}
	if len(toAdd) > 0 {
		if err := sm.platform().AddEntities(ctx, toAdd, false, nil); err != nil {
			sm.log.Error("Error adding energy sensors", "error", err)
		}
	}
	for k := range toRemove {
		removeOrder = append(removeOrder, k)
	}
	slices.Sort(removeOrder)
	for _, k := range removeOrder {
		e := toRemove[k]
		delete(sm.current, k)
		removeIfAdded(ctx, e)
	}
	var pOrder []string
	for k := range powerToRemove {
		pOrder = append(pOrder, k)
	}
	slices.Sort(pOrder)
	for _, k := range pOrder {
		e := powerToRemove[k]
		delete(sm.currentP, k)
		removeIfAdded(ctx, e)
	}
}

// removeIfAdded is _async_remove_if_added.
func removeIfAdded(ctx context.Context, e entity.Entity) {
	if e.EntityBase().Added() {
		entity.Remove(ctx, e, false)
	}
}

// processSensorData is _process_sensor_data.
func (sm *sensorManager) processSensorData(a sourceAdapter, config *pyval.Dict, toRemove map[string]*costSensor) *costSensor {
	// No need to create an entity if we already have a cost stat.
	if config.Value(a.totalMoneyKey) != nil {
		return nil
	}
	// Skip when the energy stat is not configured (export-only or
	// power-only grids).
	stat, ok := truthy(config, a.statEnergyKey)
	if !ok {
		return nil
	}
	key := costKey(a.sourceType, stat)
	// An existing entity is not taken out of toRemove, so it is removed.
	if !core.ValidEntityID(stat) || (config.Value("entity_energy_price") == nil && config.Value("number_energy_price") == nil) {
		return nil
	}
	if cur, ok := toRemove[key]; ok {
		delete(toRemove, key)
		cur.updateConfig(config)
		return nil
	}
	c := newCostSensor(sm, a, config)
	sm.current[key] = c
	return c
}

// processGridExport is _process_grid_export_sensor.
func (sm *sensorManager) processGridExport(config *pyval.Dict, toRemove map[string]*costSensor) *costSensor {
	to := config.Value("stat_energy_to")
	if to == nil || config.Value("stat_compensation") != nil {
		return nil
	}
	stat := pyval.Str(to)
	key := costKey("grid", stat)
	if !core.ValidEntityID(stat) ||
		(config.Value("entity_energy_price_export") == nil && config.Value("number_energy_price_export") == nil) {
		return nil
	}
	// The export price fields under the names EnergyCostSensor reads.
	export := pyval.DictOf("stat_energy_to", stat, "stat_compensation", config.Value("stat_compensation"),
		"entity_energy_price", config.Value("entity_energy_price_export"),
		"number_energy_price", config.Value("number_energy_price_export"))
	if cur, ok := toRemove[key]; ok {
		delete(toRemove, key)
		cur.updateConfig(export)
		return nil
	}
	c := newCostSensor(sm, gridExportAdapter, export)
	sm.current[key] = c
	return c
}

// needsPowerSensor is _needs_power_sensor.
func needsPowerSensor(pc *pyval.Dict) bool {
	return pc.HasStr("stat_rate_inverted") || (pc.HasStr("stat_rate_from") && pc.HasStr("stat_rate_to")) ||
		slices.ContainsFunc(batteryDirections, func(d direction) bool { return pc.HasStr(d.power) })
}

// processPowerSensor is _process_power_sensor_data and
// _create_or_keep_power_sensor.
func (sm *sensorManager) processPowerSensor(s *pyval.Dict, toRemove map[string]*powerSensor) *powerSensor {
	t, _ := s.StrOK("type")
	if t != "battery" && t != "grid" {
		return nil
	}
	pc := dict(s.Value("power_config"))
	if pc == nil || pc.Len() == 0 || !needsPowerSensor(pc) {
		return nil
	}
	uid := powerSensorUniqueID(t, pc)
	if _, ok := toRemove[uid]; ok {
		delete(toRemove, uid)
		return nil
	}
	p := newPowerSensor(sm, t, pc, uid, powerSensorEntityID(t, pc))
	sm.currentP[uid] = p
	return p
}

// nameFromEntityID is _name_from_entity_id.
func nameFromEntityID(id string) string {
	_, obj, _ := strings.Cut(id, ".")
	s := strings.ReplaceAll(obj, "_", " ")
	return pyval.Capitalize(s)
}

// unitConverter is _unit_converter.
func unitConverter(unit string) *units.Converter {
	if slices.Contains(energyUnits, unit) {
		return units.Energy
	}
	return units.Volume
}

func (e *Energy) isStopping() bool {
	s := e.h.State()
	return s == core.StateStopping || s == core.StateFinalWrite
}

// lastEnergyState is the last priced reading: a state, or a copy of one
// with another state (a reset).
type lastEnergyState struct {
	s     *core.State
	state string
}

func (l *lastEnergyState) asDict() *pyval.Dict {
	d := l.s.AsDict()
	_ = d.Set("state", l.state)
	return d
}

// costExtraData is EnergyCostSensorExtraStoredData.
type costExtraData struct {
	sensor.ExtraStoredData
	last *lastEnergyState
}

// AsDict implements entity.ExtraStoredData.
func (d *costExtraData) AsDict() *pyval.Dict {
	out := d.ExtraStoredData.AsDict()
	_ = out.Set("last_energy_sensor_state", d.last.asDict())
	return out
}

// costSensor is EnergyCostSensor: the cost of an energy meter priced by a
// price entity or a fixed price.
type costSensor struct {
	sensor.RestoreEntity
	sm      *sensorManager
	adapter sourceAdapter

	// Guarded by the attribute lock.
	config                  *pyval.Dict
	last                    *lastEnergyState
	wrongStateClassReported bool
	wrongUnitReported       bool
	wrongPriceUnitReported  bool
}

func newCostSensor(sm *sensorManager, a sourceAdapter, config *pyval.Dict) *costSensor {
	c := &costSensor{sm: sm, adapter: a, config: config}
	stat, _ := config.StrOK(a.statEnergyKey)
	c.SetEntityID(stat + "_" + a.entityIDSuffix)
	c.Attr.TranslationKey = entity.Set(&a.translationKey)
	c.Attr.DeviceClass = entity.Set(new(sensor.DeviceClassMonetary))
	c.AttrStateClass = entity.Set(new(sensor.StateClassTotal))
	c.Attr.HasEntityName = entity.Set(true)
	c.Attr.ShouldPoll = entity.Set(false)
	c.Attr.RegistryVisibleDefault = entity.Set(false)
	return c
}

func (c *costSensor) stat() string {
	s, _ := c.config.StrOK(c.adapter.statEnergyKey)
	return s
}

// NativeUnitOfMeasurement is the currency.
func (c *costSensor) NativeUnitOfMeasurement() *string { return new(c.sm.e.currency()) }

// UniqueID is the energy entity's registry id (or statistic id), the
// source type and the suffix.
func (c *costSensor) UniqueID() *string {
	stat := c.stat()
	prefix := stat
	if c.sm.reg != nil {
		if e := c.sm.reg.Get(stat); e != nil {
			prefix = e.ID
		}
	}
	return new(prefix + "_" + c.adapter.sourceType + "_" + c.adapter.entityIDSuffix)
}

// PrepareToAddToHass names the sensor after its energy sensor.
func (c *costSensor) PrepareToAddToHass(ctx context.Context) error {
	if err := c.RestoreEntity.PrepareToAddToHass(ctx); err != nil {
		return err
	}
	var stat string
	c.Mutate(func() { stat = c.stat() })
	name := nameFromEntityID(stat)
	if s := c.sm.e.h.States.Get(stat); s != nil {
		name = s.Name()
	}
	c.Mutate(func() { c.Attr.TranslationPlaceholders = entity.Set(map[string]string{"energy_name": name}) })
	return nil
}

// reset is _reset: the cost restarts from 0 at this reading, written at
// once.
func (c *costSensor) reset(last *lastEnergyState) {
	entity.Apply(c, func() {
		c.AttrNativeValue = 0.0
		now := pyval.NewDateTime(c.sm.e.h.Now().UTC().Truncate(time.Microsecond), pyval.UTC)
		c.AttrLastReset = entity.Set(&now)
		c.last = last
	})
}

func (c *costSensor) setLast(last *lastEnergyState) { c.Mutate(func() { c.last = last }) }

// updateCost is _update_cost. It runs on one goroutine at a time (the
// add, then the state listener), and takes the attribute lock to change
// the sensor.
func (c *costSensor) updateCost() {
	h := c.sm.e.h
	var config *pyval.Dict
	var last *lastEnergyState
	c.Mutate(func() { config, last = c.config, c.last })
	var validUnits []string
	var defaultPriceUnit *string
	switch c.adapter.sourceType {
	case "grid":
		validUnits, defaultPriceUnit = energyUnits, new("kWh")
	case "gas":
		// No conversion for gas.
		validUnits = validEnergyUnitsGas
	case "water":
		validUnits, defaultPriceUnit = validVolumeUnitsWater, new("gal")
		if c.sm.e.metric() {
			defaultPriceUnit = new("m³")
		}
	}
	stat, _ := config.StrOK(c.adapter.statEnergyKey)
	energyState := h.States.Get(stat)
	if energyState == nil {
		return
	}
	sc := attr(energyState, "state_class")
	if !inStrs(sc, allowedStateClasses) {
		if !c.wrongStateClassReported {
			c.wrongStateClassReported = true
			c.sm.log.Warn(fmt.Sprintf("Found unexpected state_class %s for %s", pyval.Str(sc), energyState.EntityID))
		}
		return
	}
	// last_reset must be set if the sensor is a measurement.
	if sc == sensor.StateClassMeasurement && !hasAttr(energyState, "last_reset") {
		return
	}
	energy, ok := pyFloat(energyState.State)
	if !ok {
		return
	}
	price, priceUnit, found, valid := c.energyPrice(config, validUnits, defaultPriceUnit)
	if !found {
		return
	}
	if last == nil {
		// The first time all required entities are in place, or only the
		// price is missing: the cost updates the first time the energy is
		// updated after the price entity is in place.
		c.reset(&lastEnergyState{s: energyState, state: energyState.State})
		return
	}
	if !valid {
		return
	}
	energyUnit, isStr := attr(energyState, "unit_of_measurement").(string)
	if !isStr || !slices.Contains(validUnits, energyUnit) {
		if !c.wrongUnitReported {
			c.wrongUnitReported = true
			c.sm.log.Warn(fmt.Sprintf("Found unexpected unit %s for %s", pyval.Str(attr(energyState, "unit_of_measurement")),
				energyState.EntityID))
		}
		return
	}
	converted, ok := convertEnergyPrice(price, priceUnit, energyUnit)
	if !ok {
		if !c.wrongPriceUnitReported {
			c.wrongPriceUnitReported = true
			c.sm.log.Warn(fmt.Sprintf("Not updating cost of %s: unit %s does not match price unit per %s of %s",
				energyState.EntityID, energyUnit, unitsStr(priceUnit), pyval.Str(config.Value("entity_energy_price"))))
		}
		return
	}
	lastEnergy, _ := pyFloat(last.state)
	lastUnit := attr(last.s, "unit_of_measurement")
	if !pyval.Equal(lastUnit, energyUnit) {
		lu, _ := lastUnit.(string)
		var from *string
		if lastUnit != nil {
			from = &lu
		}
		v, err := unitConverter(energyUnit).Convert(lastEnergy, from, &energyUnit)
		if err != nil {
			// Readings in these units can't be compared: start from this one.
			c.setLast(&lastEnergyState{s: energyState, state: energyState.State})
			return
		}
		lastEnergy = v
	}
	var meterReset bool
	if sc == sensor.StateClassTotalIncreasing {
		reset, negative := c.resetDetected(stat, energy, lastEnergy, last)
		if negative {
			return
		}
		meterReset = reset
	} else {
		meterReset = !pyval.Equal(attr(energyState, "last_reset"), attr(last.s, "last_reset"))
	}
	if meterReset {
		// The energy meter was reset: reset the cost sensor too.
		c.reset(&lastEnergyState{s: energyState, state: "0.0"})
		lastEnergy = 0
	}
	c.Mutate(func() {
		cur, _ := c.AttrNativeValue.(float64)
		c.AttrNativeValue = cur + (energy-lastEnergy)*converted
		c.last = &lastEnergyState{s: energyState, state: energyState.State}
	})
}

func unitsStr(u *string) string {
	if u == nil {
		return "None"
	}
	return *u
}

// resetDetected is reset_detected (negative: its HomeAssistantError).
func (c *costSensor) resetDetected(stat string, energy, last float64, lastState *lastEnergyState) (reset, negative bool) {
	if c.sm.stats != nil {
		return c.sm.stats.ResetDetected(stat, energy, &last, lastState.s)
	}
	if energy < 0 {
		return false, true
	}
	return energy < 0.9*last, false
}

// energyPrice is _get_energy_price: found false is EntityNotFoundError,
// valid false its ValueError.
//
// shortcut: a source without the entity_energy_price key prices with its
// number (HA raises KeyError; the frontend always sends both keys).
func (c *costSensor) energyPrice(config *pyval.Dict, validUnits []string, defaultUnit *string) (price float64, unit *string,
	found, valid bool) {
	ep := config.Value("entity_energy_price")
	if ep == nil {
		f, _ := pyval.PyFloat(config.Value("number_energy_price"))
		return f, defaultUnit, true, true
	}
	ps := c.sm.e.h.States.Get(pyval.Str(ep))
	if ps == nil {
		return 0, nil, false, false
	}
	f, ok := pyFloat(ps.State)
	if !ok {
		return 0, nil, true, false
	}
	u, _ := attr(ps, "unit_of_measurement").(string)
	_, per, _ := strings.Cut(u, "/")
	// For backwards compatibility the unit of the price is not validated:
	// an invalid one is the default price unit.
	if !slices.Contains(validUnits, per) {
		return f, defaultUnit, true, true
	}
	return f, &per, true, true
}

// convertEnergyPrice is _convert_energy_price (ok false:
// PriceUnitMismatchError).
func convertEnergyPrice(price float64, priceUnit *string, energyUnit string) (float64, bool) {
	if priceUnit == nil {
		return price, true
	}
	conv := unitConverter(energyUnit)
	if !conv.IsValid(priceUnit) {
		return 0, false
	}
	v, err := conv.Convert(price, &energyUnit, priceUnit)
	return v, err == nil
}

// AddedToHass starts a new cycle from the last priced reading, so the
// energy used while stopped is priced too, and tracks the energy sensor.
func (c *costSensor) AddedToHass(ctx context.Context) error {
	if err := c.RestoreEntity.AddedToHass(ctx); err != nil {
		return err
	}
	if last := c.lastSensorData(); last != nil {
		c.reset(last)
	}
	c.updateCost()
	var stat string
	c.Mutate(func() { stat = c.stat() })
	c.sm.e.setCostSensor(stat, c.EntityID())
	unsub := c.sm.e.h.TrackStateChangeEvent([]string{stat}, func(*core.Event) { c.stateChanged() })
	c.OnRemove(unsub)
	return nil
}

// stateChanged is _async_state_changed_listener: readings after the
// shutdown save are left to the next start.
func (c *costSensor) stateChanged() {
	if c.sm.e.isStopping() {
		return
	}
	c.updateCost()
	entity.WriteState(c)
}

// EntityIDChanged updates the stat id kept for the frontend.
func (c *costSensor) EntityIDChanged(string) {
	var stat string
	c.Mutate(func() { stat = c.stat() })
	c.sm.e.setCostSensor(stat, c.EntityID())
}

// WillRemoveFromHass forgets the stat id kept for the frontend.
func (c *costSensor) WillRemoveFromHass(context.Context) {
	var stat string
	c.Mutate(func() { stat = c.stat() })
	c.sm.e.removeCostSensor(stat)
}

// updateConfig is update_config.
func (c *costSensor) updateConfig(config *pyval.Dict) {
	c.Mutate(func() { c.config = config })
}

// ExtraRestoreStateData is extra_restore_state_data: only the save made
// while stopping stores the last priced reading.
func (c *costSensor) ExtraRestoreStateData() (entity.ExtraStoredData, error) {
	base := sensor.ExtraStoredData{NativeValue: c.NativeValue(), NativeUnitOfMeasurement: c.NativeUnitOfMeasurement()}
	if c.last == nil || !c.sm.e.isStopping() {
		return &base, nil
	}
	return &costExtraData{ExtraStoredData: base, last: c.last}, nil
}

// lastSensorData is async_get_last_sensor_data: the restored data, when it
// is complete.
func (c *costSensor) lastSensorData() *lastEnergyState {
	x := c.LastExtraData()
	if x == nil {
		return nil
	}
	d := x.AsDict()
	if sensor.ExtraStoredDataFromDict(d) == nil {
		return nil
	}
	sd := dict(d.Value("last_energy_sensor_state"))
	if sd == nil {
		return nil
	}
	s, err := core.StateFromDict(sd, c.sm.e.h.Now())
	if err != nil || s == nil {
		return nil
	}
	return &lastEnergyState{s: s, state: s.State}
}

// powerTerm is a source sensor with the sign it adds to the net power.
type powerTerm struct {
	sensor string
	sign   float64
}

// powerSensor is EnergyPowerSensor: a power sensor inverted, or sensors
// combined into a net power.
type powerSensor struct {
	sensor.Entity
	sm         *sensorManager
	sourceType string
	config     *pyval.Dict
	sources    []string
	inverted   bool
	terms      []powerTerm

	wrongUnitReported bool // guarded by the attribute lock
}

func newPowerSensor(sm *sensorManager, sourceType string, pc *pyval.Dict, uid, entityID string) *powerSensor {
	p := &powerSensor{sm: sm, sourceType: sourceType, config: pc, inverted: pc.HasStr("stat_rate_inverted")}
	p.Attr.ShouldPoll = entity.Set(false)
	p.Attr.DeviceClass = entity.Set(new(sensor.DeviceClassPower))
	p.AttrStateClass = entity.Set(new(sensor.StateClassMeasurement))
	p.Attr.HasEntityName = entity.Set(true)
	p.Attr.UniqueID = &uid
	p.SetEntityID(entityID)
	if pc.HasStr("stat_rate_from") && pc.HasStr("stat_rate_to") {
		p.terms = []powerTerm{{pyval.Str(pc.Value("stat_rate_from")), 1}, {pyval.Str(pc.Value("stat_rate_to")), -1}}
	} else {
		for _, d := range batteryDirections {
			if x, ok := pc.GetStr(d.power); ok {
				sign := 1.0
				if isCharge(d) {
					sign = -1
				}
				p.terms = append(p.terms, powerTerm{pyval.Str(x), sign})
			}
		}
	}
	// Combined, the state is in watts (the sources are converted); an
	// inverted sensor copies its source's unit.
	if len(p.terms) > 0 {
		p.AttrNativeUnitOfMeasurement = entity.Set(new("W"))
		p.Attr.TranslationKey = entity.Set(new(sourceType + "_power"))
	}
	if p.inverted {
		p.sources = []string{pyval.Str(pc.Value("stat_rate_inverted"))}
		p.Attr.TranslationKey = entity.Set(new("power_inverted"))
	} else if len(p.terms) > 0 {
		for _, t := range p.terms {
			p.sources = append(p.sources, t.sensor)
		}
	}
	return p
}

// PrepareToAddToHass names an inverted sensor after its source.
func (p *powerSensor) PrepareToAddToHass(ctx context.Context) error {
	if err := p.Entity.PrepareToAddToHass(ctx); err != nil {
		return err
	}
	if !p.inverted {
		return nil
	}
	src := p.sources[0]
	var name string
	if p.sm.reg != nil {
		if e := p.sm.reg.Get(src); e != nil {
			if e.Name != nil && *e.Name != "" {
				name = *e.Name
			} else if e.OriginalName != nil {
				name = *e.OriginalName
			}
		}
	}
	if name == "" {
		name = nameFromEntityID(src)
	}
	p.Mutate(func() { p.Attr.TranslationPlaceholders = entity.Set(map[string]string{"source_name": name}) })
	return nil
}

func usable(s *core.State) bool {
	return s != nil && s.State != entity.StateUnknown && s.State != entity.StateUnavailable
}

// Available is available: the source sensors have a state.
func (p *powerSensor) Available() bool {
	if p.inverted {
		return usable(p.sm.e.h.States.Get(p.sources[0]))
	}
	if len(p.terms) > 0 {
		for _, s := range p.sources {
			if !usable(p.sm.e.h.States.Get(s)) {
				return false
			}
		}
	}
	return true
}

// updateState is _update_state.
func (p *powerSensor) updateState() {
	h := p.sm.e.h
	if p.inverted {
		s := h.States.Get(p.sources[0])
		if !usable(s) {
			p.AttrNativeValue = nil
			return
		}
		v, ok := pyFloat(s.State)
		if !ok {
			p.AttrNativeValue = nil
			return
		}
		u, isStr := attr(s, "unit_of_measurement").(string)
		if isStr {
			p.AttrNativeUnitOfMeasurement = entity.Set(&u)
		} else {
			p.AttrNativeUnitOfMeasurement = entity.Set[*string](nil)
		}
		p.AttrNativeValue = v * -1
		return
	}
	if len(p.terms) == 0 {
		return
	}
	states := make([]*core.State, 0, len(p.sources))
	for _, id := range p.sources {
		s := h.States.Get(id)
		if !usable(s) {
			p.AttrNativeValue = nil
			return
		}
		states = append(states, s)
	}
	values := make([]float64, len(states))
	for i, s := range states {
		v, ok := pyFloat(s.State)
		if !ok {
			p.AttrNativeValue = nil
			return
		}
		values[i] = v
	}
	net := 0.0
	for i, s := range states {
		v := values[i]
		if u := attr(s, "unit_of_measurement"); pyval.Truthy(u) {
			us := pyval.Str(u)
			w, err := units.Power.Convert(v, &us, new("W"))
			if err != nil {
				if !p.wrongUnitReported {
					p.wrongUnitReported = true
					p.sm.log.Warn(fmt.Sprintf("Unable to combine %s: %s", strings.Join(p.sources, " and "), err.Error()))
				}
				p.AttrNativeValue = nil
				return
			}
			v = w
		}
		net += p.terms[i].sign * v
	}
	p.AttrNativeValue = net
}

// AddedToHass puts the sensor on the device of its first source with
// one, and tracks the sources.
func (p *powerSensor) AddedToHass(ctx context.Context) error {
	if err := p.Entity.AddedToHass(ctx); err != nil {
		return err
	}
	if len(p.sources) > 0 && p.sm.reg != nil {
		var deviceID *string
		for _, s := range p.sources {
			if e := p.sm.reg.Get(s); e != nil && e.DeviceID != nil && *e.DeviceID != "" {
				deviceID = e.DeviceID
				break
			}
		}
		if deviceID != nil {
			if e := p.sm.reg.Get(p.EntityID()); e != nil {
				if _, err := p.sm.reg.UpdateEntity(e.EntityID, registry.EntityUpdate{DeviceID: registry.Set(deviceID)}); err != nil {
					return err
				}
			}
		}
	}
	p.Mutate(p.updateState)
	unsub := p.sm.e.h.TrackStateChangeEvent(p.sources, func(*core.Event) { entity.Apply(p, p.updateState) })
	p.OnRemove(unsub)
	return nil
}
