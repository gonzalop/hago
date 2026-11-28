package rest_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/components/rest"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

func addRestPlatforms(t *testing.T, r *rest.Integration, cfg *config.Config, env *template.Env, domains ...string) {
	t.Helper()
	for _, dom := range domains {
		for _, it := range cfg.PerPlatform(dom) {
			v, err := schema.PlatformSchemaBase.Validate(it.Config)
			if err != nil {
				t.Fatalf("base validate %s: %v", dom, err)
			}
			pv, err := rest.ValidatePlatform(env, dom, v.(*pyval.Dict))
			if err != nil {
				t.Fatalf("ValidatePlatform %s: %v", dom, err)
			}
			if err := r.AddPlatform(context.Background(), dom, pv); err != nil {
				t.Fatalf("AddPlatform %s: %v", dom, err)
			}
		}
	}
}

func TestRestSwitchUnknownStateAnd2xx(t *testing.T) {
	var bodyVal atomic.Value
	bodyVal.Store("MAYBE")
	var postStatus atomic.Int32
	postStatus.Store(http.StatusNoContent)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(bodyVal.Load().(string)))
			return
		}
		w.WriteHeader(int(postStatus.Load()))
	}))
	defer srv.Close()

	cfg, dir := loadConfigYAML(t, `
switch:
  - platform: rest
    name: Parity Switch
    resource: "`+srv.URL+`"
    body_on: "ON"
    body_off: "OFF"
`)
	h, m, env := newTestEnv(t, dir)
	switchcomp.Setup(m)
	r, err := rest.Setup(context.Background(), rest.Options{Entities: m, Templates: env, Config: cfg})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer r.Stop()
	addRestPlatforms(t, r, cfg, env, switchcomp.Domain)
	if st := h.States.Get("switch.parity_switch"); st == nil || st.State != "unknown" {
		t.Fatalf("expected unknown for unmatched body, got %+v", st)
	}

	// 204 No Content on turn_on succeeds and updates state to on.
	if _, err := h.Services.Call(context.Background(), switchcomp.Domain, "turn_on",
		pyval.DictOf("entity_id", "switch.parity_switch"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("turn_on 204 failed: %v", err)
	}
	if st := h.States.Get("switch.parity_switch"); st == nil || st.State != "on" {
		t.Fatalf("expected on after 204 turn_on, got %+v", st)
	}

	// Non-2xx returns error.
	postStatus.Store(http.StatusInternalServerError)
	if _, err := h.Services.Call(context.Background(), switchcomp.Domain, "turn_off",
		pyval.DictOf("entity_id", "switch.parity_switch"), core.CallOptions{Blocking: true}); err == nil {
		t.Fatal("expected error on 500 turn_off")
	}
}

func TestRestNotifyTargetTitleTemplateAndDigest(t *testing.T) {
	var gotBody map[string]any
	var gotDigest atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.Header.Get("Authorization"), "Digest ") {
			w.Header().Set("WWW-Authenticate", `Digest realm="hago", nonce="n123", qop="auth", algorithm=MD5`)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		gotDigest.Store(true)
		b, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(b, &gotBody)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfg, dir := loadConfigYAML(t, `
notify:
  - platform: rest
    name: parity_notifier
    resource: "`+srv.URL+`"
    method: POST_JSON
    authentication: digest
    username: alice
    password: secret
    title_param_name: heading
    target_param_name: recipient
    data_template:
      echo: "{{ title }}:{{ message }}"
`)
	h, m, env := newTestEnv(t, dir)
	r, err := rest.Setup(context.Background(), rest.Options{Entities: m, Templates: env, Config: cfg})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer r.Stop()
	addRestPlatforms(t, r, cfg, env, notify.Domain)

	if _, err := h.Services.Call(context.Background(), notify.Domain, "parity_notifier",
		pyval.DictOf("message", "hi", "target", pyval.NewList("first", "second")),
		core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("notify call failed: %v", err)
	}
	if !gotDigest.Load() {
		t.Fatal("expected Digest auth challenge to succeed")
	}
	if gotBody["heading"] != "Home Assistant" {
		t.Fatalf("heading = %v, want Home Assistant", gotBody["heading"])
	}
	if gotBody["recipient"] != "first" {
		t.Fatalf("recipient = %v, want first", gotBody["recipient"])
	}
	if gotBody["echo"] != "Home Assistant:hi" {
		t.Fatalf("echo = %v, want Home Assistant:hi", gotBody["echo"])
	}
}
