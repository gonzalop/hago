package esphome

import (
	"context"
	"math"
	"math/bits"
	"slices"

	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

const (
	lightCapOnOff         uint32 = 1 << 0
	lightCapBrightness    uint32 = 1 << 1
	lightCapWhite         uint32 = 1 << 2
	lightCapColorTemp     uint32 = 1 << 3
	lightCapColdWarmWhite uint32 = 1 << 4
	lightCapRGB           uint32 = 1 << 5
)

var flashLengthsSec = map[string]float64{
	light.FlashShort: 2,
	light.FlashLong:  10,
}

type colorModeCandidate struct {
	haMode string
	caps   []uint32
}

var haColorModeMapping = []colorModeCandidate{
	{light.ColorModeOnOff, []uint32{lightCapOnOff}},
	{light.ColorModeBrightness, []uint32{lightCapOnOff | lightCapBrightness, lightCapBrightness}},
	{light.ColorModeColorTemp, []uint32{
		lightCapOnOff | lightCapBrightness | lightCapColorTemp,
		lightCapOnOff | lightCapBrightness | lightCapColdWarmWhite,
	}},
	{light.ColorModeRGB, []uint32{lightCapOnOff | lightCapBrightness | lightCapRGB}},
	{light.ColorModeRGBW, []uint32{lightCapOnOff | lightCapBrightness | lightCapRGB | lightCapWhite}},
	{light.ColorModeRGBWW, []uint32{
		lightCapOnOff | lightCapBrightness | lightCapRGB | lightCapWhite | lightCapColorTemp,
		lightCapOnOff | lightCapBrightness | lightCapRGB | lightCapColdWarmWhite,
	}},
	{light.ColorModeWhite, []uint32{lightCapOnOff | lightCapBrightness | lightCapWhite}},
}

func miredToKelvin(mired float64) int64 {
	if mired <= 0 {
		return int64(math.Round(mired))
	}
	return int64(math.Round(1000000.0 / mired))
}

func esphomeColorModeToHA(mode pb.ColorMode) string {
	m := uint32(mode)
	var bestMode string
	bestBits := -1
	for _, cand := range haColorModeMapping {
		for _, capMask := range cand.caps {
			if capMask == m {
				return cand.haMode
			}
			if (m & capMask) == capMask {
				bc := bits.OnesCount32(capMask)
				if bc > bestBits {
					bestBits = bc
					bestMode = cand.haMode
				}
			}
		}
	}
	if bestMode == "" {
		return light.ColorModeUnknown
	}
	return bestMode
}

func filterNativeColorModes(modes []pb.ColorMode, reqMask uint32) []pb.ColorMode {
	var out []pb.ColorMode
	for _, m := range modes {
		if (uint32(m) & reqMask) == reqMask {
			out = append(out, m)
		}
	}
	return out
}

func leastComplexColorMode(modes []pb.ColorMode) pb.ColorMode {
	best := modes[0]
	bestBits := bits.OnesCount32(uint32(best))
	for _, m := range modes[1:] {
		if bc := bits.OnesCount32(uint32(m)); bc < bestBits {
			best = m
			bestBits = bc
		}
	}
	return best
}

type esphomeLight struct {
	light.Entity
	esp                 *esphomeEntity
	nativeModes         []pb.ColorMode
	supportsColorMode   bool
	minMireds           float64
	maxMireds           float64
	lastNativeColorMode pb.ColorMode
}

func newLight(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeLight{}
	initEsphomeEntity(e, &e.esp, esp, rd, light.Domain, info)
	return e
}

func (e *esphomeLight) applyStaticInfo(msg proto.Message) {
	info := msg.(*pb.ListEntitiesLightResponse)
	e.esp.rd.mu.RLock()
	av := e.esp.rd.APIVersion
	e.esp.rd.mu.RUnlock()

	e.supportsColorMode = !apiVersionLessThan(av, 1, 6)
	e.nativeModes = supportedColorModesCompat(info, av)
	e.minMireds = float64(info.MinMireds)
	e.maxMireds = float64(info.MaxMireds)

	var flags int64 = light.FeatureFlash
	for _, m := range e.nativeModes {
		if uint32(m) != 0 && uint32(m) != lightCapOnOff {
			flags |= light.FeatureTransition
			break
		}
	}
	if len(info.Effects) > 0 {
		flags |= light.FeatureEffect
		e.AttrEffectList = append([]string(nil), info.Effects...)
	} else {
		e.AttrEffectList = nil
	}
	e.Attr.SupportedFeatures = &flags

	modeSet := map[string]bool{}
	for _, m := range e.nativeModes {
		ha := esphomeColorModeToHA(m)
		if ha != light.ColorModeUnknown {
			modeSet[ha] = true
		}
	}
	if modeSet[light.ColorModeOnOff] && len(modeSet) > 1 {
		delete(modeSet, light.ColorModeOnOff)
	}
	if modeSet[light.ColorModeBrightness] && len(modeSet) > 1 {
		delete(modeSet, light.ColorModeBrightness)
	}
	if modeSet[light.ColorModeWhite] && len(modeSet) == 1 {
		delete(modeSet, light.ColorModeWhite)
	}
	if len(modeSet) == 0 {
		modeSet[light.ColorModeOnOff] = true
	}
	supported := make([]string, 0, len(modeSet))
	for m := range modeSet {
		supported = append(supported, m)
	}
	slices.Sort(supported)
	e.AttrSupportedColorModes = supported

	if info.MaxMireds > 0 {
		e.AttrMinColorTempKelvin = new(miredToKelvin(float64(info.MaxMireds)))
	} else {
		e.AttrMinColorTempKelvin = nil
	}
	if info.MinMireds > 0 {
		e.AttrMaxColorTempKelvin = new(miredToKelvin(float64(info.MinMireds)))
	} else {
		e.AttrMaxColorTempKelvin = nil
	}
}

func supportedColorModesCompat(info *pb.ListEntitiesLightResponse, av api.Version) []pb.ColorMode {
	if !apiVersionLessThan(av, 1, 6) {
		return info.SupportedColorModes
	}
	//lint:ignore SA1019 legacy pre-1.6 light capabilities compat
	b, r, w, ct := info.LegacySupportsBrightness, info.LegacySupportsRgb, info.LegacySupportsWhiteValue, info.LegacySupportsColorTemperature
	mask := lightCapOnOff
	if b {
		mask |= lightCapBrightness
	}
	if r {
		mask |= lightCapRGB
	}
	if w && (r || !b) {
		mask |= lightCapWhite
	}
	if ct && b {
		mask |= lightCapColorTemp
	}
	return []pb.ColorMode{pb.ColorMode(mask)}
}

func colorTempToColdWarm(minMireds, maxMireds, ctMired float64) (float64, float64) {
	if maxMireds <= minMireds {
		return 1.0, 1.0
	}
	clamped := min(max(ctMired, minMireds), maxMireds)
	wwFrac := (clamped - minMireds) / (maxMireds - minMireds)
	cwFrac := 1.0 - wwFrac
	m := max(cwFrac, wwFrac)
	if m == 0 {
		return 1.0, 1.0
	}
	return cwFrac / m, wwFrac / m
}

func (e *esphomeLight) applyState(msg proto.Message, hasState bool) {
	if !hasState {
		e.AttrIsOn = nil
		e.AttrBrightness = nil
		e.AttrColorMode = nil
		e.AttrRGBColor = nil
		e.AttrRGBWColor = nil
		e.AttrRGBWWColor = nil
		e.AttrColorTempKelvin = nil
		e.AttrEffect = nil
		e.lastNativeColorMode = pb.ColorMode_COLOR_MODE_UNKNOWN
		return
	}
	st := msg.(*pb.LightStateResponse)
	e.AttrIsOn = new(st.State)
	e.lastNativeColorMode = st.ColorMode

	bri := int64(math.Round(float64(st.Brightness) * 255.0))
	e.AttrBrightness = &bri

	var haMode string
	if !e.supportsColorMode {
		haMode = e.AttrSupportedColorModes[0]
	} else {
		haMode = esphomeColorModeToHA(st.ColorMode)
	}
	e.AttrColorMode = &haMode

	var rgb [3]int64
	if !e.supportsColorMode {
		rgb = [3]int64{
			int64(math.Round(float64(st.Red) * 255.0)),
			int64(math.Round(float64(st.Green) * 255.0)),
			int64(math.Round(float64(st.Blue) * 255.0)),
		}
	} else {
		rgb = [3]int64{
			int64(math.Round(float64(st.Red) * float64(st.ColorBrightness) * 255.0)),
			int64(math.Round(float64(st.Green) * float64(st.ColorBrightness) * 255.0)),
			int64(math.Round(float64(st.Blue) * float64(st.ColorBrightness) * 255.0)),
		}
	}
	e.AttrRGBColor = &rgb

	w := int64(math.Round(float64(st.White) * 255.0))
	rgbw := [4]int64{rgb[0], rgb[1], rgb[2], w}
	e.AttrRGBWColor = &rgbw

	var cw255, ww255 int64
	if len(filterNativeColorModes(e.nativeModes, lightCapColdWarmWhite)) == 0 {
		cw, ww := colorTempToColdWarm(e.minMireds, e.maxMireds, float64(st.ColorTemperature))
		cw255 = int64(math.Round(float64(st.White) * cw * 255.0))
		ww255 = int64(math.Round(float64(st.White) * ww * 255.0))
	} else {
		cw255 = int64(math.Round(float64(st.ColdWhite) * 255.0))
		ww255 = int64(math.Round(float64(st.WarmWhite) * 255.0))
	}
	rgbww := [5]int64{rgb[0], rgb[1], rgb[2], cw255, ww255}
	e.AttrRGBWWColor = &rgbww

	if st.ColorTemperature > 0 {
		ctK := miredToKelvin(float64(st.ColorTemperature))
		e.AttrColorTempKelvin = &ctK
	} else {
		e.AttrColorTempKelvin = nil
	}
	e.AttrEffect = optStrPtr(st.Effect)
}

func (e *esphomeLight) writeOnDeviceUpdate() bool { return false }

func (e *esphomeLight) AddedToHass(context.Context) error {
	e.esp.addedToHass()
	return nil
}

func (e *esphomeLight) TurnOn(_ context.Context, params *pyval.Dict) error {
	var (
		key                 uint32
		modes               []pb.ColorMode
		minMireds           float64
		maxMireds           float64
		supportsColorMode   bool
		hasState            bool
		lastNativeColorMode pb.ColorMode
	)
	e.Mutate(func() {
		key = e.esp.key
		modes = slices.Clone(e.nativeModes)
		minMireds = e.minMireds
		maxMireds = e.maxMireds
		supportsColorMode = e.supportsColorMode
		hasState = e.esp.hasState
		lastNativeColorMode = e.lastNativeColorMode
	})
	req := &pb.LightCommandRequest{
		Key:      key,
		DeviceId: e.esp.deviceID,
		HasState: true,
		State:    true,
	}
	tryKeepMode := true

	if params != nil {
		if v, ok := params.GetStr(light.AttrBrightness); ok && v != nil {
			b, _ := pyval.AsFloat(v)
			req.HasBrightness = true
			req.Brightness = float32(b / 255.0)
			modes = filterNativeColorModes(modes, lightCapBrightness)
		}
		if v, ok := params.GetStr(light.AttrRGBColor); ok && v != nil {
			vals := floatSlice(v)
			if len(vals) == 3 {
				r, g, b := vals[0]/255.0, vals[1]/255.0, vals[2]/255.0
				cb := max(r, g, b)
				div := cb
				if div == 0 {
					div = 1
				}
				req.HasRgb = true
				req.Red = float32(r / div)
				req.Green = float32(g / div)
				req.Blue = float32(b / div)
				req.HasColorBrightness = true
				req.ColorBrightness = float32(cb)
				modes = filterNativeColorModes(modes, lightCapRGB)
				tryKeepMode = false
			}
		}
		if v, ok := params.GetStr(light.AttrRGBWColor); ok && v != nil {
			vals := floatSlice(v)
			if len(vals) == 4 {
				r, g, b, w := vals[0]/255.0, vals[1]/255.0, vals[2]/255.0, vals[3]/255.0
				cb := max(r, g, b)
				div := cb
				if div == 0 {
					div = 1
				}
				req.HasRgb = true
				req.Red = float32(r / div)
				req.Green = float32(g / div)
				req.Blue = float32(b / div)
				req.HasWhite = true
				req.White = float32(w)
				req.HasColorBrightness = true
				req.ColorBrightness = float32(cb)
				modes = filterNativeColorModes(modes, lightCapRGB|lightCapWhite)
				tryKeepMode = false
			}
		}
		if v, ok := params.GetStr(light.AttrRGBWWColor); ok && v != nil {
			vals := floatSlice(v)
			if len(vals) == 5 {
				r, g, b, cw, ww := vals[0]/255.0, vals[1]/255.0, vals[2]/255.0, vals[3]/255.0, vals[4]/255.0
				cb := max(r, g, b)
				div := cb
				if div == 0 {
					div = 1
				}
				req.HasRgb = true
				req.Red = float32(r / div)
				req.Green = float32(g / div)
				req.Blue = float32(b / div)
				req.HasColorBrightness = true
				req.ColorBrightness = float32(cb)
				modes = filterNativeColorModes(modes, lightCapRGB)
				if cwModes := filterNativeColorModes(modes, lightCapColdWarmWhite); len(cwModes) > 0 {
					req.HasColdWhite = true
					req.ColdWhite = float32(cw)
					req.HasWarmWhite = true
					req.WarmWhite = float32(ww)
					modes = cwModes
				} else {
					w := max(cw, ww)
					req.HasWhite = true
					req.White = float32(w)
					if w != 0 && (cw+ww) > 0 {
						ctRatio := ww / (cw + ww)
						req.HasColorTemperature = true
						req.ColorTemperature = float32(minMireds + ctRatio*(maxMireds-minMireds))
					}
					modes = filterNativeColorModes(modes, lightCapColorTemp|lightCapWhite)
				}
				tryKeepMode = false
			}
		}
		if v, ok := params.GetStr(light.AttrFlash); ok && v != nil {
			if sec, ok := flashLengthsSec[pyval.Str(v)]; ok {
				req.HasFlashLength = true
				req.FlashLength = uint32(math.Round(sec * 1000))
			}
		}
		if v, ok := params.GetStr(light.AttrTransition); ok && v != nil {
			tr, _ := pyval.AsFloat(v)
			req.HasTransitionLength = true
			req.TransitionLength = uint32(math.Round(tr * 1000))
		}
		if v, ok := params.GetStr(light.AttrColorTempKelvin); ok && v != nil {
			k, _ := pyval.AsFloat(v)
			if k > 0 {
				ctMired := 1000000.0 / k
				req.HasColorTemperature = true
				req.ColorTemperature = float32(ctMired)
				if ctModes := filterNativeColorModes(modes, lightCapColorTemp); len(ctModes) > 0 {
					modes = ctModes
				} else {
					cw, ww := colorTempToColdWarm(minMireds, maxMireds, ctMired)
					req.HasColdWhite = true
					req.ColdWhite = float32(cw)
					req.HasWarmWhite = true
					req.WarmWhite = float32(ww)
					modes = filterNativeColorModes(modes, lightCapColdWarmWhite)
				}
				tryKeepMode = false
			}
		}
		if v, ok := params.GetStr(light.AttrEffect); ok && v != nil {
			req.HasEffect = true
			req.Effect = pyval.Str(v)
		}
		if v, ok := params.GetStr(light.AttrWhite); ok && v != nil {
			w, _ := pyval.AsFloat(v)
			req.HasBrightness = true
			req.Brightness = float32(w / 255.0)
			req.HasWhite = true
			req.White = 1.0
			modes = filterNativeColorModes(modes, lightCapBrightness|lightCapWhite)
			tryKeepMode = false
		}
	}

	if supportsColorMode && len(modes) > 0 {
		req.HasColorMode = true
		if tryKeepMode && hasState && slices.Contains(modes, lastNativeColorMode) {
			req.ColorMode = lastNativeColorMode
		} else {
			req.ColorMode = leastComplexColorMode(modes)
		}
	}

	return e.esp.sendCommand(req)
}

func (e *esphomeLight) TurnOff(_ context.Context, params *pyval.Dict) error {
	req := &pb.LightCommandRequest{
		Key:      e.esp.currentKey(),
		DeviceId: e.esp.deviceID,
		HasState: true,
		State:    false,
	}
	if params != nil {
		if v, ok := params.GetStr(light.AttrFlash); ok && v != nil {
			if sec, ok := flashLengthsSec[pyval.Str(v)]; ok {
				req.HasFlashLength = true
				req.FlashLength = uint32(math.Round(sec * 1000))
			}
		}
		if v, ok := params.GetStr(light.AttrTransition); ok && v != nil {
			tr, _ := pyval.AsFloat(v)
			req.HasTransitionLength = true
			req.TransitionLength = uint32(math.Round(tr * 1000))
		}
	}
	return e.esp.sendCommand(req)
}

func floatSlice(v any) []float64 {
	items, _ := pyval.ToSlice(v)
	out := make([]float64, 0, len(items))
	for _, it := range items {
		f, _ := pyval.AsFloat(it)
		out = append(out, f)
	}
	return out
}
