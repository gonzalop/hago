// Package color is homeassistant/util/color.py (with the scaling helpers
// of homeassistant/util/scaling.py it needs): conversions between RGB,
// RGBW, RGBWW, HS(V/B), CIE xy and colour temperatures, the CSS colour
// names and the Hue gamut helpers.
//
// Every formula is ported operation by operation so that float results are
// bit-identical to CPython: products that are added or subtracted are
// wrapped in float64() (which forbids fused multiply-add), Python constant
// expressions such as (1.0 + 0.055) are evaluated in float64 rather than as
// exact Go constants, and round/int/% follow Python's semantics.
//
// Functions that can raise in Python return an *Error carrying the
// Python exception type and message.
package color

import (
	"math"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

// Error is a Python exception raised by a conversion.
type Error struct {
	// Kind is the Python exception type (ValueError, ZeroDivisionError,
	// OverflowError).
	Kind string
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

// ErrUnknownColor is raised by NameToRGB for an unknown colour name.
var ErrUnknownColor = &Error{Kind: "ValueError", Msg: "Unknown color"}

var errZeroDivision = &Error{Kind: "ZeroDivisionError", Msg: "division by zero"}

// XYPoint is a CIE 1931 xy coordinate pair.
type XYPoint struct{ X, Y float64 }

// Gamut is the gamut of a light (GamutType).
type Gamut struct{ Red, Green, Blue XYPoint }

// NameToRGB converts a CSS colour name to RGB (color_name_to_rgb). Spaces
// are ignored and the match is case-insensitive.
func NameToRGB(name string) ([3]int, error) {
	rgb, ok := colors[strings.ToLower(strings.ReplaceAll(name, " ", ""))]
	if !ok {
		return [3]int{}, ErrUnknownColor
	}
	return rgb, nil
}

// roundInt is Python's round(x) for a float: banker's rounding to int.
func roundInt(x float64) int { return int(math.RoundToEven(x)) }

// pyMod is Python's float % (the result takes the sign of b).
func pyMod(a, b float64) float64 {
	m := math.Mod(a, b)
	if m != 0 {
		if (b < 0) != (m < 0) {
			m += b
		}
	} else {
		m = math.Copysign(0, b)
	}
	return m
}

// pyFloorDiv is Python's float // (float_floor_div).
func pyFloorDiv(vx, wx float64) float64 {
	mod := math.Mod(vx, wx)
	div := (vx - mod) / wx
	if mod != 0 {
		if (wx < 0) != (mod < 0) {
			div -= 1.0
		}
	}
	if div != 0 {
		fd := math.Floor(div)
		if div-fd > 0.5 {
			fd += 1.0
		}
		return fd
	}
	return math.Copysign(0, vx/wx)
}

// Constants Python folds at compile time with float64 arithmetic.
var (
	one, gammaOff, gammaDiv = 1.0, 0.055, 12.92
	gammaScale              = one + gammaOff // (1.0 + 0.055)
	gammaExp                = 2.4
	invGammaExp             = one / gammaExp // (1.0 / 2.4)
)

// RGBToXY converts RGB to xy (color_RGB_to_xy).
func RGBToXY(r, g, b float64) [2]float64 {
	x, y, _ := RGBToXYBrightness(r, g, b)
	return [2]float64{x, y}
}

// RGBToXYGamut is color_RGB_to_xy with a gamut.
func RGBToXYGamut(r, g, b float64, gamut Gamut) ([2]float64, error) {
	x, y, _, err := RGBToXYBrightnessGamut(r, g, b, gamut)
	return [2]float64{x, y}, err
}

// RGBToXYBrightness converts RGB to xy and a brightness
// (color_RGB_to_xy_brightness).
func RGBToXYBrightness(r, g, b float64) (x, y float64, brightness int) {
	x, y, brightness, _ = rgbToXYBrightness(r, g, b, nil)
	return x, y, brightness
}

// RGBToXYBrightnessGamut is color_RGB_to_xy_brightness with a gamut.
func RGBToXYBrightnessGamut(r, g, b float64, gamut Gamut) (x, y float64, brightness int, err error) {
	return rgbToXYBrightness(r, g, b, &gamut)
}

func gammaCorrect(v float64) float64 {
	if v > 0.04045 {
		return pow((v+gammaOff)/gammaScale, gammaExp)
	}
	return v / gammaDiv
}

func rgbToXYBrightness(iR, iG, iB float64, gamut *Gamut) (float64, float64, int, error) {
	if iR+iG+iB == 0 {
		return 0, 0, 0, nil
	}
	R := iR / 255
	B := iB / 255
	G := iG / 255

	R = gammaCorrect(R)
	G = gammaCorrect(G)
	B = gammaCorrect(B)

	X := float64(float64(R*0.664511)+float64(G*0.154324)) + float64(B*0.162028)
	Y := float64(float64(R*0.283881)+float64(G*0.668433)) + float64(B*0.047685)
	Z := float64(float64(R*0.000088)+float64(G*0.072310)) + float64(B*0.986039)

	if X+Y+Z == 0 {
		return 0, 0, 0, errZeroDivision
	}
	x := X / (X + Y + Z)
	y := Y / (X + Y + Z)

	Y = min(Y, 1)
	brightness := roundInt(Y * 255)

	if gamut != nil {
		in, err := PointInLampsReach([2]float64{x, y}, *gamut)
		if err != nil {
			return 0, 0, 0, err
		}
		if !in {
			p, err := ClosestPointToPoint([2]float64{x, y}, *gamut)
			if err != nil {
				return 0, 0, 0, err
			}
			x, y = p[0], p[1]
		}
	}
	return pyval.Round(x, 3), pyval.Round(y, 3), brightness, nil
}

// XYToRGB converts xy to a normalised RGB (color_xy_to_RGB).
func XYToRGB(x, y float64) [3]int {
	rgb, _ := xyBrightnessToRGB(x, y, 255, nil)
	return rgb
}

// XYToRGBGamut is color_xy_to_RGB with a gamut.
func XYToRGBGamut(x, y float64, gamut Gamut) ([3]int, error) {
	return xyBrightnessToRGB(x, y, 255, &gamut)
}

// XYBrightnessToRGB converts xy and a brightness to RGB
// (color_xy_brightness_to_RGB).
func XYBrightnessToRGB(x, y, brightness float64) [3]int {
	rgb, _ := xyBrightnessToRGB(x, y, brightness, nil)
	return rgb
}

// XYBrightnessToRGBGamut is color_xy_brightness_to_RGB with a gamut.
func XYBrightnessToRGBGamut(x, y, brightness float64, gamut Gamut) ([3]int, error) {
	return xyBrightnessToRGB(x, y, brightness, &gamut)
}

func reverseGamma(x float64) float64 {
	if x <= 0.0031308 {
		return 12.92 * x
	}
	return float64(gammaScale*pow(x, invGammaExp)) - 0.055
}

func xyBrightnessToRGB(vX, vY, ibrightness float64, gamut *Gamut) ([3]int, error) {
	if gamut != nil {
		in, err := PointInLampsReach([2]float64{vX, vY}, *gamut)
		if err != nil {
			return [3]int{}, err
		}
		if !in {
			p, err := ClosestPointToPoint([2]float64{vX, vY}, *gamut)
			if err != nil {
				return [3]int{}, err
			}
			vX, vY = p[0], p[1]
		}
	}
	brightness := ibrightness / 255.0
	if brightness == 0 {
		return [3]int{}, nil
	}
	Y := brightness
	vY = max(vY, 1e-11)

	X := (Y / vY) * vX
	Z := (Y / vY) * float64(float64(1-vX)-vY)

	r := float64(float64(X*1.656492)-float64(Y*0.354851)) - float64(Z*0.255038)
	g := float64(float64(-X*0.707196)+float64(Y*1.655397)) + float64(Z*0.036152)
	b := float64(float64(X*0.051713)-float64(Y*0.121364)) + float64(Z*1.011530)

	c := [3]float64{reverseGamma(r), reverseGamma(g), reverseGamma(b)}
	for i, v := range c {
		c[i] = pyMax(0, v)
	}
	if m := pyMax(pyMax(c[0], c[1]), c[2]); m > 1 {
		for i := range c {
			c[i] /= m
		}
	}
	return [3]int{int(c[0] * 255), int(c[1] * 255), int(c[2] * 255)}, nil
}

// pyMax is Python's max(a, b): b only when it is greater (NaN-safe in the
// same way).
func pyMax(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}

// pyMin is Python's min(a, b).
func pyMin(a, b float64) float64 {
	if b < a {
		return b
	}
	return a
}

// HSBToRGB converts hue (0..360), saturation and brightness (0..1) to
// RGB (color_hsb_to_RGB).
func HSBToRGB(fH, fS, fB float64) [3]int {
	if fS == 0 {
		v := int(fB * 255)
		return [3]int{v, v, v}
	}
	h := pyMod(fH, 360) / 60
	f := h - math.Floor(h)
	p := fB * (1 - fS)
	q := fB * float64(1-float64(fS*f))
	t := fB * float64(1-float64(fS*(1-f)))

	switch int(h) {
	case 0:
		return [3]int{int(fB * 255), int(t * 255), int(p * 255)}
	case 1:
		return [3]int{int(q * 255), int(fB * 255), int(p * 255)}
	case 2:
		return [3]int{int(p * 255), int(fB * 255), int(t * 255)}
	case 3:
		return [3]int{int(p * 255), int(q * 255), int(fB * 255)}
	case 4:
		return [3]int{int(t * 255), int(p * 255), int(fB * 255)}
	case 5:
		return [3]int{int(fB * 255), int(p * 255), int(q * 255)}
	}
	return [3]int{}
}

// rgbToHSV is colorsys.rgb_to_hsv.
func rgbToHSV(r, g, b float64) (h, s, v float64) {
	maxc := pyMax(pyMax(r, g), b)
	minc := pyMin(pyMin(r, g), b)
	rangec := maxc - minc
	v = maxc
	if minc == maxc {
		return 0, 0, v
	}
	s = rangec / maxc
	rc := (maxc - r) / rangec
	gc := (maxc - g) / rangec
	bc := (maxc - b) / rangec
	switch {
	case r == maxc:
		h = bc - gc
	case g == maxc:
		h = 2.0 + rc - bc
	default:
		h = 4.0 + gc - rc
	}
	h = pyMod(h/6.0, 1.0)
	return h, s, v
}

// hsvToRGB is colorsys.hsv_to_rgb.
func hsvToRGB(h, s, v float64) (float64, float64, float64) {
	if s == 0 {
		return v, v, v
	}
	i := math.Trunc(h * 6.0)
	f := h*6.0 - i
	p := v * (1.0 - s)
	q := v * float64(1.0-float64(s*f))
	t := v * float64(1.0-float64(s*(1.0-f)))
	switch int(pyMod(i, 6)) {
	case 0:
		return v, t, p
	case 1:
		return q, v, p
	case 2:
		return p, v, t
	case 3:
		return p, q, v
	case 4:
		return t, p, v
	default:
		return v, p, q
	}
}

// RGBToHSV converts RGB to hue (0..360), saturation and value (0..100),
// rounded to 3 decimals (color_RGB_to_hsv).
func RGBToHSV(r, g, b float64) [3]float64 {
	h, s, v := rgbToHSV(r/255.0, g/255.0, b/255.0)
	return [3]float64{pyval.Round(h*360, 3), pyval.Round(s*100, 3), pyval.Round(v*100, 3)}
}

// RGBToHS converts RGB to hue and saturation (color_RGB_to_hs).
func RGBToHS(r, g, b float64) [2]float64 {
	hsv := RGBToHSV(r, g, b)
	return [2]float64{hsv[0], hsv[1]}
}

// HSVToRGB converts hue (0..360), saturation and value (0..100) to RGB
// (color_hsv_to_RGB).
func HSVToRGB(h, s, v float64) [3]int {
	r, g, b := hsvToRGB(h/360, s/100, v/100)
	return [3]int{roundInt(r * 255), roundInt(g * 255), roundInt(b * 255)}
}

// HSToRGB converts hue and saturation to RGB (color_hs_to_RGB).
func HSToRGB(h, s float64) [3]int { return HSVToRGB(h, s, 100) }

// XYToHS converts xy to hue and saturation (color_xy_to_hs).
func XYToHS(x, y float64) [2]float64 {
	rgb := XYToRGB(x, y)
	return RGBToHS(float64(rgb[0]), float64(rgb[1]), float64(rgb[2]))
}

// XYToHSGamut is color_xy_to_hs with a gamut.
func XYToHSGamut(x, y float64, gamut Gamut) ([2]float64, error) {
	rgb, err := XYToRGBGamut(x, y, gamut)
	if err != nil {
		return [2]float64{}, err
	}
	return RGBToHS(float64(rgb[0]), float64(rgb[1]), float64(rgb[2])), nil
}

// HSToXY converts hue and saturation to xy (color_hs_to_xy).
func HSToXY(h, s float64) [2]float64 {
	rgb := HSToRGB(h, s)
	return RGBToXY(float64(rgb[0]), float64(rgb[1]), float64(rgb[2]))
}

// HSToXYGamut is color_hs_to_xy with a gamut.
func HSToXYGamut(h, s float64, gamut Gamut) ([2]float64, error) {
	rgb := HSToRGB(h, s)
	return RGBToXYGamut(float64(rgb[0]), float64(rgb[1]), float64(rgb[2]), gamut)
}

// MatchMaxScale scales out so that its maximum matches the maximum of in
// (match_max_scale).
func MatchMaxScale(in, out []float64) []int {
	maxIn := in[0]
	for _, v := range in[1:] {
		maxIn = pyMax(maxIn, v)
	}
	maxOut := out[0]
	for _, v := range out[1:] {
		maxOut = pyMax(maxOut, v)
	}
	factor := 0.0
	if maxOut != 0 {
		factor = maxIn / maxOut
	}
	res := make([]int, len(out))
	for i, v := range out {
		res[i] = roundInt(v * factor)
	}
	return res
}

// RGBToRGBW converts RGB to RGBW (color_rgb_to_rgbw).
func RGBToRGBW(r, g, b float64) [4]int {
	w := pyMin(pyMin(r, g), b)
	s := MatchMaxScale([]float64{r, g, b}, []float64{r - w, g - w, b - w, w})
	return [4]int{s[0], s[1], s[2], s[3]}
}

// RGBWToRGB converts RGBW to RGB (color_rgbw_to_rgb).
func RGBWToRGB(r, g, b, w float64) [3]int {
	s := MatchMaxScale([]float64{r, g, b, w}, []float64{r + w, g + w, b + w})
	return [3]int{s[0], s[1], s[2]}
}

// RGBToRGBWW converts RGB to RGBWW for a light whose white channels span
// minKelvin..maxKelvin (color_rgb_to_rgbww).
func RGBToRGBWW(r, g, b, minKelvin, maxKelvin float64) ([5]int, error) {
	maxMireds, err := KelvinToMired(minKelvin)
	if err != nil {
		return [5]int{}, err
	}
	minMireds, err := KelvinToMired(maxKelvin)
	if err != nil {
		return [5]int{}, err
	}
	miredRange := maxMireds - minMireds
	midpoint := float64(minMireds) + float64(miredRange)/2
	k, err := MiredToKelvin(midpoint)
	if err != nil {
		return [5]int{}, err
	}
	w := TemperatureToRGB(float64(k))
	ratio := func(c, wc float64) float64 {
		if wc != 0 {
			return c / wc
		}
		return 0
	}
	white := pyMin(pyMin(ratio(r, w[0]), ratio(g, w[1])), ratio(b, w[2]))
	ww := float64(roundInt(white * 255))
	s := MatchMaxScale([]float64{r, g, b}, []float64{
		r - float64(w[0]*white), g - float64(w[1]*white), b - float64(w[2]*white), ww, ww,
	})
	return [5]int{s[0], s[1], s[2], s[3], s[4]}, nil
}

// RGBWWToRGB converts RGBWW to RGB for a light whose white channels span
// minKelvin..maxKelvin (color_rgbww_to_rgb).
func RGBWWToRGB(r, g, b, cw, ww, minKelvin, maxKelvin float64) ([3]int, error) {
	maxMireds, err := KelvinToMired(minKelvin)
	if err != nil {
		return [3]int{}, err
	}
	minMireds, err := KelvinToMired(maxKelvin)
	if err != nil {
		return [3]int{}, err
	}
	miredRange := maxMireds - minMireds
	ctRatio := 0.5
	if cw+ww != 0 {
		ctRatio = ww / (cw + ww)
	}
	mired := float64(minMireds) + float64(ctRatio*float64(miredRange))
	k := 0.0
	if mired != 0 {
		ki, err := MiredToKelvin(mired)
		if err != nil {
			return [3]int{}, err
		}
		k = float64(ki)
	}
	w := TemperatureToRGB(k)
	white := pyMax(cw, ww) / 255
	s := MatchMaxScale([]float64{r, g, b, cw, ww}, []float64{
		r + float64(w[0]*white), g + float64(w[1]*white), b + float64(w[2]*white),
	})
	return [3]int{s[0], s[1], s[2]}, nil
}

// RGBToHex returns the lower-case hex string of RGB (color_rgb_to_hex).
func RGBToHex(r, g, b int) string {
	h := func(v int) string {
		s := strconv.FormatInt(int64(v), 16)
		if len(s) < 2 && v >= 0 {
			s = "0" + s
		}
		return s
	}
	return h(r) + h(g) + h(b)
}

// RGBHexToRGBList splits a hex colour string in three equal parts and
// parses each (rgb_hex_to_rgb_list).
func RGBHexToRGBList(hex string) ([]int, error) {
	n := len(hex) / 3
	if n == 0 {
		return nil, &Error{Kind: "ValueError", Msg: "range() arg 3 must not be zero"}
	}
	var out []int
	for i := 0; i < len(hex); i += n {
		part := hex[i:min(i+n, len(hex))]
		v, err := strconv.ParseInt(part, 16, 64)
		if err != nil {
			return nil, &Error{Kind: "ValueError", Msg: "invalid literal for int() with base 16: " + pyval.Repr(part)}
		}
		out = append(out, int(v))
	}
	return out, nil
}

// TemperatureToHS converts a colour temperature in Kelvin to hue and
// saturation (color_temperature_to_hs).
func TemperatureToHS(kelvin float64) [2]float64 {
	c := TemperatureToRGB(kelvin)
	return RGBToHS(c[0], c[1], c[2])
}

// TemperatureToRGB converts a colour temperature in Kelvin to (unrounded)
// RGB using Tanner Helland's approximation (color_temperature_to_rgb).
// Kelvin is clamped to 1000..40000.
func TemperatureToRGB(kelvin float64) [3]float64 {
	if kelvin < 1000 {
		kelvin = 1000
	} else if kelvin > 40000 {
		kelvin = 40000
	}
	t := kelvin / 100.0
	return [3]float64{getRed(t), getGreen(t), getBlue(t)}
}

// TemperatureToRGBWW converts a colour temperature to RGBWW (all colour
// in the two white channels) for a light spanning minKelvin..maxKelvin
// (color_temperature_to_rgbww).
func TemperatureToRGBWW(temperature, brightness, minKelvin, maxKelvin float64) ([5]int, error) {
	maxMireds, err := KelvinToMired(minKelvin)
	if err != nil {
		return [5]int{}, err
	}
	minMireds, err := KelvinToMired(maxKelvin)
	if err != nil {
		return [5]int{}, err
	}
	t, err := KelvinToMired(pyMin(pyMax(temperature, minKelvin), maxKelvin))
	if err != nil {
		return [5]int{}, err
	}
	miredRange := maxMireds - minMireds
	if miredRange == 0 {
		return [5]int{0, 0, 0, 0, int(brightness)}, nil
	}
	cold := (float64(maxMireds-t) / float64(miredRange)) * brightness
	warm := brightness - cold
	return [5]int{0, 0, 0, roundInt(cold), roundInt(warm)}, nil
}

// RGBWWToColorTemperature converts the white channels of RGBWW to a
// colour temperature and brightness (rgbww_to_color_temperature).
func RGBWWToColorTemperature(rgbww [5]float64, minKelvin, maxKelvin float64) (kelvin, brightness int, err error) {
	return WhiteLevelsToColorTemperature(rgbww[3], rgbww[4], minKelvin, maxKelvin)
}

// WhiteLevelsToColorTemperature converts cold and warm white levels to a
// colour temperature and brightness (_white_levels_to_color_temperature).
// With both levels 0 it returns minKelvin truncated as Python returns the
// argument unchanged.
func WhiteLevelsToColorTemperature(cold, warm, minKelvin, maxKelvin float64) (kelvin, brightness int, err error) {
	maxMireds, err := KelvinToMired(minKelvin)
	if err != nil {
		return 0, 0, err
	}
	minMireds, err := KelvinToMired(maxKelvin)
	if err != nil {
		return 0, 0, err
	}
	b := warm/255 + cold/255
	if b == 0 {
		return int(minKelvin), 0, nil
	}
	k, err := MiredToKelvin(float64((cold/255/b)*float64(minMireds-maxMireds)) + float64(maxMireds))
	if err != nil {
		return 0, 0, err
	}
	return k, min(255, roundInt(b*255)), nil
}

// XYToTemperature converts xy to a colour temperature in Kelvin with
// McCamy's approximation (color_xy_to_temperature).
func XYToTemperature(x, y float64) (int, error) {
	d := 0.1858 - y
	if d == 0 {
		return 0, errZeroDivision
	}
	n := (x - 0.3320) / d
	n3, err := powInt(n, 3)
	if err != nil {
		return 0, err
	}
	n2, err := powInt(n, 2)
	if err != nil {
		return 0, err
	}
	cct := float64(float64(float64(437*n3)+float64(3601*n2))+float64(6861*n)) + 5517
	if math.IsInf(cct, 0) {
		return 0, &Error{Kind: "OverflowError", Msg: "cannot convert float infinity to integer"}
	}
	return int(cct), nil
}

func getRed(t float64) float64 {
	if t <= 66 {
		return 255
	}
	return clamp(329.698727446 * pow(t-60, -0.1332047592))
}

func getGreen(t float64) float64 {
	var g float64
	if t <= 66 {
		g = float64(99.4708025861*log(t)) - 161.1195681661
	} else {
		g = 288.1221695283 * pow(t-60, -0.0755148492)
	}
	return clamp(g)
}

func getBlue(t float64) float64 {
	if t >= 66 {
		return 255
	}
	if t <= 19 {
		return 0
	}
	return clamp(float64(138.5177312231*log(t-10)) - 305.0447927307)
}

func clamp(c float64) float64 { return pyMin(pyMax(c, 0), 255) }

// MiredToKelvin converts mireds to Kelvin (color_temperature_mired_to_kelvin).
func MiredToKelvin(mired float64) (int, error) {
	if mired == 0 {
		return 0, errZeroDivision
	}
	return int(math.Floor(1000000 / mired)), nil
}

// KelvinToMired converts Kelvin to mireds (color_temperature_kelvin_to_mired).
func KelvinToMired(kelvin float64) (int, error) { return MiredToKelvin(kelvin) }

// CrossProduct is the cross product of two points (cross_product).
func CrossProduct(p1, p2 XYPoint) float64 {
	return float64(p1.X*p2.Y) - float64(p1.Y*p2.X)
}

// DistanceBetweenTwoPoints is the euclidean distance
// (get_distance_between_two_points).
func DistanceBetweenTwoPoints(one, two XYPoint) float64 {
	dx := one.X - two.X
	dy := one.Y - two.Y
	return math.Sqrt(float64(dx*dx) + float64(dy*dy))
}

// ClosestPointToLine finds the point of segment AB closest to P
// (get_closest_point_to_line).
func ClosestPointToLine(a, b, p XYPoint) (XYPoint, error) {
	ap := XYPoint{p.X - a.X, p.Y - a.Y}
	ab := XYPoint{b.X - a.X, b.Y - a.Y}
	ab2 := float64(ab.X*ab.X) + float64(ab.Y*ab.Y)
	apAB := float64(ap.X*ab.X) + float64(ap.Y*ab.Y)
	if ab2 == 0 {
		return XYPoint{}, errZeroDivision
	}
	t := apAB / ab2
	if t < 0 {
		t = 0
	} else if t > 1 {
		t = 1
	}
	return XYPoint{a.X + float64(ab.X*t), a.Y + float64(ab.Y*t)}, nil
}

// ClosestPointToPoint finds the closest colour within the gamut
// (get_closest_point_to_point).
func ClosestPointToPoint(xy [2]float64, gamut Gamut) ([2]float64, error) {
	p := XYPoint{xy[0], xy[1]}
	pAB, err := ClosestPointToLine(gamut.Red, gamut.Green, p)
	if err != nil {
		return [2]float64{}, err
	}
	pAC, err := ClosestPointToLine(gamut.Blue, gamut.Red, p)
	if err != nil {
		return [2]float64{}, err
	}
	pBC, err := ClosestPointToLine(gamut.Green, gamut.Blue, p)
	if err != nil {
		return [2]float64{}, err
	}
	dAB := DistanceBetweenTwoPoints(p, pAB)
	dAC := DistanceBetweenTwoPoints(p, pAC)
	dBC := DistanceBetweenTwoPoints(p, pBC)
	lowest, closest := dAB, pAB
	if dAC < lowest {
		lowest, closest = dAC, pAC
	}
	if dBC < lowest {
		closest = pBC
	}
	return [2]float64{closest.X, closest.Y}, nil
}

// PointInLampsReach reports whether xy is inside the gamut
// (check_point_in_lamps_reach).
func PointInLampsReach(xy [2]float64, gamut Gamut) (bool, error) {
	v1 := XYPoint{gamut.Green.X - gamut.Red.X, gamut.Green.Y - gamut.Red.Y}
	v2 := XYPoint{gamut.Blue.X - gamut.Red.X, gamut.Blue.Y - gamut.Red.Y}
	q := XYPoint{xy[0] - gamut.Red.X, xy[1] - gamut.Red.Y}
	d := CrossProduct(v1, v2)
	if d == 0 {
		return false, errZeroDivision
	}
	s := CrossProduct(q, v2) / d
	t := CrossProduct(v1, q) / d
	return s >= 0 && t >= 0 && s+t <= 1, nil
}

// ValidGamut reports whether the gamut is a proper triangle inside the
// unit square (check_valid_gamut).
func ValidGamut(gamut Gamut) bool {
	v1 := XYPoint{gamut.Green.X - gamut.Red.X, gamut.Green.Y - gamut.Red.Y}
	v2 := XYPoint{gamut.Blue.X - gamut.Red.X, gamut.Blue.Y - gamut.Red.Y}
	notOnLine := CrossProduct(v1, v2) > 0.0001
	in := func(p XYPoint) bool { return 0 <= p.X && p.X <= 1 && 0 <= p.Y && p.Y <= 1 }
	return notOnLine && in(gamut.Red) && in(gamut.Green) && in(gamut.Blue)
}

// BrightnessToValue converts a brightness (1..255) to a value of the
// range (brightness_to_value).
func BrightnessToValue(lowHigh [2]float64, brightness float64) float64 {
	return ScaleToRangedValue([2]float64{1, 255}, lowHigh, brightness)
}

// ValueToBrightness converts a value of the range to a brightness clamped
// to 1..255 (value_to_brightness).
func ValueToBrightness(lowHigh [2]float64, value float64) int {
	return min(255, max(1, roundInt(ScaleToRangedValue(lowHigh, [2]float64{1, 255}, value))))
}

// ScaleRangedValueToIntRange converts a value from one range to another,
// truncating (scaling.scale_ranged_value_to_int_range).
func ScaleRangedValueToIntRange(source, target [2]float64, value float64) int {
	so := source[0] - 1
	to := target[0] - 1
	return int(pyFloorDiv((value-so)*StatesInRange(target), StatesInRange(source)) + to)
}

// ScaleToRangedValue converts a value from one range to another
// (scaling.scale_to_ranged_value).
func ScaleToRangedValue(source, target [2]float64, value float64) float64 {
	so := source[0] - 1
	to := target[0] - 1
	return float64(float64((value-so)*StatesInRange(target))/StatesInRange(source)) + to
}

// StatesInRange is the number of states in a range (scaling.states_in_range).
func StatesInRange(r [2]float64) float64 { return r[1] - r[0] + 1 }

// IntStatesInRange is the integer number of states in a range
// (scaling.int_states_in_range).
func IntStatesInRange(r [2]float64) int { return int(StatesInRange(r)) }
