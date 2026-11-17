// Package units ports homeassistant/util/unit_conversion.py (the unit
// converters), homeassistant/util/unit_system.py (the metric and US
// customary unit systems) and the UnitOf* constants of homeassistant/const.py.
//
// Units are *string: nil is Python's None, which some converters accept.
// Every formula is ported operation by operation in float64 so results are
// bit-identical to CPython; explicit float64() conversions keep the compiler
// from fusing a multiply and an add.
package units

import (
	"fmt"
	"math"
	"math/big"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// Distance conversion constants.
var (
	mmToM           = 0.001
	cmToM           = 0.01
	kmToM           = 1000.0
	inToM           = 0.0254
	footToM         = inToM * 12
	yardToM         = footToM * 3
	mileToM         = yardToM * 1760
	nauticalMileToM = 1852.0
)

// Area constants to square meters.
var (
	cm2ToM2     = cmToM * cmToM // _CM_TO_M**2
	mm2ToM2     = mmToM * mmToM
	km2ToM2     = 1000.0 * 1000 // int
	in2ToM2     = inToM * inToM
	ft2ToM2     = footToM * footToM
	yd2ToM2     = yardToM * yardToM
	mi2ToM2     = mileToM * mileToM
	acreToM2    = 66 * 660 * ft2ToM2 // (66 * 660) is an int product
	hectareToM2 = 100.0 * 100
)

// Duration conversion constants (ints in Python).
const (
	minToSec   = 60
	hrsToMin   = 60
	hrsToSecs  = hrsToMin * minToSec
	daysToHrs  = 24
	daysToSecs = daysToHrs * hrsToSecs
)

// Energy, mass, pressure, volume and gas constants.
var (
	whToJ       = 3600.0
	whToCal     = whToJ / 4.184
	whToThermUS = whToJ / 1.054804e8

	poundToG = 453.59237
	ounceToG = poundToG / 16
	stoneToG = poundToG * 14

	standardGravity = 9.80665
	mercuryDensity  = 13.5951
	inH2OToPa       = 249.0889083333348

	lToCubicMeter  = 0.001
	mlToCubicMeter = 0.001 * lToCubicMeter
	// 231 * pow(_IN_TO_M, 3): CPython's pow is correctly rounded here,
	// unlike two float multiplications.
	gallonToCubicMeter      = 231 * pow3(inToM)
	fluidOunceToCubicMeter  = gallonToCubicMeter / 128
	cubicFootToCubicMeter   = pow3(footToM)
	idealGasConstant        = 8.31446261815324
	ambientTemperature      = 293.15
	ambientPressure         = 101325.0
	ambientIdealGasMolarVol = idealGasConstant * ambientTemperature / ambientPressure

	carbonMonoxideMolarMass   = 28.01
	glucoseMolarMass          = 180.16
	nitrogenDioxideMolarMass  = 46.0055
	nitrogenMonoxideMolarMass = 30.0061
	ozoneMolarMass            = 48.00
	sulphurDioxideMolarMass   = 64.066

	picocuriesPerLiterToBqPerM3 = 37.0
)

// pow3 is the correctly rounded x**3 (glibc's pow for an integer power).
func pow3(x float64) float64 {
	b := new(big.Float).SetPrec(200).SetFloat64(x)
	b.Mul(b, new(big.Float).SetFloat64(x))
	b.Mul(b, new(big.Float).SetFloat64(x))
	f, _ := b.Float64()
	return f
}

// pow15 is the correctly rounded x**1.5 for x >= 0: sqrt(x³) computed
// exactly then rounded once.
func pow15(x float64) float64 {
	if x == 0 || math.IsInf(x, 1) || math.IsNaN(x) {
		return math.Pow(x, 1.5)
	}
	b := new(big.Float).SetPrec(400).SetFloat64(x)
	b.Mul(b, new(big.Float).SetFloat64(x))
	b.Mul(b, new(big.Float).SetFloat64(x))
	b.Sqrt(b)
	f, _ := b.Float64()
	return f
}

type kind uint8

const (
	kindBase kind = iota
	kindSpeed
	kindTemperature
)

// Converter is one of HA's unit converter classes.
type Converter struct {
	// Name is the Python class name.
	Name string
	// UnitClass is UNIT_CLASS.
	UnitClass string
	// ValidUnits is VALID_UNITS.
	ValidUnits []*string
	ratios     map[string]float64
	order      []*string
	inverses   map[string]bool
	valid      map[string]bool
	kind       kind
}

// U returns a unit pointer.
//
//go:fix inline
func U(s string) *string { return new(s) }

func key(u *string) string {
	if u == nil {
		return "\x00None"
	}
	return *u
}

// Str is str() of a unit (None for nil).
func Str(u *string) string {
	if u == nil {
		return "None"
	}
	return *u
}

type ratio struct {
	unit *string
	r    float64
}

func newConverter(name, class string, k kind, ratios []ratio, valid []*string, inverses ...string) *Converter {
	c := &Converter{Name: name, UnitClass: class, kind: k, ValidUnits: valid,
		ratios: map[string]float64{}, inverses: map[string]bool{}, valid: map[string]bool{}}
	for _, r := range ratios {
		c.ratios[key(r.unit)] = r.r
		c.order = append(c.order, r.unit)
	}
	for _, u := range valid {
		c.valid[key(u)] = true
	}
	for _, u := range inverses {
		c.inverses[u] = true
	}
	return c
}

// Units returns the keys of _UNIT_CONVERSION, in order.
func (c *Converter) Units() []*string { return c.order }

// Ratio returns the _UNIT_CONVERSION ratio of a unit.
func (c *Converter) Ratio(u *string) (float64, bool) {
	r, ok := c.ratios[key(u)]
	return r, ok
}

// IsValid reports whether u is in VALID_UNITS.
func (c *Converter) IsValid(u *string) bool { return c.valid[key(u)] }

func (c *Converter) notRecognized(u *string) error {
	return &core.HomeAssistantError{Msg: fmt.Sprintf("%s is not a recognized %s unit.", Str(u), c.UnitClass)}
}

func eq(a, b *string) bool { return a == b || (a != nil && b != nil && *a == *b) }

// fromToRatio is _get_from_to_ratio.
func (c *Converter) fromToRatio(from, to *string) (float64, float64, error) {
	f, ok := c.ratios[key(from)]
	if !ok {
		return 0, 0, c.notRecognized(from)
	}
	t, ok := c.ratios[key(to)]
	if !ok {
		return 0, 0, c.notRecognized(to)
	}
	return f, t, nil
}

// AreInverses is _are_unit_inverses.
func (c *Converter) AreInverses(from, to *string) bool {
	return (from != nil && c.inverses[*from]) != (to != nil && c.inverses[*to])
}

// Convert converts value from one unit to another (convert).
func (c *Converter) Convert(value float64, from, to *string) (float64, error) {
	fn, err := c.Factory(from, to)
	if err != nil {
		return 0, err
	}
	return fn(value)
}

// Func converts a value; it fails where Python raises (ZeroDivisionError
// converting 0 between inverse units).
type Func func(float64) (float64, error)

func identity(v float64) (float64, error) { return v, nil }

func plain(fn func(float64) float64) Func {
	return func(v float64) (float64, error) { return fn(v), nil }
}

// ErrZeroDivision is Python's ZeroDivisionError("division by zero").
var ErrZeroDivision = pyval.Errorf("ZeroDivisionError", "division by zero")

// Factory returns a function converting from one unit to another
// (converter_factory).
func (c *Converter) Factory(from, to *string) (Func, error) {
	if eq(from, to) {
		return identity, nil
	}
	switch c.kind {
	case kindSpeed:
		fn, err := c.speedFactory(from, to)
		if err != nil {
			return nil, err
		}
		return plain(fn), nil
	case kindTemperature:
		fn, err := c.temperatureFactory(from, to)
		if err != nil {
			return nil, err
		}
		return plain(fn), nil
	}
	fr, tr, err := c.fromToRatio(from, to)
	if err != nil {
		return nil, err
	}
	if c.AreInverses(from, to) {
		return func(v float64) (float64, error) {
			if v/fr == 0 {
				return 0, ErrZeroDivision
			}
			return tr / (v / fr), nil
		}, nil
	}
	return plain(func(v float64) float64 { return (v / fr) * tr }), nil
}

// FactoryAllowNone is converter_factory_allow_none: the function accepts
// and returns nil (None).
func (c *Converter) FactoryAllowNone(from, to *string) (func(*float64) *float64, error) {
	if eq(from, to) {
		return func(v *float64) *float64 { return v }, nil
	}
	if c.kind != kindBase {
		var fn func(float64) float64
		var err error
		if c.kind == kindSpeed {
			fn, err = c.speedFactory(from, to)
		} else {
			fn, err = c.temperatureFactory(from, to)
		}
		if err != nil {
			return nil, err
		}
		return func(v *float64) *float64 {
			if v == nil {
				return nil
			}
			r := fn(*v)
			return &r
		}, nil
	}
	fr, tr, err := c.fromToRatio(from, to)
	if err != nil {
		return nil, err
	}
	if c.AreInverses(from, to) {
		return func(v *float64) *float64 {
			if v == nil || *v == 0 {
				return nil
			}
			r := tr / (*v / fr)
			return &r
		}, nil
	}
	return func(v *float64) *float64 {
		if v == nil {
			return nil
		}
		r := (*v / fr) * tr
		return &r
	}, nil
}

// UnitRatio is get_unit_ratio.
func (c *Converter) UnitRatio(from, to *string) (float64, error) {
	fr, tr, err := c.fromToRatio(from, to)
	if err != nil {
		return 0, err
	}
	return fr / tr, nil
}

// FlooredLogRatio is get_unit_floored_log_ratio.
func (c *Converter) FlooredLogRatio(from, to *string) (float64, error) {
	r, err := c.UnitRatio(from, to)
	if err != nil {
		return 0, err
	}
	return math.Floor(math.Max(0, Log10(r))), nil
}

func (c *Converter) speedFactory(from, to *string) (func(float64) float64, error) {
	if !c.IsValid(from) || !c.IsValid(to) {
		return nil, c.notRecognized(to)
	}
	if *from == SpeedBeaufort {
		tr := c.ratios[*to]
		return func(v float64) float64 { return beaufortToMS(v) * tr }, nil
	}
	if *to == SpeedBeaufort {
		fr := c.ratios[*from]
		return func(v float64) float64 { return msToBeaufort(v / fr) }, nil
	}
	fr, tr, err := c.fromToRatio(from, to)
	if err != nil {
		return nil, err
	}
	return func(v float64) float64 { return (v / fr) * tr }, nil
}

// msToBeaufort is SpeedConverter._ms_to_beaufort.
func msToBeaufort(ms float64) float64 {
	x := ms / 0.836
	return math.RoundToEven(math.Pow(x*x, 1.0/3))
}

// beaufortToMS is SpeedConverter._beaufort_to_ms. Python returns a complex
// number (and float() fails) for a negative input; this returns NaN.
func beaufortToMS(b float64) float64 {
	if b < 0 {
		return math.NaN()
	}
	return 0.836 * pow15(b)
}

func (c *Converter) temperatureFactory(from, to *string) (func(float64) float64, error) {
	switch {
	case from != nil && *from == TemperatureCelsius:
		switch {
		case to != nil && *to == TemperatureFahrenheit:
			return celsiusToFahrenheit, nil
		case to != nil && *to == TemperatureKelvin:
			return celsiusToKelvin, nil
		}
		return nil, c.notRecognized(to)
	case from != nil && *from == TemperatureFahrenheit:
		switch {
		case to != nil && *to == TemperatureCelsius:
			return fahrenheitToCelsius, nil
		case to != nil && *to == TemperatureKelvin:
			return fahrenheitToKelvin, nil
		}
		return nil, c.notRecognized(to)
	case from != nil && *from == TemperatureKelvin:
		switch {
		case to != nil && *to == TemperatureCelsius:
			return kelvinToCelsius, nil
		case to != nil && *to == TemperatureFahrenheit:
			return kelvinToFahrenheit, nil
		}
		return nil, c.notRecognized(to)
	}
	return nil, c.notRecognized(from)
}

func kelvinToFahrenheit(k float64) float64  { return float64((k-273.15)*1.8) + 32.0 }
func fahrenheitToKelvin(f float64) float64  { return 273.15 + ((f - 32.0) / 1.8) }
func fahrenheitToCelsius(f float64) float64 { return (f - 32.0) / 1.8 }
func kelvinToCelsius(k float64) float64     { return k - 273.15 }
func celsiusToFahrenheit(c float64) float64 { return float64(c*1.8) + 32.0 }
func celsiusToKelvin(c float64) float64     { return c + 273.15 }

// Log10 is C's log10 as CPython's math.log10 returns it: correctly rounded
// for the exact powers of ten that decide floor/ceil of unit ratio logs.
func Log10(x float64) float64 {
	l := math.Log10(x)
	if math.IsNaN(l) || math.IsInf(l, 0) {
		return l
	}
	k := math.Round(l)
	if math.Abs(l-k) > 1e-9 || k == 0 {
		return l
	}
	// The true log10(x) is k + δ with δ ≈ (x/10^k - 1)/ln 10. libm returns
	// exactly k when |δ| is below half an ulp of k.
	p := new(big.Float).SetPrec(300).SetFloat64(10)
	n := int(math.Abs(k))
	pk := new(big.Float).SetPrec(300).SetInt64(1)
	for range n {
		pk.Mul(pk, p)
	}
	xf := new(big.Float).SetPrec(300).SetFloat64(x)
	var q *big.Float
	if k > 0 {
		q = new(big.Float).SetPrec(300).Quo(xf, pk)
	} else {
		q = new(big.Float).SetPrec(300).Mul(xf, pk)
	}
	q.Sub(q, big.NewFloat(1))
	d, _ := q.Float64()
	d /= math.Ln10
	half := math.Nextafter(math.Abs(k), math.Inf(1)) - math.Abs(k)
	if math.Abs(d) < half/2 {
		return k
	}
	return k + d
}

func r(u string, v float64) ratio { return ratio{new(u), v} }

func us(units ...string) []*string {
	out := make([]*string, len(units))
	for i, u := range units {
		out[i] = new(u)
	}
	return out
}
