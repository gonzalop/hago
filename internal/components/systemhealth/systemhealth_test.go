package systemhealth

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestSystemHealthConcurrentTimeoutAndFormatting(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	cfg := coreconfig.New(h, coreconfig.Options{})
	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{})
	ws, err := wsapi.Setup(h, wsapi.Options{HTTP: srv})
	if err != nil {
		t.Fatal(err)
	}
	sh := Setup(h, cfg, ws, "test")
	sh.SetTimeout(50 * time.Millisecond)

	// Two overlapping 25ms callbacks must run concurrently (~25ms total), while
	// stuck ignores ctx and triggers the 50ms timeout.
	var active atomic.Int32
	var maxActive atomic.Int32
	var arrived atomic.Int32
	barrier := make(chan struct{})
	overlap := func(val string) InfoContext {
		return func(context.Context) (*pyval.Dict, error) {
			cur := active.Add(1)
			for {
				prev := maxActive.Load()
				if cur <= prev || maxActive.CompareAndSwap(prev, cur) {
					break
				}
			}
			if arrived.Add(1) == 2 {
				close(barrier)
			} else {
				select {
				case <-barrier:
				case <-time.After(time.Second):
				}
			}
			active.Add(-1)
			return pyval.DictOf("status", val, "at", time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)), nil
		}
	}
	sh.RegisterContext("alpha", "/config/alpha", overlap("ok1"))
	sh.RegisterContext("beta", "", overlap("ok2"))
	sh.RegisterContext("broken", "", func(context.Context) (*pyval.Dict, error) {
		return nil, errors.New("boom")
	})
	stuckDone := make(chan struct{})
	defer close(stuckDone)
	sh.RegisterContext("stuck", "", func(context.Context) (*pyval.Dict, error) {
		select {
		case <-stuckDone:
		case <-time.After(5 * time.Second):
		}
		return pyval.DictOf("never", true), nil
	})

	msgCh := make(chan string, 8)
	c := ws.LocalConn(&auth.User{ID: "u1"}, func(b []byte) {
		msgCh <- string(b)
	})
	defer c.CancelSubscriptions()

	c.Handle(pyval.DictOf("id", int64(1), "type", "system_health/info"))
	var msgs []string
	for range 3 {
		select {
		case m := <-msgCh:
			msgs = append(msgs, m)
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for system_health/info messages, got %d: %v", len(msgs), msgs)
		}
	}
	if maxActive.Load() < 2 {
		t.Fatalf("expected concurrent callbacks (maxActive=%d)", maxActive.Load())
	}

	var initial struct {
		Event struct {
			Type string `json:"type"`
			Data map[string]struct {
				Info      map[string]any `json:"info"`
				ManageURL string         `json:"manage_url"`
			} `json:"data"`
		} `json:"event"`
	}
	if err := json.Unmarshal([]byte(msgs[1]), &initial); err != nil {
		t.Fatal(err)
	}
	if initial.Event.Type != "initial" {
		t.Fatalf("event type = %q, want initial", initial.Event.Type)
	}

	alpha := initial.Event.Data["alpha"]
	if alpha.ManageURL != "/config/alpha" {
		t.Fatalf("alpha manage_url = %q", alpha.ManageURL)
	}
	dateVal, ok := alpha.Info["at"].(map[string]any)
	if !ok || dateVal["type"] != "date" || dateVal["value"] != "2026-11-23T12:00:00Z" {
		t.Fatalf("unexpected formatted date: %#v", alpha.Info["at"])
	}

	stuckErr, _ := initial.Event.Data["stuck"].Info["error"].(map[string]any)
	if stuckErr["type"] != "failed" || stuckErr["error"] != "timeout" {
		t.Fatalf("expected timeout error for stuck callback, got %#v", initial.Event.Data["stuck"])
	}
	brokenErr, _ := initial.Event.Data["broken"].Info["error"].(map[string]any)
	if brokenErr["type"] != "failed" || brokenErr["error"] != "unknown" {
		t.Fatalf("expected unknown error for broken callback, got %#v", initial.Event.Data["broken"])
	}
	if _, ok := initial.Event.Data["homeassistant"]; !ok {
		t.Fatalf("missing homeassistant section in system_health/info")
	}
}
