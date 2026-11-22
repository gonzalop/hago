package core

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestBlockTillDone(t *testing.T) {
	clk := NewManualClock(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	h := New(Options{Clock: clk, Timers: clk})
	var step atomic.Int32
	h.Go(context.Background(), func(ctx context.Context) {
		step.Store(1)
		timeout, stop := NewFuture(), NewFuture()
		cancel := h.CallLater(5*time.Second, func(time.Time) { timeout.Set() })
		defer cancel()
		if i := h.Wait(ctx, stop, timeout); i != 1 {
			t.Errorf("woken by %d, want the timeout", i)
		}
		time.Sleep(10 * time.Millisecond) // work after the wake is waited for
		step.Store(2)
	})
	h.BlockTillDone()
	if step.Load() != 1 {
		t.Fatalf("step %d after the start, want 1 (parked)", step.Load())
	}
	clk.Advance(4 * time.Second)
	h.BlockTillDone()
	if step.Load() != 1 {
		t.Fatalf("step %d before the timeout, want 1", step.Load())
	}
	clk.Advance(time.Second)
	h.BlockTillDone()
	if step.Load() != 2 {
		t.Fatalf("step %d after the timeout, want 2", step.Load())
	}
}

func TestWaitDone(t *testing.T) {
	h := New(Options{})
	f := NewFuture()
	f.Set()
	if f.Set() {
		t.Error("second Set completed the future")
	}
	if i := h.Wait(context.Background(), NewFuture(), f); i != 1 {
		t.Errorf("Wait = %d, want 1", i)
	}
}
