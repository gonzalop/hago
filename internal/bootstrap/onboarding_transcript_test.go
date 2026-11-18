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
	dir, base := httpInstance(t, nil)
	abs, _ := filepath.Abs(dir.dir)
	n := &normalizer{version: strings.NewReplacer(), known: map[string]bool{}, configDir: abs, ulids: map[string]int{},
		hexes: map[string]int{}, env: map[string]string{}}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, g := range golden.Steps {
		st := g.Step
		if st.WS != nil {
			ctx := context.Background()
			ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
			if err != nil {
				t.Fatal(err)
			}
			ws.SetReadLimit(-1)
			recvFrame(ws, 5*time.Second)
			auth, _ := json.Marshal(map[string]any{"type": "auth", "access_token": n.env[st.Bearer]})
			_ = ws.Write(ctx, websocket.MessageText, auth)
			recvFrame(ws, 5*time.Second)
			for i, cmd := range st.WS {
				cmd["id"] = i + 1
				m, _ := json.Marshal(cmd)
				_ = ws.Write(ctx, websocket.MessageText, m)
				f, _, _ := recvFrame(ws, 5*time.Second)
				if got := n.norm(f); got != g.Frames[i] {
					t.Errorf("%s %s:\n got  %s\n want %s", st.Name, m, got, g.Frames[i])
				}
			}
			ws.CloseNow()
			continue
		}
		var body io.Reader
		req, _ := http.NewRequest(st.Method, base+st.Path, nil)
		switch {
		case st.JSON != nil:
			body = strings.NewReader(n.subst(*st.JSON))
			req, _ = http.NewRequest(st.Method, base+st.Path, body)
			req.Header.Set("Content-Type", "application/json")
		case st.Form != nil:
			body = strings.NewReader(n.subst(*st.Form))
			req, _ = http.NewRequest(st.Method, base+st.Path, body)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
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
		wj, _ := json.Marshal(g.Response)
		if string(gj) != string(wj) {
			t.Errorf("%s:\n got  %s\n want %s", st.Name, gj, wj)
		}
	}
}
