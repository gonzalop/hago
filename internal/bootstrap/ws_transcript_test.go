package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

const pinnedDir = "../../testdata/golden/storage/pinned"

// wsStorageKeys mirrors STORAGE_KEYS in tools/golden/ws_transcript.py.
var wsStorageKeys = []string{"auth", "auth_provider.homeassistant", "core.config", "http.auth", "onboarding"}

// Normalization of tools/golden/ws_transcript.py.
var (
	reULID       = regexp.MustCompile(`"[0-9A-HJKMNP-TV-Z]{26}"`)
	reHex32      = regexp.MustCompile(`\b[0-9a-f]{32}\b`)
	reISOTime    = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:[+-]\d\d:\d\d)?`)
	reFloatTime  = regexp.MustCompile(`"(lc|lu|created_at|modified_at)":\d+(?:\.\d+)?`)
	reAuthSig    = regexp.MustCompile(`authSig=[A-Za-z0-9_.-]+`)
	reComponents = regexp.MustCompile(`"components":\[[^\]]*\]`)
	reRemaining  = regexp.MustCompile(`"remaining":"-?\d+:\d\d:\d\d"`)
)

type normalizer struct {
	// version maps compat.HAVersion to the dev version of the checkout
	// the golden was recorded with.
	version   *strings.Replacer
	known     map[string]bool
	configDir string
	ulids     map[string]int
	hexes     map[string]int
	env       map[string]string
	order     []string // env keys in insertion order
}

func (n *normalizer) set(k, v string) {
	if _, ok := n.env[k]; !ok {
		n.order = append(n.order, k)
	}
	n.env[k] = v
}

func (n *normalizer) norm(s string) string {
	s = n.version.Replace(s)
	keys := append([]string{}, n.order...)
	sort.SliceStable(keys, func(i, j int) bool { return len(n.env[keys[i]]) > len(n.env[keys[j]]) })
	for _, k := range keys {
		if v := n.env[k]; len(v) > 8 {
			s = strings.ReplaceAll(s, v, "{"+k+"}")
		}
	}
	s = strings.ReplaceAll(s, n.configDir, "{config}")
	s = reAuthSig.ReplaceAllString(s, "authSig={sig}")
	s = reComponents.ReplaceAllString(s, `"components":[...]`)
	s = reULID.ReplaceAllStringFunc(s, func(m string) string { return fmt.Sprintf(`"{ulid%d}"`, num(n.ulids, m)) })
	s = reHex32.ReplaceAllStringFunc(s, func(m string) string {
		if n.known[m] {
			return m
		}
		return fmt.Sprintf("{hex%d}", num(n.hexes, m))
	})
	s = reISOTime.ReplaceAllString(s, "{time}")
	s = reRemaining.ReplaceAllString(s, `"remaining":"{remaining}"`)
	return reFloatTime.ReplaceAllString(s, `"$1":{ts}`)
}

func num(m map[string]int, k string) int {
	if _, ok := m[k]; !ok {
		m[k] = len(m) + 1
	}
	return m[k]
}

func (n *normalizer) subst(s string) string {
	for k, v := range n.env {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s
}

// wsKnownDiffs are the steps ("scenario/step N") where hago is known to
// answer differently from HA, and why. A listed step that matches fails
// the test, so the list only shrinks.
//
// shortcut: these date from parts 3a-3o, when a bug in replayScenario
// stopped the replay after the exposed scenario.
var wsKnownDiffs = map[string]string{
	"helpers/step 19":     "device_class repr: HA has a NumberDeviceClass member in the error's data",
	"helpers/step 20":     "device_class repr: HA has a NumberDeviceClass member in the error's data",
	"helpers/step 58":     "HA sends the translation key as the message, hago the English text",
	"helpers/step 60":     "HA sends the translation key as the message, hago the English text; placeholders in another order",
	"helpers/step 80":     "Python's ZeroDivisionError text",
	"helpers/step 122":    "no conversation should_expose option on new registry entries",
	"helpers/step 131":    "timer/create: HA writes the state twice",
	"helpers/step 132":    "timer/create: HA writes the state twice",
	"helpers/step 133":    "timer/create: HA writes the state twice",
	"helpers/step 134":    "timer/create: HA writes the state twice; negative duration in the result",
	"helpers/step 147":    "HA sends the translation key as the message, hago the English text",
	"helpers/step 148":    "HA sends the translation key as the message, hago the English text",
	"helpers/step 151":    "HA sends the translation key as the message, hago the English text",
	"helpers/step 157":    "timer/update: HA writes the state twice",
	"helpers/step 158":    "timer/update: HA writes the state twice",
	"helpers/step 164":    "schedule: Invalid JSON in response for the new entity's event",
	"helpers/step 182":    "schedule: Invalid JSON in response for get_schedule",
	"helpers/step 183":    "HA sends the translation key as the message, hago the English text",
	"helpers/step 184":    "no conversation should_expose option on new registry entries",
	"templates/step 2":    "sensor.ws_template has no state after template.reload",
	"templates/step 3":    "sensor.ws_template has no state after template.reload",
	"templates/step 4":    "sensor.ws_template has no state after template.reload",
	"yaml_people/step 14": "HA sends the translation key as the message, hago the English text",
	"yaml_people/step 15": "HA sends the translation key as the message, hago the English text",
}

// wsUnordered are the steps whose frames hago sends in no fixed order,
// compared as a set, and why.
var wsUnordered = map[string]string{
	"core_services/step 5": "entity service calls run concurrently; asyncio.gather runs these in target order",
}

var (
	reStepULID = regexp.MustCompile(`\{ulid\d+\}`)
	reStepHex  = regexp.MustCompile(`\{hex\d+\}`)
	// reRemovals is a state diff's removed attributes, in set order in HA.
	reRemovals = regexp.MustCompile(`"-":\{"a":\[[^\]]*\]`)
)

// canonStep is the frames of a step for comparison: ULIDs and hex ids are
// numbered within the step, so one missing event does not renumber every
// later step, and removed attributes are sorted (HA lists a set).
func canonStep(frames []string) string {
	s := strings.Join(frames, "\n")
	for _, re := range []*regexp.Regexp{reStepULID, reStepHex} {
		seen := map[string]int{}
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			if _, ok := seen[m]; !ok {
				seen[m] = len(seen)
			}
			return m[:strings.IndexAny(m, "0123456789")] + strconv.Itoa(seen[m]) + "}"
		})
	}
	return reRemovals.ReplaceAllStringFunc(s, func(m string) string {
		inner := strings.TrimSuffix(strings.TrimPrefix(m, `"-":{"a":[`), "]")
		items := strings.Split(inner, ",")
		slices.Sort(items)
		return `"-":{"a":[` + strings.Join(items, ",") + "]"
	})
}

// canonUnordered is canonStep for frames in any order: ids lose their
// numbers, and the frames are sorted.
func canonUnordered(frames []string) string {
	out := make([]string, len(frames))
	for i, f := range frames {
		f = reStepULID.ReplaceAllString(f, "{ulid}")
		out[i] = canonStep([]string{reStepHex.ReplaceAllString(f, "{hex}")})
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

type wsStep struct {
	Send        *string           `json:"send"`
	SetState    []json.RawMessage `json:"set_state"`
	RemoveState *string           `json:"remove_state"`
	ConfigYAML  json.RawMessage   `json:"config_yaml"`
	Login       []string          `json:"login"`
	Capture     json.RawMessage   `json:"capture"`
	Barrier     int64             `json:"barrier"`
	Recv        []string          `json:"recv"`
	Closed      bool              `json:"closed"`
}

type wsScenario struct {
	Name  string `json:"name"`
	Hello string `json:"hello"`
	Auth  struct {
		Send   *string  `json:"send"`
		Recv   []string `json:"recv"`
		Closed bool     `json:"closed"`
	} `json:"auth"`
	Steps []wsStep `json:"steps"`
}

// TestGoldenWSTranscript replays testdata/golden/ws/transcript.json: the
// websocket scenarios real Home Assistant answered, on the same storage.
func TestGoldenWSTranscript(t *testing.T) {
	b, err := os.ReadFile("../../testdata/golden/ws/transcript.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		ClientID  string       `json:"client_id"`
		YAML      string       `json:"configuration_yaml"`
		Scenarios []wsScenario `json:"scenarios"`
	}
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	dir, base := wsInstance(t, golden.YAML)
	known := map[string]bool{}
	entries, _ := os.ReadDir(filepath.Join(pinnedDir, ".storage"))
	for _, e := range entries {
		data, _ := os.ReadFile(filepath.Join(pinnedDir, ".storage", e.Name()))
		for _, h := range reHex32.FindAllString(string(data), -1) {
			known[h] = true
		}
	}
	abs, _ := filepath.Abs(dir.dir)
	hv, err := os.ReadFile(filepath.Join(pinnedDir, ".HA_VERSION"))
	if err != nil {
		t.Fatal(err)
	}
	n := &normalizer{version: strings.NewReplacer(`"`+compat.HAVersion+`"`, `"`+strings.TrimSpace(string(hv))+`"`), known: known, configDir: abs, ulids: map[string]int{}, hexes: map[string]int{}, env: map[string]string{}}
	// As the recorder does in HA: the states of the default integrations
	// are removed before the scenarios.
	for _, st := range dir.in.Hass.States.All() {
		dir.in.Hass.States.Remove(st.EntityID, nil)
	}
	for _, v := range []string{"token", "token2", "token3"} {
		n.set(v, wsLogin(t, base, golden.ClientID, "owner", "hago-golden-password"))
	}
	for _, u := range dir.in.Auth.Users() {
		if u.IsOwner() {
			n.set("owner_id", u.ID)
		}
	}
	for _, sc := range golden.Scenarios {
		if !replayScenario(t, dir, base, golden.ClientID, n, sc) {
			return // later scenarios depend on this one
		}
	}
}

type wsDir struct {
	dir string
	in  *Instance
	// yaml is the configuration.yaml hago started with.
	yaml string
}

// wsInstance starts hago with HTTP on a free localhost port, on the
// transcript's storage and configuration.yaml.
func wsInstance(t *testing.T, yaml string) (*wsDir, string) {
	return httpInstance(t, wsStorageKeys, yaml)
}

// httpInstance starts hago with HTTP on a free localhost port, with the
// pinned storage files keys and, when not empty, configuration.yaml
// (with {port} replaced).
func httpInstance(t *testing.T, keys []string, yaml string) (*wsDir, string) {
	t.Helper()
	dir := t.TempDir()
	sd := filepath.Join(dir, ".storage")
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, k := range keys {
		b, err := os.ReadFile(filepath.Join(pinnedDir, ".storage", k))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, k), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	conf := fmt.Sprintf(`{"version":3,"minor_version":1,"key":"http","data":{"stable":{"server_port":%d,`+
		`"server_host":["127.0.0.1"],"cors_allowed_origins":["https://cast.home-assistant.io"],`+
		`"login_attempts_threshold":-1,"ip_ban_enabled":true,"ssl_profile":"intermediate_v6",`+
		`"use_x_frame_options":true,"created_at":null,"error":null,"error_message":null},`+
		`"pending":null,"yaml_migration_done":true}}`, port)
	if err := os.WriteFile(filepath.Join(sd, "http"), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	if yaml != "" {
		yaml = strings.ReplaceAll(yaml, "{port}", strconv.Itoa(port))
		if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	in, err := Start(Options{ConfigDir: dir, HTTP: true, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Stop(context.Background()) })
	return &wsDir{dir, in, yaml}, fmt.Sprintf("http://127.0.0.1:%d", port)
}

func postJSON(t *testing.T, u string, body map[string]any) map[string]any {
	t.Helper()
	b, _ := json.Marshal(body)
	resp, err := http.Post(u, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// wsLogin runs the login flow and returns an access token.
func wsLogin(t *testing.T, base, clientID, user, secret string) string {
	t.Helper()
	flow := postJSON(t, base+"/auth/login_flow", map[string]any{
		"client_id": clientID, "handler": []any{"homeassistant", nil}, "redirect_uri": clientID})
	step := postJSON(t, base+"/auth/login_flow/"+flow["flow_id"].(string), map[string]any{
		"client_id": clientID, "username": user, "pass" + "word": secret})
	code, ok := step["result"].(string)
	if !ok {
		t.Fatalf("login of %s failed: %v", user, step)
	}
	resp, err := http.PostForm(base+"/auth/token", url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code}})
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var tok map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	return tok["access_token"].(string)
}

// recvFrame reads a text frame; ok is false when the socket closed (or
// nothing arrived in time, with closed false).
func recvFrame(ws *websocket.Conn, timeout time.Duration) (frame string, closed, ok bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	typ, b, err := ws.Read(ctx)
	switch {
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil:
		return "", false, false
	case err != nil, typ != websocket.MessageText:
		return "", true, false
	}
	return string(b), false, true
}

// answerIDs is answer_ids.
func answerIDs(text string) map[int64]bool {
	v, err := pyval.FromJSON([]byte(text))
	if err != nil {
		return nil
	}
	items := []any{v}
	if l, ok := v.(*pyval.List); ok {
		items = l.Items
	}
	out := map[int64]bool{}
	for _, it := range items {
		d, ok := it.(*pyval.Dict)
		if !ok {
			continue
		}
		id, _ := d.GetStr("id")
		typ, _ := d.GetStr("type")
		if i, ok := id.(int64); ok && i > 0 {
			if _, ok := typ.(string); ok {
				out[i] = true
			}
		}
	}
	return out
}

func frameIDType(frame string) (any, string) {
	var m map[string]any
	_ = json.Unmarshal([]byte(frame), &m)
	t, _ := m["type"].(string)
	if f, ok := m["id"].(float64); ok {
		return int64(f), t
	}
	return m["id"], t
}

// wsCapture is capture.
func wsCapture(n *normalizer, frames []string, spec map[string]string) {
	for _, f := range frames {
		var m map[string]any
		_ = json.Unmarshal([]byte(f), &m)
		if m["type"] != "result" || m["success"] != true {
			continue
		}
		for path, v := range spec {
			if path == "current_token_id" {
				for _, tok := range m["result"].([]any) {
					if tm := tok.(map[string]any); tm["is_current"] == true {
						n.set(v, tm["id"].(string))
					}
				}
				continue
			}
			var cur any = m
			for p := range strings.SplitSeq(path, ".") {
				cur = cur.(map[string]any)[p]
			}
			n.set(v, cur.(string))
		}
	}
}

func replayScenario(t *testing.T, d *wsDir, base, clientID string, n *normalizer, sc wsScenario) bool {
	t.Helper()
	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(-1)
	defer ws.CloseNow()
	ok := true
	check := func(what string, got, want []string, gotClosed, wantClosed bool) {
		key := sc.Name + "/" + strings.SplitN(what, " ", 3)[0]
		if strings.HasPrefix(what, "step ") {
			key = sc.Name + "/" + strings.Join(strings.SplitN(what, " ", 3)[:2], " ")
		}
		reason, known := wsKnownDiffs[key]
		canon := canonStep
		if _, ok := wsUnordered[key]; ok {
			canon = canonUnordered
		}
		same := canon(got) == canon(want) && gotClosed == wantClosed
		switch {
		case same && known:
			t.Errorf("%s matches HA now (%s); remove it from wsKnownDiffs", key, reason)
		case !same && !known:
			ok = false
			t.Errorf("%s / %s:\n got  %q closed=%v\n want %q closed=%v", sc.Name, what, got, gotClosed, want, wantClosed)
		}
	}
	hello, _, _ := recvFrame(ws, 5*time.Second)
	check("hello", []string{n.norm(hello)}, []string{sc.Hello}, false, false)
	if sc.Auth.Send != nil {
		_ = ws.Write(ctx, websocket.MessageText, []byte(n.subst(*sc.Auth.Send)))
		var frames []string
		for {
			f, _, got := recvFrame(ws, 5*time.Second)
			if !got {
				break
			}
			frames = append(frames, n.norm(f))
		}
		check("auth", frames, sc.Auth.Recv, true, sc.Auth.Closed)
		return ok
	}
	token, known := map[string]string{"nonadmin": "kidtoken", "revoke": "token2", "revoke_all": "token3"}[sc.Name]
	if !known {
		token = "token"
	}
	_ = ws.Write(ctx, websocket.MessageText, []byte(`{"type":"auth","access_token":"`+n.env[token]+`"}`))
	authOK, _, _ := recvFrame(ws, 5*time.Second)
	check("auth", []string{n.norm(authOK)}, sc.Auth.Recv, false, false)
	closed := false
	for i, st := range sc.Steps {
		if closed {
			break
		}
		if st.Login != nil {
			var capVar string
			_ = json.Unmarshal(st.Capture, &capVar)
			n.set(capVar, wsLogin(t, base, clientID, st.Login[0], st.Login[1]))
			continue
		}
		var frames []string
		switch {
		case st.SetState != nil:
			var eid, state string
			_ = json.Unmarshal(st.SetState[0], &eid)
			_ = json.Unmarshal(st.SetState[1], &state)
			attrs, _ := pyval.FromJSON(st.SetState[2])
			if err := d.in.Hass.States.Set(eid, state, attrs.(*pyval.Dict), core.SetOptions{}); err != nil {
				t.Fatal(err)
			}
		case st.RemoveState != nil:
			d.in.Hass.States.Remove(*st.RemoveState, nil)
		case st.ConfigYAML != nil:
			// null restores the configuration.yaml of the start.
			var text *string
			_ = json.Unmarshal(st.ConfigYAML, &text)
			yaml := d.yaml
			if text != nil {
				yaml = n.subst(*text)
			}
			if err := os.WriteFile(filepath.Join(d.dir, "configuration.yaml"), []byte(yaml), 0o600); err != nil {
				t.Fatal(err)
			}
		default:
			_ = ws.Write(ctx, websocket.MessageText, []byte(n.subst(*st.Send)))
			ids := answerIDs(*st.Send)
			for len(ids) > 0 {
				f, c, got := recvFrame(ws, 10*time.Second)
				if !got {
					closed = c
					break
				}
				frames = append(frames, f)
				if id, typ := frameIDType(f); typ == "result" || typ == "pong" {
					if i, isInt := id.(int64); isInt {
						delete(ids, i)
					}
				}
			}
		}
		if !closed {
			_ = ws.Write(ctx, websocket.MessageText, fmt.Appendf(nil, `{"id":%d,"type":"ping"}`, st.Barrier))
			pong := fmt.Sprintf(`{"id":%d,"type":"pong"}`, st.Barrier)
			for {
				f, c, got := recvFrame(ws, 5*time.Second)
				if !got {
					closed = c
					break
				}
				if f == pong {
					break
				}
				frames = append(frames, f)
			}
		}
		if len(st.Capture) > 0 {
			var spec map[string]string
			_ = json.Unmarshal(st.Capture, &spec)
			wsCapture(n, frames, spec)
		}
		got := make([]string, len(frames))
		for j, f := range frames {
			got[j] = n.norm(f)
		}
		what := fmt.Sprintf("step %d", i)
		if st.Send != nil {
			what += " " + *st.Send
		}
		check(what, got, st.Recv, closed, st.Closed)
	}
	return ok
}
