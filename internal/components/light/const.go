package light

import (
	"time"

	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the light domain.
const Domain = "light"

// ScanInterval is the polling interval of light platforms.
const ScanInterval = 30 * time.Second

// Colour modes (ColorMode).
const (
	// ColorModeUnknown is an ambiguous colour mode.
	ColorModeUnknown = "unknown"
	// ColorModeOnOff must be the only supported mode.
	ColorModeOnOff = "onoff"
	// ColorModeBrightness must be the only supported mode.
	ColorModeBrightness = "brightness"
	ColorModeColorTemp  = "color_temp"
	ColorModeHS         = "hs"
	ColorModeXY         = "xy"
	ColorModeRGB        = "rgb"
	ColorModeRGBW       = "rgbw"
	ColorModeRGBWW      = "rgbww"
	// ColorModeWhite must not be the only supported mode.
	ColorModeWhite = "white"
)

// colorModeNames maps each ColorMode value to its member name.
var colorModeNames = map[string]string{
	ColorModeUnknown:    "UNKNOWN",
	ColorModeOnOff:      "ONOFF",
	ColorModeBrightness: "BRIGHTNESS",
	ColorModeColorTemp:  "COLOR_TEMP",
	ColorModeHS:         "HS",
	ColorModeXY:         "XY",
	ColorModeRGB:        "RGB",
	ColorModeRGBW:       "RGBW",
	ColorModeRGBWW:      "RGBWW",
	ColorModeWhite:      "WHITE",
}

// ValidColorModes are the colour modes a light may support
// (VALID_COLOR_MODES).
var ValidColorModes = []string{
	ColorModeOnOff, ColorModeBrightness, ColorModeColorTemp, ColorModeHS, ColorModeXY,
	ColorModeRGB, ColorModeRGBW, ColorModeRGBWW, ColorModeWhite,
}

// ColorModesBrightness are the modes with brightness (COLOR_MODES_BRIGHTNESS).
var ColorModesBrightness = []string{
	ColorModeBrightness, ColorModeColorTemp, ColorModeHS, ColorModeXY,
	ColorModeRGB, ColorModeRGBW, ColorModeRGBWW, ColorModeWhite,
}

// ColorModesColor are the modes with colour (COLOR_MODES_COLOR).
var ColorModesColor = []string{ColorModeHS, ColorModeRGB, ColorModeRGBW, ColorModeRGBWW, ColorModeXY}

// Default colour temperature range (the Philips Hue values HA assumes).
const (
	DefaultMinKelvin = 2000 // 500 mireds
	DefaultMaxKelvin = 6535 // 153 mireds
)

// Supported features (LightEntityFeature).
const (
	FeatureEffect     = 4
	FeatureFlash      = 8
	FeatureTransition = 32
)

// Attribute and service argument names (ATTR_*, LightServiceArgument).
const (
	AttrColorMode           = "color_mode"
	AttrSupportedColorModes = "supported_color_modes"
	AttrTransition          = "transition"
	AttrRGBColor            = "rgb_color"
	AttrRGBWColor           = "rgbw_color"
	AttrRGBWWColor          = "rgbww_color"
	AttrXYColor             = "xy_color"
	AttrHSColor             = "hs_color"
	AttrColorTempKelvin     = "color_temp_kelvin"
	AttrMinColorTempKelvin  = "min_color_temp_kelvin"
	AttrMaxColorTempKelvin  = "max_color_temp_kelvin"
	AttrColorName           = "color_name"
	AttrWhite               = "white"
	AttrBrightness          = "brightness"
	AttrBrightnessPct       = "brightness_pct"
	AttrBrightnessStep      = "brightness_step"
	AttrBrightnessStepPct   = "brightness_step_pct"
	AttrProfile             = "profile"
	AttrFlash               = "flash"
	AttrEffectList          = "effect_list"
	AttrEffect              = "effect"
)

// Flash lengths and well-known effects.
const (
	FlashShort      = "short"
	FlashLong       = "long"
	EffectColorloop = "colorloop"
	EffectOff       = "off"
	EffectRandom    = "random"
	EffectWhite     = "white"
)

// ColorGroup is the exclusion group of the colour arguments.
const ColorGroup = "Color descriptors"

// ProfilesFile is the light profiles file name in the config directory.
const ProfilesFile = "light_profiles.csv"

// Service argument validators (VALID_*).
var (
	ValidTransition        = schema.All(schema.CoerceFloat, schema.Clamp(int64(0), int64(6553)))
	ValidBrightness        = schema.All(schema.CoerceInt, schema.Clamp(int64(0), int64(255)))
	ValidBrightnessPct     = schema.All(schema.CoerceFloat, schema.Percentage)
	ValidBrightnessStep    = schema.All(schema.CoerceInt, schema.Clamp(int64(-255), int64(255)))
	ValidBrightnessStepPct = schema.All(schema.CoerceFloat, schema.Clamp(int64(-100), int64(100)))
	ValidFlash             = schema.InStr(FlashShort, FlashLong)
)

func byteTuple(n int) schema.Validator {
	vs := make([]schema.Validator, n)
	for i := range vs {
		vs[i] = schema.Byte
	}
	return schema.All(schema.CoerceTuple, schema.ExactSequence(vs...))
}

// TurnOnFields is LIGHT_TURN_ON_SCHEMA.
func TurnOnFields() []schema.Field {
	F := schema.F
	ex := schema.Exclusive
	return []schema.Field{
		F(ex(AttrProfile, ColorGroup), schema.String),
		F(schema.Optional(AttrTransition), ValidTransition),
		F(ex(AttrBrightness, AttrBrightness), ValidBrightness),
		F(ex(AttrBrightnessPct, AttrBrightness), ValidBrightnessPct),
		F(ex(AttrBrightnessStep, AttrBrightness), ValidBrightnessStep),
		F(ex(AttrBrightnessStepPct, AttrBrightness), ValidBrightnessStepPct),
		F(ex(AttrColorName, ColorGroup), schema.String),
		F(ex(AttrColorTempKelvin, ColorGroup), schema.PositiveInt),
		F(ex(AttrHSColor, ColorGroup), schema.All(schema.CoerceTuple, schema.ExactSequence(
			schema.All(schema.CoerceFloat, schema.Range(schema.RangeOpts{Min: int64(0), Max: int64(360)})),
			schema.All(schema.CoerceFloat, schema.Percentage),
		))),
		F(ex(AttrRGBColor, ColorGroup), byteTuple(3)),
		F(ex(AttrRGBWColor, ColorGroup), byteTuple(4)),
		F(ex(AttrRGBWWColor, ColorGroup), byteTuple(5)),
		F(ex(AttrXYColor, ColorGroup), schema.All(schema.CoerceTuple, schema.ExactSequence(schema.SmallFloat, schema.SmallFloat))),
		F(ex(AttrWhite, ColorGroup), schema.Any(schema.Literal(true), ValidBrightness)),
		F(schema.Optional(AttrFlash), ValidFlash),
		F(schema.Optional(AttrEffect), schema.String),
	}
}

// TurnOffFields is LIGHT_TURN_OFF_SCHEMA.
func TurnOffFields() []schema.Field {
	return []schema.Field{
		schema.F(schema.Optional(AttrTransition), ValidTransition),
		schema.F(schema.Optional(AttrFlash), ValidFlash),
	}
}
