package notify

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

type goldenNotify struct {
	Entity
	rec *platformtest.Recorder
}

func (g *goldenNotify) SetAttr(string, any) bool { return false }

func (g *goldenNotify) SendMessage(_ context.Context, message string, title *string) error {
	d := pyval.DictOf(AttrMessage, message)
	if title != nil {
		_ = d.Set(AttrTitle, *title)
	}
	return g.rec.Invoke("async_send_message", d)
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenNotify{rec: rec}
		if spec.Description != nil {
			g.Description = platformtest.BaseDescription(t, spec.Description, nil)
		}
		if _, ok := spec.Methods["async_send_message"]; ok || spec.Raise["async_send_message"] != "" {
			return g
		}
		// Unimpl: do not implement Sender on the entity if neither methods nor raise lists async_send_message.
		return &unimplNotify{Entity: &g.Entity}
	})
}

type unimplNotify struct{ *Entity }

func (*unimplNotify) SetAttr(string, any) bool { return false }

type plain struct{ Entity }

func TestSendMessageNotImplemented(t *testing.T) {
	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	p := &plain{}
	p.Attr.Name = entity.Str("P")
	if err := c.AddEntities(context.Background(), []entity.Entity{p}, false); err != nil {
		t.Fatal(err)
	}
	env.Clock.Advance(1500 * time.Millisecond)
	_, err := env.Hass.Services.Call(context.Background(), Domain, ServiceSendMessage,
		pyval.DictOf("entity_id", "notify.p", "message", "hello"), core.CallOptions{Blocking: true})
	if !errors.Is(err, entity.ErrNotImplemented) {
		t.Fatalf("err %v", err)
	}
	// Unlike button, notify records the timestamp only after SendMessage succeeds.
	if s := env.Hass.States.Get("notify.p"); s.State != entity.StateUnknown {
		t.Fatalf("state %q, want %q", s.State, entity.StateUnknown)
	}
	if p.ShouldPoll() {
		t.Fatal("notify entities do not poll by default")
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
			item := `{"state":{"entity_id":"notify.n","state":"` + tc.stored + `","attributes":{"supported_features":0},"last_changed":"2026-06-14T10:00:00+00:00","last_reported":"2026-06-14T10:00:00+00:00","last_updated":"2026-06-14T10:00:00+00:00","context":{"id":"01J0000000000000000000000A","parent_id":null,"user_id":null}},"extra_data":null,"last_seen":"2026-06-15T11:00:00+00:00","entity_registry_id":null}`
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
			n := &plain{}
			n.Attr.Name = entity.Str("N")
			if err := c.AddEntities(context.Background(), []entity.Entity{n}, false); err != nil {
				t.Fatal(err)
			}
			if s := h.States.Get("notify.n"); s == nil || s.State != tc.want {
				t.Fatalf("state %v", s)
			}
		})
	}
}

func TestPersistentNotificationService(t *testing.T) {
	env := platformtest.NewEnv(t)
	var got *pyval.Dict
	env.Hass.Services.Register("persistent_notification", "create", &core.Service{
		Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			got = call.Data
			return nil, nil
		},
	})
	Setup(env.M)

	_, err := env.Hass.Services.Call(context.Background(), Domain, ServicePersistentNotification,
		pyval.DictOf("message", "hello", "title", "Alert", "target", "ignored", "data", pyval.DictOf("notification_id", "n1")),
		core.CallOptions{Blocking: true})
	if err != nil {
		t.Fatal(err)
	}
	if got == nil {
		t.Fatal("persistent_notification.create was not called")
	}
	if msg, _ := got.GetStr("message"); msg != "hello" {
		t.Fatalf("message %v", msg)
	}
	if title, _ := got.GetStr("title"); title != "Alert" {
		t.Fatalf("title %v", title)
	}
	if nid, _ := got.GetStr("notification_id"); nid != "n1" {
		t.Fatalf("notification_id %v", nid)
	}
}
