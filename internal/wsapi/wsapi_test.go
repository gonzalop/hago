package wsapi

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
)

type env struct {
	h     *core.Hass
	m     *auth.Manager
	api   *API
	url   string
	token string
	user  *auth.User
}

func newEnv(t *testing.T, groups ...string) *env {
	t.Helper()
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	m, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) == 0 {
		groups = []string{auth.GroupIDAdmin}
	}
	if _, err := m.CreateUser("Owner", []string{auth.GroupIDAdmin}, nil); err != nil {
		t.Fatal(err)
	}
	u, err := m.CreateUser("Paulus", groups, nil)
	if err != nil {
		t.Fatal(err)
	}
	cid := "http://localhost/"
	rt, err := m.CreateRefreshToken(u, auth.RefreshTokenCreate{ClientID: &cid})
	if err != nil {
		t.Fatal(err)
	}
	tok, err := m.CreateAccessToken(rt, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	srv := httpapi.NewServer(h, conf, httpapi.Options{Auth: m.HTTPAuth()})
	cfg := coreconfig.New(h, coreconfig.Options{})
	api, err := Setup(h, Options{Auth: m, HTTP: srv, Config: cfg})
	if err != nil {
		t.Fatal(err)
	}
	h.Start()
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return &env{h: h, m: m, api: api, url: "ws" + strings.TrimPrefix(ts.URL, "http") + URL, token: tok, user: u}
}

type client struct {
	t  *testing.T
	ws *websocket.Conn
}

func (e *env) dial(t *testing.T) *client {
	t.Helper()
	ws, _, err := websocket.Dial(context.Background(), e.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(-1)
	t.Cleanup(func() { _ = ws.CloseNow() })
	return &client{t, ws}
}

func (c *client) send(s string) {
	c.t.Helper()
	if err := c.ws.Write(context.Background(), websocket.MessageText, []byte(s)); err != nil {
		c.t.Fatal(err)
	}
}

func (c *client) recv() string {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, b, err := c.ws.Read(ctx)
	if err != nil {
		c.t.Fatal(err)
	}
	return string(b)
}

func (c *client) expect(want string) {
	c.t.Helper()
	if got := c.recv(); got != want {
		c.t.Fatalf("got  %s\nwant %s", got, want)
	}
}

// login runs the auth phase.
func (e *env) login(t *testing.T) *client {
	c := e.dial(t)
	c.recv()
	c.send(`{"type":"auth","access_token":"` + e.token + `"}`)
	if got := c.recv(); !strings.Contains(got, `"auth_ok"`) {
		t.Fatalf("auth: %s", got)
	}
	return c
}

func TestAuthPhase(t *testing.T) {
	e := newEnv(t)
	c := e.dial(t)
	c.expect(`{"type":"auth_required","ha_version":"` + compatVersion() + `"}`)
	c.send(`{"type":"auth","access_token":"nope"}`)
	c.expect(`{"type":"auth_invalid","message":"Invalid access token or password"}`)

	c = e.dial(t)
	c.recv()
	c.send(`{"type":"auth","access_token":"a","api_password":"b"}`)
	c.expect(`{"type":"auth_invalid","message":"Auth message incorrectly formatted: two or more values in the same group of exclusion 'auth' at '<auth>'. Got None"}`)
}

func compatVersion() string {
	b := authRequiredMessage()
	v, _ := pyval.FromJSON(b)
	s, _ := v.(*pyval.Dict).GetStr("ha_version")
	return s.(string)
}

func TestCommandBasics(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	c.send(`{"id":5,"type":"ping"}`)
	c.expect(`{"id":5,"type":"pong"}`)
	c.send(`{"id":5,"type":"ping"}`)
	c.expect(`{"id":5,"type":"result","success":false,"error":{"code":"id_reuse","message":"Identifier values have to increase."}}`)
	c.send(`{"id":6,"type":"nope"}`)
	c.expect(`{"id":6,"type":"result","success":false,"error":{"code":"unknown_command","message":"Unknown command."}}`)
	if e.api.UnknownCommands()["nope"] != 1 {
		t.Fatal("unknown command not counted")
	}
	c.send(`{"type":"ping","password":"x"}`)
	c.expect(`{"id":null,"type":"result","success":false,"error":{"code":"invalid_format","message":"Message incorrectly formatted."}}`)
	c.send(`{"id":7,"type":"ping","x":1}`)
	c.expect(`{"id":7,"type":"result","success":false,"error":{"code":"invalid_format","message":"extra keys not allowed. Got {'id': 7, 'type': 'ping', 'x': 1}"}}`)
	c.send(`[{"id":8,"type":"ping"},{"id":9,"type":"ping"}]`)
	c.expect(`{"id":8,"type":"pong"}`)
	c.expect(`{"id":9,"type":"pong"}`)
}

func TestSubscribeEntities(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	if err := e.h.States.Set("light.kitchen", "on", pyval.DictOf("brightness", int64(100)), core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	c.send(`{"id":1,"type":"subscribe_entities","entity_ids":["light.kitchen"]}`)
	c.expect(`{"id":1,"type":"result","success":true,"result":null}`)
	if got := c.recv(); !strings.HasPrefix(got, `{"id":1,"type":"event","event":{"a":{"light.kitchen":{"s":"on","a":{"brightness":100},"c":"`) {
		t.Fatalf("initial: %s", got)
	}
	_ = e.h.States.Set("light.kitchen", "on", pyval.DictOf("brightness", int64(50)), core.SetOptions{})
	if got := c.recv(); !strings.HasPrefix(got, `{"type":"event","event":{"c":{"light.kitchen":{"+":{"lu":`) ||
		!strings.Contains(got, `"a":{"brightness":50}}}}},"id":1}`) {
		t.Fatalf("diff: %s", got)
	}
	_ = e.h.States.Set("light.other", "on", nil, core.SetOptions{})
	e.h.States.Remove("light.kitchen", nil)
	c.expect(`{"type":"event","event":{"r":["light.kitchen"]},"id":1}`)
}

func TestCoalesce(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	c.send(`{"id":1,"type":"supported_features","features":{"coalesce_messages":1}}`)
	c.expect(`{"id":1,"type":"result","success":true,"result":null}`)
	c.send(`[{"id":2,"type":"ping"},{"id":3,"type":"ping"},{"id":4,"type":"ping"}]`)
	got := c.recv()
	for !strings.Contains(got, `"id":4`) {
		got += c.recv()
	}
	if !strings.HasPrefix(got, `[`) {
		t.Fatalf("not coalesced: %s", got)
	}
}

func TestNonAdmin(t *testing.T) {
	e := newEnv(t, auth.GroupIDUser)
	c := e.login(t)
	c.send(`{"id":1,"type":"fire_event","event_type":"x"}`)
	c.expect(`{"id":1,"type":"result","success":false,"error":{"code":"unauthorized","message":"Unauthorized"}}`)
	c.send(`{"id":2,"type":"subscribe_events","event_type":"call_service"}`)
	c.expect(`{"id":2,"type":"result","success":false,"error":{"code":"unauthorized","message":"Unauthorized"}}`)
	c.send(`{"id":3,"type":"subscribe_events","event_type":"state_changed"}`)
	c.expect(`{"id":3,"type":"result","success":true,"result":null}`)
}

func TestRevokeClosesConnection(t *testing.T) {
	e := newEnv(t)
	c := e.login(t)
	c.send(`{"id":1,"type":"ping"}`)
	c.recv()
	rt := e.m.ValidateAccessToken(e.token)
	e.m.RemoveRefreshToken(rt)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := c.ws.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatalf("connection still open: %v", err)
	}
}

func TestGetServicesAndSources(t *testing.T) {
	e := newEnv(t)
	noop := func(context.Context, *core.ServiceCall) (*pyval.Dict, error) { return nil, nil }
	e.h.Services.Register("light", "turn_on", &core.Service{Handler: noop})
	e.h.Services.Register("hago_test", "run", &core.Service{Handler: noop, SupportsResponse: core.ResponseOptional})
	e.h.Services.Register("light", "toggle", &core.Service{Handler: noop})
	c := e.login(t)
	c.send(`{"id":1,"type":"get_services"}`)
	got := c.recv()
	for _, want := range []string{
		`{"id":1,"type":"result","success":true,"result":{"light":{"turn_on":{"fields":{"transition":`,
		`"hago_test":{"run":{"fields":{},"response":{"optional":true}}}}}`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("get_services lacks %s:\n%s", want, got)
		}
	}
	if strings.Index(got, `"turn_on"`) > strings.Index(got, `"toggle"`) || strings.Index(got, `"light"`) > strings.Index(got, `"hago_test"`) {
		t.Fatal("services not in registration order")
	}
	c.send(`{"id":2,"type":"entity/source"}`)
	c.expect(`{"id":2,"type":"result","success":true,"result":{}}`)
}

func TestUnknownCommandsBounded(t *testing.T) {
	e := newEnv(t)
	for i := range maxUnknown + 10 {
		e.api.countUnknown(strings.Repeat("x", i+1))
	}
	e.api.countUnknown("x")
	if n := len(e.api.UnknownCommands()); n != maxUnknown || e.api.UnknownCommands()["x"] != 2 {
		t.Fatalf("got %d types", n)
	}
}

func TestHandleExceptionLogsUnknownError(t *testing.T) {
	e := newEnv(t)
	var buf bytes.Buffer
	e.api.log = slog.New(slog.NewTextHandler(&buf, nil))
	e.api.Register(&Command{
		Type: "boom/cmd",
		Handler: func(*Conn, *Msg) error {
			return errors.New("disk full")
		},
	})
	c := e.login(t)
	c.send(`{"id":7,"type":"boom/cmd"}`)
	c.expect(`{"id":7,"type":"result","success":false,"error":{"code":"unknown_error","message":"Unknown error"}}`)
	c.send(`{"id":8,"type":"ping"}`)
	c.expect(`{"id":8,"type":"pong"}`)
	got := buf.String()
	for _, want := range []string{"Unknown error (unknown_error) Paulus", "type=boom/cmd", `err="disk full"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("log missing %q:\n%s", want, got)
		}
	}
}
