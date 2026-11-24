package zwavejs

import "github.com/gonzalop/hago/internal/components/zwavejs/client"

// legacyDiscoverySchemas mirrors Home Assistant's zwave_js DISCOVERY_SCHEMAS.
var legacyDiscoverySchemas = []DiscoverySchema{
	{
		Platform:       "fan",
		Hint:           "has_fan_value_mapping",
		ManufacturerID: []int{0x0039},
		ProductID:      []int{0x3131},
		ProductType:    []int{0x4944},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
				Property:     []client.ValueKey{sk("targetValue")},
				Type:         []string{"number"},
			},
		},
		DataTemplate: FixedFanValueMappingDataTemplate{FanValueMapping: FanValueMapping{Speeds: [][2]int{{1, 32}, {33, 66}, {67, 99}}}},
	},
	{
		Platform:       "fan",
		Hint:           "has_fan_value_mapping",
		ManufacturerID: []int{0x0063},
		ProductID:      []int{0x3034},
		ProductType:    []int{0x4944},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		DataTemplate: FixedFanValueMappingDataTemplate{FanValueMapping: FanValueMapping{Speeds: [][2]int{{1, 33}, {34, 67}, {68, 99}}}},
	},
	{
		Platform:       "fan",
		Hint:           "has_fan_value_mapping",
		ManufacturerID: []int{0x0063},
		ProductID:      []int{0x3131, 0x3138},
		ProductType:    []int{0x4944},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		DataTemplate: FixedFanValueMappingDataTemplate{FanValueMapping: FanValueMapping{Speeds: [][2]int{{1, 32}, {33, 66}, {67, 99}}}},
	},
	{
		Platform:       "fan",
		Hint:           "has_fan_value_mapping",
		ManufacturerID: []int{0x0063},
		ProductID:      []int{0x3337},
		ProductType:    []int{0x4944},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		DataTemplate: FixedFanValueMappingDataTemplate{FanValueMapping: FanValueMapping{Speeds: [][2]int{{1, 33}, {34, 66}, {67, 99}}}},
	},
	{
		Platform:       "fan",
		Hint:           "has_fan_value_mapping",
		ManufacturerID: []int{0x0063},
		ProductID:      []int{0x3533},
		ProductType:    []int{0x4944},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		DataTemplate: FixedFanValueMappingDataTemplate{FanValueMapping: FanValueMapping{Speeds: [][2]int{{1, 25}, {26, 50}, {51, 75}, {76, 99}}}},
	},
	{
		Platform:       "fan",
		Hint:           "has_fan_value_mapping",
		ManufacturerID: []int{0x001D},
		ProductID:      []int{0x0002},
		ProductType:    []int{0x0038},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		DataTemplate: FixedFanValueMappingDataTemplate{FanValueMapping: FanValueMapping{Speeds: [][2]int{{1, 25}, {26, 50}, {51, 75}, {76, 99}}}},
	},
	{
		Platform:       "fan",
		Hint:           "has_fan_value_mapping",
		ManufacturerID: []int{0x001D},
		ProductID:      []int{0x0209, 0x0334},
		ProductType:    []int{0x1001},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		DataTemplate: FixedFanValueMappingDataTemplate{FanValueMapping: FanValueMapping{Speeds: [][2]int{{1, 32}, {33, 66}, {67, 99}}}},
	},
	{
		Platform:       "fan",
		Hint:           "has_fan_value_mapping",
		ManufacturerID: []int{0x031E},
		ProductID:      []int{0x0001},
		ProductType:    []int{0x000E},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Endpoint:     []int{2},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		DataTemplate: FixedFanValueMappingDataTemplate{FanValueMapping: FanValueMapping{Presets: map[int]string{1: "breeze"}, Speeds: [][2]int{{2, 33}, {34, 66}, {67, 99}}}},
	},
	{
		Platform:       "fan",
		Hint:           "has_fan_value_mapping",
		ManufacturerID: []int{0x000C},
		ProductID:      []int{0x0001},
		ProductType:    []int{0x0203},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		DataTemplate: ConfigurableFanValueMappingDataTemplate{
			ConfigurationOption: ValueIDSpec{CommandClass: client.CCConfiguration, Property: ik(5), Endpoint: new(0)},
			ConfigurationValueToFanValueMapping: map[int]FanValueMapping{
				0: FanValueMapping{Speeds: [][2]int{{1, 33}, {34, 66}, {67, 99}}},
				1: FanValueMapping{Speeds: [][2]int{{1, 24}, {25, 49}, {50, 74}, {75, 99}}},
			},
		},
	},
	{
		Platform:       "cover",
		Hint:           "shutter",
		ManufacturerID: []int{0x010F},
		ProductType:    []int{0x0301, 0x0302},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCConfiguration},
				Endpoint:     []int{0},
				Property:     []client.ValueKey{ik(10)},
				Value:        []any{0, 1},
			},
		},
	},
	{
		Platform:       "cover",
		Hint:           "gate",
		ManufacturerID: []int{0x010F},
		ProductType:    []int{0x0301, 0x0302},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCConfiguration},
				Endpoint:     []int{0},
				Property:     []client.ValueKey{ik(10)},
				Value:        []any{3, 4},
			},
		},
	},
	{
		Platform:       "cover",
		Hint:           "blind_tilt",
		ManufacturerID: []int{0x010F},
		ProductID:      []int{0x1000, 0x1001},
		ProductType:    []int{0x0301, 0x0302},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCManufacturerProprietary},
				Property:     []client.ValueKey{sk("fibaro")},
				PropertyKey:  []client.ValueKey{sk("venetianBlindsTilt")},
			},
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCConfiguration},
				Endpoint:     []int{0},
				Property:     []client.ValueKey{ik(10)},
				Value:        []any{2},
			},
		},
		DataTemplate: CoverTiltDataTemplate{
			CurrentTiltValue: ValueIDSpec{CommandClass: client.CCManufacturerProprietary, Property: sk("fibaro"), Endpoint: new(0), PropertyKey: new(sk("venetianBlindsTilt"))},
			TargetTiltValue:  ValueIDSpec{CommandClass: client.CCManufacturerProprietary, Property: sk("fibaro"), Endpoint: new(0), PropertyKey: new(sk("venetianBlindsTilt"))},
		},
	},
	{
		Platform:       "cover",
		Hint:           "blind",
		ManufacturerID: []int{0x010F},
		ProductType:    []int{0x0301, 0x0302},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCConfiguration},
				Endpoint:     []int{0},
				Property:     []client.ValueKey{ik(10)},
				Value:        []any{2},
			},
		},
	},
	{
		Platform:       "cover",
		Hint:           "blind_tilt",
		ManufacturerID: []int{0x010F},
		ProductType:    []int{0x0303},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Endpoint:     []int{1},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCConfiguration},
				Endpoint:     []int{0},
				Property:     []client.ValueKey{ik(151)},
				Value:        []any{2},
			},
		},
		DataTemplate: CoverTiltDataTemplate{
			CurrentTiltValue: ValueIDSpec{CommandClass: client.CCSwitchMultilevel, Property: sk("currentValue"), Endpoint: new(2)},
			TargetTiltValue:  ValueIDSpec{CommandClass: client.CCSwitchMultilevel, Property: sk("targetValue"), Endpoint: new(2)},
		},
	},
	{
		Platform:            "cover",
		Hint:                "shutter",
		DiscoverySuppressed: true,
		ManufacturerID:      []int{0x010F},
		ProductType:         []int{0x0303},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Endpoint:     []int{2},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:       "cover",
		Hint:           "shutter",
		ManufacturerID: []int{0x010F},
		ProductType:    []int{0x0303},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCConfiguration},
				Endpoint:     []int{0},
				Property:     []client.ValueKey{ik(151)},
				Value:        []any{1, 5, 6},
			},
		},
	},
	{
		Platform:       "cover",
		Hint:           "gate",
		ManufacturerID: []int{0x010F},
		ProductType:    []int{0x0303},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCConfiguration},
				Endpoint:     []int{0},
				Property:     []client.ValueKey{ik(151)},
				Value:        []any{3, 4},
			},
		},
	},
	{
		Platform:       "cover",
		Hint:           "gate",
		ManufacturerID: []int{0x0441},
		ProductID:      []int{0x1000},
		ProductType:    []int{0x2400},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
				Property:     []client.ValueKey{sk("targetValue")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform:       "cover",
		Hint:           "blind_tilt",
		ManufacturerID: []int{0x0460},
		ProductID:      []int{0x0082, 0x0083, 0x0085},
		ProductType:    []int{0x0003},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Endpoint:     []int{1},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCConfiguration},
				Endpoint:     []int{0},
				Property:     []client.ValueKey{ik(71)},
				Value:        []any{1},
			},
		},
		DataTemplate: CoverTiltDataTemplate{
			CurrentTiltValue: ValueIDSpec{CommandClass: client.CCSwitchMultilevel, Property: sk("currentValue"), Endpoint: new(2)},
			TargetTiltValue:  ValueIDSpec{CommandClass: client.CCSwitchMultilevel, Property: sk("targetValue"), Endpoint: new(2)},
		},
	},
	{
		Platform:            "cover",
		Hint:                "shutter",
		DiscoverySuppressed: true,
		ManufacturerID:      []int{0x0460},
		ProductID:           []int{0x0082, 0x0083, 0x0085},
		ProductType:         []int{0x0003},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Endpoint:     []int{2},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:       "cover",
		Hint:           "shutter",
		ManufacturerID: []int{0x0460},
		ProductID:      []int{0x0082, 0x0083, 0x0085},
		ProductType:    []int{0x0003},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:       "cover",
		Hint:           "shutter",
		ManufacturerID: []int{0x0371},
		ProductID:      []int{0x008D},
		ProductType:    []int{0x0003, 0x0103, 0x0203},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:       "cover",
		Hint:           "shutter",
		ManufacturerID: []int{0x0159},
		ProductID:      []int{0x0052, 0x0053},
		ProductType:    []int{0x0003},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:       "cover",
		Hint:           "blind",
		ManufacturerID: []int{0x026E},
		ProductID:      []int{0x5A31},
		ProductType:    []int{0x4353},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:       "cover",
		Hint:           "blind",
		ManufacturerID: []int{0x0287},
		ProductID:      []int{0x000D},
		ProductType:    []int{0x0003},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:       "cover",
		Hint:           "shutter",
		ManufacturerID: []int{0x007A},
		ProductID:      []int{0x0001},
		ProductType:    []int{0x8003},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Endpoint:     []int{0, 1},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		AssumedState: true,
	},
	{
		Platform:                     "cover",
		Hint:                         "shutter",
		EntityRegistryEnabledDefault: new(false),
		ManufacturerID:               []int{0x007A},
		ProductID:                    []int{0x0001},
		ProductType:                  []int{0x8003},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Endpoint:     []int{2},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		AssumedState: true,
	},
	{
		Platform:                     "select",
		EntityRegistryEnabledDefault: new(false),
		ManufacturerID:               []int{0x007A},
		ProductID:                    []int{0x0001},
		ProductType:                  []int{0x8003},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCProtection},
			Endpoint:     []int{2},
			Property:     []client.ValueKey{sk("local"), sk("rf")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:       "cover",
		Hint:           "shade",
		ManufacturerID: []int{0x045A},
		ProductID:      []int{0x0507},
		ProductType:    []int{0x0904},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:       "cover",
		Hint:           "shutter",
		ManufacturerID: []int{0x0267},
		ProductID:      []int{0x0000},
		ProductType:    []int{0x0102},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:       "switch",
		ManufacturerID: []int{0x0109},
		ProductID:      []int{0x1711, 0x1717},
		ProductType:    []int{0x2017},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchBinary},
			Property:     []client.ValueKey{sk("currentValue")},
		},
		AssumedState: true,
	},
	{
		Platform:       "climate",
		Hint:           "dynamic_current_temp",
		ManufacturerID: []int{0x019B},
		ProductID:      []int{0x3001, 0x3006},
		ProductType:    []int{0x0030},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCThermostatMode},
			Property:     []client.ValueKey{sk("mode")},
			Type:         []string{"number"},
		},
		DataTemplate: DynamicCurrentTempClimateDataTemplate{
			DependentValue: ValueIDSpec{CommandClass: client.CCConfiguration, Property: ik(2), Endpoint: new(0)},
			LookupTable: map[string]ValueIDSpec{
				"External":                  ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(3)},
				"External with floor limit": ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(3)},
				"Floor":                     ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(4)},
				"Internal":                  ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(2)},
				"Internal with floor limit": ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(2)},
				"Power regulator":           ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(2)},
			},
		},
	},
	{
		Platform:       "climate",
		Hint:           "dynamic_current_temp",
		ManufacturerID: []int{0x019B},
		ProductID:      []int{0x0203},
		ProductType:    []int{0x0003},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCThermostatMode},
			Property:     []client.ValueKey{sk("mode")},
			Type:         []string{"number"},
		},
		DataTemplate: DynamicCurrentTempClimateDataTemplate{
			DependentValue: ValueIDSpec{CommandClass: client.CCConfiguration, Property: ik(2), Endpoint: new(0)},
			LookupTable: map[string]ValueIDSpec{
				"A":   ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(2)},
				"A2":  ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(3)},
				"A2F": ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(3)},
				"AF":  ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(2)},
				"F":   ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(4)},
			},
		},
	},
	{
		Platform:             "climate",
		Hint:                 "dynamic_current_temp",
		ManufacturerID:       []int{0x019B},
		ProductID:            []int{0x0202},
		ProductType:          []int{0x0003},
		FirmwareVersionRange: &FirmwareVersionRange{Min: "3.0"},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCThermostatMode},
			Property:     []client.ValueKey{sk("mode")},
			Type:         []string{"number"},
		},
		DataTemplate: DynamicCurrentTempClimateDataTemplate{
			DependentValue: ValueIDSpec{CommandClass: client.CCConfiguration, Property: ik(2), Endpoint: new(0)},
			LookupTable: map[string]ValueIDSpec{
				"A2":  ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(2)},
				"A2F": ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(2)},
				"F":   ValueIDSpec{CommandClass: client.CCSensorMultilevel, Property: sk("Air temperature"), Endpoint: new(3)},
			},
		},
	},
	{
		Platform:       "select",
		Hint:           "multilevel_switch",
		ManufacturerID: []int{0x0084},
		ProductID:      []int{0x0107, 0x0108, 0x0109, 0x010B, 0x0205},
		ProductType:    []int{0x0311, 0x0313, 0x0331, 0x0341, 0x0343},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		DataTemplate: StaticDataTemplate{Data: map[int]string{0: "Off", 33: "Strobe ONLY", 66: "Siren ONLY", 99: "Siren & Strobe FULL Alarm"}},
	},
	{
		Platform:       "light",
		Hint:           "zwa2_led_color",
		EntityCategory: "config",
		ManufacturerID: []int{0x0466},
		ProductID:      []int{0x0001},
		ProductType:    []int{0x0001},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCColorSwitch},
			Property:     []client.ValueKey{sk("currentColor")},
			PropertyKey:  []client.ValueKey{nilKey()},
		},
		AbsentValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSwitchBinary},
				Property:     []client.ValueKey{sk("currentValue")},
			},
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
				Property:     []client.ValueKey{sk("currentValue")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform:       "light",
		Hint:           "zwa2_led_onoff",
		EntityCategory: "config",
		ManufacturerID: []int{0x0466},
		ProductID:      []int{0x0001},
		ProductType:    []int{0x0001},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchBinary},
			Property:     []client.ValueKey{sk("currentValue")},
		},
		AbsentValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCColorSwitch},
				Property:     []client.ValueKey{sk("currentColor")},
				PropertyKey:  []client.ValueKey{nilKey()},
			},
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
				Property:     []client.ValueKey{sk("currentValue")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform: "lock",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCDoorLock},
			Property:     []client.ValueKey{sk("currentMode")},
			Type:         []string{"number"},
		},
		AllowMulti: true,
	},
	{
		Platform: "select",
		Hint:     "door_lock",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCDoorLock},
			Property:     []client.ValueKey{sk("currentMode")},
			Type:         []string{"number"},
		},
	},
	{
		Platform: "lock",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCLock},
			Property:     []client.ValueKey{sk("locked")},
			Type:         []string{"boolean"},
		},
		AbsentValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCDoorLock},
				Property:     []client.ValueKey{sk("currentMode")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform: "binary_sensor",
		Hint:     "property",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCDoorLock, client.CCLock},
			Property:     []client.ValueKey{sk("doorStatus")},
			Type:         []string{"any"},
		},
	},
	{
		Platform:                     "fan",
		Hint:                         "thermostat_fan",
		EntityRegistryEnabledDefault: new(false),
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCThermostatFanMode},
			Property:     []client.ValueKey{sk("mode")},
			Type:         []string{"number"},
		},
	},
	{
		Platform: "humidifier",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCHumidityControlMode},
			Property:     []client.ValueKey{sk("mode")},
			Type:         []string{"number"},
		},
	},
	{
		Platform: "climate",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCThermostatMode},
			Property:     []client.ValueKey{sk("mode")},
			Type:         []string{"number"},
		},
	},
	{
		Platform: "climate",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCThermostatSetpoint},
			Property:     []client.ValueKey{sk("setpoint")},
			Type:         []string{"number"},
		},
		AbsentValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCThermostatMode},
				Property:     []client.ValueKey{sk("mode")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform:           "binary_sensor",
		Hint:               "boolean",
		DeviceClassGeneric: []string{"Binary Sensor"},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSensorBinary},
			Type:         []string{"boolean"},
		},
	},
	{
		Platform:                     "binary_sensor",
		Hint:                         "boolean",
		EntityRegistryEnabledDefault: new(false),
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSensorBinary},
			Type:         []string{"boolean"},
		},
	},
	{
		Platform: "binary_sensor",
		Hint:     "boolean",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCBattery, client.CCSensorAlarm},
			Type:         []string{"boolean"},
		},
	},
	{
		Platform:                     "binary_sensor",
		Hint:                         "boolean",
		EntityRegistryEnabledDefault: new(false),
		EntityCategory:               "diagnostic",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCIndicator},
			Type:         []string{"boolean"},
			Readable:     new(true),
			Writeable:    new(false),
		},
	},
	{
		Platform: "sensor",
		Hint:     "string_sensor",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSensorAlarm},
			Type:         []string{"string"},
		},
	},
	{
		Platform: "sensor",
		Hint:     "numeric_sensor",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSensorMultilevel, client.CCEnergyProduction, client.CCSensorAlarm},
			Type:         []string{"number"},
		},
		DataTemplate: NumericSensorDataTemplate{},
	},
	{
		Platform: "sensor",
		Hint:     "numeric_sensor",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCBattery},
			Property:     []client.ValueKey{sk("maximumCapacity")},
			Type:         []string{"number"},
		},
		DataTemplate: NumericSensorDataTemplate{},
	},
	{
		Platform: "sensor",
		Hint:     "numeric_sensor",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCBattery},
			Property:     []client.ValueKey{sk("temperature")},
			Type:         []string{"number"},
		},
		DataTemplate: NumericSensorDataTemplate{},
	},
	{
		Platform: "sensor",
		Hint:     "list",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCBattery},
			Property:     []client.ValueKey{sk("chargingStatus"), sk("rechargeOrReplace")},
			Type:         []string{"number"},
		},
		DataTemplate: NumericSensorDataTemplate{},
	},
	{
		Platform:                     "sensor",
		Hint:                         "numeric_sensor",
		EntityRegistryEnabledDefault: new(false),
		EntityCategory:               "diagnostic",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCIndicator},
			Type:         []string{"number"},
			Readable:     new(true),
			Writeable:    new(false),
		},
		DataTemplate: NumericSensorDataTemplate{},
	},
	{
		Platform: "sensor",
		Hint:     "meter",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCMeter},
			Property:     []client.ValueKey{sk("value")},
			Type:         []string{"number"},
		},
		DataTemplate: NumericSensorDataTemplate{},
	},
	{
		Platform:                     "number",
		EntityRegistryEnabledDefault: new(false),
		EntityCategory:               "config",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass:   []client.CommandClass{client.CCIndicator},
			NotPropertyKey: []client.ValueKey{ik(3), ik(4), ik(5)},
			Type:           []string{"number"},
			Readable:       new(true),
			Writeable:      new(true),
		},
	},
	{
		Platform:       "button",
		EntityCategory: "config",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCIndicator},
			Type:         []string{"boolean"},
			Readable:     new(false),
			Writeable:    new(true),
		},
	},
	{
		Platform:                     "switch",
		Hint:                         "indicator",
		EntityRegistryEnabledDefault: new(false),
		EntityCategory:               "config",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCIndicator},
			Type:         []string{"boolean"},
			Readable:     new(true),
			Writeable:    new(true),
		},
	},
	{
		Platform: "switch",
		Hint:     "barrier_event_signaling_state",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCBarrierOperator},
			Property:     []client.ValueKey{sk("signalingState")},
			Type:         []string{"number"},
		},
	},
	{
		Platform: "cover",
		Hint:     "window_covering",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCWindowCovering},
			Property:     []client.ValueKey{sk("currentValue")},
			PropertyKey:  []client.ValueKey{ik(0), ik(1), ik(2), ik(3), ik(4), ik(5), ik(6), ik(7), ik(8), ik(9), ik(12), ik(13), ik(14), ik(15), ik(16), ik(17), ik(18), ik(19), ik(20), ik(21)},
		},
	},
	{
		Platform: "cover",
		Hint:     "window_covering",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCWindowCovering},
			Property:     []client.ValueKey{sk("currentValue")},
			PropertyKey:  []client.ValueKey{ik(10), ik(11), ik(22), ik(23)},
		},
		AbsentValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCWindowCovering},
				Property:     []client.ValueKey{sk("currentValue")},
				PropertyKey:  []client.ValueKey{ik(0), ik(1), ik(2), ik(3), ik(4), ik(5), ik(6), ik(7), ik(8), ik(9), ik(12), ik(13), ik(14), ik(15), ik(16), ik(17), ik(18), ik(19), ik(20), ik(21)},
			},
		},
	},
	{
		Platform:            "cover",
		Hint:                "multilevel_switch",
		DeviceClassGeneric:  []string{"Multilevel Switch"},
		DeviceClassSpecific: []string{"Motor Control Class A", "Motor Control Class B", "Motor Control Class C", "Multiposition Motor"},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		AbsentValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCWindowCovering},
				Property:     []client.ValueKey{sk("currentValue")},
				PropertyKey:  []client.ValueKey{ik(0), ik(1), ik(2), ik(3), ik(4), ik(5), ik(6), ik(7), ik(8), ik(9), ik(12), ik(13), ik(14), ik(15), ik(16), ik(17), ik(18), ik(19), ik(20), ik(21)},
			},
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCWindowCovering},
				Property:     []client.ValueKey{sk("currentValue")},
				PropertyKey:  []client.ValueKey{ik(10), ik(11), ik(22), ik(23)},
			},
		},
	},
	{
		Platform: "cover",
		Hint:     "motorized_barrier",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCBarrierOperator},
			Property:     []client.ValueKey{sk("currentState")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCBarrierOperator},
				Property:     []client.ValueKey{sk("targetState")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform:            "fan",
		Hint:                "fan",
		DeviceClassGeneric:  []string{"Multilevel Switch"},
		DeviceClassSpecific: []string{"Fan Switch"},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
				Property:     []client.ValueKey{sk("targetValue")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform:           "number",
		Hint:               "Valve control",
		DeviceClassGeneric: []string{"Thermostat"},
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform: "light",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
	},
	{
		Platform: "switch",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchBinary},
			Property:     []client.ValueKey{sk("currentValue")},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
				Property:     []client.ValueKey{sk("currentValue")},
				Type:         []string{"number"},
			},
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCColorSwitch},
				Property:     []client.ValueKey{sk("currentColor")},
				PropertyKey:  []client.ValueKey{nilKey()},
			},
		},
	},
	{
		Platform: "light",
		Hint:     "color_onoff",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchBinary},
			Property:     []client.ValueKey{sk("currentValue")},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCColorSwitch},
				Property:     []client.ValueKey{sk("currentColor")},
				PropertyKey:  []client.ValueKey{nilKey()},
			},
		},
	},
	{
		Platform: "switch",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSwitchBinary},
			Property:     []client.ValueKey{sk("currentValue")},
		},
		AbsentValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCColorSwitch},
				Property:     []client.ValueKey{sk("currentColor")},
				PropertyKey:  []client.ValueKey{nilKey()},
			},
		},
	},
	{
		Platform: "light",
		Hint:     "color_onoff",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCColorSwitch},
			Property:     []client.ValueKey{sk("currentColor")},
			PropertyKey:  []client.ValueKey{nilKey()},
		},
		AbsentValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSwitchBinary},
				Property:     []client.ValueKey{sk("currentValue")},
			},
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSwitchMultilevel},
				Property:     []client.ValueKey{sk("currentValue")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform: "light",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCBasic},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCBasic},
				Property:     []client.ValueKey{sk("targetValue")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform: "sensor",
		Hint:     "numeric_sensor",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCBasic},
			Property:     []client.ValueKey{sk("currentValue")},
			Type:         []string{"number"},
		},
		AbsentValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCBasic},
				Property:     []client.ValueKey{sk("targetValue")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform: "siren",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSoundSwitch},
			Property:     []client.ValueKey{sk("toneId")},
			Type:         []string{"number"},
		},
	},
	{
		Platform: "select",
		Hint:     "Default tone",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSoundSwitch},
			Property:     []client.ValueKey{sk("defaultToneId")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSoundSwitch},
				Property:     []client.ValueKey{sk("toneId")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform: "number",
		Hint:     "volume",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCSoundSwitch},
			Property:     []client.ValueKey{sk("defaultVolume")},
			Type:         []string{"number"},
		},
		RequiredValues: []ValueDiscoverySchema{
			ValueDiscoverySchema{
				CommandClass: []client.CommandClass{client.CCSoundSwitch},
				Property:     []client.ValueKey{sk("toneId")},
				Type:         []string{"number"},
			},
		},
	},
	{
		Platform: "select",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCProtection},
			Property:     []client.ValueKey{sk("local"), sk("rf")},
			Type:         []string{"number"},
		},
	},
	{
		Platform:                     "button",
		Hint:                         "notification idle",
		EntityRegistryEnabledDefault: new(false),
		PrimaryValue: ValueDiscoverySchema{
			CommandClass:       []client.CommandClass{client.CCNotification},
			Type:               []string{"number"},
			AnyAvailableStates: []StatePair{{Key: 0, Val: "idle"}},
		},
		AllowMulti: true,
	},
	{
		Platform:       "button",
		Hint:           "meter reset",
		EntityCategory: "config",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCMeter},
			Property:     []client.ValueKey{sk("reset")},
			Type:         []string{"boolean"},
		},
	},
	{
		Platform: "binary_sensor",
		Hint:     "notification",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCNotification},
			Type:         []string{"number"},
		},
		AllowMulti: true,
	},
	{
		Platform:                     "sensor",
		Hint:                         "notification_alarm",
		EntityRegistryEnabledDefault: new(false),
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCNotification},
			Property:     []client.ValueKey{sk("alarmLevel"), sk("alarmType")},
			Type:         []string{"number"},
		},
	},
	{
		Platform: "sensor",
		Hint:     "notification",
		PrimaryValue: ValueDiscoverySchema{
			CommandClass: []client.CommandClass{client.CCNotification},
			Type:         []string{"number"},
		},
	},
}
