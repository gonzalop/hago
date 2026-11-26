package wyzeapi

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"sync"

	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wyze"
)

const (
	effectSunMatch = "sun match"
	effectShadow   = "shadow"
	effectLeap     = "leap"
	effectFlicker  = "flicker"
)

func (h *hub) setupLights(ctx context.Context, p *entity.Platform) error {
	h.mu.Lock()
	bulbs := append([]wyze.Bulb(nil), h.bulbs...)
	cams := append([]wyze.Camera(nil), h.cameras...)
	h.mu.Unlock()

	var ents []entity.Entity

	for _, b := range bulbs {
		e := newWyzeBulbLight(h, b)
		h.mu.Lock()
		h.bulbEnts[b.MAC] = e
		h.mu.Unlock()
		ents = append(ents, e)
	}

	for _, cam := range cams {
		dongle := fmt.Sprint(cam.DeviceParams["dongle_product_model"])
		var lightType string
		switch {
		case cam.ProductModel == "HL_BC":
			lightType = "bulbcam"
		case (cam.ProductModel == "WYZE_CAKP2JFUS" && dongle == "HL_CFL") ||
			cam.ProductModel == "LD_CFP" || cam.ProductModel == "HL_CFL2":
			lightType = "floodlight"
		case (cam.ProductModel == "WYZE_CAKP2JFUS" || cam.ProductModel == "HL_CAM4") &&
			dongle == "HL_CAM3SS":
			lightType = "lampsocket"
		case cam.ProductModel == "AN_RSCW":
			lightType = "spotlight"
		}
		if lightType != "" {
			fl := newWyzeCameraFloodlight(h, cam, lightType)
			h.addCameraListener(cam.MAC, fl.applyCamera)
			ents = append(ents, fl)
		}
	}

	if len(ents) == 0 {
		return nil
	}
	return p.AddEntities(ctx, ents, false, nil)
}

// --- Wyze Bulb / Mesh Light / Lightstrip ---

type wyzeBulbLight struct {
	light.Entity
	hub *hub
	mu  sync.Mutex
	dev wyze.Bulb
}

func newWyzeBulbLight(h *hub, dev wyze.Bulb) *wyzeBulbLight {
	l := &wyzeBulbLight{hub: h, dev: dev}
	uid := dev.MAC
	name := dev.Nickname
	l.Attr.UniqueID = &uid
	l.Attr.Name = entity.Set(&name)
	l.Attr.ShouldPoll = entity.Set(false)
	l.Attr.Available = entity.Set(dev.Available)
	l.Attr.DeviceInfo = standardDeviceInfo(dev.MAC, dev.Nickname, dev.ProductModel, true)
	feat := int64(light.FeatureEffect)
	l.Attr.SupportedFeatures = &feat

	minK := int64(2700)
	maxK := int64(6500)
	dt := dev.Type()
	if dt == wyze.DeviceTypeMeshLight || dt == wyze.DeviceTypeLightStrip {
		minK = 1800
		l.AttrSupportedColorModes = []string{light.ColorModeColorTemp, light.ColorModeHS}
	} else {
		l.AttrSupportedColorModes = []string{light.ColorModeColorTemp}
	}
	l.AttrMinColorTempKelvin = &minK
	l.AttrMaxColorTempKelvin = &maxK

	if dt == wyze.DeviceTypeLightStrip {
		l.AttrEffectList = []string{effectShadow, effectLeap, effectFlicker, effectSunMatch}
	} else {
		l.AttrEffectList = []string{effectSunMatch}
	}

	l.syncLocked(dev)
	return l
}

func (l *wyzeBulbLight) syncLocked(b wyze.Bulb) {
	l.Attr.Available = entity.Set(b.Available)
	on := b.On
	l.AttrIsOn = &on
	bri := int64(math.Round(float64(b.Brightness) * 2.55))
	l.AttrBrightness = &bri
	ct := int64(b.ColorTemp)
	l.AttrColorTempKelvin = &ct

	dt := b.Type()
	cm := light.ColorModeColorTemp
	if dt != wyze.DeviceTypeLight && b.ColorMode != "2" {
		cm = light.ColorModeHS
	}
	l.AttrColorMode = &cm

	if len(b.Color) == 6 {
		if hs, ok := hexToHS(b.Color); ok {
			l.AttrHSColor = &hs
		}
	}

	extras := deviceParamsExtraAttrs(b.DeviceParams)
	_ = extras.Set("Sun Match", b.SunMatch)
	localCtrl := l.hub != nil && l.hub.client != nil && l.hub.client.UsesLocalBulbControl(b)
	_ = extras.Set("local_control", localCtrl)
	if dt == wyze.DeviceTypeLightStrip && b.ColorMode == "3" {
		switch b.Effects {
		case "1":
			_ = extras.Set("effect_mode", "Shadow")
		case "2":
			_ = extras.Set("effect_mode", "Leap")
		case "3":
			_ = extras.Set("effect_mode", "Flicker")
		}
	}
	if dt == wyze.DeviceTypeMeshLight || dt == wyze.DeviceTypeLightStrip {
		switch b.ColorMode {
		case "1":
			_ = extras.Set("mode", "Color")
		case "2":
			_ = extras.Set("mode", "White")
		case "3":
			_ = extras.Set("mode", "Effect")
		}
	}
	l.Attr.ExtraStateAttributes = entity.Set(extras)
}

func (l *wyzeBulbLight) applyBulb(b wyze.Bulb) {
	l.mu.Lock()
	l.dev = b
	l.mu.Unlock()
	l.Mutate(func() {
		l.syncLocked(b)
	})
	writeStateIfAdded(l)
}

func (l *wyzeBulbLight) TurnOn(ctx context.Context, params *pyval.Dict) error {
	l.mu.Lock()
	b := l.dev
	l.mu.Unlock()

	dt := b.Type()
	var opts []wyze.PIDPair

	if params != nil {
		if rawBri, ok := params.GetStr(light.AttrBrightness); ok && rawBri != nil {
			if bri, ok := pyFloat(rawBri); ok {
				pct := int(math.Round((bri / 255.0) * 100.0))
				opts = append(opts, wyze.CreatePIDPair(wyze.PropBrightness, strconv.Itoa(pct)))
				b.Brightness = pct
			}
		}

		_, hasCT := params.GetStr(light.AttrColorTempKelvin)
		_, hasHS := params.GetStr(light.AttrHSColor)
		if b.SunMatch && (hasCT || hasHS) {
			opts = append(opts, wyze.CreatePIDPair(wyze.PropSunMatch, "0"))
			b.SunMatch = false
		}

		if rawCT, ok := params.GetStr(light.AttrColorTempKelvin); ok && rawCT != nil {
			if ct, ok := pyFloat(rawCT); ok {
				ctInt := int(math.Round(ct))
				opts = append(opts, wyze.CreatePIDPair(wyze.PropColorTemp, strconv.Itoa(ctInt)))
				if dt == wyze.DeviceTypeMeshLight || dt == wyze.DeviceTypeLightStrip {
					opts = append(opts, wyze.CreatePIDPair(wyze.PropColorMode, "2"))
					b.ColorMode = "2"
				}
				b.ColorTemp = ctInt
			}
		}

		if rawHS, ok := params.GetStr(light.AttrHSColor); ok && rawHS != nil &&
			(dt == wyze.DeviceTypeMeshLight || dt == wyze.DeviceTypeLightStrip) {
			if hVal, sVal, ok := pyPairFloat(rawHS); ok {
				hex := hsToHex(hVal, sVal)
				opts = append(opts,
					wyze.CreatePIDPair(wyze.PropColor, hex),
					wyze.CreatePIDPair(wyze.PropColorMode, "1"),
				)
				b.Color = hex
				b.ColorMode = "1"
			}
		}

		if rawEff, ok := params.GetStr(light.AttrEffect); ok && rawEff != nil {
			eff := fmt.Sprint(rawEff)
			if eff == effectSunMatch {
				opts = append(opts, wyze.CreatePIDPair(wyze.PropSunMatch, "1"))
				b.SunMatch = true
			} else {
				opts = append(opts, wyze.CreatePIDPair(wyze.PropColorMode, "3"))
				b.ColorMode = "3"
				switch eff {
				case effectShadow:
					opts = append(opts, wyze.CreatePIDPair(wyze.PropLightstripEffects, "1"))
					b.Effects = "1"
				case effectLeap:
					opts = append(opts, wyze.CreatePIDPair(wyze.PropLightstripEffects, "2"))
					b.Effects = "2"
				case effectFlicker:
					opts = append(opts, wyze.CreatePIDPair(wyze.PropLightstripEffects, "3"))
					b.Effects = "3"
				}
			}
		}
	}

	if err := l.hub.client.TurnOnBulb(ctx, b, opts...); err != nil {
		return err
	}
	b.On = true
	l.applyBulb(b)
	return nil
}

func (l *wyzeBulbLight) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	l.mu.Lock()
	b := l.dev
	l.mu.Unlock()
	if err := l.hub.client.TurnOffBulb(ctx, b); err != nil {
		return err
	}
	b.On = false
	l.applyBulb(b)
	return nil
}

// --- Camera Floodlight / Spotlight / Lamp Socket / Bulb Cam Light ---

type wyzeCameraFloodlight struct {
	light.Entity
	hub       *hub
	lightType string
	mu        sync.Mutex
	dev       wyze.Camera
}

func newWyzeCameraFloodlight(h *hub, cam wyze.Camera, lightType string) *wyzeCameraFloodlight {
	fl := &wyzeCameraFloodlight{hub: h, dev: cam, lightType: lightType}
	uid := cam.MAC + "-" + lightType
	fl.Attr.UniqueID = &uid

	suffix := map[string]string{
		"lampsocket": "Lamp Socket",
		"floodlight": "Floodlight",
		"spotlight":  "Spotlight",
		"bulbcam":    "Light",
	}[lightType]
	if suffix == "" {
		suffix = "Light"
	}
	name := cam.Nickname + " " + suffix
	fl.Attr.Name = entity.Set(&name)

	icon := map[string]string{
		"lampsocket": "mdi:lightbulb",
		"floodlight": "mdi:track-light",
		"spotlight":  "mdi:spotlight",
		"bulbcam":    "mdi:lightbulb",
	}[lightType]
	if icon == "" {
		icon = "mdi:lightbulb"
	}
	fl.Attr.Icon = entity.Set(&icon)
	fl.Attr.ShouldPoll = entity.Set(false)
	fl.Attr.Available = entity.Set(cam.Available)
	fl.Attr.DeviceInfo = standardDeviceInfo(cam.MAC, cam.Nickname, cam.ProductModel, true)
	cm := light.ColorModeOnOff
	fl.AttrColorMode = &cm
	fl.AttrSupportedColorModes = []string{light.ColorModeOnOff}
	on := cam.Floodlight
	fl.AttrIsOn = &on
	return fl
}

func (fl *wyzeCameraFloodlight) applyCamera(cam wyze.Camera) {
	fl.mu.Lock()
	fl.dev = cam
	fl.mu.Unlock()
	fl.Mutate(func() {
		fl.Attr.Available = entity.Set(cam.Available)
		on := cam.Floodlight
		fl.AttrIsOn = &on
	})
	writeStateIfAdded(fl)
}

func (fl *wyzeCameraFloodlight) TurnOn(ctx context.Context, _ *pyval.Dict) error {
	fl.mu.Lock()
	cam := fl.dev
	fl.mu.Unlock()
	if err := fl.hub.client.CameraFloodlightOn(ctx, cam); err != nil {
		return err
	}
	cam.Floodlight = true
	fl.applyCamera(cam)
	return nil
}

func (fl *wyzeCameraFloodlight) TurnOff(ctx context.Context, _ *pyval.Dict) error {
	fl.mu.Lock()
	cam := fl.dev
	fl.mu.Unlock()
	if err := fl.hub.client.CameraFloodlightOff(ctx, cam); err != nil {
		return err
	}
	cam.Floodlight = false
	fl.applyCamera(cam)
	return nil
}

// --- Color & value helpers ---

func pyFloat(v any) (float64, bool) {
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

func pyPairFloat(v any) (float64, float64, bool) {
	switch seq := v.(type) {
	case *pyval.List:
		if len(seq.Items) >= 2 {
			a, ok1 := pyFloat(seq.Items[0])
			b, ok2 := pyFloat(seq.Items[1])
			return a, b, ok1 && ok2
		}
	case pyval.Tuple:
		if len(seq) >= 2 {
			a, ok1 := pyFloat(seq[0])
			b, ok2 := pyFloat(seq[1])
			return a, b, ok1 && ok2
		}
	case []any:
		if len(seq) >= 2 {
			a, ok1 := pyFloat(seq[0])
			b, ok2 := pyFloat(seq[1])
			return a, b, ok1 && ok2
		}
	}
	return 0, 0, false
}

func hexToHS(hexStr string) ([2]float64, bool) {
	if len(hexStr) != 6 {
		return [2]float64{}, false
	}
	rv, err1 := strconv.ParseUint(hexStr[0:2], 16, 8)
	gv, err2 := strconv.ParseUint(hexStr[2:4], 16, 8)
	bv, err3 := strconv.ParseUint(hexStr[4:6], 16, 8)
	if err1 != nil || err2 != nil || err3 != nil {
		return [2]float64{}, false
	}
	r := float64(rv) / 255.0
	g := float64(gv) / 255.0
	b := float64(bv) / 255.0
	maxC := math.Max(r, math.Max(g, b))
	minC := math.Min(r, math.Min(g, b))
	delta := maxC - minC

	var h, s float64
	if maxC > 0 {
		s = (delta / maxC) * 100.0
	}
	if delta > 0 {
		switch maxC {
		case r:
			h = 60.0 * math.Mod((g-b)/delta, 6.0)
		case g:
			h = 60.0 * ((b-r)/delta + 2.0)
		case b:
			h = 60.0 * ((r-g)/delta + 4.0)
		}
		if h < 0 {
			h += 360.0
		}
	}
	return [2]float64{math.Round(h*1000) / 1000, math.Round(s*1000) / 1000}, true
}

func hsToHex(h, s float64) string {
	s /= 100.0
	c := s
	x := c * (1.0 - math.Abs(math.Mod(h/60.0, 2.0)-1.0))
	m := 1.0 - c
	var r1, g1, b1 float64
	switch {
	case h < 60:
		r1, g1, b1 = c, x, 0
	case h < 120:
		r1, g1, b1 = x, c, 0
	case h < 180:
		r1, g1, b1 = 0, c, x
	case h < 240:
		r1, g1, b1 = 0, x, c
	case h < 300:
		r1, g1, b1 = x, 0, c
	default:
		r1, g1, b1 = c, 0, x
	}
	r := uint8(math.Round((r1 + m) * 255.0))
	g := uint8(math.Round((g1 + m) * 255.0))
	b := uint8(math.Round((b1 + m) * 255.0))
	return fmt.Sprintf("%02x%02x%02x", r, g, b)
}
