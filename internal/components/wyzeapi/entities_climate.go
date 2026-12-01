package wyzeapi

import (
	"context"
	"fmt"
	"math"
	"sync"

	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wyze"
)

const (
	climateFanOn      = "on"
	climatePresetHome = "home"
	climatePresetAway = "away"
	climatePresetSlp  = "sleep"
)

func (h *hub) setupClimates(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	therms := append([]wyze.Thermostat(nil), h.thermostats...)
	h.mu.Unlock()

	if len(therms) == 0 {
		return nil
	}
	ents := make([]entity.Entity, 0, len(therms))
	for _, th := range therms {
		e := newWyzeThermostat(h, th)
		h.mu.Lock()
		h.thermostatEnts[th.MAC] = e
		h.mu.Unlock()
		ents = append(ents, e)
	}
	return p.AddEntities(ctx, ents, false, nil)
}

type wyzeThermostat struct {
	climate.Entity
	hub       *hub
	mu        sync.Mutex
	dev       wyze.Thermostat
	outOfSync bool
}

func newWyzeThermostat(h *hub, dev wyze.Thermostat) *wyzeThermostat {
	t := &wyzeThermostat{hub: h, dev: dev}
	uid := dev.MAC
	name := dev.Nickname
	t.Attr.UniqueID = &uid
	t.Attr.Name = entity.Set(&name)
	t.Attr.ShouldPoll = entity.Set(false)
	t.Attr.DeviceInfo = standardDeviceInfo(dev.MAC, dev.Nickname, dev.ProductModel, true)
	attr := Attribution
	t.Attr.Attribution = &attr

	feat := climate.FeatureTargetTemperature |
		climate.FeatureTargetTemperatureRange |
		climate.FeatureFanMode |
		climate.FeaturePresetMode
	t.Attr.SupportedFeatures = &feat

	t.AttrNativeTemperatureUnit = "°F"
	t.AttrHVACModes = []string{climate.HVACAuto, climate.HVACHeat, climate.HVACCool, climate.HVACOff}
	t.AttrFanModes = []string{climate.FanAuto, climateFanOn}
	t.AttrPresetModes = []string{climatePresetHome, climatePresetAway, climatePresetSlp}

	t.syncAttrs(dev)
	return t
}

func (t *wyzeThermostat) syncAttrs(dev wyze.Thermostat) {
	curTemp := dev.Temperature
	high := float64(dev.CoolSetPoint)
	low := float64(dev.HeatSetPoint)

	var hvacMode string
	var targetTemp *float64
	switch dev.HVACMode {
	case wyze.ThermostatHVACAuto:
		hvacMode = climate.HVACAuto
	case wyze.ThermostatHVACHeat:
		hvacMode = climate.HVACHeat
		target := low
		targetTemp = &target
	case wyze.ThermostatHVACCool:
		hvacMode = climate.HVACCool
		target := high
		targetTemp = &target
	default:
		hvacMode = climate.HVACOff
	}

	var action string
	switch dev.HVACState {
	case wyze.ThermostatStateHeating:
		action = "heating"
	case wyze.ThermostatStateCooling:
		action = "cooling"
	case wyze.ThermostatStateIdle:
		action = "idle"
	default:
		action = "off"
	}

	fanMode := climate.FanAuto
	if dev.FanMode == wyze.ThermostatFanOn {
		fanMode = climateFanOn
	}

	preset := climatePresetHome
	switch dev.Preset {
	case wyze.ThermostatPresetAway:
		preset = climatePresetAway
	case wyze.ThermostatPresetSleep:
		preset = climatePresetSlp
	}

	t.Mutate(func() {
		t.Attr.Available = entity.Set(dev.Available)
		t.AttrNativeCurrentTemperature = &curTemp
		t.AttrCurrentHumidity = int64(dev.Humidity)
		t.AttrNativeTargetTemperatureHigh = &high
		t.AttrNativeTargetTemperatureLow = &low
		t.AttrNativeTargetTemperature = targetTemp
		t.AttrHVACMode = &hvacMode
		t.AttrHVACAction = &action
		t.AttrFanMode = &fanMode
		t.AttrPresetMode = &preset
	})
}

func (t *wyzeThermostat) applyThermostat(dev wyze.Thermostat) {
	t.mu.Lock()
	if t.outOfSync {
		t.outOfSync = false
		t.mu.Unlock()
		return
	}
	t.dev = dev
	t.mu.Unlock()
	t.syncAttrs(dev)
	writeStateIfAdded(t)
}

func dictFloat(d *pyval.Dict, key string) (float64, bool) {
	if d == nil {
		return 0, false
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return 0, false
	}
	switch x := v.(type) {
	case float64:
		return x, true
	case int64:
		return float64(x), true
	case int:
		return float64(x), true
	default:
		return 0, false
	}
}

func (t *wyzeThermostat) SetTemperature(ctx context.Context, kwargs *pyval.Dict) error {
	if kwargs == nil {
		return nil
	}
	if mode := dataString(kwargs, climate.AttrHVACMode); mode != "" {
		if err := t.SetHVACMode(ctx, mode); err != nil {
			return err
		}
	}

	t.mu.Lock()
	dev := t.dev
	t.mu.Unlock()

	var targetLow, targetHigh *float64
	if low, ok := dictFloat(kwargs, climate.AttrTargetTempLow); ok {
		v := low
		targetLow = &v
		if high, ok := dictFloat(kwargs, climate.AttrTargetTempHigh); ok {
			vh := high
			targetHigh = &vh
		}
	} else if temp, ok := dictFloat(kwargs, climate.AttrTemperature); ok {
		switch dev.HVACMode {
		case wyze.ThermostatHVACCool:
			v := temp
			targetHigh = &v
		case wyze.ThermostatHVACHeat:
			v := temp
			targetLow = &v
		default:
			return &core.ServiceValidationError{
				Message: "A single target temperature can only be set in heat or cool mode; use target_temp_low/target_temp_high instead",
			}
		}
	}

	if targetLow != nil {
		heatSP := int(math.Round(*targetLow))
		if err := t.hub.client.SetThermostatHeatPoint(ctx, dev.Device, heatSP); err != nil {
			return fmt.Errorf("wyzeapi: set heat setpoint: %w", err)
		}
		dev.HeatSetPoint = heatSP
	}
	if targetHigh != nil {
		coolSP := int(math.Round(*targetHigh))
		if err := t.hub.client.SetThermostatCoolPoint(ctx, dev.Device, coolSP); err != nil {
			return fmt.Errorf("wyzeapi: set cool setpoint: %w", err)
		}
		dev.CoolSetPoint = coolSP
	}

	t.mu.Lock()
	t.outOfSync = true
	t.dev = dev
	t.mu.Unlock()
	t.syncAttrs(dev)
	writeStateIfAdded(t)
	return nil
}

func (t *wyzeThermostat) SetHVACMode(ctx context.Context, mode string) error {
	var wyzeMode wyze.ThermostatHVACMode
	switch mode {
	case climate.HVACOff:
		wyzeMode = wyze.ThermostatHVACOff
	case climate.HVACHeat:
		wyzeMode = wyze.ThermostatHVACHeat
	case climate.HVACCool:
		wyzeMode = wyze.ThermostatHVACCool
	case climate.HVACAuto:
		wyzeMode = wyze.ThermostatHVACAuto
	default:
		return fmt.Errorf("wyzeapi: unsupported hvac mode %q", mode)
	}
	t.mu.Lock()
	dev := t.dev
	t.mu.Unlock()

	if err := t.hub.client.SetThermostatHVACMode(ctx, dev.Device, wyzeMode); err != nil {
		return fmt.Errorf("wyzeapi: set hvac mode: %w", err)
	}
	t.mu.Lock()
	dev = t.dev
	dev.HVACMode = wyzeMode
	t.outOfSync = true
	t.dev = dev
	t.mu.Unlock()
	t.syncAttrs(dev)
	writeStateIfAdded(t)
	return nil
}

func (t *wyzeThermostat) SetFanMode(ctx context.Context, mode string) error {
	var wyzeMode wyze.ThermostatFanMode
	switch mode {
	case climateFanOn:
		wyzeMode = wyze.ThermostatFanOn
	case climate.FanAuto:
		wyzeMode = wyze.ThermostatFanAuto
	default:
		return fmt.Errorf("wyzeapi: unsupported fan mode %q", mode)
	}
	t.mu.Lock()
	dev := t.dev
	t.mu.Unlock()

	if err := t.hub.client.SetThermostatFanMode(ctx, dev.Device, wyzeMode); err != nil {
		return fmt.Errorf("wyzeapi: set fan mode: %w", err)
	}
	t.mu.Lock()
	dev = t.dev
	dev.FanMode = wyzeMode
	t.outOfSync = true
	t.dev = dev
	t.mu.Unlock()
	t.syncAttrs(dev)
	writeStateIfAdded(t)
	return nil
}

func (t *wyzeThermostat) SetPresetMode(ctx context.Context, mode string) error {
	var wyzePreset wyze.ThermostatPreset
	switch mode {
	case climatePresetHome:
		wyzePreset = wyze.ThermostatPresetHome
	case climatePresetAway:
		wyzePreset = wyze.ThermostatPresetAway
	case climatePresetSlp:
		wyzePreset = wyze.ThermostatPresetSleep
	default:
		return fmt.Errorf("wyzeapi: unsupported preset mode %q", mode)
	}
	t.mu.Lock()
	dev := t.dev
	t.mu.Unlock()

	if err := t.hub.client.SetThermostatPreset(ctx, dev.Device, wyzePreset); err != nil {
		return fmt.Errorf("wyzeapi: set preset mode: %w", err)
	}
	t.mu.Lock()
	dev = t.dev
	dev.Preset = wyzePreset
	t.outOfSync = true
	t.dev = dev
	t.mu.Unlock()
	t.syncAttrs(dev)
	writeStateIfAdded(t)
	return nil
}
