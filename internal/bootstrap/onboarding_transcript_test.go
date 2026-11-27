package bootstrap

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type obStep struct {
	Name    string            `json:"name"`
	Method  string            `json:"method"`
	Path    string            `json:"path"`
	JSON    *string           `json:"json"`
	Form    *string           `json:"form"`
	Bearer  string            `json:"bearer"`
	NoBody  bool              `json:"nobody"`
	Capture map[string]string `json:"capture"`
	WS      []map[string]any  `json:"ws"`
}

// TestGoldenOnboardingTranscript replays tools/golden/onboarding_transcript.py
// on an empty config dir.
func TestGoldenOnboardingTranscript(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("../../testdata/golden/onboarding/transcript.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Steps []struct {
			Step     obStep         `json:"step"`
			Response map[string]any `json:"response"`
			Frames   []string       `json:"frames"`
		} `json:"steps"`
	}
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	if len(golden.Steps) < 20 {
		t.Fatalf("%d steps", len(golden.Steps))
	}
	dir, base := httpInstance(t, nil, "")
	abs, _ := filepath.Abs(dir.dir)
	n := &normalizer{version: strings.NewReplacer(), known: map[string]bool{}, configDir: abs, ulids: map[string]int{},
		hexes: map[string]int{}, env: map[string]string{}}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, g := range golden.Steps {
		st := g.Step
		if st.WS != nil {
			replayWS(t, base, n, st.Name, st.Bearer, st.WS, g.Frames)
			continue
		}
		var body *string
		switch {
		case st.JSON != nil:
			body = st.JSON
		case st.Form != nil:
			body = st.Form
		}
		replayHTTP(t, client, base, n, httpStep{Name: st.Name, Method: st.Method, Path: st.Path, Body: body,
			Form: st.Form != nil, Bearer: st.Bearer, NoBody: st.NoBody, Capture: st.Capture}, g.Response)
	}
}

// replayWS sends cmds over a websocket authenticated as bearer and
// compares the normalized replies with want.
func replayWS(t *testing.T, base string, n *normalizer, name, bearer string, cmds []map[string]any, want []string) {
	t.Helper()
	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	recvFrame(ws, 5*time.Second)
	auth, _ := json.Marshal(map[string]any{"type": "auth", "access_token": n.env[bearer]})
	_ = ws.Write(ctx, websocket.MessageText, auth)
	recvFrame(ws, 5*time.Second)
	for i, cmd := range cmds {
		cmd["id"] = i + 1
		m, _ := json.Marshal(cmd)
		_ = ws.Write(ctx, websocket.MessageText, m)
		f, _, _ := recvFrame(ws, 5*time.Second)
		if got := n.norm(f); got != want[i] {
			t.Errorf("%s %s:\n got  %s\n want %s", name, m, got, want[i])
		}
	}
}

// httpStep is one HTTP request of a golden transcript.
type httpStep struct {
	Name, Method, Path string
	Body               *string
	Form               bool // the body is form-encoded, not JSON
	Bearer             string
	NoBody             bool
	Capture            map[string]string
}

// replayHTTP sends st and compares status, Content-Type, Location and the
// normalized body with want.
func replayHTTP(t *testing.T, client *http.Client, base string, n *normalizer, st httpStep, want map[string]any) {
	t.Helper()
	var body io.Reader
	if st.Body != nil {
		body = strings.NewReader(n.subst(*st.Body))
	}
	req, _ := http.NewRequest(st.Method, base+st.Path, body)
	if st.Body != nil {
		ct := "application/json"
		if st.Form {
			ct = "application/x-www-form-urlencoded"
		}
		req.Header.Set("Content-Type", ct)
	}
	if st.Bearer != "" {
		req.Header.Set("Authorization", "Bearer "+n.env[st.Bearer])
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	got := map[string]any{"status": float64(resp.StatusCode)}
	for _, h := range []string{"Content-Type", "Location"} {
		if v := resp.Header.Get(h); v != "" {
			got[h] = v
		}
	}
	if st.Capture != nil && resp.StatusCode == 200 {
		var data map[string]any
		_ = json.Unmarshal(raw, &data)
		for k, v := range st.Capture {
			s, _ := data[k].(string)
			n.set(v, s)
		}
	}
	if !st.NoBody {
		got["body"] = strings.ReplaceAll(n.norm(string(raw)), base, "{base}")
	}
	gj, _ := json.Marshal(got)
	wj, _ := json.Marshal(want)
	if string(gj) != string(wj) {
		t.Errorf("%s:\n got  %s\n want %s", st.Name, gj, wj)
	}
}
