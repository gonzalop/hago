package script

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestShutdownGraceStopsLateScripts(t *testing.T) {
	h := core.New(core.Options{})
	e := NewEngine(h, nil, nil)
	e.shutdownGrace = 20 * time.Millisecond

	// Simulate shutdown starting before the late script is created.
	_ = h.Bus.Fire(core.EventHomeAssistantStop, nil, core.OriginLocal, nil)

	seq := pyval.NewList(pyval.DictOf("delay", pyval.TimeDelta{Seconds: 10}))
	s := e.New(seq, "late", "script", Options{})

	started := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = s.Run(context.Background(), nil, core.NewContext("", ""), func() { close(started) })
	}()
	<-started

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("late script was not stopped after shutdownGrace")
	}

	// Subsequent runs are refused immediately.
	ran := false
	res, err := s.Run(context.Background(), nil, core.NewContext("", ""), func() { ran = true })
	if err != nil || res != nil || ran {
		t.Fatalf("post-grace run = (%v, %v, ran=%v), want (nil, nil, false)", res, err, ran)
	}
}
