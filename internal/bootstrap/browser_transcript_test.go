package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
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
)

type browserMsg struct {
	D    string `json:"d"` // "s" sent by the page, "r" received
	ID   *int64 `json:"id"`
	Type string `json:"type"`
	Text string `json:"text"`
}

var (
	rePlaceholder = regexp.MustCompile(`"\{(ulid|hex)(\d+)\}"`)
	reTS          = regexp.MustCompile(`:\{ts\}`)
	reToken       = regexp.MustCompile(`"token":"[^"]+"`)
	// The internal URL takes the host's default address.
	reInternalURL = regexp.MustCompile(`"internal":"http://[^"]+"`)
)

// browserGaps are commands whose replies differ from HA's, with what
// closes the gap. The test fails when one of them starts to match.
var browserGaps = map[string]string{
	"diagnostics/list": "diagnostics is missing (browserMissing); the helpers page asks for it",
}

// browserMissing are integrations HA loads as frontend or person
// dependencies that hago does not have yet; they are left out of HA's
// replies listing integrations.
var browserMissing = []string{"diagnostics", "file_upload", "image_upload", "search"}

// browserComparable is a normalized reply text made comparable: values
// that depend on the run are replaced and, for replies listing
// integrations, what browserMissing names is dropped.
func browserComparable(typ, text string) string {
	switch typ {
	case "brands/access_token", "map_tiles/access_token":
		return reToken.ReplaceAllString(text, `"token":"{token}"`)
	case "system_log/list":
		// The log of the recording run.
		var m map[string]any
		_ = json.Unmarshal([]byte(text), &m)
		return fmt.Sprint(m["success"])
	case "network/url":
		return reInternalURL.ReplaceAllString(text, `"internal":"{internal}"`)
	case "network", "system_health/info":
		// The adapters are the host's: only loopback is compared.
	case "manifest/list", "frontend/get_translations", "get_services", "repairs/list_issues":
	case "frontend/get_icons":
		// HA iterates a set of components: the order follows string hashes.
	default:
		return text
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(reTS.ReplaceAllString(text, `:"{ts}"`)), &m); err != nil {
		return text
	}
	missing := func(domain string) bool { return slices.Contains(browserMissing, domain) }
	switch r := m["result"].(type) {
	case []any: // manifest/list: sorted by domain
		r = slices.DeleteFunc(r, func(x any) bool { d, _ := x.(map[string]any)["domain"].(string); return missing(d) })
		slices.SortFunc(r, func(a, b any) int {
			return strings.Compare(a.(map[string]any)["domain"].(string), b.(map[string]any)["domain"].(string))
		})
		m["result"] = r
	case map[string]any:
		switch typ {
		case "get_services":
			for _, d := range browserMissing {
				delete(r, d)
			}
		case "frontend/get_translations":
			res, _ := r["resources"].(map[string]any)
			for k := range res {
				if parts := strings.SplitN(k, ".", 3); len(parts) == 3 && parts[0] == "component" && missing(parts[1]) {
					delete(res, k)
				}
			}
		case "repairs/list_issues":
			// HA warns that Core installations are deprecated; that is
			// about HA's install methods, not hago's.
			issues, _ := r["issues"].([]any)
			r["issues"] = slices.DeleteFunc(issues, func(x any) bool { return x.(map[string]any)["issue_id"] == "deprecated_method" })
		}
	}
	if typ == "network" {
		r, _ := m["result"].(map[string]any)
		ads, _ := r["adapters"].([]any)
		r["adapters"] = slices.DeleteFunc(ads, func(x any) bool { return x.(map[string]any)["name"] != "lo" })
	}
	if typ == "system_health/info" {
		// What describes the build and the machine.
		ev, _ := m["event"].(map[string]any)
		data, _ := ev["data"].(map[string]any)
		ha, _ := data["homeassistant"].(map[string]any)
		info, _ := ha["info"].(map[string]any)
		for _, k := range []string{"version", "dev", "virtualenv", "python_version", "os_version"} {
			if _, ok := info[k]; ok {
				info[k] = "{" + k + "}"
			}
		}
		net, _ := data["network"].(map[string]any)
		if info, ok := net["info"].(map[string]any); ok {
			for k := range info {
				info[k] = "{host}"
			}
		}
		// hago's own runtime info section does not exist in Python HA.
		delete(data, "hago")
	}
	b, _ := json.Marshal(m) // sorted keys: dict order is not compared here
	return string(b)
}

// TestGoldenBrowserTranscript replays the frontend's websocket messages
// recorded by tools/golden/browser_transcript.py on a fresh hago and
// compares the replies with real HA's.
func TestGoldenBrowserTranscript(t *testing.T) {
	b, err := os.ReadFile("../../testdata/golden/browser/transcript.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		User  map[string]any `json:"user"`
		Pages []struct {
			Path    string         `json:"path"`
			Sockets [][]browserMsg `json:"sockets"`
		} `json:"pages"`
	}
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	dir, base := httpInstance(t, nil, "")
	hv, _ := os.ReadFile(filepath.Join(pinnedDir, ".HA_VERSION"))
	n := &normalizer{version: strings.NewReplacer(`"`+compat.HAVersion+`"`, `"`+strings.TrimSpace(string(hv))+`"`),
		known: map[string]bool{}, configDir: dir.dir,
		ulids: map[string]int{}, hexes: map[string]int{}, env: map[string]string{}}
	tok := browserOnboard(t, base, golden.User)
	n.set("token", tok["access_token"].(string))
	n.set("refresh", tok["refresh_token"].(string))

	type diff struct{ page, got, want string }
	diffs := map[string][]diff{}
	for _, p := range golden.Pages {
		for _, sock := range p.Sockets {
			got := replayBrowserSocket(t, base, n, sock)
			sent := map[int64]string{}
			want := map[int64][]string{}
			for _, m := range sock {
				switch {
				case m.ID == nil:
				case m.D == "s":
					sent[*m.ID] = m.Type
				default:
					want[*m.ID] = append(want[*m.ID], m.Text)
				}
			}
			for id, typ := range sent {
				g, w := got[id], want[id]
				if len(w) == 0 {
					continue
				}
				// The reply, and the first event of a subscription.
				for i := range min(len(w), 2) {
					gi := "(no reply)"
					if i < len(g) {
						gi = browserComparable(typ, g[i])
					}
					if wi := browserComparable(typ, w[i]); gi != wi {
						diffs[typ] = append(diffs[typ], diff{p.Path, gi, wi})
						break
					}
				}
			}
		}
	}
	// The replay drops its sockets without a close frame; as in aiohttp,
	// that is a quiet close, not a "Disconnected" warning.
	logs := replayBrowserSocket(t, base, n, []browserMsg{
		{D: "s", Type: "auth", Text: `{"type":"auth","access_token":"{token}"}`},
		{D: "s", ID: new(int64(1)), Type: "system_log/list", Text: `{"id":1,"type":"system_log/list"}`},
	})
	if l := logs[1]; len(l) == 0 || strings.Contains(l[0], "Disconnected") {
		t.Errorf("system log after the replay: %v", l)
	}
	for typ, why := range browserGaps {
		if _, ok := diffs[typ]; !ok {
			t.Errorf("%s is listed in browserGaps (%s) but matches now", typ, why)
		}
		delete(diffs, typ)
	}
	types := make([]string, 0, len(diffs))
	for k := range diffs {
		types = append(types, k)
	}
	sort.Strings(types)
	for _, typ := range types {
		d := diffs[typ][0]
		t.Errorf("%s: %d differences; first on %s:\n got  %s\n want %s", typ, len(diffs[typ]), d.page,
			around(d.got, d.want), around(d.want, d.got))
	}
}

// browserOnboard does onboarding as browser_transcript.py's onboard does
// and returns the tokens.
func browserOnboard(t *testing.T, base string, user map[string]any) map[string]any {
	t.Helper()
	clientID := base + "/"
	body := map[string]any{"client_id": clientID}
	maps.Copy(body, user)
	code := postJSON(t, base+"/api/onboarding/users", body)["auth_code"].(string)
	resp, err := http.PostForm(base+"/auth/token", url.Values{
		"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code}})
	if err != nil {
		t.Fatal(err)
	}
	var tok map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&tok)
	_ = resp.Body.Close()
	for _, p := range []string{"core_config", "analytics", "integration"} {
		var rb *strings.Reader
		if p == "integration" {
			rb = strings.NewReader(fmt.Sprintf(`{"client_id":%q,"redirect_uri":%q}`, clientID, clientID+"?auth_callback=1"))
		} else {
			rb = strings.NewReader("")
		}
		req, _ := http.NewRequest("POST", base+"/api/onboarding/"+p, rb)
		req.Header.Set("Authorization", "Bearer "+tok["access_token"].(string))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("onboarding %s: %d", p, resp.StatusCode)
		}
	}
	return tok
}

// replayBrowserSocket sends the page's messages of one socket in order,
// each after the reply to the one before, and returns hago's normalized
// replies by id.
func replayBrowserSocket(t *testing.T, base string, n *normalizer, sock []browserMsg) map[int64][]string {
	t.Helper()
	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)
	port := base[strings.LastIndex(base, ":")+1:]
	got := map[int64][]string{}
	recv := func(timeout time.Duration) bool {
		f, _, ok := recvFrame(ws, timeout)
		if !ok {
			return false
		}
		msgs := []json.RawMessage{json.RawMessage(f)}
		if strings.HasPrefix(f, "[") {
			msgs = nil
			_ = json.Unmarshal([]byte(f), &msgs)
		}
		for _, m := range msgs {
			id, _ := frameIDType(string(m))
			if i, ok := id.(int64); ok {
				text := strings.ReplaceAll(n.norm(string(m)), base, "{base}")
				got[i] = append(got[i], strings.ReplaceAll(text, ":"+port, ":{port}"))
			}
		}
		return true
	}
	inverse := func(m map[string]int, k int) string {
		for v, i := range m {
			if i == k {
				return v
			}
		}
		return ""
	}
	recv(5 * time.Second) // auth_required
	for _, m := range sock {
		if m.D != "s" {
			continue
		}
		text := rePlaceholder.ReplaceAllStringFunc(n.subst(m.Text), func(s string) string {
			sm := rePlaceholder.FindStringSubmatch(s)
			k, _ := strconv.Atoi(sm[2])
			mm := n.ulids
			if sm[1] == "hex" {
				mm = n.hexes
			}
			if v := inverse(mm, k); v != "" {
				return strconv.Quote(v)
			}
			return s
		})
		if err := ws.Write(ctx, websocket.MessageText, []byte(text)); err != nil {
			t.Fatal(err)
		}
		if m.Type == "auth" {
			recv(5 * time.Second)
			continue
		}
		for len(got[*m.ID]) == 0 {
			if !recv(5 * time.Second) {
				break
			}
		}
	}
	// The events that follow the last replies.
	for {
		if !recv(300 * time.Millisecond) {
			return got
		}
	}
}

// around returns s near its first difference with other.
func around(s, other string) string {
	i := 0
	for i < len(s) && i < len(other) && s[i] == other[i] {
		i++
	}
	lo, hi := max(i-150, 0), min(i+350, len(s))
	return fmt.Sprintf("…%s…", s[lo:hi])
}
