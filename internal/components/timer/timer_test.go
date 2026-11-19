package timer

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// A restored timer resumes, finishes if its end has passed, or stays
// paused; a running one finishes when its end comes. The clock starts at
// 2026-06-15 12:00 UTC.
func TestRestoreAndFinish(t *testing.T) {
	for _, tc := range []struct {
		name, state, attrs string
		restore            bool
		want, events       string // state now; events fired so far
		advance            time.Duration
		after, afterEvents string
	}{
		{"active", "active", `{"duration":"0:01:00","finishes_at":"2026-06-15T12:00:30+00:00"}`, true,
			"active", "timer.restarted", 30 * time.Second, "idle", "timer.restarted timer.finished@2026-06-15T12:00:30+00:00"},
		{"expired", "active", `{"duration":"0:01:00","finishes_at":"2026-06-15T11:59:00+00:00"}`, true,
			"idle", "timer.finished@2026-06-15T11:59:00+00:00", 0, "idle", "timer.finished@2026-06-15T11:59:00+00:00"},
		{"paused", "paused", `{"duration":"0:01:00","remaining":"0:00:20"}`, true,
			"paused", "", time.Hour, "paused", ""},
		{"no restore", "active", `{"duration":"0:01:00","finishes_at":"2026-06-15T12:00:30+00:00"}`, false,
			"idle", "", time.Hour, "idle", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := platformtest.RestoreEnv(t, "timer.tea", tc.state, tc.attrs, "null")
			var events string
			_, _ = env.Hass.Bus.Listen(core.MatchAll, func(ev *core.Event) {
				if len(ev.Type) < 6 || ev.Type[:6] != "timer." {
					return
				}
				if events != "" {
					events += " "
				}
				events += ev.Type
				if v, ok := ev.Data.GetStr("finished_at"); ok {
					events += "@" + pyval.Str(v)
				}
			}, nil)
			c := env.M.NewComponent(Domain, 0)
			item := pyval.DictOf("id", "tea", "name", "Tea", "duration", "0:01:00", "restore", tc.restore)
			if err := c.AddEntities(context.Background(), []entity.Entity{newTimer(item, true)}, false); err != nil {
				t.Fatal(err)
			}
			check := func(want, wantEvents string) {
				t.Helper()
				if s := env.Hass.States.Get("timer.tea"); s == nil || s.State != want || events != wantEvents {
					t.Fatalf("state %v, events %q; want %s, %q", s, events, want, wantEvents)
				}
			}
			check(tc.want, tc.events)
			env.Clock.Advance(tc.advance)
			check(tc.after, tc.afterEvents)
		})
	}
}

func TestFormatDuration(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:                                     "0:00:00",
		90*time.Second + 500*time.Millisecond: "0:01:30",
		-5 * time.Second:                      "-1:59:55",
		26 * time.Hour:                        "26:00:00",
	} {
		if got := formatDuration(d); got != want {
			t.Errorf("%v: got %s, want %s", d, got, want)
		}
	}
}
