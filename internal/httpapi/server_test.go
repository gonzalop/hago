package httpapi

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

type fakeUser struct {
	id                   string
	active, admin, local bool
}

func (u *fakeUser) UserID() string  { return u.id }
func (u *fakeUser) IsActive() bool  { return u.active }
func (u *fakeUser) IsAdmin() bool   { return u.admin }
func (u *fakeUser) LocalOnly() bool { return u.local }

// fakeAuth accepts "good" (refresh token r1) and "localonly" (r2).
type fakeAuth struct{ used []string }

var (
	userGood  = &fakeUser{id: "u1", active: true, admin: true}
	userLocal = &fakeUser{id: "u2", active: true, local: true}
)

func (a *fakeAuth) ValidateAccessToken(tok string) (string, User, bool) {
	switch tok {
	case "good":
		return "r1", userGood, true
	case "localonly":
		return "r2", userLocal, true
	}
	return "", nil, false
}

func (a *fakeAuth) RefreshTokenUser(id string) (User, bool) {
	switch id {
	case "r1":
		return userGood, true
	case "r2":
		return userLocal, true
	}
	return nil, false
}

func (a *fakeAuth) LogAccessTokenUsage(id, remote string) { a.used = append(a.used, id+"@"+remote) }

func do(s *Server, method, target, remote string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	r.RemoteAddr = remote + ":5000"
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	return w
}

func whoView() *View {
	return &View{URL: "/api/who", Name: "api:who", Methods: map[string]HandlerFunc{
		"GET": func(w http.ResponseWriter, r *http.Request) error {
			ri := Info(r)
			return JSON(w, r, http.StatusOK, pyval.DictOf("user", ri.User.UserID(), "token", ri.RefreshTokenID))
		},
	}}
}

func TestAuthAndBans(t *testing.T) {
	auth := &fakeAuth{}
	var notes []string
	conf := &ServerConfig{IPBanEnabled: true, LoginAttemptsThreshold: 4, UseXFrameOptions: true}
	s, logs := testServer(t, conf, Options{Auth: auth, Notify: func(_, _, id string) { notes = append(notes, id) }})
	if err := s.RegisterView(whoView()); err != nil {
		t.Fatal(err)
	}

	w := do(s, "GET", "/api/who", "10.1.1.1", "Authorization", "Bearer good")
	if w.Code != 200 || w.Body.String() != `{"user":"u1","token":"r1"}` {
		t.Fatalf("bearer: %d %s", w.Code, w.Body)
	}
	if len(auth.used) != 1 || auth.used[0] != "r1@10.1.1.1" {
		t.Errorf("usage %v", auth.used)
	}
	for _, h := range [][]string{
		{"Authorization", "Bearer bad"},
		{"Authorization", "Basic good"},
		{"Authorization", "Bearergood"},
		{},
	} {
		if w := do(s, "GET", "/api/who", "10.9.9.9", h...); w.Code != 401 || w.Body.String() != "401: Unauthorized" {
			t.Errorf("%v: %d %s", h, w.Code, w.Body)
		}
		if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("X-Frame-Options") != "SAMEORIGIN" ||
			w.Header().Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("security headers missing: %v", w.Header())
		}
	}
	// Local-only users from a public address are refused.
	if w := do(s, "GET", "/api/who", "8.8.8.8", "Authorization", "Bearer localonly"); w.Code != 401 {
		t.Errorf("local-only from public: %d", w.Code)
	}
	if w := do(s, "GET", "/api/who", "192.168.1.5", "Authorization", "Bearer localonly"); w.Code != 200 {
		t.Errorf("local-only from LAN: %d", w.Code)
	}

	// 10.9.9.9 failed four times with threshold 4: banned, persisted.
	if w := do(s, "GET", "/api/who", "10.9.9.9", "Authorization", "Bearer good"); w.Code != 403 || w.Body.String() != "403: Forbidden" {
		t.Errorf("banned client: %d %s", w.Code, w.Body)
	}
	b, err := os.ReadFile(filepath.Join(s.hass.ConfigDir, IPBansFile))
	if err != nil || !strings.HasPrefix(string(b), "\n10.9.9.9:\n  banned_at: '20") || strings.Count(string(b), "banned_at") != 1 {
		t.Errorf("ip_bans.yaml %q %v", b, err)
	}
	if len(notes) < 5 || notes[3] != NotificationIDLogin || notes[4] != NotificationIDBan {
		t.Errorf("notifications %v", notes)
	}
	var found bool
	for _, m := range logs.take() {
		found = found || strings.HasPrefix(m, "Login attempt or request with invalid authentication from ") &&
			strings.HasSuffix(m, "Requested URL: '/api/who'. (None)")
	}
	if !found {
		t.Error("no failed-login log")
	}

	// A new server loads the ban.
	reloaded := newBanManager(s.hass.ConfigDir, 4, s.log, s.hass.Now, nil)
	reloaded.load()
	if !reloaded.banned(mustAddr("10.9.9.9")) {
		t.Error("ban not loaded")
	}

	// Success resets the counter: 3 + 3 failures do not ban.
	for range 3 {
		do(s, "GET", "/api/who", "10.2.2.2")
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "10.2.2.2:1"
	r, _ = withInfo(r)
	s.ProcessSuccessLogin(r)
	for range 3 {
		do(s, "GET", "/api/who", "10.2.2.2")
	}
	if w := do(s, "GET", "/api/who", "10.2.2.2", "Authorization", "Bearer good"); w.Code != 200 {
		t.Errorf("counter not reset: %d", w.Code)
	}
}

func mustAddr(s string) netip.Addr { a, _ := parsePyIP(s); return a }

func TestLoadBans(t *testing.T) {
	dir := t.TempDir()
	yaml := "1.2.3.4:\n  banned_at: '2026-01-01T00:00:00+00:00'\n::1:\n  banned_at: '2026-01-01T00:00:00+00:00'\n" +
		"5.6.7.8:\n  banned_at: null\nnot-an-ip:\n  banned_at: '2026-01-01T00:00:00+00:00'\n9.9.9.9: oops\n"
	if err := os.WriteFile(filepath.Join(dir, IPBansFile), []byte(yaml), 0o644); err != nil {
		t.Fatal(err)
	}
	logs := &logCapture{}
	b := newBanManager(dir, 1, slog.New(logs), time.Now, nil)
	b.load()
	for ip, want := range map[string]bool{"1.2.3.4": true, "::1": true, "5.6.7.8": true, "9.9.9.9": false} {
		if b.banned(mustAddr(ip)) != want {
			t.Errorf("%s banned=%v", ip, !want)
		}
	}
	if got := logs.take(); len(got) != 2 {
		t.Errorf("logs %q", got)
	}
}

// TestSignPathGolden checks SignPath against async_sign_path and that the
// signed URLs authenticate GET requests (testdata/golden/http/jwt.json).
func TestSignPathGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/http/jwt.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Now      time.Time
		Decode   []struct{ Key string }
		SignPath []struct{ Path, Signed string } `json:"sign_path"`
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	clock := core.NewManualClock(g.Now)
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clock, Timers: clock})
	s := NewServer(h, &ServerConfig{ServerPort: 1}, Options{Auth: &fakeAuth{}})
	s.signSecret = g.Decode[0].Key
	if err := s.RegisterView(&View{URL: "/api/camera_proxy/{entity_id}", Methods: map[string]HandlerFunc{
		"GET": func(w http.ResponseWriter, r *http.Request) error { return JSON(w, r, 200, Info(r).User.UserID()) },
	}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.SignPath {
		if got := s.SignPath(c.Path, 30*time.Second, "r1"); got != c.Signed {
			t.Errorf("SignPath(%s)\n got %s\nwant %s", c.Path, got, c.Signed)
		}
	}
	signed := s.SignPath("/api/camera_proxy/camera.front?width=100", 30*time.Second, "r1")
	target := strings.Replace(signed, "?", "?height=9&", 1) // safe params may be added
	if w := do(s, "GET", target, "10.0.0.1"); w.Code != 200 || w.Body.String() != `"u1"` {
		t.Errorf("signed GET: %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{
		strings.Replace(signed, "camera.front", "camera.back", 1),
		signed + "&extra=1",
		strings.Replace(signed, "authSig=", "authSig=x", 1),
	} {
		if w := do(s, "GET", bad, "10.0.0.1"); w.Code != 401 {
			t.Errorf("%s: %d", bad, w.Code)
		}
	}
	if w := do(s, "POST", signed, "10.0.0.1"); w.Code != 405 {
		t.Errorf("signed POST: %d", w.Code)
	}
	clock.Advance(31 * time.Second)
	if w := do(s, "GET", signed, "10.0.0.1"); w.Code != 401 {
		t.Errorf("expired signature: %d", w.Code)
	}
}

func TestViewsAndRouting(t *testing.T) {
	s, _ := testServer(t, &ServerConfig{CORSOrigins: []string{"https://cast.home-assistant.io"}}, Options{Auth: &fakeAuth{}})
	big := strings.Repeat("x", 2000)
	views := []*View{
		{URL: "/api/", NoAuth: true, Methods: map[string]HandlerFunc{
			"GET": func(w http.ResponseWriter, r *http.Request) error { return JSONMessage(w, r, 200, "API running.", "") },
		}},
		{URL: "/api/big", NoAuth: true, CORSAllowed: true, Methods: map[string]HandlerFunc{
			"GET": func(w http.ResponseWriter, r *http.Request) error { return JSON(w, r, 200, big) },
		}},
		{URL: "/api/err/{kind}", NoAuth: true, MaxBodySize: 10, Methods: map[string]HandlerFunc{
			"POST": func(_ http.ResponseWriter, r *http.Request) error {
				switch r.PathValue("kind") {
				case "invalid":
					return schema.Errorf("bad")
				case "unauth":
					return &core.Unauthorized{}
				case "notfound":
					return &core.ServiceNotFound{Domain: "a", Service: "b"}
				case "status":
					return Errorf(http.StatusConflict, "busy")
				case "body":
					_, err := io.ReadAll(r.Body)
					return err
				}
				return io.EOF
			},
		}},
	}
	for _, v := range views {
		if err := s.RegisterView(v); err != nil {
			t.Fatal(err)
		}
	}
	if w := do(s, "GET", "/api/", "1.1.1.1"); w.Code != 200 || w.Body.String() != `{"message":"API running."}` ||
		w.Header().Get("Content-Type") != "application/json" {
		t.Errorf("/api/: %d %s %v", w.Code, w.Body, w.Header())
	}
	if w := do(s, "GET", "/api", "1.1.1.1"); w.Code != 404 || w.Body.String() != "404: Not Found" {
		t.Errorf("/api: %d %s", w.Code, w.Body)
	}
	if w := do(s, "DELETE", "/api/", "1.1.1.1"); w.Code != 405 || w.Header().Get("Allow") != "GET,HEAD,OPTIONS" {
		t.Errorf("DELETE /api/: %d %v", w.Code, w.Header())
	}
	w := do(s, "GET", "/api/big", "1.1.1.1", "Accept-Encoding", "gzip, deflate")
	zr, err := gzip.NewReader(w.Body)
	if err != nil || w.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("big not compressed: %v %v", err, w.Header())
	}
	if b, _ := io.ReadAll(zr); string(b) != `"`+big+`"` {
		t.Error("big body")
	}
	if w := do(s, "GET", "/api/big", "1.1.1.1"); w.Header().Get("Content-Encoding") != "" {
		t.Error("compressed without Accept-Encoding")
	}
	for kind, code := range map[string]int{"invalid": 400, "unauth": 401, "notfound": 500, "status": 409, "other": 500} {
		if w := do(s, "POST", "/api/err/"+kind, "1.1.1.1"); w.Code != code {
			t.Errorf("%s: %d, want %d", kind, w.Code, code)
		}
	}
	r := httptest.NewRequest("POST", "/api/err/body", strings.NewReader(strings.Repeat("y", 11)))
	w = httptest.NewRecorder()
	s.Handler().ServeHTTP(w, r)
	if w.Code != 413 {
		t.Errorf("oversized body: %d", w.Code)
	}

	// CORS: configured origins on normal views, any origin on CORSAllowed.
	cast := "https://cast.home-assistant.io"
	if w := do(s, "GET", "/api/", "1.1.1.1", "Origin", cast); w.Header().Get("Access-Control-Allow-Origin") != cast {
		t.Errorf("configured origin: %v", w.Header())
	}
	if w := do(s, "GET", "/api/", "1.1.1.1", "Origin", "https://evil.example"); w.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Error("unknown origin allowed")
	}
	if w := do(s, "GET", "/api/big", "1.1.1.1", "Origin", "https://any.example"); w.Header().Get("Access-Control-Allow-Origin") != "https://any.example" {
		t.Error("cors_allowed view refused an origin")
	}
	w = do(s, "OPTIONS", "/api/", "1.1.1.1", "Origin", cast, "Access-Control-Request-Method", "GET",
		"Access-Control-Request-Headers", "authorization, content-type")
	if w.Code != 200 || w.Header().Get("Access-Control-Allow-Methods") != "GET" ||
		w.Header().Get("Access-Control-Allow-Headers") != "AUTHORIZATION,CONTENT-TYPE" {
		t.Errorf("preflight: %d %v", w.Code, w.Header())
	}
	if w := do(s, "OPTIONS", "/api/", "1.1.1.1", "Origin", cast, "Access-Control-Request-Method", "GET",
		"Access-Control-Request-Headers", "x-evil"); w.Code != 403 {
		t.Errorf("preflight with a bad header: %d", w.Code)
	}
	if w := do(s, "OPTIONS", "/api/", "1.1.1.1", "Origin", "https://evil.example", "Access-Control-Request-Method", "GET"); w.Code != 403 {
		t.Errorf("preflight from an unknown origin: %d", w.Code)
	}

	// Stopping: 503.
	s.hass.Start()
	stopped := make(chan struct{})
	s.hass.Bus.Listen(core.EventHomeAssistantStop, func(*core.Event) {
		if w := do(s, "GET", "/api/", "1.1.1.1"); w.Code != 503 {
			t.Errorf("while stopping: %d", w.Code)
		}
		close(stopped)
	}, nil)
	s.hass.Stop(context.Background())
	<-stopped
}

func TestStatic(t *testing.T) {
	s, _ := testServer(t, &ServerConfig{}, Options{})
	fsys := fstest.MapFS{
		"app.js":     {Data: []byte("plain")},
		"app.js.gz":  {Data: []byte("gz")},
		"app.js.br":  {Data: []byte("br")},
		"style.css":  {Data: []byte("css")},
		"sub/x.json": {Data: []byte("{}")},
	}
	if err := s.RegisterStaticDir("/static", fsys, true); err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterStaticFile("/sw.js", fsys, "app.js", false); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		target, enc string
		code        int
		body, ce    string
	}{
		{"/static/app.js", "", 200, "plain", ""},
		{"/static/app.js", "gzip", 200, "gz", "gzip"},
		{"/static/app.js", "gzip, br", 200, "br", "br"},
		{"/static/style.css", "gzip", 200, "css", ""},
		{"/static/sub/x.json", "", 200, "{}", ""},
		{"/static/sub", "", 403, "403: Forbidden", ""},
		{"/static/missing", "", 404, "404: Not Found", ""},
		{"/sw.js", "", 200, "plain", ""},
	}
	for _, c := range cases {
		w := do(s, "GET", c.target, "1.1.1.1", "Accept-Encoding", c.enc)
		if w.Code != c.code || w.Body.String() != c.body || w.Header().Get("Content-Encoding") != c.ce {
			t.Errorf("%s (%s): %d %q %v", c.target, c.enc, w.Code, w.Body, w.Header())
		}
	}
	w := do(s, "GET", "/static/app.js", "1.1.1.1")
	if w.Header().Get("Cache-Control") != CacheHeader || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/javascript") ||
		w.Header().Get("Vary") != "Accept-Encoding" {
		t.Errorf("headers %v", w.Header())
	}
	if w := do(s, "GET", "/sw.js", "1.1.1.1"); w.Header().Get("Cache-Control") != "" {
		t.Error("uncached file has Cache-Control")
	}

	// A directory on disk cannot be escaped through a symlink.
	dir := t.TempDir()
	_ = os.WriteFile(filepath.Join(dir, "in.txt"), []byte("in"), 0o644)
	secret := filepath.Join(t.TempDir(), "secret")
	_ = os.WriteFile(secret, []byte("secret"), 0o644)
	_ = os.Symlink(secret, filepath.Join(dir, "link"))
	dfs, err := DirFS(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RegisterStaticDir("/local", dfs, false); err != nil {
		t.Fatal(err)
	}
	if w := do(s, "GET", "/local/in.txt", "1.1.1.1"); w.Code != 200 || w.Body.String() != "in" {
		t.Errorf("in.txt: %d", w.Code)
	}
	if w := do(s, "GET", "/local/link", "1.1.1.1"); w.Code == 200 {
		t.Error("symlink escaped the directory")
	}
}

// TestSetupBindFallback binds for real: a pending config whose port is
// taken falls back to stable and records the error.
func TestSetupBindFallback(t *testing.T) {
	h, _ := newHass(t)
	busy, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = busy.Close() }()
	free, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freePort := free.Addr().(*net.TCPAddr).Port
	_ = free.Close()
	conf := func(port int) *pyval.Dict {
		return pyval.DictOf(ConfServerPort, int64(port), ConfServerHost, pyval.NewList("127.0.0.1"),
			ConfCORSOrigins, pyval.NewList(), ConfLoginAttemptsThreshold, int64(-1), ConfIPBanEnabled, true,
			ConfSSLProfile, SSLIntermediateV6, ConfUseXFrameOptions, true,
			keyCreatedAt, "2026-01-01T00:00:00+00:00", keyError, nil, keyErrorMessage, nil)
	}
	store, _ := LoadConfigStore(h)
	store.stable = conf(freePort)
	_ = store.SetPending(conf(busy.Addr().(*net.TCPAddr).Port))

	srv, store, err := Setup(h, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if store.ActiveType() != ActiveStable || srv.Port() != freePort {
		t.Fatalf("active %s port %d", store.ActiveType(), srv.Port())
	}
	if e, _ := store.Pending().GetStr(keyError); e != ErrorApplyFailed {
		t.Errorf("pending error %v", e)
	}
	if err := srv.RegisterView(&View{URL: "/api/", NoAuth: true, Methods: map[string]HandlerFunc{
		"GET": func(w http.ResponseWriter, r *http.Request) error { return JSONMessage(w, r, 200, "API running.", "") },
	}}); err != nil {
		t.Fatal(err)
	}
	h.Start()
	srv.Start()
	resp, err := http.Get("http://" + srv.Addrs()[0].String() + "/api/")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != 200 || string(b) != `{"message":"API running."}` {
		t.Errorf("GET /api/: %d %s", resp.StatusCode, b)
	}
	h.Stop(context.Background())
	if _, err := http.Get("http://" + srv.Addrs()[0].String() + "/api/"); err == nil {
		t.Error("still serving after stop")
	}
}
