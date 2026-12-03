package auth

import (
	"bytes"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

const pinnedStorage = "../../../testdata/golden/storage/pinned/.storage"

// transcriptServer is hago on a copy of the pinned storage with the
// transcript's extra logins, serving on port 8123.
func transcriptServer(t *testing.T, seed []any) (http.Handler, *core.ManualClock) {
	t.Helper()
	dir := t.TempDir()
	sd := filepath.Join(dir, storage.Dir)
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	err := filepath.WalkDir(pinnedStorage, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() == "http" {
			return err
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(sd, d.Name()), b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	provPath := filepath.Join(sd, auth.HassProviderStorageKey)
	b, err := os.ReadFile(provPath)
	if err != nil {
		t.Fatal(err)
	}
	v, err := pyval.FromJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	users := get(get(v.(*pyval.Dict), "data").(*pyval.Dict), "users").(*pyval.List)
	users.Items = append(users.Items, seed...)
	out, err := pyval.Orjson(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(provPath, out, 0o600); err != nil {
		t.Fatal(err)
	}

	// A manual clock advanced per step so tokens minted in separate steps
	// (e.g. token_ok and refresh_ok) get distinct iat timestamps without
	// depending on wall-clock timing.
	clk := core.NewManualClock(time.Now().UTC().Truncate(time.Second))
	h := core.New(core.Options{ConfigDir: dir, Clock: clk, Timers: clk, Log: slog.New(slog.DiscardHandler)})
	m, err := auth.New(h, auth.Options{})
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
	if _, err := Setup(h, Options{Auth: m, HTTP: srv}); err != nil {
		t.Fatal(err)
	}
	return srv.Handler(), clk
}

func subst(s string, env map[string]string) string {
	for k, v := range env {
		s = strings.ReplaceAll(s, "{"+k+"}", v)
	}
	return s
}

// normalize replaces captured values, longest first and, for equal
// lengths, in capture order (Python's stable sort over dict order).
func normalize(s string, env map[string]string, order []string) string {
	type kv struct{ k, v string }
	var vars []kv
	for _, k := range order {
		vars = append(vars, kv{k, env[k]})
	}
	sort.SliceStable(vars, func(i, j int) bool { return len(vars[i].v) > len(vars[j].v) })
	for _, x := range vars {
		if x.v != "" {
			s = strings.ReplaceAll(s, x.v, "{"+x.k+"}")
		}
	}
	return s
}

var transcriptHeaders = []string{"Content-Type", "Cache-Control", "Pragma", "Allow"}

// TestGoldenTranscript replays testdata/golden/auth/transcript.json: the
// same /auth requests that real Home Assistant answered, on the same
// storage, compared after replacing captured ids, codes and tokens.
func TestGoldenTranscript(t *testing.T) {
	b, err := os.ReadFile("../../../testdata/golden/auth/transcript.json")
	if err != nil {
		t.Fatal(err)
	}
	gv, err := pyval.FromJSON(b)
	if err != nil {
		t.Fatal(err)
	}
	golden := gv.(*pyval.Dict)
	handler, clk := transcriptServer(t, items(get(golden, "seed_users")))
	const base = "http://127.0.0.1:8123"
	env := map[string]string{}
	var order []string
	for _, it := range items(get(golden, "steps")) {
		clk.Advance(time.Second)
		st := get(it.(*pyval.Dict), "step").(*pyval.Dict)
		want := get(it.(*pyval.Dict), "response").(*pyval.Dict)
		name := get(st, "name").(string)
		var body io.Reader
		hdr := http.Header{}
		switch {
		case get(st, "json") != nil:
			body = strings.NewReader(subst(get(st, "json").(string), env))
			hdr.Set("Content-Type", "application/json")
		case get(st, "form") != nil:
			body = strings.NewReader(subst(get(st, "form").(string), env))
			hdr.Set("Content-Type", "application/x-www-form-urlencoded")
		case get(st, "multipart") != nil:
			var buf bytes.Buffer
			mw := multipart.NewWriter(&buf)
			for _, f := range items(get(st, "multipart")) {
				kv := items(f)
				_ = mw.WriteField(kv[0].(string), subst(kv[1].(string), env))
			}
			_ = mw.Close()
			body = &buf
			hdr.Set("Content-Type", mw.FormDataContentType())
		}
		if bv, ok := get(st, "bearer").(string); ok {
			hdr.Set("Authorization", "Bearer "+env[bv])
		}
		req := httptest.NewRequest(get(st, "method").(string), base+subst(get(st, "path").(string), env), body)
		req.Header = hdr
		req.RemoteAddr = "127.0.0.1:40000"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		res := rec.Result()
		raw, _ := io.ReadAll(res.Body)

		if capt, ok := get(st, "capture").(*pyval.Dict); ok && res.StatusCode == http.StatusOK {
			v, err := pyval.FromJSON(raw)
			if err != nil {
				t.Fatalf("%s: %v in %s", name, err, raw)
			}
			for i := range capt.Len() {
				k, varName := capt.At(i)
				val, _ := v.(*pyval.Dict).GetStr(k.(string))
				if _, seen := env[varName.(string)]; !seen {
					order = append(order, varName.(string))
				}
				env[varName.(string)], _ = val.(string)
			}
		}
		gotBody := strings.ReplaceAll(normalize(string(raw), env, order), base, "{base}")
		if code := get(want, "status").(int64); int64(res.StatusCode) != code {
			t.Errorf("%s: status %d, want %d (body %s)", name, res.StatusCode, code, gotBody)
		}
		for _, h := range transcriptHeaders {
			w, _ := get(want, h).(string)
			if g := res.Header.Get(h); g != w {
				t.Errorf("%s: %s %q, want %q", name, h, g, w)
			}
		}
		if w := get(want, "body").(string); gotBody != w {
			t.Errorf("%s: body\n got %s\nwant %s", name, gotBody, w)
		}
	}
}
