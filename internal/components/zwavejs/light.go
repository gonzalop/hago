package zwavejs

import (
	"context"
	"fmt"
	"math"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/color"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	colorComponentWarmWhite = 0
	colorComponentColdWhite = 1
	colorComponentRed       = 2
	colorComponentGreen     = 3
	colorComponentBlue      = 4
	colorComponentAmber     = 5
	colorComponentCyan      = 6
	colorComponentPurple    = 7

	lightMinMireds = 153
	lightMaxMireds = 370
)

var multiColorMap = map[int]string{
	colorComponentWarmWhite: "warmWhite",
	colorComponentColdWhite: "coldWhite",
	colorComponentRed:       "red",
	colorComponentGreen:     "green",
	colorComponentBlue:      "blue",
	colorComponentAmber:     "amber",
	colorComponentCyan:      "cyan",
	colorComponentPurple:    "purple",
}

func buildLightEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	switch info.PlatformHint {
	case "zwa2_led_color":
		return []entity.Entity{newZWA2LEDColorLight(rt, info)}
	case "zwa2_led_onoff":
		return []entity.Entity{newZWA2LEDOnOffLight(rt, info)}
	case "color_onoff":
		return []entity.Entity{newZWaveColorOnOffLight(rt, info)}
	default:
		return []entity.Entity{newZWaveLight(rt, info)}
	}
}

func byteToZWaveBrightness(val int) int {
	if val > 0 {
		return max(1, int(math.Round((float64(val)/255.0)*99.0)))
	}
	return 0
}

type zwaveLight struct {
	light.Entity
	zwaveBase

	supportsColor     bool
	supportsRGBW      bool
	supportsColorTemp bool
	supportsDimming   bool

	warmWhite        *client.Value
	coldWhite        *client.Value
	targetBrightness *client.Value
	currentColor     *client.Value
	targetColor      *client.Value

	supportsBrightnessTransition bool
	supportsColorTransition      bool

	stateMu            sync.Mutex
	setOptimisticState bool
}

func newZWaveLight(rt *EntryRuntime, info *DiscoveryInfo) *zwaveLight {
	e := &zwaveLight{}
	e.initLight(rt, info)
	return e
}

func (e *zwaveLight) initLight(rt *EntryRuntime, info *DiscoveryInfo) {
	e.initBase(&e.Base, rt, info)

	minK := int64(2700)
	maxK := int64(6500)
	e.AttrMinColorTempKelvin = &minK
	e.AttrMaxColorTempKelvin = &maxK

	ccColor := client.CCColorSwitch
	pkWW := client.IntKey(colorComponentWarmWhite)
	pkCW := client.IntKey(colorComponentColdWhite)
	e.warmWhite = e.getZWaveValue(client.StringKey("targetColor"), &ccColor, nil, &pkWW, false, false)
	e.coldWhite = e.getZWaveValue(client.StringKey("targetColor"), &ccColor, nil, &pkCW, false, false)

	switch info.PrimaryValue.CommandClass {
	case client.CCSwitchBinary:
		cc := client.CCSwitchBinary
		e.targetBrightness = e.getZWaveValue(client.StringKey("targetValue"), &cc, nil, nil, false, false)
		e.supportsDimming = false
	case client.CCSwitchMultilevel:
		cc := client.CCSwitchMultilevel
		e.targetBrightness = e.getZWaveValue(client.StringKey("targetValue"), &cc, nil, nil, false, false)
		e.supportsDimming = true
	case client.CCBasic:
		e.Attr.Name = entity.Str(e.generateName(nameOpts{includeValueName: true, alternateValueName: "Basic"}))
		cc := client.CCBasic
		e.targetBrightness = e.getZWaveValue(client.StringKey("targetValue"), &cc, nil, nil, false, false)
		e.supportsDimming = true
	}

	e.currentColor = e.getZWaveValue(client.StringKey("currentColor"), &ccColor, nil, nil, true, false)
	e.targetColor = e.getZWaveValue(client.StringKey("targetColor"), &ccColor, nil, nil, false, false)

	e.calculateColorSupport()
	var modes []string
	if e.supportsRGBW {
		modes = append(modes, light.ColorModeRGBW)
	} else if e.supportsColor {
		modes = append(modes, light.ColorModeHS)
	}
	if e.supportsColorTemp {
		modes = append(modes, light.ColorModeColorTemp)
	}
	if len(modes) == 0 {
		if info.PrimaryValue.CommandClass == client.CCSwitchBinary {
			modes = append(modes, light.ColorModeOnOff)
		} else {
			modes = append(modes, light.ColorModeBrightness)
		}
	}
	e.AttrSupportedColorModes = modes
	e.calculateColorValues()

	e.supportsBrightnessTransition = e.targetBrightness != nil &&
		slices.Contains(e.targetBrightness.Metadata.ValueChangeOptions, "transitionDuration")
	e.supportsColorTransition = e.targetColor != nil &&
		slices.Contains(e.targetColor.Metadata.ValueChangeOptions, "transitionDuration")

	if e.supportsBrightnessTransition || e.supportsColorTransition {
		sf := int64(light.FeatureTransition)
		e.Attr.SupportedFeatures = &sf
	}

	e.onValueUpdate = e.calculateColorValues
}

func (e *zwaveLight) Available() bool { return e.available() }

func (e *zwaveLight) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveLight) Brightness() *int64 {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	v, ok := toFloat64(pv.Value)
	if !ok {
		return nil
	}
	b := int64(math.Round((v / 99.0) * 255.0))
	return &b
}

func (e *zwaveLight) IsOn() *bool {
	e.stateMu.Lock()
	if e.setOptimisticState {
		e.setOptimisticState = false
		e.stateMu.Unlock()
		t := true
		return &t
	}
	e.stateMu.Unlock()

	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	if pv.CommandClass == client.CCSwitchBinary {
		if b, ok := pv.Value.(bool); ok {
			return &b
		}
	}
	b := e.Brightness()
	if b == nil {
		return nil
	}
	on := *b > 0
	return &on
}

func (e *zwaveLight) TurnOn(ctx context.Context, params *pyval.Dict) error {
	transition, hasTransition := extractFloatParam(params, light.AttrTransition)
	var transPtr *float64
	if hasTransition {
		transPtr = &transition
	}
	brightness, hasBrightness := extractIntParam(params, light.AttrBrightness)
	var brightPtr *int
	if hasBrightness {
		brightPtr = &brightness
	}
	hsColor := extractHSParam(params)
	colorTempK, hasCT := extractIntParam(params, light.AttrColorTempKelvin)
	var ctPtr *int
	if hasCT {
		ctPtr = &colorTempK
	}
	rgbw := extractRGBWParam(params)

	if newColors := e.getNewColors(hsColor, ctPtr, rgbw, nil); newColors != nil {
		if err := e.setColors(ctx, newColors, transPtr); err != nil {
			return err
		}
	}
	return e.setBrightness(ctx, e, brightPtr, transPtr)
}

func (e *zwaveLight) TurnOff(ctx context.Context, params *pyval.Dict) error {
	transition, hasTransition := extractFloatParam(params, light.AttrTransition)
	var transPtr *float64
	if hasTransition {
		transPtr = &transition
	}
	z := 0
	return e.setBrightness(ctx, e, &z, transPtr)
}

func (e *zwaveLight) getNewColors(
	hsColor *[2]float64,
	colorTempK *int,
	rgbw *[4]int,
	brightnessScale *float64,
) map[int]int {
	if hsColor != nil && e.supportsColor {
		rgb := color.HSToRGB(hsColor[0], hsColor[1])
		r, g, b := rgb[0], rgb[1], rgb[2]
		if brightnessScale != nil {
			r = int(math.Round(float64(r) * *brightnessScale))
			g = int(math.Round(float64(g) * *brightnessScale))
			b = int(math.Round(float64(b) * *brightnessScale))
		}
		colors := map[int]int{
			colorComponentRed:   r,
			colorComponentGreen: g,
			colorComponentBlue:  b,
		}
		if e.supportsColorTemp {
			colors[colorComponentWarmWhite] = 0
			colors[colorComponentColdWhite] = 0
		}
		return colors
	}

	if colorTempK != nil && e.supportsColorTemp {
		mired, err := color.KelvinToMired(float64(*colorTempK))
		if err != nil {
			return nil
		}
		cold := min(max(int(math.Round(float64(lightMaxMireds-mired)/float64(lightMaxMireds-lightMinMireds)*255.0)), 0), 255)
		warm := 255 - cold
		colors := map[int]int{
			colorComponentWarmWhite: warm,
			colorComponentColdWhite: cold,
		}
		if e.supportsColor {
			colors[colorComponentRed] = 0
			colors[colorComponentGreen] = 0
			colors[colorComponentBlue] = 0
		}
		return colors
	}

	var supportsRGBW bool
	e.Mutate(func() {
		supportsRGBW = e.supportsRGBW
	})
	if rgbw != nil && supportsRGBW {
		colors := map[int]int{
			colorComponentRed:   rgbw[0],
			colorComponentGreen: rgbw[1],
			colorComponentBlue:  rgbw[2],
		}
		if e.warmWhite != nil {
			colors[colorComponentWarmWhite] = rgbw[3]
		}
		if e.coldWhite != nil {
			colors[colorComponentColdWhite] = rgbw[3]
		}
		return colors
	}

	return nil
}

func (e *zwaveLight) setColors(ctx context.Context, colors map[int]int, transition *float64) error {
	ccColor := client.CCColorSwitch
	combined := e.getZWaveValue(client.StringKey("targetColor"), &ccColor, nil, nil, false, false)
	if combined == nil {
		return nil
	}
	var opts map[string]any
	if e.supportsColorTransition {
		if transition != nil {
			opts = map[string]any{"transitionDuration": fmt.Sprintf("%ds", int(*transition))}
		} else {
			opts = map[string]any{"transitionDuration": "default"}
		}
	}
	colorsDict := make(map[string]any, len(colors))
	for comp, val := range colors {
		if name, ok := multiColorMap[comp]; ok {
			colorsDict[name] = val
		}
	}
	return e.setValue(ctx, combined, colorsDict, opts)
}

func (e *zwaveLight) setBrightness(ctx context.Context, self entity.Entity, brightness *int, transition *float64) error {
	if e.targetBrightness == nil {
		return nil
	}
	var zwaveBrightness int
	if brightness == nil {
		zwaveBrightness = multilevelSetPrevVal
	} else {
		zwaveBrightness = byteToZWaveBrightness(*brightness)
	}

	var opts map[string]any
	if e.supportsBrightnessTransition {
		if transition != nil {
			opts = map[string]any{"transitionDuration": fmt.Sprintf("%ds", int(*transition))}
		} else {
			opts = map[string]any{"transitionDuration": "default"}
		}
	}

	var err error
	if e.supportsDimming {
		err = e.setValue(ctx, e.targetBrightness, zwaveBrightness, opts)
	} else {
		err = e.setValue(ctx, e.targetBrightness, zwaveBrightness > 0, opts)
	}
	if err != nil {
		return err
	}

	pv := e.primaryValue()
	if zwaveBrightness == multilevelSetPrevVal && pv != nil &&
		(pv.CommandClass == client.CCBasic || pv.CommandClass == client.CCSwitchMultilevel) {
		e.stateMu.Lock()
		e.setOptimisticState = true
		e.stateMu.Unlock()
		entity.WriteState(self)
	}
	return nil
}

func (e *zwaveLight) getColorValues() (red, green, blue, ww, cw *client.Value) {
	cc := client.CCColorSwitch
	pkR := client.IntKey(colorComponentRed)
	pkG := client.IntKey(colorComponentGreen)
	pkB := client.IntKey(colorComponentBlue)
	pkWW := client.IntKey(colorComponentWarmWhite)
	pkCW := client.IntKey(colorComponentColdWhite)
	red = e.getZWaveValue(client.StringKey("currentColor"), &cc, nil, &pkR, true, false)
	green = e.getZWaveValue(client.StringKey("currentColor"), &cc, nil, &pkG, true, false)
	blue = e.getZWaveValue(client.StringKey("currentColor"), &cc, nil, &pkB, true, false)
	ww = e.getZWaveValue(client.StringKey("currentColor"), &cc, nil, &pkWW, true, false)
	cw = e.getZWaveValue(client.StringKey("currentColor"), &cc, nil, &pkCW, true, false)
	return
}

func (e *zwaveLight) calculateColorSupport() {
	red, green, blue, ww, cw := e.getColorValues()
	if red != nil && green != nil && blue != nil {
		e.supportsColor = true
	}
	if ww != nil && cw != nil {
		e.supportsColorTemp = true
	} else if (red != nil && green != nil && blue != nil && ww != nil) || cw != nil {
		e.supportsRGBW = true
	}
}

func (e *zwaveLight) calculateColorValues() {
	redVal, greenVal, blueVal, wwVal, cwVal := e.getColorValues()

	var multiColor map[string]any
	if cur := e.freshValue(e.currentColor); cur != nil {
		if m, ok := cur.Value.(map[string]any); ok {
			multiColor = m
		}
	}

	mode := light.ColorModeUnknown
	if len(e.AttrSupportedColorModes) == 1 && e.AttrSupportedColorModes[0] == light.ColorModeBrightness {
		mode = light.ColorModeBrightness
	} else if len(e.AttrSupportedColorModes) == 1 && e.AttrSupportedColorModes[0] == light.ColorModeOnOff {
		mode = light.ColorModeOnOff
	}

	var hsColor *[2]float64
	var setHS bool
	var colorTempKelvin *int64
	var setCT bool
	var rgbwColor *[4]int64
	var setRGBW bool
	var setSupportsRGBW bool

	var r, g, b int
	var hasRGB bool
	if redVal != nil && greenVal != nil && blueVal != nil {
		rv, okR := colorChannelInt(multiColor, "red", redVal)
		gv, okG := colorChannelInt(multiColor, "green", greenVal)
		bv, okB := colorChannelInt(multiColor, "blue", blueVal)
		if okR && okG && okB {
			r, g, b, hasRGB = rv, gv, bv, true
			hs := color.RGBToHS(float64(r), float64(g), float64(b))
			hsColor = &[2]float64{hs[0], hs[1]}
			setHS = true
			mode = light.ColorModeHS
		}
	}

	if wwVal != nil && cwVal != nil {
		ww, _ := colorChannelInt(multiColor, "warmWhite", wwVal)
		cw, _ := colorChannelInt(multiColor, "coldWhite", cwVal)
		if cw > 0 || ww > 0 {
			mired := float64(lightMaxMireds) - (float64(cw)/255.0)*float64(lightMaxMireds-lightMinMireds)
			if k, err := color.MiredToKelvin(mired); err == nil {
				kv := int64(k)
				colorTempKelvin = &kv
				setCT = true
			}
			mode = light.ColorModeColorTemp
		} else {
			colorTempKelvin = nil
			setCT = true
		}
	} else if hasRGB && wwVal != nil {
		if w, ok := colorChannelInt(multiColor, "warmWhite", wwVal); ok {
			rgbwColor = &[4]int64{int64(r), int64(g), int64(b), int64(w)}
			setRGBW = true
			mode = light.ColorModeRGBW
		}
	} else if cwVal != nil {
		setSupportsRGBW = true
		if w, ok := colorChannelInt(multiColor, "coldWhite", cwVal); ok && hasRGB {
			rgbwColor = &[4]int64{int64(r), int64(g), int64(b), int64(w)}
			setRGBW = true
			mode = light.ColorModeRGBW
		}
	}

	e.Mutate(func() {
		if setHS {
			e.AttrHSColor = hsColor
		}
		if setCT {
			e.AttrColorTempKelvin = colorTempKelvin
		}
		if setRGBW {
			e.AttrRGBWColor = rgbwColor
		}
		if setSupportsRGBW {
			e.supportsRGBW = true
		}
		e.AttrColorMode = &mode
	})
}

func colorChannelInt(multiColor map[string]any, key string, fallback *client.Value) (int, bool) {
	if multiColor != nil {
		if v, ok := multiColor[key]; ok && v != nil {
			if i, ok := toInt(v); ok {
				return i, true
			}
		}
	}
	if fallback != nil && fallback.Value != nil {
		return toInt(fallback.Value)
	}
	return 0, false
}

// zwaveColorOnOffLight scales RGB channels for dimming when no separate multilevel dimmer exists.
type zwaveColorOnOffLight struct {
	zwaveLight
	lastOnColor    map[int]int
	lastBrightness *int
}

func newZWaveColorOnOffLight(rt *EntryRuntime, info *DiscoveryInfo) *zwaveColorOnOffLight {
	e := &zwaveColorOnOffLight{}
	e.initLight(rt, info)
	return e
}

func (e *zwaveColorOnOffLight) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveColorOnOffLight) Brightness() *int64 {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	if e.targetBrightness != nil {
		if b, ok := pv.Value.(bool); ok && !b {
			var z int64
			return &z
		}
	}
	r, g, b, ww, cw := e.getColorValues()
	var maxVal int
	for _, v := range []*client.Value{r, g, b, ww, cw} {
		if v != nil && v.Value != nil {
			if iv, ok := toInt(v.Value); ok && iv > maxVal {
				maxVal = iv
			}
		}
	}
	res := int64(maxVal)
	return &res
}

func (e *zwaveColorOnOffLight) IsOn() *bool {
	b := e.Brightness()
	if b == nil {
		return nil
	}
	on := *b > 0
	return &on
}

func (e *zwaveColorOnOffLight) TurnOn(ctx context.Context, params *pyval.Dict) error {
	if extractRGBWParam(params) != nil {
		return e.zwaveLight.TurnOn(ctx, params)
	}
	if _, hasCT := extractIntParam(params, light.AttrColorTempKelvin); hasCT {
		return e.zwaveLight.TurnOn(ctx, params)
	}

	transition, hasTransition := extractFloatParam(params, light.AttrTransition)
	var transPtr *float64
	if hasTransition {
		transPtr = &transition
	}
	brightness, hasBrightness := extractIntParam(params, light.AttrBrightness)
	var brightPtr *int
	if hasBrightness {
		brightPtr = &brightness
	}
	hsColor := extractHSParam(params)

	var newColors map[int]int
	var scale *float64
	var curB *int64
	if hsColor != nil && !hasBrightness {
		curB = e.Brightness()
	}

	var restoreBrightnessOnly bool
	e.Mutate(func() {
		if !hasBrightness && hsColor == nil {
			if e.lastOnColor != nil {
				if e.targetBrightness != nil {
					restoreBrightnessOnly = true
				} else {
					newColors = e.lastOnColor
				}
			} else if e.supportsColor {
				newColors = map[int]int{
					colorComponentRed:   255,
					colorComponentGreen: 255,
					colorComponentBlue:  255,
				}
			}
		} else if hasBrightness {
			if e.AttrColorMode != nil && *e.AttrColorMode == light.ColorModeHS {
				s := float64(brightness) / 255.0
				scale = &s
			}
			if e.lastOnColor != nil {
				oldMax := 0
				for _, v := range e.lastOnColor {
					if v > oldMax {
						oldMax = v
					}
				}
				if oldMax > 0 {
					ns := float64(brightness) / float64(oldMax)
					scale = &ns
					newColors = make(map[int]int, len(e.lastOnColor))
					for k, v := range e.lastOnColor {
						newColors[k] = int(math.Round(float64(v) * ns))
					}
				}
			} else if hsColor == nil && e.AttrColorMode != nil && *e.AttrColorMode == light.ColorModeHS && e.AttrHSColor != nil && len(*e.AttrHSColor) == 2 {
				hs := [2]float64{(*e.AttrHSColor)[0], (*e.AttrHSColor)[1]}
				hsColor = &hs
			}
		} else if hsColor != nil && !hasBrightness {
			if curB != nil && *curB == 0 && e.lastBrightness != nil {
				s := float64(*e.lastBrightness) / 255.0
				scale = &s
			} else if curB != nil {
				s := float64(*curB) / 255.0
				scale = &s
			}
		}
		if !restoreBrightnessOnly {
			e.lastOnColor = nil
			e.lastBrightness = nil
		}
	})

	if restoreBrightnessOnly {
		return e.setBrightness(ctx, e, nil, transPtr)
	}

	if newColors == nil {
		newColors = e.getNewColors(hsColor, nil, nil, scale)
	}
	if newColors != nil {
		if err := e.setColors(ctx, newColors, transPtr); err != nil {
			return err
		}
	}
	return e.setBrightness(ctx, e, brightPtr, transPtr)
}

func (e *zwaveColorOnOffLight) TurnOff(ctx context.Context, params *pyval.Dict) error {
	transition, hasTransition := extractFloatParam(params, light.AttrTransition)
	var transPtr *float64
	if hasTransition {
		transPtr = &transition
	}

	var curB *int64
	var needBrightness bool
	e.Mutate(func() {
		needBrightness = e.lastBrightness == nil
	})
	if needBrightness {
		curB = e.Brightness()
	}

	var lastColors map[int]int
	if cur := e.freshValue(e.currentColor); cur != nil {
		if m, ok := cur.Value.(map[string]any); ok {
			last := make(map[int]int)
			if r, ok := toInt(m["red"]); ok {
				last[colorComponentRed] = r
			}
			if g, ok := toInt(m["green"]); ok {
				last[colorComponentGreen] = g
			}
			if b, ok := toInt(m["blue"]); ok {
				last[colorComponentBlue] = b
			}
			maxV := 0
			for _, v := range last {
				if v > maxV {
					maxV = v
				}
			}
			if maxV > 0 {
				lastColors = last
			}
		}
	}

	e.Mutate(func() {
		if e.lastBrightness == nil && curB != nil {
			bv := int(*curB)
			e.lastBrightness = &bv
		}
		if lastColors != nil {
			e.lastOnColor = lastColors
		}
	})

	if e.targetBrightness != nil {
		z := 0
		return e.setBrightness(ctx, e, &z, transPtr)
	}
	return e.setColors(ctx, map[int]int{
		colorComponentRed:   0,
		colorComponentGreen: 0,
		colorComponentBlue:  0,
	}, transPtr)
}

func newZWA2LEDColorLight(rt *EntryRuntime, info *DiscoveryInfo) *zwaveColorOnOffLight {
	e := newZWaveColorOnOffLight(rt, info)
	e.Attr.Name = entity.Str("LED")
	return e
}

func newZWA2LEDOnOffLight(rt *EntryRuntime, info *DiscoveryInfo) *zwaveLight {
	e := newZWaveLight(rt, info)
	e.Attr.Name = entity.Str("LED")
	return e
}

func extractFloatParam(params *pyval.Dict, key string) (float64, bool) {
	if params == nil {
		return 0, false
	}
	v, ok := params.Get(key)
	if !ok || v == nil {
		return 0, false
	}
	return toFloat64(v)
}

func extractIntParam(params *pyval.Dict, key string) (int, bool) {
	if params == nil {
		return 0, false
	}
	v, ok := params.Get(key)
	if !ok || v == nil {
		return 0, false
	}
	return toInt(v)
}

func extractHSParam(params *pyval.Dict) *[2]float64 {
	if params == nil {
		return nil
	}
	v, ok := params.Get(light.AttrHSColor)
	if !ok || v == nil {
		return nil
	}
	var raw []any
	switch s := v.(type) {
	case *pyval.List:
		if s != nil {
			raw = s.Items
		}
	case pyval.Tuple:
		raw = s
	case []any:
		raw = s
	case [2]float64:
		return &s
	case []float64:
		if len(s) == 2 {
			return &[2]float64{s[0], s[1]}
		}
		return nil
	default:
		return nil
	}
	if len(raw) != 2 {
		return nil
	}
	h, ok1 := toFloat64(raw[0])
	sat, ok2 := toFloat64(raw[1])
	if !ok1 || !ok2 {
		return nil
	}
	return &[2]float64{h, sat}
}

func extractRGBWParam(params *pyval.Dict) *[4]int {
	if params == nil {
		return nil
	}
	v, ok := params.Get(light.AttrRGBWColor)
	if !ok || v == nil {
		return nil
	}
	var raw []any
	switch s := v.(type) {
	case *pyval.List:
		if s != nil {
			raw = s.Items
		}
	case pyval.Tuple:
		raw = s
	case []any:
		raw = s
	case [4]int64:
		return &[4]int{int(s[0]), int(s[1]), int(s[2]), int(s[3])}
	case []int64:
		if len(s) == 4 {
			return &[4]int{int(s[0]), int(s[1]), int(s[2]), int(s[3])}
		}
		return nil
	default:
		return nil
	}
	if len(raw) != 4 {
		return nil
	}
	var out [4]int
	for i := range 4 {
		iv, ok := toInt(raw[i])
		if !ok {
			return nil
		}
		out[i] = iv
	}
	return &out
}
