package wyze

import (
	"context"
	"strconv"
)

// ThermostatHVACMode represents the operating mode of a Wyze Thermostat.
type ThermostatHVACMode string

// ThermostatHVACMode values.
const (
	ThermostatHVACAuto ThermostatHVACMode = "auto"
	ThermostatHVACHeat ThermostatHVACMode = "heat"
	ThermostatHVACCool ThermostatHVACMode = "cool"
	ThermostatHVACOff  ThermostatHVACMode = "off"
)

// ThermostatFanMode represents the fan mode of a Wyze Thermostat.
type ThermostatFanMode string

// ThermostatFanMode values.
const (
	ThermostatFanAuto ThermostatFanMode = "auto"
	ThermostatFanOn   ThermostatFanMode = "on"
)

// TemperatureUnit represents the temperature unit reported by a Wyze Thermostat.
type TemperatureUnit string

// TemperatureUnit values.
const (
	TempUnitFahrenheit TemperatureUnit = "F"
	TempUnitCelsius    TemperatureUnit = "C"
)

// ThermostatPreset represents the comfort preset of a Wyze Thermostat.
type ThermostatPreset string

// ThermostatPreset values.
const (
	ThermostatPresetHome  ThermostatPreset = "home"
	ThermostatPresetAway  ThermostatPreset = "away"
	ThermostatPresetSleep ThermostatPreset = "sleep"
)

// ThermostatHVACState represents the live working state of a Wyze Thermostat.
type ThermostatHVACState string

// ThermostatHVACState values.
const (
	ThermostatStateCooling ThermostatHVACState = "cooling"
	ThermostatStateHeating ThermostatHVACState = "heating"
	ThermostatStateIdle    ThermostatHVACState = "idle"
)

// Thermostat represents a Wyze Thermostat device.
type Thermostat struct {
	Device
	TempUnit     TemperatureUnit
	CoolSetPoint int
	HeatSetPoint int
	FanMode      ThermostatFanMode
	HVACMode     ThermostatHVACMode
	Preset       ThermostatPreset
	Temperature  float64
	Humidity     int
	HVACState    ThermostatHVACState
}

// NewThermostat constructs a Thermostat with wyzeapy defaults.
func NewThermostat(dev Device) Thermostat {
	dev.Available = true
	return Thermostat{
		Device:       dev,
		TempUnit:     TempUnitFahrenheit,
		CoolSetPoint: 74,
		HeatSetPoint: 64,
		FanMode:      ThermostatFanAuto,
		HVACMode:     ThermostatHVACAuto,
		Preset:       ThermostatPresetHome,
		Temperature:  71,
		Humidity:     50,
		HVACState:    ThermostatStateIdle,
	}
}

const thermostatIoTKeys = "trigger_off_val,emheat,temperature,humidity,time2temp_val,protect_time,mode_sys,heat_sp,cool_sp," +
	"current_scenario,config_scenario,temp_unit,fan_mode,iot_state,w_city_id,w_lat,w_lon,working_state," +
	"dev_hold,dev_holdtime,asw_hold,app_version,setup_state,wiring_logic_id,save_comfort_balance," +
	"kid_lock,calibrate_humidity,calibrate_temperature,fancirc_time,query_schedule"

// GetThermostats returns all Wyze Thermostats on the account.
func (c *Client) GetThermostats(ctx context.Context) ([]Thermostat, error) {
	devs, err := c.GetCachedDevices(ctx)
	if err != nil {
		return nil, err
	}
	var out []Thermostat
	for _, d := range devs {
		if d.Type() == DeviceTypeThermostat {
			out = append(out, NewThermostat(d))
		}
	}
	return out, nil
}

// UpdateThermostat fetches the current IoT properties for t.
func (c *Client) UpdateThermostat(ctx context.Context, t Thermostat) (Thermostat, error) {
	resp, err := c.GetIoTProp(ctx, c.earthURL+"/plugin/earth/get_iot_prop", t.Device, thermostatIoTKeys)
	if err != nil {
		return t, err
	}
	data, _ := resp["data"].(map[string]any)
	props, _ := data["props"].(map[string]any)
	for k, v := range props {
		switch k {
		case "temp_unit":
			if s := strVal(v); s == string(TempUnitFahrenheit) || s == string(TempUnitCelsius) {
				t.TempUnit = TemperatureUnit(s)
			}
		case "cool_sp":
			if n, ok := intVal(v); ok {
				t.CoolSetPoint = n
			}
		case "heat_sp":
			if n, ok := intVal(v); ok {
				t.HeatSetPoint = n
			}
		case "fan_mode":
			if s := strVal(v); s == string(ThermostatFanAuto) || s == string(ThermostatFanOn) {
				t.FanMode = ThermostatFanMode(s)
			}
		case "mode_sys":
			switch ThermostatHVACMode(strVal(v)) {
			case ThermostatHVACAuto, ThermostatHVACHeat, ThermostatHVACCool, ThermostatHVACOff:
				t.HVACMode = ThermostatHVACMode(strVal(v))
			}
		case "current_scenario":
			switch ThermostatPreset(strVal(v)) {
			case ThermostatPresetHome, ThermostatPresetAway, ThermostatPresetSleep:
				t.Preset = ThermostatPreset(strVal(v))
			}
		case "temperature":
			if f, ok := floatVal(v); ok {
				t.Temperature = f
			}
		case "iot_state":
			t.Available = strVal(v) == "connected"
		case "humidity":
			if n, ok := intVal(v); ok {
				t.Humidity = n
			}
		case "working_state":
			switch ThermostatHVACState(strVal(v)) {
			case ThermostatStateCooling, ThermostatStateHeating, ThermostatStateIdle:
				t.HVACState = ThermostatHVACState(strVal(v))
			}
		}
	}
	return t, nil
}

func (c *Client) setThermostatIoTProp(ctx context.Context, dev Device, key string, val any) error {
	return c.SetIoTProp(ctx, c.earthURL+"/plugin/earth/set_iot_prop_by_topic", dev, key, val)
}

// SetThermostatCoolPoint sets the cool setpoint (integer °F).
func (c *Client) SetThermostatCoolPoint(ctx context.Context, dev Device, temp int) error {
	return c.setThermostatIoTProp(ctx, dev, "cool_sp", strconv.Itoa(temp))
}

// SetThermostatHeatPoint sets the heat setpoint (integer °F).
func (c *Client) SetThermostatHeatPoint(ctx context.Context, dev Device, temp int) error {
	return c.setThermostatIoTProp(ctx, dev, "heat_sp", strconv.Itoa(temp))
}

// SetThermostatHVACMode sets the thermostat system mode.
func (c *Client) SetThermostatHVACMode(ctx context.Context, dev Device, mode ThermostatHVACMode) error {
	return c.setThermostatIoTProp(ctx, dev, "mode_sys", string(mode))
}

// SetThermostatFanMode sets the thermostat fan mode.
func (c *Client) SetThermostatFanMode(ctx context.Context, dev Device, mode ThermostatFanMode) error {
	return c.setThermostatIoTProp(ctx, dev, "fan_mode", string(mode))
}

// SetThermostatPreset sets the thermostat comfort preset.
func (c *Client) SetThermostatPreset(ctx context.Context, dev Device, preset ThermostatPreset) error {
	return c.setThermostatIoTProp(ctx, dev, "current_scenario", string(preset))
}

func floatVal(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case string:
		f, err := strconv.ParseFloat(x, 64)
		return f, err == nil
	default:
		return 0, false
	}
}
