package prometheus

import (
	"bytes"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/entityfilter"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
)

const (
	stateUnavailable = "unavailable"
	stateUnknown     = "unknown"
	stateOn          = "on"
	stateOff         = "off"
	stateOpen        = "open"
	stateOpening     = "opening"
	stateClosed      = "closed"
	stateClosing     = "closing"
	stateHome        = "home"
	stateNotHome     = "not_home"
	stateLocked      = "locked"
	stateUnlocked    = "unlocked"
	stateAboveHoriz  = "above_horizon"
	stateBelowHoriz  = "below_horizon"

	directionForward = "forward"
	directionReverse = "reverse"
)

var (
	coverStates = []string{stateClosed, stateClosing, stateOpen, stateOpening}

	hvacActions = []string{
		"cooling",
		"defrosting",
		"drying",
		"fan",
		"heating",
		"idle",
		"off",
		"preheating",
	}

	alarmControlPanelStates = []string{
		"disarmed",
		"armed_home",
		"armed_away",
		"armed_night",
		"armed_vacation",
		"armed_custom_bypass",
		"pending",
		"arming",
		"disarming",
		"triggered",
	}

	ignoredStateKeepMetrics = map[string]bool{
		"state_change":              true,
		"entity_available":          true,
		"last_updated_time_seconds": true,
		"entity_info":               true,
	}
)

// Options configures Setup.
type Options struct {
	Hass       *core.Hass
	HTTP       *httpapi.Server
	Registries *registry.Registries
	Config     *config.Config
	Log        *slog.Logger
}

// Integration holds the active Prometheus metrics collector and bus listeners.
type Integration struct {
	metrics *Metrics
	unsubs  []func()
}

// Metrics returns the underlying metrics collector (primarily for testing).
func (in *Integration) Metrics() *Metrics { return in.metrics }

// Stop unsubscribes all bus listeners.
func (in *Integration) Stop() {
	for _, u := range in.unsubs {
		if u != nil {
			u()
		}
	}
	in.unsubs = nil
}

// Setup validates prometheus: from YAML, registers /api/prometheus, attaches bus
// listeners, and seeds existing floors, areas, and states.
func Setup(o Options) (*Integration, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	var root *pyval.Dict
	if o.Config != nil {
		root = o.Config.Data
	}
	cfg, err := ParseConfig(root)
	if err != nil {
		return nil, err
	}

	m := NewMetrics(cfg, o.Registries, o.Log)

	if o.HTTP != nil {
		if err := o.HTTP.RegisterView(&httpapi.View{
			URL:    APIEndpoint,
			Name:   "api:prometheus",
			NoAuth: !cfg.RequiresAuth,
			Methods: map[string]httpapi.HandlerFunc{
				http.MethodGet: m.handleHTTP,
			},
		}); err != nil {
			return nil, err
		}
	}

	var unsubs []func()
	if o.Hass != nil {
		for _, sub := range []struct {
			ev string
			fn core.Listener
		}{
			{core.EventStateChanged, m.HandleStateChangedEvent},
			{registry.EventEntityRegistryUpdated, m.HandleEntityRegistryUpdated},
			{registry.EventDeviceRegistryUpdated, m.HandleDeviceRegistryUpdated},
			{registry.EventAreaRegistryUpdated, m.HandleAreaRegistryUpdated},
			{registry.EventFloorRegistryUpdated, m.HandleFloorRegistryUpdated},
		} {
			u, err := o.Hass.Bus.Listen(sub.ev, sub.fn, nil)
			if err != nil {
				for _, prev := range unsubs {
					prev()
				}
				return nil, err
			}
			unsubs = append(unsubs, u)
		}
	}

	if o.Registries != nil {
		if o.Registries.Floors != nil {
			for _, f := range o.Registries.Floors.List() {
				m.HandleFloor(f)
			}
		}
		if o.Registries.Areas != nil {
			for _, a := range o.Registries.Areas.List() {
				m.HandleArea(a)
			}
		}
	}

	if o.Hass != nil {
		for _, st := range o.Hass.States.All() {
			if cfg.Filter.Match(st.EntityID) {
				m.HandleState(st)
			}
		}
	}

	return &Integration{metrics: m, unsubs: unsubs}, nil
}

type metricLabelKey struct {
	fullName  string
	valuesKey string
}

type metricLabelRecord struct {
	rawName  string
	fullName string
	values   []string
}

// Metrics models all Home Assistant metrics exposed to Prometheus.
type Metrics struct {
	mu             sync.RWMutex
	filter         *entityfilter.Filter
	metricsPrefix  string
	overrides      overrideLookup
	overrideMetric string
	defaultMetric  string
	registries     *registry.Registries
	log            *slog.Logger

	store             *metricStore
	metricsByEntityID map[string]map[metricLabelKey]metricLabelRecord
	areaInfoMetrics   map[string]metricLabelRecord
	floorInfoMetrics  map[string]metricLabelRecord
	warnedMismatch    map[string]bool
}

// NewMetrics constructs a PrometheusMetrics collector.
func NewMetrics(cfg *Config, regs *registry.Registries, log *slog.Logger) *Metrics {
	if log == nil {
		log = slog.Default()
	}
	prefix := ""
	if cfg.Namespace != "" {
		prefix = cfg.Namespace + "_"
	}
	f := cfg.Filter
	if f == nil {
		f = entityfilter.New(entityfilter.Config{})
	}
	return &Metrics{
		filter:            f,
		metricsPrefix:     prefix,
		overrides:         cfg.overrides,
		overrideMetric:    cfg.OverrideMetric,
		defaultMetric:     cfg.DefaultMetric,
		registries:        regs,
		log:               log,
		store:             newMetricStore(),
		metricsByEntityID: make(map[string]map[metricLabelKey]metricLabelRecord),
		areaInfoMetrics:   make(map[string]metricLabelRecord),
		floorInfoMetrics:  make(map[string]metricLabelRecord),
		warnedMismatch:    make(map[string]bool),
	}
}

// Exposition renders the current Prometheus text exposition payload.
func (m *Metrics) Exposition() []byte {
	m.mu.RLock()
	defer m.mu.RUnlock()
	var buf bytes.Buffer
	m.store.WriteExposition(&buf)
	return buf.Bytes()
}

func (m *Metrics) handleHTTP(w http.ResponseWriter, _ *http.Request) error {
	body := m.Exposition()
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, err := w.Write(body)
	return err
}

// HandleStateChangedEvent processes core.EventStateChanged bus events.
func (m *Metrics) HandleStateChangedEvent(ev *core.Event) {
	if ev == nil || ev.Data == nil {
		return
	}
	rawNew, _ := ev.Data.GetStr("new_state")
	newState, _ := rawNew.(*core.State)
	if newState == nil {
		return
	}
	if !m.filter.Match(newState.EntityID) {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	if rawOld, _ := ev.Data.GetStr("old_state"); rawOld != nil {
		if oldState, ok := rawOld.(*core.State); ok && oldState != nil {
			if friendlyNameLabel(oldState) != friendlyNameLabel(newState) {
				m.removeLabelsetsLocked(oldState.EntityID, nil)
			}
		}
	}
	m.handleStateLocked(newState)
}

// HandleState adds or updates metrics for a single entity state.
func (m *Metrics) HandleState(st *core.State) {
	if st == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handleStateLocked(st)
}

func (m *Metrics) handleStateLocked(st *core.State) {
	entityID := st.EntityID

	if len(m.metricsByEntityID[entityID]) == 0 {
		if areaID, ok := m.findAreaID(entityID); ok {
			m.addEntityInfoLocked(entityID, areaID)
		}
	}

	labels := baseLabels(st)
	m.counterIncLocked("state_change", "The number of state changes", labels)

	avail := 1.0
	if isIgnoredState(st.State) {
		avail = 0.0
	}
	m.gaugeSetLocked("entity_available", "Entity is available (not in the unavailable or unknown state)", labels, avail)
	m.gaugeSetLocked("last_updated_time_seconds", "The last_updated timestamp", labels, float64(st.LastUpdated.UnixNano())/1e9)

	if isIgnoredState(st.State) {
		m.removeLabelsetsLocked(entityID, ignoredStateKeepMetrics)
		return
	}
	if st.State == "" {
		return
	}

	switch st.Domain {
	case "binary_sensor":
		m.numericMetricLocked(st, "binary_sensor", "binary sensor")
	case "input_boolean":
		m.numericMetricLocked(st, "input_boolean", "input boolean")
	case "input_number":
		m.numericMetricLocked(st, "input_number", "input number")
	case "number":
		m.numericMetricLocked(st, "number", "number")
	case "device_tracker":
		m.numericMetricLocked(st, "device_tracker", "device tracker")
	case "person":
		m.numericMetricLocked(st, "person", "person")
	case "geo_location":
		m.handleGeoLocationLocked(st)
	case "lock":
		m.numericMetricLocked(st, "lock", "lock")
	case "cover":
		m.handleCoverLocked(st)
	case "light":
		m.handleLightLocked(st)
	case "climate":
		m.handleClimateLocked(st)
	case "humidifier":
		m.handleHumidifierLocked(st)
	case "water_heater":
		m.handleWaterHeaterLocked(st)
	case "switch":
		m.handleSwitchLocked(st)
	case "fan":
		m.handleFanLocked(st)
	case "zwave":
		m.batteryMetricLocked(st)
	case "automation":
		m.counterIncLocked("automation_triggered_count", "Count of times an automation has been triggered", labels)
	case "counter":
		if val, ok := stateAsNumber(st); ok {
			m.gaugeSetLocked("counter_value", "Value of counter entities", labels, val)
		}
	case "update":
		m.numericMetricLocked(st, "update", "update")
	case "alarm_control_panel":
		m.enumMetricLocked(st, st.State, true, alarmControlPanelStates, "alarm_control_panel_state", "State of the alarm control panel (0/1)", "state")
	case "sensor":
		m.handleSensorLocked(st)
	}
}

// HandleEntityRegistryUpdated processes entity registry change events.
func (m *Metrics) HandleEntityRegistryUpdated(ev *core.Event) {
	if ev == nil || ev.Data == nil {
		return
	}
	action, _ := ev.Data.StrOK("action")
	if action == "" || action == "create" {
		return
	}
	entityID, _ := ev.Data.StrOK("entity_id")

	m.mu.Lock()
	defer m.mu.Unlock()

	var removeID string
	switch action {
	case "remove":
		removeID = entityID
	case "update":
		changes, ok := ev.Data.DictOK("changes")
		if !ok {
			return
		}
		if s, ok := changes.StrOK("entity_id"); ok {
			removeID = s
		} else if _, ok := changes.GetStr("disabled_by"); ok {
			removeID = entityID
		} else {
			_, hasArea := changes.GetStr("area_id")
			_, hasDev := changes.GetStr("device_id")
			if (hasArea || hasDev) && entityID != "" {
				m.removeEntityInfoLocked(entityID)
				if areaID, ok := m.findAreaID(entityID); ok {
					m.addEntityInfoLocked(entityID, areaID)
				}
			}
		}
	}
	if removeID != "" {
		m.removeLabelsetsLocked(removeID, nil)
	}
}

// HandleDeviceRegistryUpdated processes device registry area_id changes.
func (m *Metrics) HandleDeviceRegistryUpdated(ev *core.Event) {
	if ev == nil || ev.Data == nil {
		return
	}
	action, _ := ev.Data.StrOK("action")
	if action != "update" {
		return
	}
	changes, ok := ev.Data.DictOK("changes")
	if !ok {
		return
	}
	if _, ok := changes.GetStr("area_id"); !ok {
		return
	}
	deviceID, _ := ev.Data.StrOK("device_id")
	if deviceID == "" || m.registries == nil || m.registries.Devices == nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	m.refreshDeviceEntitiesAreaLocked(deviceID)
	for _, child := range m.registries.Devices.Children(deviceID) {
		if child.AreaID == nil {
			m.refreshDeviceEntitiesAreaLocked(child.ID)
		}
	}
}

func (m *Metrics) refreshDeviceEntitiesAreaLocked(deviceID string) {
	if m.registries == nil || m.registries.Devices == nil || m.registries.Entities == nil {
		return
	}
	dev := m.registries.Devices.Get(deviceID)
	if dev == nil {
		return
	}
	areaID := m.registries.Devices.EffectiveAreaID(dev)
	for _, ent := range m.registries.Entities.ForDevice(deviceID, false) {
		if ent.AreaID != nil {
			continue
		}
		if _, tracked := m.metricsByEntityID[ent.EntityID]; !tracked {
			continue
		}
		m.removeEntityInfoLocked(ent.EntityID)
		if areaID != nil {
			m.addEntityInfoLocked(ent.EntityID, *areaID)
		}
	}
}

// HandleAreaRegistryUpdated processes area registry change events.
func (m *Metrics) HandleAreaRegistryUpdated(ev *core.Event) {
	if ev == nil || ev.Data == nil {
		return
	}
	areaID, ok := ev.Data.StrOK("area_id")
	if !ok || areaID == "" {
		return
	}
	action, _ := ev.Data.StrOK("action")

	m.mu.Lock()
	defer m.mu.Unlock()

	if action == "update" || action == "remove" {
		if rec, exists := m.areaInfoMetrics[areaID]; exists {
			delete(m.areaInfoMetrics, areaID)
			if f, ok := m.store.families[rec.fullName]; ok {
				f.remove(rec.values)
			}
		}
	}
	if (action == "update" || action == "create") && m.registries != nil && m.registries.Areas != nil {
		if area := m.registries.Areas.Get(areaID); area != nil {
			m.handleAreaLocked(area)
		}
	}
}

// HandleArea adds or updates an area_info metric.
func (m *Metrics) HandleArea(area *registry.AreaEntry) {
	if area == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handleAreaLocked(area)
}

func (m *Metrics) handleAreaLocked(area *registry.AreaEntry) {
	floor := ""
	if area.FloorID != nil {
		floor = *area.FloorID
	}
	labels := []labelPair{
		{name: "area", value: area.ID},
		{name: "area_name", value: area.Name},
		{name: "floor", value: floor},
	}
	m.areaInfoMetrics[area.ID] = metricLabelRecord{
		rawName:  "area_info",
		fullName: sanitizeMetricName(m.metricsPrefix + "area_info"),
		values:   []string{area.ID, area.Name, floor},
	}
	m.gaugeSetLocked("area_info", "Area information", labels, 1.0)
}

// HandleFloorRegistryUpdated processes floor registry change events.
func (m *Metrics) HandleFloorRegistryUpdated(ev *core.Event) {
	if ev == nil || ev.Data == nil {
		return
	}
	floorID, ok := ev.Data.StrOK("floor_id")
	if !ok || floorID == "" {
		return
	}
	action, _ := ev.Data.StrOK("action")

	m.mu.Lock()
	defer m.mu.Unlock()

	if action == "update" || action == "remove" {
		if rec, exists := m.floorInfoMetrics[floorID]; exists {
			delete(m.floorInfoMetrics, floorID)
			if f, ok := m.store.families[rec.fullName]; ok {
				f.remove(rec.values)
			}
		}
	}
	if (action == "update" || action == "create") && m.registries != nil && m.registries.Floors != nil {
		if floor := m.registries.Floors.Get(floorID); floor != nil {
			m.handleFloorLocked(floor)
		}
	}
}

// HandleFloor adds or updates a floor_info metric.
func (m *Metrics) HandleFloor(floor *registry.FloorEntry) {
	if floor == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.handleFloorLocked(floor)
}

func (m *Metrics) handleFloorLocked(floor *registry.FloorEntry) {
	level := ""
	if floor.Level != nil {
		level = strconv.FormatInt(*floor.Level, 10)
	}
	labels := []labelPair{
		{name: "floor", value: floor.FloorID},
		{name: "floor_name", value: floor.Name},
		{name: "floor_level", value: level},
	}
	m.floorInfoMetrics[floor.FloorID] = metricLabelRecord{
		rawName:  "floor_info",
		fullName: sanitizeMetricName(m.metricsPrefix + "floor_info"),
		values:   []string{floor.FloorID, floor.Name, level},
	}
	m.gaugeSetLocked("floor_info", "Floor information", labels, 1.0)
}

// Domain handlers.

func (m *Metrics) handleGeoLocationLocked(st *core.State) {
	source, _ := st.Attributes.StrOK("source")
	labels := withExtraLabel(baseLabels(st), "source", source)
	if val, ok := stateAsNumber(st); ok {
		if unit, hasUnit := st.Attributes.StrOK("unit_of_measurement"); hasUnit {
			to := units.LengthMeters
			if conv, err := units.Distance.Convert(val, &unit, &to); err == nil {
				val = conv
			}
		}
		m.gaugeSetLocked("geo_location_distance_meters", "Distance of the geo location event from home in meters", labels, val)
	}
	if lat, ok := attrFloat(st, "latitude"); ok {
		m.gaugeSetLocked("geo_location_latitude_degrees", "Latitude of the geo location event in degrees", labels, lat)
	}
	if lon, ok := attrFloat(st, "longitude"); ok {
		m.gaugeSetLocked("geo_location_longitude_degrees", "Longitude of the geo location event in degrees", labels, lon)
	}
}

func (m *Metrics) handleCoverLocked(st *core.State) {
	m.enumMetricLocked(st, st.State, true, coverStates, "cover_state", "State of the cover (0/1)", "state")
	m.floatMetricLocked(st, "current_position", "cover_position", "Position of the cover (0-100)")
	m.floatMetricLocked(st, "current_tilt_position", "cover_tilt_position", "Tilt Position of the cover (0-100)")
}

func (m *Metrics) handleLightLocked(st *core.State) {
	val, ok := stateAsNumber(st)
	if !ok {
		return
	}
	if st.State == stateOn {
		if br, ok := attrFloat(st, "brightness"); ok {
			val = br / 255.0
		}
	}
	val *= 100
	m.gaugeSetLocked("light_brightness_percent", "Light brightness percentage (0..100)", baseLabels(st), val)
}

func (m *Metrics) handleClimateLocked(st *core.State) {
	unit, ok := st.Attributes.StrOK("temperature_unit")
	if !ok {
		return
	}
	m.temperatureMetricLocked(st, "temperature", unit, "climate_target_temperature_celsius", "Target temperature in degrees Celsius")
	m.temperatureMetricLocked(st, "target_temp_high", unit, "climate_target_temperature_high_celsius", "Target high temperature in degrees Celsius")
	m.temperatureMetricLocked(st, "target_temp_low", unit, "climate_target_temperature_low_celsius", "Target low temperature in degrees Celsius")
	m.temperatureMetricLocked(st, "current_temperature", unit, "climate_current_temperature_celsius", "Current temperature in degrees Celsius")

	action, hasAction := st.Attributes.StrOK("hvac_action")
	m.enumMetricLocked(st, action, hasAction && action != "", hvacActions, "climate_action", "HVAC action", "action")
	m.enumMetricLocked(st, st.State, true, attrStrList(st, "hvac_modes"), "climate_mode", "HVAC mode", "mode")

	preset, hasPreset := st.Attributes.StrOK("preset_mode")
	m.enumMetricLocked(st, preset, hasPreset, attrStrList(st, "preset_modes"), "climate_preset_mode", "Preset mode enum", "mode")

	fanMode, hasFanMode := st.Attributes.StrOK("fan_mode")
	m.enumMetricLocked(st, fanMode, hasFanMode, attrStrList(st, "fan_modes"), "climate_fan_mode", "Fan mode enum", "mode")
}

func (m *Metrics) handleHumidifierLocked(st *core.State) {
	m.numericMetricLocked(st, "humidifier", "humidifier")
	m.floatMetricLocked(st, "humidity", "humidifier_target_humidity_percent", "Target Relative Humidity")
	mode, hasMode := st.Attributes.StrOK("mode")
	m.enumMetricLocked(st, mode, hasMode, attrStrList(st, "available_modes"), "humidifier_mode", "Humidifier Mode", "mode")
}

func (m *Metrics) handleWaterHeaterLocked(st *core.State) {
	unit, ok := st.Attributes.StrOK("temperature_unit")
	if !ok {
		return
	}
	m.temperatureMetricLocked(st, "temperature", unit, "water_heater_temperature_celsius", "Target temperature in degrees Celsius")
	m.temperatureMetricLocked(st, "current_temperature", unit, "water_heater_current_temperature_celsius", "Current temperature in degrees Celsius")
	m.temperatureMetricLocked(st, "target_temp_high", unit, "water_heater_target_temperature_high_celsius", "Target high temperature in degrees Celsius")
	m.temperatureMetricLocked(st, "target_temp_low", unit, "water_heater_target_temperature_low_celsius", "Target low temperature in degrees Celsius")
	m.temperatureMetricLocked(st, "min_temp", unit, "water_heater_min_temperature_celsius", "Minimum allowed temperature in degrees Celsius")
	m.temperatureMetricLocked(st, "max_temp", unit, "water_heater_max_temperature_celsius", "Maximum allowed temperature in degrees Celsius")

	opMode, hasOp := st.Attributes.StrOK("operation_mode")
	if !hasOp || opMode == "" {
		opMode = st.State
	}
	m.enumMetricLocked(st, opMode, opMode != "", attrStrList(st, "operation_list"), "water_heater_operation_mode", "Water heater operation mode", "mode")
	m.boolMetricLocked(st, "away_mode", "water_heater_away_mode", "Whether away mode is on (0/1)", map[string]bool{stateOn: true})
}

func (m *Metrics) handleSwitchLocked(st *core.State) {
	m.numericMetricLocked(st, "switch", "switch")
	m.handleAttributesLocked(st)
}

func (m *Metrics) handleFanLocked(st *core.State) {
	m.numericMetricLocked(st, "fan", "fan")
	m.floatMetricLocked(st, "percentage", "fan_speed_percent", "Fan speed percent (0-100)")
	m.boolMetricLocked(st, "oscillating", "fan_is_oscillating", "Whether the fan is oscillating (0/1)", nil)
	preset, hasPreset := st.Attributes.StrOK("preset_mode")
	m.enumMetricLocked(st, preset, hasPreset, attrStrList(st, "preset_modes"), "fan_preset_mode", "Fan preset mode enum", "mode")

	if dir, ok := st.Attributes.StrOK("direction"); ok && (dir == directionForward || dir == directionReverse) {
		m.boolMetricLocked(st, "direction", "fan_direction_reversed", "Fan direction reversed (bool)", map[string]bool{directionReverse: true})
	}
}

func (m *Metrics) handleSensorLocked(st *core.State) {
	rawUnit, hasUnit := st.Attributes.StrOK("unit_of_measurement")
	var unit string
	if hasUnit {
		unit = unitString(rawUnit)
	}

	metricName := m.sensorMetricName(st, unit, hasUnit)
	if metricName != "" {
		if val, ok := stateAsNumber(st); ok {
			doc := "State of the sensor"
			if unit != "" {
				doc = "Sensor data measured in " + unit
			}
			if rawUnit == units.TemperatureFahrenheit {
				from := units.TemperatureFahrenheit
				to := units.TemperatureCelsius
				if conv, err := units.Temperature.Convert(val, &from, &to); err == nil {
					val = conv
				}
			}
			m.gaugeSetLocked(metricName, doc, baseLabels(st), val)
		}
	}
	m.batteryMetricLocked(st)
}

func (m *Metrics) sensorMetricName(st *core.State, unit string, hasUnit bool) string {
	// 1. component_config override_metric
	if ov := m.overrides.get(st.EntityID); ov != "" {
		return ov
	}
	// 2. global override_metric
	if m.overrideMetric != "" {
		return m.overrideMetric
	}
	// 3. timestamp device_class
	dc, hasDC := st.Attributes.StrOK("device_class")
	if hasDC && dc == "timestamp" {
		return "sensor_timestamp_seconds"
	}
	// 4. device_class attribute metric
	if hasDC {
		unitPart := unit
		if !hasUnit {
			unitPart = "None"
		}
		return fmt.Sprintf("sensor_%s_%s", dc, unitPart)
	}
	// 5. default_metric
	if m.defaultMetric != "" {
		return m.defaultMetric
	}
	// 6. fallback metric
	if hasUnit && unit != "" {
		return "sensor_unit_" + unit
	}
	return "sensor_state"
}

// Metric helpers.

func (m *Metrics) handleAttributesLocked(st *core.State) {
	if st.Attributes == nil {
		return
	}
	labels := baseLabels(st)
	for i := range st.Attributes.Len() {
		rk, rv := st.Attributes.At(i)
		k, ok := rk.(string)
		if !ok {
			continue
		}
		val, ok := toFloat(rv)
		if !ok {
			continue
		}
		m.gaugeSetLocked(
			fmt.Sprintf("%s_attr_%s", st.Domain, strings.ToLower(k)),
			fmt.Sprintf("%s attribute of %s entity", k, st.Domain),
			labels,
			val,
		)
	}
}

func (m *Metrics) batteryMetricLocked(st *core.State) {
	val, ok := attrFloat(st, "battery_level")
	if !ok {
		return
	}
	m.gaugeSetLocked("battery_level_percent", "Battery level as a percentage of its capacity", baseLabels(st), val)
}

func (m *Metrics) temperatureMetricLocked(st *core.State, attr, unit, metricName, doc string) {
	val, ok := attrFloat(st, attr)
	if !ok {
		return
	}
	to := units.TemperatureCelsius
	if conv, err := units.Temperature.Convert(val, &unit, &to); err == nil {
		val = conv
	}
	m.gaugeSetLocked(metricName, doc, baseLabels(st), val)
}

func (m *Metrics) boolMetricLocked(st *core.State, attr, metricName, doc string, trueValues map[string]bool) {
	if st.Attributes == nil {
		return
	}
	raw, ok := st.Attributes.GetStr(attr)
	if !ok || raw == nil {
		return
	}
	var res bool
	if trueValues == nil {
		res = pyval.Truthy(raw)
	} else if s, ok := raw.(string); ok {
		res = trueValues[s]
	}
	v := 0.0
	if res {
		v = 1.0
	}
	m.gaugeSetLocked(metricName, doc, baseLabels(st), v)
}

func (m *Metrics) floatMetricLocked(st *core.State, attr, metricName, doc string) {
	val, ok := attrFloat(st, attr)
	if !ok {
		return
	}
	m.gaugeSetLocked(metricName, doc, baseLabels(st), val)
}

func (m *Metrics) enumMetricLocked(st *core.State, current string, hasCurrent bool, values []string, metricName, doc, enumLabel string) {
	if !hasCurrent || len(values) == 0 {
		return
	}
	base := baseLabels(st)
	for _, v := range values {
		val := 0.0
		if v == current {
			val = 1.0
		}
		m.gaugeSetLocked(metricName, doc, withExtraLabel(base, enumLabel, v), val)
	}
}

func (m *Metrics) numericMetricLocked(st *core.State, domain, title string) {
	val, ok := stateAsNumber(st)
	if !ok {
		return
	}
	rawUnit, hasUnit := st.Attributes.StrOK("unit_of_measurement")
	var unit string
	if hasUnit {
		unit = unitString(rawUnit)
	}

	var metricName, doc string
	if unit != "" {
		metricName = fmt.Sprintf("%s_state_%s", domain, unit)
		doc = fmt.Sprintf("State of the %s measured in %s", title, unit)
	} else {
		metricName = fmt.Sprintf("%s_state", domain)
		doc = fmt.Sprintf("State of the %s", title)
	}

	if rawUnit == units.TemperatureFahrenheit {
		from := units.TemperatureFahrenheit
		to := units.TemperatureCelsius
		if conv, err := units.Temperature.Convert(val, &from, &to); err == nil {
			val = conv
		}
	}
	m.gaugeSetLocked(metricName, doc, baseLabels(st), val)
}

// Low-level store & labelset tracking.

func (m *Metrics) gaugeSetLocked(rawName, doc string, labels []labelPair, val float64) {
	f, vals := m.recordMetricLocked(rawName, kindGauge, doc, labels)
	if f != nil {
		f.set(vals, val)
	}
}

func (m *Metrics) counterIncLocked(rawName, doc string, labels []labelPair) {
	f, vals := m.recordMetricLocked(rawName, kindCounter, doc, labels)
	if f != nil {
		f.inc(vals)
	}
}

func (m *Metrics) recordMetricLocked(rawName string, kind metricKind, doc string, labels []labelPair) (*metricFamily, []string) {
	names := make([]string, len(labels))
	vals := make([]string, len(labels))
	entityID := ""
	for i, lp := range labels {
		names[i] = lp.name
		vals[i] = lp.value
		if lp.name == "entity" {
			entityID = lp.value
		}
	}
	fullName := sanitizeMetricName(m.metricsPrefix + rawName)
	f := m.store.ensureFamily(fullName, kind, doc, names)
	if !slices.Equal(f.labelNames, names) {
		if !m.warnedMismatch[fullName] {
			m.warnedMismatch[fullName] = true
			m.log.Warn("prometheus metric label mismatch; skipping sample",
				"metric", fullName, "expected", f.labelNames, "got", names)
		}
		return nil, nil
	}
	if entityID != "" {
		set := m.metricsByEntityID[entityID]
		if set == nil {
			set = make(map[metricLabelKey]metricLabelRecord)
			m.metricsByEntityID[entityID] = set
		}
		key := metricLabelKey{fullName: fullName, valuesKey: labelValuesKey(vals)}
		if _, exists := set[key]; !exists {
			cp := make([]string, len(vals))
			copy(cp, vals)
			set[key] = metricLabelRecord{rawName: rawName, fullName: fullName, values: cp}
		}
	}
	return f, vals
}

func (m *Metrics) removeLabelsetsLocked(entityID string, ignored map[string]bool) {
	set := m.metricsByEntityID[entityID]
	if len(set) == 0 {
		delete(m.metricsByEntityID, entityID)
		return
	}
	for k, rec := range set {
		if ignored != nil && ignored[rec.rawName] {
			continue
		}
		if f, ok := m.store.families[rec.fullName]; ok {
			f.remove(rec.values)
		}
		delete(set, k)
	}
	if len(set) == 0 {
		delete(m.metricsByEntityID, entityID)
	}
}

func (m *Metrics) removeEntityInfoLocked(entityID string) {
	set := m.metricsByEntityID[entityID]
	if len(set) == 0 {
		return
	}
	for k, rec := range set {
		if rec.rawName != "entity_info" {
			continue
		}
		if f, ok := m.store.families[rec.fullName]; ok {
			f.remove(rec.values)
		}
		delete(set, k)
	}
	if len(set) == 0 {
		delete(m.metricsByEntityID, entityID)
	}
}

func (m *Metrics) addEntityInfoLocked(entityID, areaID string) {
	labels := []labelPair{
		{name: "entity", value: entityID},
		{name: "area", value: areaID},
	}
	m.gaugeSetLocked("entity_info", "The area of an entity", labels, 1.0)
}

func (m *Metrics) findAreaID(entityID string) (string, bool) {
	if m.registries == nil || m.registries.Entities == nil {
		return "", false
	}
	ent := m.registries.Entities.Get(entityID)
	if ent == nil {
		return "", false
	}
	if ent.AreaID != nil {
		return *ent.AreaID, true
	}
	if ent.DeviceID != nil && m.registries.Devices != nil {
		if dev := m.registries.Devices.Get(*ent.DeviceID); dev != nil {
			if areaID := m.registries.Devices.EffectiveAreaID(dev); areaID != nil {
				return *areaID, true
			}
		}
	}
	return "", false
}

// Pure helpers.

func isIgnoredState(s string) bool {
	return s == stateUnavailable || s == stateUnknown
}

func baseLabels(st *core.State) []labelPair {
	return []labelPair{
		{name: "entity", value: st.EntityID},
		{name: "domain", value: st.Domain},
		{name: "friendly_name", value: friendlyNameLabel(st)},
	}
}

func withExtraLabel(base []labelPair, name, value string) []labelPair {
	out := make([]labelPair, len(base)+1)
	copy(out, base)
	out[len(base)] = labelPair{name: name, value: value}
	return out
}

func friendlyNameLabel(st *core.State) string {
	if st.Attributes == nil {
		return "None"
	}
	v, ok := st.Attributes.GetStr("friendly_name")
	if !ok || v == nil {
		return "None"
	}
	if s, ok := v.(string); ok {
		return s
	}
	return pyval.Str(v)
}

func stateAsNumber(st *core.State) (float64, bool) {
	if dc, ok := st.Attributes.StrOK("device_class"); ok && dc == "timestamp" {
		dt, ok := dtutil.ParseDatetime(st.State)
		if !ok {
			return 0, false
		}
		return dt.Timestamp(), true
	}
	switch st.State {
	case stateOn, stateLocked, stateAboveHoriz, stateOpen, stateHome:
		return 1.0, true
	case stateOff, stateUnlocked, stateUnknown, stateBelowHoriz, stateClosed, stateNotHome:
		return 0.0, true
	}
	f, err := strconv.ParseFloat(strings.TrimSpace(st.State), 64)
	if err != nil {
		return 0, false
	}
	return f, true
}

func unitString(unit string) string {
	switch unit {
	case units.TemperatureCelsius, units.TemperatureFahrenheit:
		return "celsius"
	case "%":
		return "percent"
	}
	s := strings.ReplaceAll(unit, "/", "_per_")
	s = strings.ReplaceAll(s, "\u03bc", "\u00b5")
	return strings.ToLower(s)
}

func attrStrList(st *core.State, key string) []string {
	if st.Attributes == nil {
		return nil
	}
	v, ok := st.Attributes.GetStr(key)
	if !ok || v == nil {
		return nil
	}
	return pyval.Strings(v)
}

func attrFloat(st *core.State, key string) (float64, bool) {
	if st.Attributes == nil {
		return 0, false
	}
	v, ok := st.Attributes.GetStr(key)
	if !ok || v == nil {
		return 0, false
	}
	return toFloat(v)
}

func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	case *big.Int:
		f, _ := new(big.Float).SetInt(x).Float64()
		return f, true
	case bool:
		if x {
			return 1.0, true
		}
		return 0.0, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		if err != nil {
			return 0, false
		}
		return f, true
	}
	return 0, false
}
