// Package tasmota implements Home Assistant's native Tasmota integration
// over MQTT discovery (tasmota/discovery/#).
//
// shortcut: Tasmota camera (ESP32-CAM) and device triggers (tasmota_event)
// are not yet implemented.
package tasmota

import (
	"fmt"
	"strconv"
	"strings"
)

const (
	// Domain is the integration domain.
	Domain = "tasmota"

	// ConfDiscoveryPrefix is the config entry key for the MQTT discovery prefix.
	ConfDiscoveryPrefix = "discovery_prefix"

	// DefaultPrefix is Tasmota's default MQTT discovery topic prefix.
	DefaultPrefix = "tasmota/discovery"

	// Tasmota relay types in config "rl".
	rlNone    = 0
	rlRelay   = 1
	rlLight   = 2
	rlShutter = 3

	// Light types matching hatasmota.light.
	lightTypeNone     = 0
	lightTypeDimmer   = 1
	lightTypeColdWarm = 2
	lightTypeRGB      = 3
	lightTypeRGBW     = 4
	lightTypeRGBCW    = 5

	// Tasmota brightness range is 0..100, HA is 0..255.
	tasmotaBrightnessMax = 100
	haBrightnessMax      = 255

	// Default CT range in mireds (SetOption82=0 vs SetOption82=1).
	ctMinMiredsDefault = 153
	ctMaxMiredsDefault = 500
	ctMinMiredsSO82    = 200
	ctMaxMiredsSO82    = 380

	// Tasmota fan speeds (iFan02/iFan03).
	fanSpeedOff    = 0
	fanSpeedLow    = 1
	fanSpeedMedium = 2
	fanSpeedHigh   = 3
)

// tasmotaConfig is the JSON payload published on <prefix>/<MAC>/config.
type tasmotaConfig struct {
	IP           string         `json:"ip"`
	DeviceName   string         `json:"dn"`
	FriendlyName []*string      `json:"fn"`
	Hostname     string         `json:"hn"`
	IFan         int            `json:"if"`
	Cam          int            `json:"cam"`
	LightLinked  int            `json:"lk"`
	MAC          string         `json:"mac"`
	Model        string         `json:"md"`
	Offline      string         `json:"ofln"`
	Online       string         `json:"onln"`
	State        []string       `json:"state"`
	SWVersion    string         `json:"sw"`
	SwitchName   []*string      `json:"swn"`
	Topic        string         `json:"t"`
	FullTopic    string         `json:"ft"`
	Prefix       []string       `json:"tp"` // [cmnd, stat, tele]
	Relays       []int          `json:"rl"`
	Switches     []int          `json:"swc"`
	Buttons      []int          `json:"btn"`
	SetOptions   map[string]int `json:"so"`
	Tuya         int            `json:"ty"`
	LightSubType int            `json:"lt_st"`
	ShutterOpts  []int          `json:"sho"`
	ShutterTilt  [][]int        `json:"sht"`
	DeepSleep    int            `json:"dslp"`
	Version      int            `json:"ver"`
}

// tasmotaSensorsMsg is the JSON payload published on <prefix>/<MAC>/sensors.
type tasmotaSensorsMsg struct {
	SN  map[string]any `json:"sn"`
	Ver int            `json:"ver"`
}

func (c *tasmotaConfig) prefix(idx int) string {
	if idx < len(c.Prefix) && c.Prefix[idx] != "" {
		return c.Prefix[idx]
	}
	defaults := []string{"cmnd", "stat", "tele"}
	if idx >= 0 && idx < len(defaults) {
		return defaults[idx]
	}
	return ""
}

func (c *tasmotaConfig) fullTopic() string {
	if c.FullTopic != "" {
		return c.FullTopic
	}
	return "%prefix%/%topic%/"
}

func (c *tasmotaConfig) topicBase(prefixIdx int) string {
	ft := c.fullTopic()
	ft = strings.ReplaceAll(ft, "%prefix%", c.prefix(prefixIdx))
	ft = strings.ReplaceAll(ft, "%topic%", c.Topic)
	if !strings.HasSuffix(ft, "/") {
		ft += "/"
	}
	return ft
}

func (c *tasmotaConfig) topicCommand(cmd string) string {
	return c.topicBase(0) + cmd
}

func (c *tasmotaConfig) topicStat(suffix string) string {
	return c.topicBase(1) + suffix
}

func (c *tasmotaConfig) topicTele(suffix string) string {
	return c.topicBase(2) + suffix
}

func (c *tasmotaConfig) topicTeleWill() string {
	return c.topicTele("LWT")
}

func (c *tasmotaConfig) topicTeleState() string {
	return c.topicTele("STATE")
}

func (c *tasmotaConfig) topicTeleSensor() string {
	return c.topicTele("SENSOR")
}

func (c *tasmotaConfig) topicStatResult() string {
	return c.topicStat("RESULT")
}

func (c *tasmotaConfig) topicStatStatus(n int) string {
	if n == 0 {
		return c.topicStat("STATUS")
	}
	return c.topicStat("STATUS" + strconv.Itoa(n))
}

func (c *tasmotaConfig) stateOnline() string {
	if c.Online != "" {
		return c.Online
	}
	return "Online"
}

func (c *tasmotaConfig) stateOffline() string {
	if c.Offline != "" {
		return c.Offline
	}
	return "Offline"
}

func (c *tasmotaConfig) stateOn() string {
	if len(c.State) > 1 && c.State[1] != "" {
		return c.State[1]
	}
	return "ON"
}

func (c *tasmotaConfig) stateOff() string {
	if len(c.State) > 0 && c.State[0] != "" {
		return c.State[0]
	}
	return "OFF"
}

func (c *tasmotaConfig) setOption(key string) int {
	if c.SetOptions == nil {
		return 0
	}
	return c.SetOptions[key]
}

func (c *tasmotaConfig) friendlyName(idx int, fallback string) string {
	if idx >= 0 && idx < len(c.FriendlyName) && c.FriendlyName[idx] != nil && *c.FriendlyName[idx] != "" {
		return *c.FriendlyName[idx]
	}
	return fallback
}

func (c *tasmotaConfig) switchName(idx int) string {
	if idx >= 0 && idx < len(c.SwitchName) && c.SwitchName[idx] != nil && *c.SwitchName[idx] != "" {
		return *c.SwitchName[idx]
	}
	return fmt.Sprintf("Binary Sensor %d", idx+1)
}

// normalizeMAC formats a Tasmota 12-hex MAC (e.g. "00000049A3BC") into HA's
// canonical colon-separated lowercase form ("00:00:00:49:a3:bc").
func normalizeMAC(raw string) string {
	clean := strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(raw), ":", ""), "-", ""))
	if len(clean) != 12 {
		return strings.ToLower(strings.TrimSpace(raw))
	}
	return clean[0:2] + ":" + clean[2:4] + ":" + clean[4:6] + ":" + clean[6:8] + ":" + clean[8:10] + ":" + clean[10:12]
}

// sensorMeta describes HA device_class, state_class, icon, and default unit
// for a Tasmota sensor quantity (matching HA tasmota/sensor.py).
type sensorMeta struct {
	deviceClass string
	stateClass  string
	icon        string
	unit        string
}

// sensorQuantityMeta maps Tasmota sensor leaf key names (and status sensor keys)
// to HA metadata. Keys are matched case-sensitively first, then after stripping
// trailing digits (e.g. "Temperature1" -> "Temperature").
var sensorQuantityMeta = map[string]sensorMeta{
	"Ambient":        {deviceClass: "illuminance", stateClass: "measurement", unit: "lx"},
	"ApparentPower":  {deviceClass: "apparent_power", stateClass: "measurement", unit: "VA"},
	"Battery":        {deviceClass: "battery", stateClass: "measurement", unit: "%"},
	"CCT":            {icon: "mdi:temperature-kelvin", stateClass: "measurement", unit: "K"},
	"CarbonDioxide":  {deviceClass: "carbon_dioxide", stateClass: "measurement", unit: "ppm"},
	"eCO2":           {icon: "mdi:molecule-co2", unit: "ppm"},
	"Blue":           {icon: "mdi:palette"},
	"Green":          {icon: "mdi:palette"},
	"Red":            {icon: "mdi:palette"},
	"Current":        {deviceClass: "current", stateClass: "measurement", unit: "A"},
	"CurrentNeutral": {deviceClass: "current", stateClass: "measurement", unit: "A"},
	"DewPoint":       {deviceClass: "temperature", icon: "mdi:weather-rainy", stateClass: "measurement"},
	"Distance":       {deviceClass: "distance", stateClass: "measurement", unit: "cm"},
	"Energy":         {deviceClass: "energy", stateClass: "total", unit: "kWh"},
	"ExportActive":   {deviceClass: "energy", stateClass: "total", unit: "kWh"},
	"ExportReactive": {stateClass: "total", unit: "kVArh"},
	"ExportTariff":   {deviceClass: "energy", stateClass: "total", unit: "kWh"},
	"ImportActive":   {deviceClass: "energy", stateClass: "total", unit: "kWh"},
	"ImportReactive": {stateClass: "total", unit: "kVArh"},
	"Today":          {deviceClass: "energy", stateClass: "total_increasing", unit: "kWh"},
	"Total":          {deviceClass: "energy", stateClass: "total", unit: "kWh"},
	"TotalTariff":    {deviceClass: "energy", stateClass: "total", unit: "kWh"},
	"Yesterday":      {deviceClass: "energy", unit: "kWh"},
	"TotalStartTime": {icon: "mdi:progress-clock"},
	"Frequency":      {deviceClass: "frequency", stateClass: "measurement", unit: "Hz"},
	"Humidity":       {deviceClass: "humidity", stateClass: "measurement", unit: "%"},
	"Illuminance":    {deviceClass: "illuminance", stateClass: "measurement", unit: "lx"},
	"Moisture":       {deviceClass: "moisture", unit: "%"},
	"PB0.3":          {icon: "mdi:flask"},
	"PB0.5":          {icon: "mdi:flask"},
	"PB1":            {icon: "mdi:flask"},
	"PB2.5":          {icon: "mdi:flask"},
	"PB5":            {icon: "mdi:flask"},
	"PB10":           {icon: "mdi:flask"},
	"PM1":            {deviceClass: "pm1", stateClass: "measurement", unit: "µg/m³"},
	"PM2.5":          {deviceClass: "pm25", stateClass: "measurement", unit: "µg/m³"},
	"PM10":           {deviceClass: "pm10", stateClass: "measurement", unit: "µg/m³"},
	"Factor":         {deviceClass: "power_factor", stateClass: "measurement"},
	"Power":          {deviceClass: "power", stateClass: "measurement", unit: "W"},
	"TotalPower":     {deviceClass: "power", stateClass: "measurement", unit: "W"},
	"ReactivePower":  {deviceClass: "reactive_power", stateClass: "measurement", unit: "var"},
	"Pressure":       {deviceClass: "pressure", stateClass: "measurement", unit: "hPa"},
	"SeaPressure":    {deviceClass: "pressure", stateClass: "measurement", unit: "hPa"},
	"Proximity":      {icon: "mdi:ruler"},
	"Temperature":    {deviceClass: "temperature", stateClass: "measurement"},
	"TVOC":           {icon: "mdi:air-filter", unit: "ppb"},
	"Voltage":        {deviceClass: "voltage", stateClass: "measurement", unit: "V"},
	"Weight":         {deviceClass: "weight", stateClass: "measurement", unit: "kg"},
}

// statusSensorDef describes one of Tasmota's built-in diagnostic status sensors
// matching hatasmota.status_sensor.SENSORS and HA tasmota/sensor.py.
type statusSensorDef struct {
	key             string
	name            string
	deviceClass     string
	stateClass      string
	icon            string
	unit            string
	disabledDefault bool
	statusTopic     int      // 0=STATUS, 1=STATUS1, 2=STATUS2, 5=STATUS5, 11=STATUS11
	telePath        []string // path in tele/<t>/STATE (empty if not in STATE)
	statPath        []string // path in stat/<t>/STATUS<n>
	isRestartTime   bool
}

var statusSensorDefs = []statusSensorDef{
	{
		key:           "last_restart_time",
		name:          "Last Restart Time",
		deviceClass:   "timestamp",
		statusTopic:   11,
		telePath:      []string{"UptimeSec"},
		statPath:      []string{"StatusSTS", "UptimeSec"},
		isRestartTime: true,
	},
	{
		key:         "status_mqtt_count",
		name:        "MQTT Connect Count",
		icon:        "mdi:counter",
		statusTopic: 11,
		telePath:    []string{"MqttCount"},
		statPath:    []string{"StatusSTS", "MqttCount"},
	},
	{
		key:         "status_link_count",
		name:        "WiFi Connect Count",
		icon:        "mdi:counter",
		statusTopic: 11,
		telePath:    []string{"Wifi", "LinkCount"},
		statPath:    []string{"StatusSTS", "Wifi", "LinkCount"},
	},
	{
		key:             "status_signal",
		name:            "Signal",
		deviceClass:     "signal_strength",
		stateClass:      "measurement",
		unit:            "dBm",
		disabledDefault: true,
		statusTopic:     11,
		telePath:        []string{"Wifi", "Signal"},
		statPath:        []string{"StatusSTS", "Wifi", "Signal"},
	},
	{
		key:             "status_rssi",
		name:            "RSSI",
		icon:            "mdi:access-point",
		stateClass:      "measurement",
		unit:            "%",
		disabledDefault: true,
		statusTopic:     11,
		telePath:        []string{"Wifi", "RSSI"},
		statPath:        []string{"StatusSTS", "Wifi", "RSSI"},
	},
	{
		key:         "status_ssid",
		name:        "SSID",
		icon:        "mdi:access-point-network",
		statusTopic: 11,
		telePath:    []string{"Wifi", "SSId"},
		statPath:    []string{"StatusSTS", "Wifi", "SSId"},
	},
	{
		key:             "status_ip",
		name:            "IP",
		icon:            "mdi:ip-network",
		disabledDefault: true,
		statusTopic:     5,
		statPath:        []string{"StatusNET", "IPAddress"},
	},
	{
		key:         "status_restart_reason",
		name:        "Restart Reason",
		icon:        "mdi:information-outline",
		statusTopic: 1,
		statPath:    []string{"StatusPRM", "RestartReason"},
	},
	{
		key:             "status_version",
		name:            "Firmware Version",
		disabledDefault: true,
		statusTopic:     2,
		statPath:        []string{"StatusFWR", "Version"},
	},
}

func mapTempUnit(u string) string {
	switch strings.ToUpper(strings.TrimSpace(u)) {
	case "F", "°F":
		return "°F"
	case "K":
		return "K"
	default:
		return "°C"
	}
}

func mapPressureUnit(u string) string {
	switch strings.TrimSpace(u) {
	case "mmHg":
		return "mmHg"
	case "inHg":
		return "inHg"
	case "psi":
		return "psi"
	default:
		return "hPa"
	}
}

func mapSpeedUnit(u string) string {
	switch strings.TrimSpace(u) {
	case "m/s":
		return "m/s"
	case "km/h":
		return "km/h"
	case "mph":
		return "mph"
	default:
		return u
	}
}

// stripTrailingDigits strips numeric suffixes like "Temperature1" -> "Temperature".
func stripTrailingDigits(s string) string {
	i := len(s)
	for i > 0 && s[i-1] >= '0' && s[i-1] <= '9' {
		i--
	}
	if i == 0 {
		return s
	}
	return s[:i]
}
