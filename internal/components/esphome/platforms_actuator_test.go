package esphome

import (
	"context"
	"math"
	"testing"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

func TestActuatorPlatformsLightCoverFanValveLock(t *testing.T) {
	env := newPlatformTestEnv(t, "")
	mac := "AA:BB:CC:DD:EE:10"

	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:         "actuator-node",
		FriendlyName: "Actuator Node",
		MacAddress:   mac,
	})
	fn.entities = []proto.Message{
		&pb.ListEntitiesLightResponse{
			ObjectId: "ceiling_rgbww",
			Key:      1,
			Name:     "Ceiling Light",
			SupportedColorModes: []pb.ColorMode{
				pb.ColorMode_COLOR_MODE_RGB_COLD_WARM_WHITE,
				pb.ColorMode_COLOR_MODE_COLOR_TEMPERATURE,
			},
			MinMireds: 153,
			MaxMireds: 500,
			Effects:   []string{"None", "Rainbow"},
		},
		&pb.ListEntitiesCoverResponse{
			ObjectId:         "blinds",
			Key:              2,
			Name:             "Blinds",
			DeviceClass:      "blind",
			SupportsPosition: true,
			SupportsTilt:     true,
			SupportsStop:     true,
		},
		&pb.ListEntitiesFanResponse{
			ObjectId:             "exhaust",
			Key:                  3,
			Name:                 "Exhaust Fan",
			SupportsSpeed:        true,
			SupportsOscillation:  true,
			SupportsDirection:    true,
			SupportedSpeedCount:  4,
			SupportedPresetModes: []string{"Auto", "Sleep"},
		},
		&pb.ListEntitiesValveResponse{
			ObjectId:         "irrigation",
			Key:              4,
			Name:             "Irrigation Valve",
			DeviceClass:      "water",
			SupportsPosition: true,
			SupportsStop:     true,
		},
		&pb.ListEntitiesLockResponse{
			ObjectId:     "front_door",
			Key:          5,
			Name:         "Front Door",
			SupportsOpen: true,
			RequiresCode: true,
			CodeFormat:   `^\d{4}$`,
		},
	}
	fn.initialStates = []proto.Message{
		&pb.LightStateResponse{
			Key:             1,
			State:           true,
			ColorMode:       pb.ColorMode_COLOR_MODE_RGB_COLD_WARM_WHITE,
			Brightness:      0.5,
			ColorBrightness: 1.0,
			Red:             1.0,
			Green:           0.0,
			Blue:            0.0,
			ColdWhite:       0.2,
			WarmWhite:       0.8,
			Effect:          "Rainbow",
		},
		&pb.CoverStateResponse{
			Key:              2,
			Position:         0.6,
			Tilt:             0.25,
			CurrentOperation: pb.CoverOperation_COVER_OPERATION_IS_OPENING,
		},
		&pb.FanStateResponse{
			Key:         3,
			State:       true,
			SpeedLevel:  2,
			Oscillating: true,
			Direction:   pb.FanDirection_FAN_DIRECTION_REVERSE,
			PresetMode:  "Auto",
		},
		&pb.ValveStateResponse{
			Key:              4,
			Position:         0.5,
			CurrentOperation: pb.ValveOperation_VALVE_OPERATION_IS_CLOSING,
		},
		&pb.LockStateResponse{
			Key:   5,
			State: pb.LockState_LOCK_STATE_LOCKED,
		},
	}

	host, port := fn.hostPort()
	entry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Version:  1,
		Title:    "Actuator Node",
		UniqueID: new(FormatMAC(mac)),
		Data:     pyval.DictOf(ConfHost, host, ConfPort, int64(port), ConfDeviceName, "actuator-node"),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	t.Cleanup(func() { _, _ = env.entries.Unload(context.Background(), entry.EntryID) })

	// Verify light state & commands
	stLight := waitState(t, env.hass, "light.actuator_node_ceiling_light", "on")
	if eff, _ := stLight.Attributes.GetStr("effect"); eff != "Rainbow" {
		t.Fatalf("light effect = %v, want Rainbow", eff)
	}
	if _, err := env.hass.Services.Call(context.Background(), "light", "turn_on",
		pyval.DictOf("entity_id", "light.actuator_node_ceiling_light", "brightness", int64(255), "rgbww_color", pyval.NewList(int64(255), int64(128), int64(0), int64(255), int64(0)), "transition", 1.5, "flash", "short"),
		core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("light.turn_on: %v", err)
	}
	lCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.LightCommandRequest); return ok }).(*pb.LightCommandRequest)
	if !lCmd.HasState || !lCmd.State || !lCmd.HasBrightness || lCmd.Brightness != 1.0 || !lCmd.HasRgb || !lCmd.HasColdWhite || lCmd.TransitionLength != 1500 || lCmd.FlashLength != 2000 {
		t.Fatalf("unexpected LightCommandRequest: %+v", lCmd)
	}

	// Verify cover state & commands
	stCov := waitState(t, env.hass, "cover.actuator_node_blinds", "opening")
	if pos, _ := stCov.Attributes.GetStr("current_position"); pos != int64(60) {
		t.Fatalf("cover current_position = %v, want 60", pos)
	}
	if tilt, _ := stCov.Attributes.GetStr("current_tilt_position"); tilt != int64(25) {
		t.Fatalf("cover current_tilt_position = %v, want 25", tilt)
	}
	for _, tc := range []struct {
		svc  string
		data *pyval.Dict
		chk  func(*pb.CoverCommandRequest) bool
	}{
		{"set_cover_position", pyval.DictOf("entity_id", "cover.actuator_node_blinds", "position", int64(50)), func(c *pb.CoverCommandRequest) bool { return c.HasPosition && c.Position == 0.5 }},
		{"set_cover_tilt_position", pyval.DictOf("entity_id", "cover.actuator_node_blinds", "tilt_position", int64(80)), func(c *pb.CoverCommandRequest) bool { return c.HasTilt && math.Abs(float64(c.Tilt)-0.8) < 0.01 }},
		{"stop_cover", pyval.DictOf("entity_id", "cover.actuator_node_blinds"), func(c *pb.CoverCommandRequest) bool { return c.Stop }},
	} {
		if _, err := env.hass.Services.Call(context.Background(), "cover", tc.svc, tc.data, core.CallOptions{Blocking: true}); err != nil {
			t.Fatalf("cover.%s: %v", tc.svc, err)
		}
		cmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.CoverCommandRequest); return ok }).(*pb.CoverCommandRequest)
		if !tc.chk(cmd) {
			t.Fatalf("cover.%s produced unexpected command: %+v", tc.svc, cmd)
		}
	}

	// Verify fan state & commands
	stFan := waitState(t, env.hass, "fan.actuator_node_exhaust_fan", "on")
	if pct, _ := stFan.Attributes.GetStr("percentage"); pct != int64(50) {
		t.Fatalf("fan percentage = %v, want 50", pct)
	}
	if dir, _ := stFan.Attributes.GetStr("direction"); dir != "reverse" {
		t.Fatalf("fan direction = %v, want reverse", dir)
	}
	if _, err := env.hass.Services.Call(context.Background(), "fan", "set_percentage",
		pyval.DictOf("entity_id", "fan.actuator_node_exhaust_fan", "percentage", int64(75)), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("fan.set_percentage: %v", err)
	}
	fCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.FanCommandRequest); return ok }).(*pb.FanCommandRequest)
	if !fCmd.HasSpeedLevel || fCmd.SpeedLevel != 3 {
		t.Fatalf("unexpected FanCommandRequest: %+v", fCmd)
	}

	// Verify valve state & commands
	stValve := waitState(t, env.hass, "valve.actuator_node_irrigation_valve", "closing")
	if pos, _ := stValve.Attributes.GetStr("current_position"); pos != int64(50) {
		t.Fatalf("valve current_position = %v, want 50", pos)
	}
	if _, err := env.hass.Services.Call(context.Background(), "valve", "set_valve_position",
		pyval.DictOf("entity_id", "valve.actuator_node_irrigation_valve", "position", int64(20)), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("valve.set_valve_position: %v", err)
	}
	vCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.ValveCommandRequest); return ok }).(*pb.ValveCommandRequest)
	if !vCmd.HasPosition || math.Abs(float64(vCmd.Position)-0.2) > 0.01 {
		t.Fatalf("unexpected ValveCommandRequest: %+v", vCmd)
	}

	// Verify lock state & commands (with code + open)
	waitState(t, env.hass, "lock.actuator_node_front_door", "locked")
	if _, err := env.hass.Services.Call(context.Background(), "lock", "unlock",
		pyval.DictOf("entity_id", "lock.actuator_node_front_door", "code", "1234"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("lock.unlock: %v", err)
	}
	lkCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.LockCommandRequest); return ok }).(*pb.LockCommandRequest)
	if lkCmd.Command != pb.LockCommand_LOCK_UNLOCK || !lkCmd.HasCode || lkCmd.Code != "1234" {
		t.Fatalf("unexpected LockCommandRequest: %+v", lkCmd)
	}
	if _, err := env.hass.Services.Call(context.Background(), "lock", "open",
		pyval.DictOf("entity_id", "lock.actuator_node_front_door", "code", "1234"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("lock.open: %v", err)
	}
	openCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.LockCommandRequest); return ok }).(*pb.LockCommandRequest)
	if openCmd.Command != pb.LockCommand_LOCK_OPEN {
		t.Fatalf("unexpected LockCommandRequest open: %+v", openCmd)
	}
}

func TestClimateAndWaterHeaterPlatforms(t *testing.T) {
	env := newPlatformTestEnv(t, "")
	mac := "AA:BB:CC:DD:EE:11"

	fn := newFakeNode(t, &pb.DeviceInfoResponse{
		Name:         "hvac-node",
		FriendlyName: "HVAC Node",
		MacAddress:   mac,
	})
	fn.apiVersionMinor = 13
	fn.entities = []proto.Message{
		&pb.ListEntitiesClimateResponse{
			ObjectId: "thermostat",
			Key:      1,
			Name:     "Thermostat",
			FeatureFlags: climateFeatCurrentTemp | climateFeatTwoPointTemp |
				climateFeatCurrentHumidity | climateFeatTargetHumidity | climateFeatAction,
			SupportedModes: []pb.ClimateMode{
				pb.ClimateMode_CLIMATE_MODE_OFF,
				pb.ClimateMode_CLIMATE_MODE_HEAT,
				pb.ClimateMode_CLIMATE_MODE_COOL,
				pb.ClimateMode_CLIMATE_MODE_HEAT_COOL,
			},
			SupportedFanModes:           []pb.ClimateFanMode{pb.ClimateFanMode_CLIMATE_FAN_AUTO},
			SupportedCustomFanModes:     []string{"turbo"},
			SupportedPresets:            []pb.ClimatePreset{pb.ClimatePreset_CLIMATE_PRESET_HOME, pb.ClimatePreset_CLIMATE_PRESET_ECO},
			SupportedCustomPresets:      []string{"party"},
			SupportedSwingModes:         []pb.ClimateSwingMode{pb.ClimateSwingMode_CLIMATE_SWING_OFF, pb.ClimateSwingMode_CLIMATE_SWING_VERTICAL},
			VisualMinTemperature:        10,
			VisualMaxTemperature:        32,
			VisualTargetTemperatureStep: 0.5,
			VisualMinHumidity:           20,
			VisualMaxHumidity:           80,
			TemperatureUnit:             pb.TemperatureUnit_TEMPERATURE_UNIT_CELSIUS,
		},
		&pb.ListEntitiesWaterHeaterResponse{
			ObjectId:              "boiler",
			Key:                   2,
			Name:                  "Boiler",
			MinTemperature:        35,
			MaxTemperature:        70,
			TargetTemperatureStep: 1,
			SupportedModes:        []pb.WaterHeaterMode{pb.WaterHeaterMode_WATER_HEATER_MODE_OFF, pb.WaterHeaterMode_WATER_HEATER_MODE_ECO, pb.WaterHeaterMode_WATER_HEATER_MODE_HEAT_PUMP},
			SupportedFeatures:     whFeatureSupportsOnOff | whFeatureSupportsAway,
			TemperatureUnit:       pb.TemperatureUnit_TEMPERATURE_UNIT_CELSIUS,
		},
	}
	fn.initialStates = []proto.Message{
		&pb.ClimateStateResponse{
			Key:                   1,
			Mode:                  pb.ClimateMode_CLIMATE_MODE_HEAT,
			Action:                pb.ClimateAction_CLIMATE_ACTION_HEATING,
			CurrentTemperature:    20.5,
			TargetTemperatureLow:  22.0,
			TargetTemperatureHigh: 26.0,
			CurrentHumidity:       45.2,
			TargetHumidity:        50.0,
			CustomFanMode:         "turbo",
			Preset:                pb.ClimatePreset_CLIMATE_PRESET_ECO,
			SwingMode:             pb.ClimateSwingMode_CLIMATE_SWING_VERTICAL,
		},
		&pb.WaterHeaterStateResponse{
			Key:                2,
			CurrentTemperature: 48.0,
			TargetTemperature:  55.0,
			Mode:               pb.WaterHeaterMode_WATER_HEATER_MODE_ECO,
			State:              whStateFlagAway | whStateFlagOn,
		},
	}

	host, port := fn.hostPort()
	entry, err := env.entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Version:  1,
		Title:    "HVAC Node",
		UniqueID: new(FormatMAC(mac)),
		Data:     pyval.DictOf(ConfHost, host, ConfPort, int64(port), ConfDeviceName, "hvac-node"),
	})
	if err != nil {
		t.Fatalf("entries.Add: %v", err)
	}
	t.Cleanup(func() { _, _ = env.entries.Unload(context.Background(), entry.EntryID) })

	// Climate state & attrs
	stCli := waitState(t, env.hass, "climate.hvac_node_thermostat", "heat")
	if act, _ := stCli.Attributes.GetStr("hvac_action"); act != "heating" {
		t.Fatalf("climate hvac_action = %v, want heating", act)
	}
	if temp, _ := stCli.Attributes.GetStr("temperature"); temp != 22.0 {
		t.Fatalf("climate two-point heat mode temperature = %v, want 22.0", temp)
	}
	if fm, _ := stCli.Attributes.GetStr("fan_mode"); fm != "turbo" {
		t.Fatalf("climate custom fan_mode = %v, want turbo", fm)
	}

	if _, err := env.hass.Services.Call(context.Background(), "climate", "set_temperature",
		pyval.DictOf("entity_id", "climate.hvac_node_thermostat", "target_temp_low", 21.0, "target_temp_high", 25.0),
		core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("climate.set_temperature: %v", err)
	}
	cCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.ClimateCommandRequest); return ok }).(*pb.ClimateCommandRequest)
	if !cCmd.HasTargetTemperatureLow || cCmd.TargetTemperatureLow != 21.0 || !cCmd.HasTargetTemperatureHigh || cCmd.TargetTemperatureHigh != 25.0 {
		t.Fatalf("unexpected ClimateCommandRequest: %+v", cCmd)
	}

	if _, err := env.hass.Services.Call(context.Background(), "climate", "set_preset_mode",
		pyval.DictOf("entity_id", "climate.hvac_node_thermostat", "preset_mode", "party"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("climate.set_preset_mode: %v", err)
	}
	cpCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.ClimateCommandRequest); return ok }).(*pb.ClimateCommandRequest)
	if !cpCmd.HasCustomPreset || cpCmd.CustomPreset != "party" {
		t.Fatalf("unexpected custom preset ClimateCommandRequest: %+v", cpCmd)
	}

	// Water heater state & commands
	stWH := waitState(t, env.hass, "water_heater.hvac_node_boiler", "eco")
	if away, _ := stWH.Attributes.GetStr("away_mode"); away != "on" {
		t.Fatalf("water_heater away_mode = %v, want on", away)
	}
	if _, err := env.hass.Services.Call(context.Background(), "water_heater", "set_temperature",
		pyval.DictOf("entity_id", "water_heater.hvac_node_boiler", "temperature", 60.0), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("water_heater.set_temperature: %v", err)
	}
	whCmd := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.WaterHeaterCommandRequest); return ok }).(*pb.WaterHeaterCommandRequest)
	if whCmd.HasFields&uint32(pb.WaterHeaterCommandHasField_WATER_HEATER_COMMAND_HAS_TARGET_TEMPERATURE) == 0 || whCmd.TargetTemperature != 60.0 {
		t.Fatalf("unexpected WaterHeaterCommandRequest: %+v", whCmd)
	}
	if _, err := env.hass.Services.Call(context.Background(), "water_heater", "turn_off",
		pyval.DictOf("entity_id", "water_heater.hvac_node_boiler"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("water_heater.turn_off: %v", err)
	}
	whOff := fn.waitForMsg(t, func(m proto.Message) bool { _, ok := m.(*pb.WaterHeaterCommandRequest); return ok }).(*pb.WaterHeaterCommandRequest)
	if whOff.HasFields&uint32(pb.WaterHeaterCommandHasField_WATER_HEATER_COMMAND_HAS_ON_STATE) == 0 || whOff.State != 0 {
		t.Fatalf("unexpected WaterHeaterCommandRequest turn_off: %+v", whOff)
	}
}
