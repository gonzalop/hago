package trigger

import (
	"context"
	"log/slog"
	"testing"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

// TestShutdownTrigger checks homeassistant event: shutdown runs as a
// shutdown job, before homeassistant_stop, and not once removed.
func TestShutdownTrigger(t *testing.T) {
	for _, removed := range []bool{false, true} {
		h := core.New(core.Options{})
		v := cv.New(template.NewProductionEnv(h, newTestConfig(), nil))
		e := &Env{Hass: h, Cond: &condition.Env{Hass: h}, CV: func() *cv.V { return v }}
		static, err := v.Trigger(pyval.DictOf("trigger", "homeassistant", "event", "shutdown"))
		if err != nil {
			t.Fatal(err)
		}
		validated, err := e.ValidateList(static.(*pyval.List))
		if err != nil {
			t.Fatal(err)
		}
		var order []string
		h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { order = append(order, "stop") })
		remove, err := e.Initialize(validated, func(vars *pyval.Dict, _ *core.Context) {
			trig, _ := vars.GetStr("trigger")
			d, _ := trig.(*pyval.Dict).GetStr("description")
			order = append(order, d.(string))
		}, "test", "Test", func(slog.Level, string) {}, nil)
		if err != nil || remove == nil {
			t.Fatalf("initialize: attached %v, %v", remove != nil, err)
		}
		if removed {
			remove()
		}
		h.Stop(context.Background())
		h.BlockTillDone()
		want := "[Home Assistant stopping stop]"
		if removed {
			want = "[stop]"
		}
		if got := fmtList(order); got != want {
			t.Errorf("removed=%v: order %v, want %s", removed, order, want)
		}
	}
}

func fmtList(l []string) string {
	out := "["
	for i, s := range l {
		if i > 0 {
			out += " "
		}
		out += s
	}
	return out + "]"
}
