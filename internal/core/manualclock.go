package core

import (
	"sort"
	"sync"
	"time"
)

// Timers schedules callbacks; ManualClock replaces it in tests.
type Timers interface {
	// AfterFunc runs f after d on its own goroutine. stop cancels it and
	// reports whether it was still pending.
	AfterFunc(d time.Duration, f func()) (stop func() bool)
}

type systemTimers struct{}

func (systemTimers) AfterFunc(d time.Duration, f func()) func() bool {
	t := time.AfterFunc(d, f)
	return t.Stop
}

// SystemTimers uses time.AfterFunc.
var SystemTimers Timers = systemTimers{}

// ManualClock is a Clock and Timers for tests: time only moves with Advance,
// which runs due timers synchronously in time order.
type ManualClock struct {
	mu     sync.Mutex
	now    time.Time
	seq    int
	timers []*manualTimer
}

type manualTimer struct {
	at   time.Time
	seq  int
	f    func()
	dead bool
}

// NewManualClock returns a clock set to t.
func NewManualClock(t time.Time) *ManualClock { return &ManualClock{now: t} }

// Now implements Clock.
func (c *ManualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// AfterFunc implements Timers.
func (c *ManualClock) AfterFunc(d time.Duration, f func()) func() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.seq++
	t := &manualTimer{at: c.now.Add(d), seq: c.seq, f: f}
	c.timers = append(c.timers, t)
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		was := !t.dead
		t.dead = true
		return was
	}
}

// Advance moves time forward by d, firing timers due on the way at their
// scheduled times (timers scheduled by callbacks fire too if due).
func (c *ManualClock) Advance(d time.Duration) { c.advance(d, false) }

// Jump moves the clock forward by d at once and then runs the timers due
// by then, in order: callbacks see the new time, as with Home Assistant's
// test helper async_fire_time_changed.
func (c *ManualClock) Jump(d time.Duration) { c.advance(d, true) }

func (c *ManualClock) advance(d time.Duration, jump bool) {
	c.mu.Lock()
	target := c.now.Add(d)
	if jump {
		c.now = target
	}
	c.mu.Unlock()
	for {
		c.mu.Lock()
		sort.Slice(c.timers, func(i, j int) bool {
			if !c.timers[i].at.Equal(c.timers[j].at) {
				return c.timers[i].at.Before(c.timers[j].at)
			}
			return c.timers[i].seq < c.timers[j].seq
		})
		var next *manualTimer
		for _, t := range c.timers {
			if !t.dead {
				next = t
				break
			}
		}
		if next == nil || next.at.After(target) {
			c.now = target
			c.compact()
			c.mu.Unlock()
			return
		}
		next.dead = true
		if next.at.After(c.now) {
			c.now = next.at
		}
		c.mu.Unlock()
		next.f()
	}
}

func (c *ManualClock) compact() {
	live := c.timers[:0]
	for _, t := range c.timers {
		if !t.dead {
			live = append(live, t)
		}
	}
	c.timers = live
}
