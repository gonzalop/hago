// Package sun is a port of the parts of astral 2.2's sun module (Apache-2.0)
// that Home Assistant uses: dawn, sunrise, noon, sunset, dusk, midnight,
// elevation and azimuth (NOAA algorithm), plus HA's next-event helper
// (homeassistant.helpers.sun.get_observer_astral_event_next).
//
// Results must match astral to the microsecond, so the arithmetic follows
// the Python code step by step, including its truncations.
package sun

import (
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// Observer is a location on Earth; Elevation is metres above the horizon.
type Observer struct {
	Latitude, Longitude, Elevation float64
}

// Depressions for dawn and dusk.
const (
	Civil        = 6.0
	Nautical     = 12.0
	Astronomical = 18.0

	apparentRadius = 32.0 / (60.0 * 2.0)
)

// Event names as used by Home Assistant.
const (
	EventDawn     = "dawn"
	EventSunrise  = "sunrise"
	EventNoon     = "noon"
	EventSunset   = "sunset"
	EventDusk     = "dusk"
	EventMidnight = "midnight"
)

// ErrNever is wrapped by errors for events that do not happen on a date.
var ErrNever = errors.New("event does not occur")

func radians(d float64) float64 { return d * math.Pi / 180 }
func degrees(r float64) float64 { return r * 180 / math.Pi }

func floorDiv(a float64) float64 { return math.Floor(a) }

func julianDay(y int, m time.Month, d int) float64 {
	yy, mm := float64(y), float64(m)
	if mm <= 2 {
		yy--
		mm += 12
	}
	a := floorDiv(yy / 100)
	b := 2 - a + floorDiv(a/4)
	return floorDiv(365.25*(yy+4716)) + floorDiv(30.6001*(mm+1)) + float64(d) + b - 1524.5
}

func jdayToJcentury(jd float64) float64 { return (jd - 2451545.0) / 36525.0 }
func jcenturyToJday(jc float64) float64 { return jc*36525.0 + 2451545.0 }

func pyMod(a, b float64) float64 {
	m := math.Mod(a, b)
	if m != 0 && (m < 0) != (b < 0) {
		m += b
	}
	return m
}

func geomMeanLongSun(t float64) float64 {
	return pyMod(280.46646+t*(36000.76983+0.0003032*t), 360.0)
}

func geomMeanAnomalySun(t float64) float64 {
	return 357.52911 + t*(35999.05029-0.0001537*t)
}

func eccentricity(t float64) float64 {
	return 0.016708634 - t*(0.000042037+0.0000001267*t)
}

func sunEqOfCenter(t float64) float64 {
	mrad := radians(geomMeanAnomalySun(t))
	return math.Sin(mrad)*(1.914602-t*(0.004817+0.000014*t)) +
		math.Sin(mrad+mrad)*(0.019993-0.000101*t) +
		math.Sin(mrad+mrad+mrad)*0.000289
}

func sunTrueLong(t float64) float64 { return geomMeanLongSun(t) + sunEqOfCenter(t) }

func sunApparentLong(t float64) float64 {
	omega := 125.04 - 1934.136*t
	return sunTrueLong(t) - 0.00569 - 0.00478*math.Sin(radians(omega))
}

func meanObliquity(t float64) float64 {
	seconds := 21.448 - t*(46.815+t*(0.00059-t*0.001813))
	return 23.0 + (26.0+seconds/60.0)/60.0
}

func obliquityCorrection(t float64) float64 {
	omega := 125.04 - 1934.136*t
	return meanObliquity(t) + 0.00256*math.Cos(radians(omega))
}

func sunDeclination(t float64) float64 {
	sint := math.Sin(radians(obliquityCorrection(t))) * math.Sin(radians(sunApparentLong(t)))
	return degrees(math.Asin(sint))
}

func varY(t float64) float64 {
	y := math.Tan(radians(obliquityCorrection(t)) / 2.0)
	return y * y
}

func eqOfTime(t float64) float64 {
	l0 := geomMeanLongSun(t)
	e := eccentricity(t)
	m := geomMeanAnomalySun(t)
	y := varY(t)
	sin2l0 := math.Sin(2.0 * radians(l0))
	sinm := math.Sin(radians(m))
	cos2l0 := math.Cos(2.0 * radians(l0))
	sin4l0 := math.Sin(4.0 * radians(l0))
	sin2m := math.Sin(2.0 * radians(m))
	etime := y*sin2l0 - 2.0*e*sinm + 4.0*e*y*sinm*cos2l0 - 0.5*y*y*sin4l0 - 1.25*e*e*sin2m
	return degrees(etime) * 4.0
}

// hourAngle fails like CPython 3.14's math.acos. astral 2.2 converts only
// the pre-3.14 "math domain error" text into its friendlier messages, so
// under HA's Python the raw acos message is what users see; we keep it.
func hourAngle(lat, decl, zenith float64, setting bool) (float64, error) {
	latR, declR := radians(lat), radians(decl)
	h := (math.Cos(radians(zenith)) - math.Sin(latR)*math.Sin(declR)) / (math.Cos(latR) * math.Cos(declR))
	if h < -1 || h > 1 {
		return 0, fmt.Errorf("%w: expected a number in range from -1 up to 1, got %s", ErrNever, pyval.Repr(h))
	}
	ha := math.Acos(h)
	if setting {
		ha = -ha
	}
	return ha, nil
}

func adjustToHorizon(elevation float64) float64 {
	if elevation <= 0 {
		return 0
	}
	const r = 6356900.0
	return degrees(math.Acos(r / (r + elevation)))
}

func refractionAtZenith(zenith float64) float64 {
	elevation := 90 - zenith
	if elevation >= 85.0 {
		return 0
	}
	te := math.Tan(radians(elevation))
	var c float64
	switch {
	case elevation > 5.0:
		c = 58.1/te - 0.07/(te*te*te) + 0.000086/(te*te*te*te*te)
	case elevation > -0.575:
		step1 := -12.79 + elevation*0.711
		step2 := 103.4 + elevation*step1
		step3 := -518.2 + elevation*step2
		c = 1735.0 + elevation*step3
	default:
		c = -20.774 / te
	}
	return c / 3600.0
}

// minutesToDuration mirrors astral's minutes_to_timedelta truncations.
func minutesToDuration(minutes float64) time.Duration {
	d := math.Trunc(minutes / 1440)
	minutes -= d * 1440
	minutes *= 60
	s := math.Trunc(minutes)
	us := math.Trunc((minutes - s) * 1_000_000)
	return time.Duration(d)*24*time.Hour + time.Duration(s)*time.Second + time.Duration(us)*time.Microsecond
}

func clampLat(lat float64) float64 {
	return math.Max(-89.8, math.Min(89.8, lat))
}

func timeOfTransit(o Observer, date time.Time, zenith float64, setting bool) (time.Time, error) {
	lat := clampLat(o.Latitude)
	adjElev := adjustToHorizon(o.Elevation)
	adjRefr := refractionAtZenith(zenith + adjElev)
	t := jdayToJcentury(julianDay(date.Date()))
	ha, err := hourAngle(lat, sunDeclination(t), zenith+adjElev-adjRefr, setting)
	if err != nil {
		return time.Time{}, err
	}
	timeUTC := 720.0 + 4.0*(-o.Longitude-degrees(ha)) - eqOfTime(t)
	t = jdayToJcentury(jcenturyToJday(t) + timeUTC/1440.0)
	ha, err = hourAngle(lat, sunDeclination(t), zenith+adjElev+adjRefr, setting)
	if err != nil {
		return time.Time{}, err
	}
	timeUTC = 720 + 4.0*(-o.Longitude-degrees(ha)) - eqOfTime(t)
	y, m, d := date.Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC).Add(minutesToDuration(timeUTC)), nil
}

// Dawn returns the time the sun reaches depression degrees below the
// horizon in the morning of date (only the calendar date is used).
func Dawn(o Observer, date time.Time, depression float64) (time.Time, error) {
	return timeOfTransit(o, date, 90.0+depression, false)
}

// Dusk is Dawn for the evening.
func Dusk(o Observer, date time.Time, depression float64) (time.Time, error) {
	return timeOfTransit(o, date, 90.0+depression, true)
}

// Sunrise returns the time of sunrise on date.
func Sunrise(o Observer, date time.Time) (time.Time, error) {
	return timeOfTransit(o, date, 90.0+apparentRadius, false)
}

// Sunset returns the time of sunset on date.
func Sunset(o Observer, date time.Time) (time.Time, error) {
	return timeOfTransit(o, date, 90.0+apparentRadius, true)
}

func hms(timeUTC float64) (h, m, s int) {
	h = int(timeUTC)
	m = int((timeUTC - float64(h)) * 60)
	s = int(((timeUTC-float64(h))*60 - float64(m)) * 60)
	if s > 59 {
		s -= 60
		m++
	} else if s < 0 {
		s += 60
		m--
	}
	if m > 59 {
		m -= 60
		h++
	} else if m < 0 {
		m += 60
		h--
	}
	return h, m, s
}

// Noon returns solar noon on date (whole seconds, as astral).
func Noon(o Observer, date time.Time) time.Time {
	t := jdayToJcentury(julianDay(date.Date()))
	timeUTC := (720.0 - 4*o.Longitude - eqOfTime(t)) / 60.0
	h, m, s := hms(timeUTC)
	y, mo, d := date.Date()
	day := time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
	if h > 23 {
		h -= 24
		day = day.AddDate(0, 0, 1)
	} else if h < 0 {
		h += 24
		day = day.AddDate(0, 0, -1)
	}
	return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(s)*time.Second)
}

// Midnight returns solar midnight on date.
func Midnight(o Observer, date time.Time) time.Time {
	y, mo, d := date.Date()
	t := jdayToJcentury(julianDay(y, mo, d) + 0.5 + -o.Longitude/360.0)
	timeUTC := ((-o.Longitude * 4.0) - eqOfTime(t)) / 60.0
	h, m, s := hms(timeUTC)
	day := time.Date(y, mo, d, 0, 0, 0, 0, time.UTC)
	if h < 0 {
		h += 24
		day = day.AddDate(0, 0, -1)
	}
	return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(s)*time.Second)
}

// ZenithAndAzimuth returns the solar zenith and azimuth in degrees at t.
// Like astral, the Julian day and solar time use t's own wall clock and
// offset, so pass t in the zone the caller has.
func ZenithAndAzimuth(o Observer, t time.Time, withRefraction bool) (zenith, azimuth float64) {
	lat := clampLat(o.Latitude)
	_, off := t.Zone()
	zone := -float64(off) / 3600.0
	u := t.UTC()
	timenow := float64(u.Hour()) + float64(u.Minute())/60.0 + float64(u.Second())/3600.0
	jc := jdayToJcentury(julianDay(t.Date()) + timenow/24.0)
	decl := sunDeclination(jc)
	fix := eqOfTime(jc) - 4.0*-o.Longitude + 60*zone
	trueSolar := float64(t.Hour())*60.0 + float64(t.Minute()) + float64(t.Second())/60.0 + fix
	for trueSolar > 1440 {
		trueSolar -= 1440
	}
	ha := trueSolar/4.0 - 180.0
	if ha < -180 {
		ha += 360.0
	}
	csz := math.Sin(radians(lat))*math.Sin(radians(decl)) + math.Cos(radians(lat))*math.Cos(radians(decl))*math.Cos(radians(ha))
	csz = math.Max(-1, math.Min(1, csz))
	zenith = degrees(math.Acos(csz))
	azDenom := math.Cos(radians(lat)) * math.Sin(radians(zenith))
	if math.Abs(azDenom) > 0.001 {
		azRad := (math.Sin(radians(lat))*math.Cos(radians(zenith)) - math.Sin(radians(decl))) / azDenom
		azRad = math.Max(-1, math.Min(1, azRad))
		azimuth = 180.0 - degrees(math.Acos(azRad))
		if ha > 0.0 {
			azimuth = -azimuth
		}
	} else if lat > 0.0 {
		azimuth = 180.0
	}
	if azimuth < 0.0 {
		azimuth += 360.0
	}
	if withRefraction {
		zenith -= refractionAtZenith(zenith)
	}
	return zenith, azimuth
}

// Elevation returns the solar elevation in degrees at t.
func Elevation(o Observer, t time.Time) float64 {
	z, _ := ZenithAndAzimuth(o, t, true)
	return 90.0 - z
}

// Azimuth returns the solar azimuth in degrees at t.
func Azimuth(o Observer, t time.Time) float64 {
	_, a := ZenithAndAzimuth(o, t, true)
	return a
}

// Event computes the named event on date with astral's default depression.
func Event(o Observer, event string, date time.Time) (time.Time, error) {
	switch event {
	case EventDawn:
		return Dawn(o, date, Civil)
	case EventDusk:
		return Dusk(o, date, Civil)
	case EventSunrise:
		return Sunrise(o, date)
	case EventSunset:
		return Sunset(o, date)
	case EventNoon:
		return Noon(o, date), nil
	case EventMidnight:
		return Midnight(o, date), nil
	}
	return time.Time{}, fmt.Errorf("unknown solar event %q", event)
}

// Next is get_observer_astral_event_next: the first occurrence of event
// (plus offset) strictly after now, searching day by day from the local
// date in loc minus one, for up to a year.
func Next(o Observer, event string, now time.Time, loc *time.Location, offset time.Duration) (time.Time, error) {
	return NextFunc(func(date time.Time) (time.Time, error) { return Event(o, event, date) }, now, loc, offset)
}

// NextDepression is Next for dawn or dusk at depression degrees below
// the horizon (get_observer_astral_event_next with depression).
func NextDepression(o Observer, event string, now time.Time, loc *time.Location, offset time.Duration, depression float64) (time.Time, error) {
	f := Dawn
	if event == EventDusk {
		f = Dusk
	}
	return NextFunc(func(date time.Time) (time.Time, error) { return f(o, date, depression) }, now, loc, offset)
}

// NextFunc is Next over an event function of the date.
func NextFunc(event func(date time.Time) (time.Time, error), now time.Time, loc *time.Location, offset time.Duration) (time.Time, error) {
	y, m, d := now.In(loc).Date()
	var firstErr error
	for mod := -1; mod < 367; mod++ {
		date := time.Date(y, m, d+mod, 0, 0, 0, 0, time.UTC)
		t, err := event(date)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if t = t.Add(offset); t.After(now) {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("Unable to find event after one year, initial ValueError: %w", firstErr)
}

// IsUp is helpers.sun.is_up.
func IsUp(o Observer, now time.Time, loc *time.Location) bool {
	rise, err1 := Next(o, EventSunrise, now, loc, 0)
	set, err2 := Next(o, EventSunset, now, loc, 0)
	if err1 != nil || err2 != nil {
		return err1 != nil // polar night has no sunrise
	}
	return rise.After(set)
}
