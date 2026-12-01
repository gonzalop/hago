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
	"github.com/gonzalop/hago/internal/schema"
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

func TestWSDeferAuthClose(t *testing.T) {
	t.Run("self_revoke_replies_then_closes", func(t *testing.T) {
		e := newEnv(t)
		e.api.Register(&Command{
			Type: "test/self_revoke",
			Handler: func(c *Conn, m *Msg) error {
				c.DeferAuthClose(func() {
					rt := e.m.RefreshToken(c.RefreshTokenID)
					if rt != nil {
						e.m.RemoveRefreshToken(rt)
					}
					c.SendResult(m.ID, "bye")
				})
				return nil
			},
		})
		c := e.login(t)
		c.send(`{"id":1,"type":"test/self_revoke"}`)
		c.expect(`{"id":1,"type":"result","success":true,"result":"bye"}`)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, _, err := c.ws.Read(ctx); err == nil {
			t.Fatal("expected connection to close after deferred self-revocation")
		}
	})

	t.Run("panic_decrements_deferring", func(t *testing.T) {
		e := newEnv(t)
		e.api.Register(&Command{
			Type: "test/panic_defer",
			Handler: func(c *Conn, _ *Msg) error {
				c.DeferAuthClose(func() {
					panic("boom")
				})
				return nil
			},
		})
		c := e.login(t)
		c.send(`{"id":1,"type":"test/panic_defer"}`)
		reply := c.recv()
		if !strings.Contains(reply, `"code":"unknown_error"`) {
			t.Fatalf("got %s, want unknown_error", reply)
		}
		// Revoking the token now must still close the connection (deferring == 0).
		for _, rt := range e.user.RefreshTokens() {
			e.m.RemoveRefreshToken(rt)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, _, err := c.ws.Read(ctx); err == nil {
			t.Fatal("expected connection to close on revocation after panicked DeferAuthClose")
		}
	})
}

func TestWSCheckUserDenials(t *testing.T) {
	e := newEnv(t) // Paulus is admin, non-owner, non-system, active
	cases := []struct {
		name  string
		check UserCheck
		want  string
	}{
		{"only_owner", UserCheck{OnlyOwner: true}, `"code":"only_owner"`},
		{"only_system_user", UserCheck{OnlySystemUser: true}, `"code":"only_system_user"`},
	}
	for i, tc := range cases {
		check := tc.check
		e.api.Register(&Command{
			Type:    "test/check_" + tc.name,
			User:    &check,
			Handler: func(c *Conn, m *Msg) error { c.SendResult(m.ID, "ok"); return nil },
		})
		c := e.login(t)
		c.send(`{"id":` + pyval.Str(int64(i+1)) + `,"type":"test/check_` + tc.name + `"}`)
		if got := c.recv(); !strings.Contains(got, tc.want) {
			t.Fatalf("%s: got %s, want %s", tc.name, got, tc.want)
		}
	}

	// NoSystemUser denial with a system-generated user.
	e.api.Register(&Command{
		Type:    "test/no_sys",
		User:    &UserCheck{NoSystemUser: true},
		Handler: func(c *Conn, m *Msg) error { c.SendResult(m.ID, "ok"); return nil },
	})
	sysUser, err := e.m.CreateSystemUser("Sys", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	sysRT, err := e.m.CreateRefreshToken(sysUser, auth.RefreshTokenCreate{TokenType: auth.TokenTypeSystem})
	if err != nil {
		t.Fatal(err)
	}
	sysTok, err := e.m.CreateAccessToken(sysRT, nil)
	if err != nil {
		t.Fatal(err)
	}
	sc := e.dial(t)
	_ = sc.recv()
	sc.send(`{"type":"auth","access_token":"` + sysTok + `"}`)
	_ = sc.recv()
	sc.send(`{"id":1,"type":"test/no_sys"}`)
	if got := sc.recv(); !strings.Contains(got, `"code":"not_system_user"`) {
		t.Fatalf("no_system_user: got %s", got)
	}

	// Inactive user denial via direct checkUser check (active token cannot connect once deactivated).
	var gotErr []byte
	inactiveConn := &Conn{
		User: e.user,
		local: func(b []byte) {
			gotErr = append([]byte(nil), b...)
		},
	}
	e.m.UpdateUser(e.user, auth.UserUpdate{IsActive: new(false)})
	if inactiveConn.checkUser(9, &UserCheck{}) {
		t.Fatal("expected checkUser to reject inactive user")
	}
	if !strings.Contains(string(gotErr), `"code":"only_active_user"`) {
		t.Fatalf("inactive user: got %s", gotErr)
	}
}

func TestWSCallServiceErrors(t *testing.T) {
	e := newEnv(t)
	e.h.Services.Register("demo", "child_missing", &core.Service{
		Handler: func(context.Context, *core.ServiceCall) (*pyval.Dict, error) {
			return nil, &core.ServiceNotFound{Domain: "demo", Service: "missing"}
		},
	})
	e.h.Services.Register("demo", "invalid_schema", &core.Service{
		Handler: func(context.Context, *core.ServiceCall) (*pyval.Dict, error) {
			return nil, &schema.Invalid{Msg: "bad value"}
		},
	})
	e.h.Services.Register("demo", "validation_err", &core.Service{
		Handler: func(context.Context, *core.ServiceCall) (*pyval.Dict, error) {
			return nil, &core.ServiceValidationError{Message: "out of range"}
		},
	})
	e.h.Services.Register("demo", "ha_err", &core.Service{
		Handler: func(context.Context, *core.ServiceCall) (*pyval.Dict, error) {
			return nil, &core.HomeAssistantError{Msg: "device offline"}
		},
	})
	e.h.Services.Register("demo", "unknown_err", &core.Service{
		Handler: func(context.Context, *core.ServiceCall) (*pyval.Dict, error) {
			return nil, errors.New("boom")
		},
	})

	c := e.login(t)
	cases := []struct {
		id      int
		service string
		want    []string
	}{
		{1, "no_such", []string{`"code":"not_found"`, `Service demo.no_such not found.`}},
		{2, "child_missing", []string{`"code":"home_assistant_error"`, `Service demo.missing called service demo.child_missing which was not found.`, `"translation_key":"child_service_not_found"`}},
		{3, "invalid_schema", []string{`"code":"invalid_format"`, `bad value`}},
		{4, "validation_err", []string{`"code":"service_validation_error"`, `Validation error: out of range`}},
		{5, "ha_err", []string{`"code":"home_assistant_error"`, `device offline`}},
		{6, "unknown_err", []string{`"code":"unknown_error"`, `boom`}},
	}
	for _, tc := range cases {
		c.send(`{"id":` + pyval.Str(int64(tc.id)) + `,"type":"call_service","domain":"demo","service":"` + tc.service + `"}`)
		got := c.recv()
		for _, w := range tc.want {
			if !strings.Contains(got, w) {
				t.Fatalf("service %s: got %s, missing %q", tc.service, got, w)
			}
		}
	}
}
