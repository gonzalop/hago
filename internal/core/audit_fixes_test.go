package core

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
)

func TestBusListenOnceConcurrentFire(t *testing.T) {
	b := NewBus(nil, nil)
	var wg sync.WaitGroup
	var calls atomic.Int64
	for range 50 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			b.ListenOnce("ping", func(*Event) {
				calls.Add(1)
			})
		}()
		go func() {
			defer wg.Done()
			_ = b.Fire("ping", nil, OriginLocal, nil)
		}()
	}
	wg.Wait()
	_ = b.Fire("ping", nil, OriginLocal, nil)
	if calls.Load() == 0 {
		t.Fatal("expected ListenOnce callbacks to fire")
	}
}

func TestTrackDomainStatesConcurrentCancel(t *testing.T) {
	h := New(Options{})
	h.States.Set("sensor.a", "1", nil, SetOptions{})
	for range 50 {
		cancel := h.TrackDomainStates([]string{"sensor"}, func(*Event) {})
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			h.States.Set("sensor.b", "2", nil, SetOptions{})
			h.States.Remove("sensor.b", nil)
		}()
		go func() {
			defer wg.Done()
			cancel()
		}()
		wg.Wait()
	}
	if counts := h.Bus.ListenerCounts(); counts[EventStateChanged] != 0 {
		t.Fatalf("leaked state_changed listeners: %d", counts[EventStateChanged])
	}
}

func TestHassStopConcurrent(t *testing.T) {
	h := New(Options{})
	var shutdownRuns, hookRuns atomic.Int64
	h.AddShutdownJob(func(context.Context) {
		shutdownRuns.Add(1)
	})
	h.OnFinalWrite(func(context.Context) {
		hookRuns.Add(1)
	})
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			h.Stop(context.Background())
		})
	}
	wg.Wait()
	if shutdownRuns.Load() != 1 {
		t.Fatalf("shutdown jobs ran %d times, want 1", shutdownRuns.Load())
	}
	if hookRuns.Load() != 1 {
		t.Fatalf("finalWriteHooks ran %d times, want 1", hookRuns.Load())
	}
}

func TestBusFireEventLoop(t *testing.T) {
	b := NewBus(nil, nil)
	var loopErr error
	b.Listen("loop", func(*Event) {
		if err := b.Fire("loop", nil, OriginLocal, nil); err != nil {
			loopErr = err
		}
	}, nil)
	if err := b.Fire("loop", nil, OriginLocal, nil); err != nil {
		t.Fatalf("top-level Fire err = %v, want nil", err)
	}
	if _, ok := errors.AsType[*ErrEventLoop](loopErr); !ok {
		t.Fatalf("recursive Fire err = %v, want *ErrEventLoop", loopErr)
	}
}
