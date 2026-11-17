package core

import (
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

func newTimedHass(start time.Time) (*Hass, *ManualClock) {
	clk := NewManualClock(start)
	return New(Options{Clock: clk, Timers: clk}), clk
}

func TestTrackPointAndInterval(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	h, clk := newTimedHass(start)
	var fired []time.Time
	h.TrackPointInUTCTime(start.Add(10*time.Second), func(at time.Time) { fired = append(fired, at) })
	cancel := h.CallLater(5*time.Second, func(time.Time) { t.Error("cancelled call ran") })
	cancel()
	var ticks []time.Time
	stop := h.TrackTimeInterval(3*time.Second, func(now time.Time) { ticks = append(ticks, now) })
	clk.Advance(10 * time.Second)
	stop()
	clk.Advance(10 * time.Second)
	if len(fired) != 1 || !fired[0].Equal(start.Add(10*time.Second)) {
		t.Errorf("point: %v", fired)
	}
	if len(ticks) != 3 || !ticks[2].Equal(start.Add(9*time.Second)) {
		t.Errorf("interval ticks: %v", ticks)
	}
}

func TestTrackTimeChange(t *testing.T) {
	ams, _ := time.LoadLocation("Europe/Amsterdam")
	// 2021-03-28 00:59:00 CET; clocks jump 02:00 -> 03:00.
	start := time.Date(2021, 3, 28, 0, 59, 0, 0, ams)
	h, clk := newTimedHass(start.UTC())
	h.SetTimeZone(ams)
	var got []string
	cancel, err := h.TrackTimeChange(nil, "30", "0", true, func(now time.Time) {
		got = append(got, now.Format("15:04:05 MST"))
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(3 * time.Hour)
	cancel()
	// 01:30 CET, 02:30 does not exist, then 03:30 and 04:30 CEST (now 04:59).
	if want := "01:30:00 CET,03:30:00 CEST,04:30:00 CEST"; strings.Join(got, ",") != want {
		t.Errorf("got %v, want %s", got, want)
	}
	if _, err := h.TrackTimeChange("25", nil, nil, false, func(time.Time) {}); err == nil {
		t.Error("hour 25 accepted")
	}
}

func TestTrackStateChangeEvent(t *testing.T) {
	h, _ := newTimedHass(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	var seen []string
	cancel := h.TrackStateChangeEvent([]string{"Light.A", "light.b"}, func(e *Event) {
		id, _ := e.Data.GetStr("entity_id")
		seen = append(seen, pyval.Str(id))
	})
	for _, id := range []string{"light.a", "light.c", "light.b"} {
		_ = h.States.Set(id, "on", nil, SetOptions{})
	}
	cancel()
	_ = h.States.Set("light.a", "off", nil, SetOptions{})
	if strings.Join(seen, ",") != "light.a,light.b" {
		t.Errorf("seen %v", seen)
	}
}
