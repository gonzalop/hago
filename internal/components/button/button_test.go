package button

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

type goldenButton struct {
	Entity
	rec *platformtest.Recorder
}

func (g *goldenButton) SetAttr(string, any) bool { return false }

func (g *goldenButton) Press(context.Context) error {
	return g.rec.Invoke("async_press", nil)
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenButton{rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		return g
	})
}

type plain struct{ Entity }

func TestPressNotImplemented(t *testing.T) {
	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	p := &plain{}
	p.Attr.Name = entity.Str("P")
	if err := c.AddEntities(context.Background(), []entity.Entity{p}, false); err != nil {
		t.Fatal(err)
	}
	env.Clock.Advance(1500 * time.Millisecond)
	_, err := env.Hass.Services.Call(context.Background(), Domain, ServicePress, pyval.DictOf("entity_id", "button.p"), core.CallOptions{Blocking: true})
	if !errors.Is(err, entity.ErrNotImplemented) {
		t.Fatalf("err %v", err)
	}
	// The press time is written before pressing.
	if s := env.Hass.States.Get("button.p"); s.State != "2026-06-15T12:00:01.500000+00:00" {
		t.Fatalf("state %q", s.State)
	}
	if p.ShouldPoll() {
		t.Fatal("buttons do not poll by default")
	}
}

// TestRestore seeds core.restore_state as a previous run wrote it.
func TestRestore(t *testing.T) {
	for _, tc := range []struct{ stored, want string }{
		{"2026-06-14T10:00:00+00:00", "2026-06-14T10:00:00+00:00"},
		{"unavailable", "unknown"},
		{"unknown", "unknown"},
	} {
		t.Run(tc.stored, func(t *testing.T) {
			dir := t.TempDir()
			item := `{"state":{"entity_id":"button.b","state":"` + tc.stored + `","attributes":{},"last_changed":"2026-06-14T10:00:00+00:00","last_reported":"2026-06-14T10:00:00+00:00","last_updated":"2026-06-14T10:00:00+00:00","context":{"id":"01J0000000000000000000000A","parent_id":null,"user_id":null}},"extra_data":null,"last_seen":"2026-06-15T11:00:00+00:00","entity_registry_id":null}`
			env := `{"version":1,"minor_version":1,"key":"core.restore_state","data":[` + item + `]}`
			if err := os.MkdirAll(filepath.Join(dir, storage.Dir), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, storage.Dir, entity.RestoreStorageKey), []byte(env), 0o644); err != nil {
				t.Fatal(err)
			}
			clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
			h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk})
			noTimers := func(time.Duration, func()) func() bool { return func() bool { return true } }
			reg := registry.New(h, registry.Options{Store: storage.Options{AfterFunc: noTimers}})
			if err := reg.Load(); err != nil {
				t.Fatal(err)
			}
			m := entity.NewManager(h, reg, entity.Options{Translator: func(string, string, string) map[string]string { return nil }})
			if err := m.LoadRestoreState(false); err != nil {
				t.Fatal(err)
			}
			h.Start()
			c := Setup(m)
			b := &plain{}
			b.Attr.Name = entity.Str("B")
			if err := c.AddEntities(context.Background(), []entity.Entity{b}, false); err != nil {
				t.Fatal(err)
			}
			if s := h.States.Get("button.b"); s == nil || s.State != tc.want {
				t.Fatalf("state %v", s)
			}
		})
	}
}
