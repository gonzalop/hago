package bootstrap

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// TestGoldenRESTTranscript replays tools/golden/rest_transcript.py.
func TestGoldenRESTTranscript(t *testing.T) {
	b, err := os.ReadFile("../../testdata/golden/rest/transcript.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		ClientID string `json:"client_id"`
		Steps    []struct {
			Step struct {
				Name   string  `json:"name"`
				Method string  `json:"method"`
				Path   string  `json:"path"`
				Body   *string `json:"body"`
				Bearer *string `json:"bearer"`
				NoBody bool    `json:"nobody"`
			} `json:"step"`
			Response map[string]any `json:"response"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden.Steps) < 30 {
		t.Fatalf("%d steps", len(golden.Steps))
	}
	dir, base := wsInstance(t)
	known := map[string]bool{}
	entries, _ := os.ReadDir(filepath.Join(pinnedDir, ".storage"))
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(pinnedDir, ".storage", e.Name()))
		for _, h := range reHex32.FindAllString(string(data), -1) {
			known[h] = true
		}
	}
	abs, _ := filepath.Abs(dir.dir)
	hv, _ := os.ReadFile(filepath.Join(pinnedDir, ".HA_VERSION"))
	n := &normalizer{version: strings.NewReplacer(`"`+compat.HAVersion+`"`, `"`+strings.TrimSpace(string(hv))+`"`),
		known: known, configDir: abs, ulids: map[string]int{}, hexes: map[string]int{}, env: map[string]string{}}
	for _, st := range dir.in.Hass.States.All() {
		dir.in.Hass.States.Remove(st.EntityID, nil)
	}
	// The recorder's non-admin user.
	am := dir.in.Auth
	prov, err := auth.HassProviderOf(am)
	if err != nil {
		t.Fatal(err)
	}
	if err := prov.AddAuth("kid", "kid-golden-password"); err != nil {
		t.Fatal(err)
	}
	kid, err := am.CreateUser("Kid", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cred, err := prov.GetOrCreateCredentials(pyval.DictOf("username", "kid"))
	if err != nil {
		t.Fatal(err)
	}
	if err := am.LinkUser(kid, cred); err != nil {
		t.Fatal(err)
	}
	n.set("token", wsLogin(t, base, golden.ClientID, "owner", "hago-golden-password"))
	n.set("kid", wsLogin(t, base, golden.ClientID, "kid", "kid-golden-password"))
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, g := range golden.Steps {
		st := g.Step
		bearer := ""
		if st.Bearer != nil {
			bearer = *st.Bearer
		}
		replayHTTP(t, client, base, n, httpStep{Name: st.Name, Method: st.Method, Path: st.Path, Body: st.Body,
			Bearer: bearer, NoBody: st.NoBody}, g.Response)
	}

	// A service call answers with the states it changed (its context's),
	// not with other writes made meanwhile.
	h := dir.in.Hass
	h.Services.Register("golden", "set", &core.Service{SupportsResponse: core.ResponseOptional,
		Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			_ = h.States.Set("light.other", "on", nil, core.SetOptions{})
			_ = h.States.Set("light.changed", "on", nil, core.SetOptions{Context: call.Context})
			return pyval.DictOf("ok", true), nil
		}})
	for path, want := range map[string]string{
		"/api/services/golden/set":                 `[{"entity_id":"light.changed"`,
		"/api/services/golden/set?return_response": `{"changed_states":[],"service_response":{"ok":true}}`,
	} {
		req, _ := http.NewRequest("POST", base+path, nil)
		req.Header.Set("Authorization", "Bearer "+n.env["token"])
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !strings.HasPrefix(string(body), want) || strings.Contains(string(body), "light.other") {
			t.Errorf("%s: %s", path, body)
		}
	}

	// /api/stream: a ping on open, then the events asked for.
	req, _ := http.NewRequest("GET", base+"/api/stream?restrict=golden_stream", nil)
	req.Header.Set("Authorization", "Bearer "+n.env["token"])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("stream content type %q", ct)
	}
	r := bufio.NewReader(resp.Body)
	line := func() string {
		done := make(chan string, 1)
		go func() { s, _ := r.ReadString('\n'); done <- s }()
		select {
		case s := <-done:
			return s
		case <-time.After(5 * time.Second):
			t.Fatal("stream timed out")
			return ""
		}
	}
	if l := line(); l != "data: ping\n" {
		t.Fatalf("stream open: %q", l)
	}
	line()
	_ = dir.in.Hass.Bus.Fire("other_event", nil, "LOCAL", nil)
	_ = dir.in.Hass.Bus.Fire("golden_stream", pyval.DictOf("a", int64(1)), "LOCAL", nil)
	if l := line(); !strings.HasPrefix(l, `data: {"event_type":"golden_stream","data":{"a":1}`) {
		t.Fatalf("stream event: %q", l)
	}
}
