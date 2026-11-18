package httpapi

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/core"
)

// logCapture collects warning and error messages.
type logCapture struct {
	mu   sync.Mutex
	msgs []string
}

func (c *logCapture) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	c.msgs = append(c.msgs, r.Message)
	c.mu.Unlock()
	return nil
}
func (c *logCapture) WithAttrs([]slog.Attr) slog.Handler { return c }
func (c *logCapture) WithGroup(string) slog.Handler      { return c }

func (c *logCapture) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.msgs
	c.msgs = nil
	return out
}

func testServer(t *testing.T, conf *ServerConfig, o Options) (*Server, *logCapture) {
	t.Helper()
	logs := &logCapture{}
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(logs)})
	o.Log = h.Log
	if conf.ServerPort == 0 {
		conf.ServerPort = ServerPort
	}
	s := NewServer(h, conf, o)
	s.lookupAddr = func(context.Context, string) ([]string, error) { return nil, errors.New("no DNS in tests") }
	return s, logs
}

// rawRequest parses a request the way the server would read it off the
// wire; a parse error is the 400 net/http answers.
func rawRequest(t *testing.T, target string, headers [][2]string) (*http.Request, error) {
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, "GET %s HTTP/1.1\r\nHost: hago.test\r\nConnection: close\r\n", target)
	for _, h := range headers {
		fmt.Fprintf(&b, "%s: %s\r\n", h[0], h[1])
	}
	b.WriteString("\r\n")
	r, err := http.ReadRequest(bufio.NewReader(strings.NewReader(b.String())))
	if err != nil {
		return nil, err
	}
	r.RemoteAddr = "127.0.0.1:40000"
	return r, nil
}

// TestMiddlewareGolden replays testdata/golden/http/middleware.json: HA's
// security filter and forwarded middlewares on raw requests.
func TestMiddlewareGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/http/middleware.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Cases []struct {
			Group, Target, Body string
			UseXForwardedFor    bool     `json:"use_x_forwarded_for"`
			TrustedProxies      []string `json:"trusted_proxies"`
			Headers             [][2]string
			Status              int
			Log                 []string
		}
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	if len(g.Cases) < 50 {
		t.Fatalf("only %d cases", len(g.Cases))
	}
	for _, c := range g.Cases {
		name := c.Group + " " + c.Target + fmt.Sprint(c.Headers)
		conf := &ServerConfig{UseXForwardedFor: c.UseXForwardedFor}
		for _, p := range c.TrustedProxies {
			pfx, err := parseNetwork(p)
			if err != nil {
				t.Fatal(err)
			}
			conf.TrustedProxies = append(conf.TrustedProxies, pfx)
		}
		s, logs := testServer(t, conf, Options{})
		if err := s.handle(http.MethodGet, "/{all...}", corsNone, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ri := Info(r)
			_, _ = io.WriteString(w, ri.Remote.String()+"|"+ri.Scheme+"|"+ri.Host)
		})); err != nil {
			t.Fatal(err)
		}
		r, err := rawRequest(t, c.Target, c.Headers)
		if err != nil {
			// net/http refuses the request line itself.
			if c.Status != http.StatusBadRequest {
				t.Errorf("%s: parse error %v, want %d", name, err, c.Status)
			}
			continue
		}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, r)
		if w.Code != c.Status || w.Body.String() != c.Body {
			t.Errorf("%s: got %d %q, want %d %q", name, w.Code, w.Body.String(), c.Status, c.Body)
		}
		if got := logs.take(); !slices.Equal(got, c.Log) && !(len(got) == 0 && len(c.Log) == 0) {
			t.Errorf("%s: log %q, want %q", name, got, c.Log)
		}
	}
}
