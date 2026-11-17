package sun

import (
	"encoding/json"
	"math"
	"os"
	"strings"
	"testing"
	"time"
)

// testdata/astral.json was produced by astral 2.2 and HA's
// get_observer_astral_event_next in the pinned environment.
func TestMatchesAstral(t *testing.T) {
	b, err := os.ReadFile("testdata/astral.json")
	if err != nil {
		t.Fatal(err)
	}
	var data struct {
		Events []struct {
			Lat, Lon, El      float64
			Date, Ev, Ok, Err string
		}
		Pos []struct {
			Lat, Lon, El, Elev, Az float64
			T                      string
		}
		Next []struct {
			TZ, Now, Ev, Ok, Err string
			Lat, Lon, El         float64
			Off                  int
		}
	}
	if err := json.Unmarshal(b, &data); err != nil {
		t.Fatal(err)
	}
	for _, c := range data.Events {
		o := Observer{c.Lat, c.Lon, c.El}
		d, _ := time.Parse("2006-01-02", c.Date)
		got, err := Event(o, c.Ev, d)
		if c.Err != "" {
			// The out-of-range acos argument in the message can differ in
			// the last digits (Go math vs glibc); the event times match.
			prefix, _, _ := strings.Cut(c.Err, " got ")
			if err == nil || !strings.Contains(err.Error(), prefix) {
				t.Errorf("%v %s %s: got %v %v, want error %q", o, c.Date, c.Ev, got, err, c.Err)
			}
			continue
		}
		want, _ := time.Parse(time.RFC3339Nano, c.Ok)
		if err != nil || !got.Equal(want) {
			t.Errorf("%v %s %s: got %v %v, want %v", o, c.Date, c.Ev, got, err, want)
		}
	}
	for _, c := range data.Pos {
		o := Observer{c.Lat, c.Lon, c.El}
		ts, _ := time.Parse(time.RFC3339, c.T)
		if e, a := Elevation(o, ts), Azimuth(o, ts); math.Abs(e-c.Elev) > 1e-9 || math.Abs(a-c.Az) > 1e-9 {
			t.Errorf("%v %s: elev %v az %v, want %v %v", o, c.T, e, a, c.Elev, c.Az)
		}
	}
	for _, c := range data.Next {
		loc, _ := time.LoadLocation(c.TZ)
		now, _ := time.Parse(time.RFC3339, c.Now)
		got, err := Next(Observer{c.Lat, c.Lon, c.El}, c.Ev, now, loc, time.Duration(c.Off)*time.Second)
		if c.Err != "" {
			if err == nil {
				t.Errorf("next %s %s %s: got %v, want error", c.TZ, c.Now, c.Ev, got)
			}
			continue
		}
		want, _ := time.Parse(time.RFC3339Nano, c.Ok)
		if err != nil || !got.Equal(want) {
			t.Errorf("next %s %s %s off %d: got %v %v, want %v", c.TZ, c.Now, c.Ev, c.Off, got, err, want)
		}
	}
}
