package core

import (
	"context"
	"strings"
	"sync"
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

func TestGoEager(t *testing.T) {
	h := New(Options{})
	var order []string
	var mu sync.Mutex
	add := func(s string) {
		mu.Lock()
		order = append(order, s)
		mu.Unlock()
	}
	release := NewFuture()
	h.Go(context.Background(), func(ctx context.Context) {
		for _, name := range []string{"a", "b"} {
			h.GoEager(ctx, func(ctx context.Context) {
				// A nested goroutine counts: the branch is idle only
				// once it parks too.
				inner := NewFuture()
				h.Go(ctx, func(ctx context.Context) {
					add(name + "1")
					h.Wait(ctx, release)
					add(name + "2")
					inner.Set()
				})
				h.Wait(ctx, inner)
			})
			add(name + " started")
		}
	})
	h.BlockTillDone()
	mu.Lock()
	got := strings.Join(order, ",")
	mu.Unlock()
	if want := "a1,a started,b1,b started"; got != want {
		t.Fatalf("order %s, want %s", got, want)
	}
	release.Set()
	h.BlockTillDone()
	if len(order) != 6 {
		t.Fatalf("order %v", order)
	}
}
