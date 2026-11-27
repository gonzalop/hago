package script

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

func TestWaitTemplateLiveVariables(t *testing.T) {
	h := core.New(core.Options{})
	v := cv.New(template.NewProductionEnv(h, testConfig{}, nil))
	e := NewEngine(h, v, nil)

	_ = h.States.Set("sensor.x", "go", nil, core.SetOptions{})

	raw := pyval.NewList(
		pyval.DictOf("variables", pyval.DictOf("target", "wait")),
		pyval.DictOf("parallel", pyval.NewList(
			pyval.DictOf("sequence", pyval.NewList(
				pyval.DictOf("wait_template", "{{ states('sensor.x') == target }}"),
			)),
			pyval.DictOf("sequence", pyval.NewList(
				pyval.DictOf("delay", pyval.DictOf("milliseconds", int64(20))),
				pyval.DictOf("variables", pyval.DictOf("target", "ready")),
				pyval.DictOf("action", "test.poke"),
			)),
		)),
	)
	seqV, err := v.Script(raw)
	if err != nil {
		t.Fatal(err)
	}
	seq, err := e.ValidateActions(seqV.(*pyval.List))
	if err != nil {
		t.Fatal(err)
	}
	h.Services.Register("test", "poke", &core.Service{
		Handler: func(context.Context, *core.ServiceCall) (*pyval.Dict, error) {
			_ = h.States.Set("sensor.x", "ready", nil, core.SetOptions{})
			return nil, nil
		},
	})

	s := e.New(seq, "live-vars", "script", Options{})
	done := make(chan error, 1)
	go func() {
		_, err := s.Run(context.Background(), nil, core.NewContext("", ""), nil)
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("wait_template did not observe live variable mutation from parallel branch")
	}
}
