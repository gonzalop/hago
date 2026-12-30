package bootstrap

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/components/commandline"
	"github.com/gonzalop/hago/internal/components/restcommand"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

type scriptingGoldenFile struct {
	Cases []scriptingGoldenCase `json:"cases"`
}

type scriptingGoldenCase struct {
	Name          string                `json:"name"`
	YAML          string                `json:"yaml"`
	InitialStates map[string]string     `json:"initial_states"`
	Entities      []string              `json:"entities"`
	Steps         []scriptingGoldenStep `json:"steps"`
}

type scriptingGoldenStep struct {
	Step        map[string]any            `json:"step"`
	States      map[string]map[string]any `json:"states"`
	Response    any                       `json:"response"`
	FileContent *string                   `json:"file_content"`
}

func startScriptingTestServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/json/", func(w http.ResponseWriter, r *http.Request) {
		item := strings.TrimPrefix(r.URL.Path, "/json/")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"ok":     true,
			"item":   item,
			"header": r.Header.Get("X-Custom"),
			"method": r.Method,
		})
	})
	mux.HandleFunc("/echo", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"method":       r.Method,
			"content_type": r.Header.Get("Content-Type"),
			"body":         string(body),
		})
	})
	mux.HandleFunc("/auth", func(w http.ResponseWriter, r *http.Request) {
		want := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:s3cr3t"))
		if r.Header.Get("Authorization") != want {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("unauthorized"))
			return
		}
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte("authorized"))
	})
	mux.HandleFunc("/missing", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("not found"))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestScriptingHelpersGolden(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", "scripting_helpers", "cases.json"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var gf scriptingGoldenFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatalf("unmarshal golden: %v", err)
	}

	srv := startScriptingTestServer(t)

	for _, tc := range gf.Cases {
		t.Run(tc.Name, func(t *testing.T) {
			cfgDir := t.TempDir()
			renderedYAML := strings.ReplaceAll(tc.YAML, "{{BASE_URL}}", srv.URL)
			renderedYAML = strings.ReplaceAll(renderedYAML, "{{TMP_DIR}}", cfgDir)

			// Seed initial states via input_text if referenced before command_line starts.
			if len(tc.InitialStates) > 0 {
				var b strings.Builder
				b.WriteString("input_text:\n")
				for eid, st := range tc.InitialStates {
					if objID, ok := strings.CutPrefix(eid, "input_text."); ok {
						fmt.Fprintf(&b, "  %s:\n    initial: %q\n", objID, st)
					}
				}
				renderedYAML = b.String() + "\n" + renderedYAML
			}

			if err := os.WriteFile(filepath.Join(cfgDir, "configuration.yaml"), []byte(renderedYAML), 0o600); err != nil {
				t.Fatalf("write config: %v", err)
			}

			inst, err := Start(Options{
				ConfigDir:  cfgDir,
				HTTP:       true,
				HTTPListen: "127.0.0.1:0",
				Offline:    false,
			})
			if err != nil {
				t.Fatalf("bootstrap.Start: %v", err)
			}
			t.Cleanup(func() { inst.Stop(context.Background()) })

			ctx := context.Background()
			for idx, st := range tc.Steps {
				op, _ := st.Step["op"].(string)
				switch op {
				case "set_state":
					eid, _ := st.Step["entity_id"].(string)
					val, _ := st.Step["state"].(string)
					inst.Hass.States.Set(eid, val, nil, core.SetOptions{})
				case "call_service":
					dom, _ := st.Step["domain"].(string)
					svc, _ := st.Step["service"].(string)
					retResp, _ := st.Step["return_response"].(bool)
					data := pyval.NewDict()
					if rawData, ok := st.Step["data"].(map[string]any); ok {
						for k, v := range rawData {
							data.Set(k, v)
						}
					}
					resp, err := inst.Hass.Services.Call(ctx, dom, svc, data, core.CallOptions{
						Blocking:       true,
						ReturnResponse: retResp,
					})
					if err != nil {
						t.Fatalf("step %d (%s.%s): %v", idx, dom, svc, err)
					}
					if retResp {
						gotNorm := map[string]any{}
						if resp != nil {
							if s, ok := resp.GetStr("status"); ok {
								gotNorm["status"] = jsonRoundTripAny(t, s)
							}
							if c, ok := resp.GetStr("content"); ok {
								gotNorm["content"] = jsonRoundTripAny(t, c)
							}
							if h, ok := resp.GetStr("headers"); ok {
								if hd, ok := h.(*pyval.Dict); ok {
									if ct, ok := hd.GetStr("Content-Type"); ok {
										gotNorm["content_type_header"] = strings.Split(pyval.Str(ct), ";")[0]
									}
								}
							}
						}
						if !reflect.DeepEqual(gotNorm, st.Response) {
							t.Fatalf("step %d response mismatch:\ngot:  %#v\nwant: %#v", idx, gotNorm, st.Response)
						}
					} else if resp != nil {
						t.Fatalf("step %d: expected nil response, got %#v", idx, resp)
					}
				case "read_file":
					rel, _ := st.Step["path"].(string)
					b, err := os.ReadFile(filepath.Join(cfgDir, rel))
					var got *string
					if err == nil {
						s := string(b)
						got = &s
					}
					if !reflect.DeepEqual(got, st.FileContent) {
						t.Fatalf("step %d file_content mismatch: got %v, want %v", idx, got, st.FileContent)
					}
				case "snapshot":
				}

				for _, eid := range tc.Entities {
					want := st.States[eid]
					gotState := inst.Hass.States.Get(eid)
					if want == nil {
						if gotState != nil {
							t.Fatalf("step %d %s: expected nil state, got %+v", idx, eid, gotState)
						}
						continue
					}
					if gotState == nil {
						t.Fatalf("step %d %s: missing state, want %+v", idx, eid, want)
					}
					wantStateStr, _ := want["state"].(string)
					if gotState.State != wantStateStr {
						t.Fatalf("step %d %s state = %q, want %q", idx, eid, gotState.State, wantStateStr)
					}
					gotAttrs := jsonRoundTripAny(t, gotState.Attributes)
					wantAttrs := want["attributes"]
					if !reflect.DeepEqual(gotAttrs, wantAttrs) {
						t.Fatalf("step %d %s attrs mismatch:\ngot:  %#v\nwant: %#v", idx, eid, gotAttrs, wantAttrs)
					}
				}
			}
		})
	}
}

func jsonRoundTripAny(t *testing.T, v any) any {
	t.Helper()
	b, err := pyval.Orjson(v)
	if err != nil {
		t.Fatalf("Orjson(%T): %v", v, err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("json.Unmarshal(%s): %v", string(b), err)
	}
	return out
}

func TestRestCommandReloadDigestAndErrors(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/v1":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("v1"))
		case "/v2":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("v2"))
		case "/digest":
			authHdr := r.Header.Get("Authorization")
			if !strings.HasPrefix(authHdr, "Digest ") {
				w.Header().Set("WWW-Authenticate", `Digest realm="test", nonce="abc123", algorithm=MD5`)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			ha1 := md5Hex("bob:test:pw")
			ha2 := md5Hex("GET:/digest")
			wantResp := md5Hex(ha1 + ":abc123:" + ha2)
			if !strings.Contains(authHdr, fmt.Sprintf(`response="%s"`, wantResp)) {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"digest":true}`))
		case "/badjson":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`not-json`))
		case "/slow":
			time.Sleep(1500 * time.Millisecond)
			_, _ = w.Write([]byte("late"))
		default:
			if strings.HasPrefix(r.RequestURI, "/raw/") {
				w.Header().Set("Content-Type", "text/plain")
				_, _ = w.Write([]byte(r.RequestURI))
			}
		}
	}))
	defer srv.Close()

	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "configuration.yaml")
	writeYAML := func(body string) {
		if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeYAML(fmt.Sprintf(`
rest_command:
  ping:
    url: "%s/v1"
  digest_call:
    url: "%s/digest"
    authentication: digest
    username: bob
    password: pw
  bad_json:
    url: "%s/badjson"
  slow_call:
    url: "%s/slow"
    timeout: 1
  raw_url:
    url: "%s/raw/{a}/b%%20c?x=1#frag"
    skip_url_encoding: true
`, srv.URL, srv.URL, srv.URL, srv.URL, srv.URL))

	// checkconfig valid + invalid cases
	res := checkconfig.Check(cfgDir, nil)
	if len(res.Errors) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("unexpected checkconfig issues: errors=%+v warnings=%+v", res.Errors, res.Warnings)
	}

	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "configuration.yaml"), []byte("rest_command:\n  bad:\n    url: http://example.com\n    username: \"a:b\"\n    password: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if badRes := checkconfig.Check(badDir, nil); len(badRes.Errors) == 0 && len(badRes.Warnings) == 0 {
		t.Fatalf("expected checkconfig warning/error for colon in username")
	}

	inst, err := Start(Options{ConfigDir: cfgDir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: false})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { inst.Stop(context.Background()) })

	ctx := context.Background()
	// Digest auth
	resp, err := inst.Hass.Services.Call(ctx, restcommand.Domain, "digest_call", nil, core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("digest_call: %v", err)
	}
	contentVal, _ := resp.GetStr("content")
	if got := jsonRoundTripAny(t, contentVal); !reflect.DeepEqual(got, map[string]any{"digest": true}) {
		t.Fatalf("digest_call content = %#v", got)
	}

	// Bad JSON error
	if _, err := inst.Hass.Services.Call(ctx, restcommand.Domain, "bad_json", nil, core.CallOptions{Blocking: true, ReturnResponse: true}); err == nil {
		t.Fatalf("expected JSON decode error")
	}

	// Timeout error
	if _, err := inst.Hass.Services.Call(ctx, restcommand.Domain, "slow_call", nil, core.CallOptions{Blocking: true, ReturnResponse: true}); err == nil {
		t.Fatalf("expected timeout error")
	}

	// skip_url_encoding preserves raw path bytes and strips #fragment
	rawResp, err := inst.Hass.Services.Call(ctx, restcommand.Domain, "raw_url", nil, core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("raw_url: %v", err)
	}
	if got, _ := rawResp.GetStr("content"); got != "/raw/{a}/b%20c?x=1" {
		t.Fatalf("raw_url content = %q, want %q", got, "/raw/{a}/b%20c?x=1")
	}

	// Reload: replace ping with pong
	writeYAML(fmt.Sprintf(`
rest_command:
  pong:
    url: "%s/v2"
`, srv.URL))
	if _, err := inst.Hass.Services.Call(ctx, restcommand.Domain, restcommand.ServiceReload, nil, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("reload: %v", err)
	}
	if inst.Hass.Services.Has(restcommand.Domain, "ping") {
		t.Fatalf("expected ping to be removed after reload")
	}
	resp, err = inst.Hass.Services.Call(ctx, restcommand.Domain, "pong", nil, core.CallOptions{Blocking: true, ReturnResponse: true})
	if err != nil {
		t.Fatalf("pong: %v", err)
	}
	if got, _ := resp.GetStr("content"); got != "v2" {
		t.Fatalf("pong content = %#v, want v2", got)
	}

	// Offline mode makes 0 HTTP requests.
	inst.Stop(context.Background())
	before := hits.Load()
	offInst, err := Start(Options{ConfigDir: cfgDir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: true})
	if err != nil {
		t.Fatalf("Start offline: %v", err)
	}
	t.Cleanup(func() { offInst.Stop(context.Background()) })
	if _, err := offInst.Hass.Services.Call(ctx, restcommand.Domain, "pong", nil, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("offline pong: %v", err)
	}
	if hits.Load() != before {
		t.Fatalf("offline mode made HTTP requests: before=%d after=%d", before, hits.Load())
	}
}

func TestCommandLineReloadCheckConfigAndOffline(t *testing.T) {
	t.Parallel()
	cfgDir := t.TempDir()
	cfgPath := filepath.Join(cfgDir, "configuration.yaml")
	marker := filepath.Join(cfgDir, "ran.txt")

	writeYAML := func(body string) {
		if err := os.WriteFile(cfgPath, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	writeYAML(`
command_line:
  - sensor:
      name: One
      command: "printf '1'"
  - sensor:
      name: Boot Time
      device_class: timestamp
      command: "printf '2026-12-01T12:30:00+00:00'"
  - sensor:
      name: Build Date
      device_class: date
      command: "printf '2026-12-01'"
`)

	// checkconfig valid + invalid
	if res := checkconfig.Check(cfgDir, nil); len(res.Errors) != 0 || len(res.Warnings) != 0 {
		t.Fatalf("unexpected checkconfig issues: errors=%+v warnings=%+v", res.Errors, res.Warnings)
	}
	badDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(badDir, "configuration.yaml"), []byte("command_line:\n  - sensor:\n      name: Bad\n      command: echo hi\n      command_timeout: -1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if badRes := checkconfig.Check(badDir, nil); len(badRes.Errors) == 0 && len(badRes.Warnings) == 0 {
		t.Fatalf("expected checkconfig warning/error for command_timeout: -1")
	}

	// Offline mode must not execute commands.
	offDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(offDir, "configuration.yaml"), []byte(fmt.Sprintf("command_line:\n  - sensor:\n      name: Off\n      command: \"touch %s && printf ok\"\n", marker)), 0o600); err != nil {
		t.Fatal(err)
	}
	offInst, err := Start(Options{ConfigDir: offDir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: true})
	if err != nil {
		t.Fatalf("Start offline: %v", err)
	}
	offInst.Stop(context.Background())
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("offline mode executed shell command")
	}

	// Live reload via command_line.reload.
	inst, err := Start(Options{ConfigDir: cfgDir, HTTP: true, HTTPListen: "127.0.0.1:0", Offline: false})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(func() { inst.Stop(context.Background()) })

	if st := inst.Hass.States.Get("sensor.one"); st == nil || st.State != "1" {
		t.Fatalf("sensor.one = %+v, want 1", st)
	}
	if st := inst.Hass.States.Get("sensor.boot_time"); st == nil || st.State != "2026-12-01T12:30:00+00:00" {
		t.Fatalf("sensor.boot_time = %+v, want 2026-12-01T12:30:00+00:00", st)
	}
	if st := inst.Hass.States.Get("sensor.build_date"); st == nil || st.State != "2026-12-01" {
		t.Fatalf("sensor.build_date = %+v, want 2026-12-01", st)
	}

	writeYAML(`
command_line:
  - sensor:
      name: Two
      command: "printf '2'"
`)
	if _, err := inst.Hass.Services.Call(context.Background(), commandline.Domain, commandline.ServiceReload, nil, core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("command_line.reload: %v", err)
	}
	if st := inst.Hass.States.Get("sensor.one"); st != nil {
		t.Fatalf("expected sensor.one removed after reload, got %+v", st)
	}
	if st := inst.Hass.States.Get("sensor.two"); st == nil || st.State != "2" {
		t.Fatalf("sensor.two = %+v, want 2", st)
	}

	// Verify restcommand.Check / commandline.Check direct calls with template env.
	cfg, err := config.Load(cfgDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	env := template.NewHAEnv()
	if _, err := restcommand.Check(env, cfg); err != nil {
		t.Fatalf("restcommand.Check: %v", err)
	}
	if _, err := commandline.Check(env, cfg); err != nil {
		t.Fatalf("commandline.Check: %v", err)
	}
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s)) //nolint:gosec // test helper for RFC 7616 MD5 digest auth
	return hex.EncodeToString(sum[:])
}
