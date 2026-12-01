package wsapi

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/httpapi"
)

func TestWSOriginCheck(t *testing.T) {
	e := newEnv(t)

	// Cross-origin request from an untrusted origin must be rejected.
	_, resp, err := websocket.Dial(context.Background(), e.url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {"https://evil.example"}},
	})
	if err == nil {
		t.Fatal("expected cross-origin WebSocket dial to fail")
	}
	if resp != nil && resp.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d, want 403", resp.StatusCode)
	}

	// Same-origin request must be accepted.
	sameOrigin := "http" + strings.TrimPrefix(strings.TrimSuffix(e.url, URL), "ws")
	ws, _, err := websocket.Dial(context.Background(), e.url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {sameOrigin}},
	})
	if err != nil {
		t.Fatalf("same-origin WebSocket dial failed: %v", err)
	}
	_ = ws.CloseNow()

	// Configured CORS origin (default: https://cast.home-assistant.io) must be accepted.
	ws, _, err = websocket.Dial(context.Background(), e.url, &websocket.DialOptions{
		HTTPHeader: http.Header{"Origin": {"https://cast.home-assistant.io"}},
	})
	if err != nil {
		t.Fatalf("configured CORS origin WebSocket dial failed: %v", err)
	}
	_ = ws.CloseNow()
}

func TestWSAsyncConcurrencyCap(t *testing.T) {
	e := newEnv(t)
	release := make(chan struct{})
	var started sync.WaitGroup
	started.Add(maxAsyncPerConn)

	e.api.Register(&Command{
		Type:  "test/block",
		Async: true,
		Handler: func(c *Conn, m *Msg) error {
			started.Done()
			<-release
			c.SendResult(m.ID, nil)
			return nil
		},
	})

	c := e.login(t)
	for i := 1; i <= maxAsyncPerConn; i++ {
		c.send(fmt.Sprintf(`{"id":%d,"type":"test/block"}`, i))
	}
	doneWait := make(chan struct{})
	go func() {
		started.Wait()
		close(doneWait)
	}()
	select {
	case <-doneWait:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("timed out waiting for async commands to start")
	}

	// Next async command must be rejected immediately with too_many_requests.
	c.send(fmt.Sprintf(`{"id":%d,"type":"test/block"}`, maxAsyncPerConn+1))
	reply := c.recv()
	if !strings.Contains(reply, `"success":false`) || !strings.Contains(reply, `"code":"too_many_requests"`) {
		close(release)
		t.Fatalf("expected too_many_requests error reply, got %s", reply)
	}

	close(release)
}

func TestWSOutgoingByteBudget(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	s := &socket{
		ctx:   ctx,
		stop:  cancel,
		log:   slog.New(slog.DiscardHandler),
		ready: make(chan struct{}, 1),
	}
	chunk := bytes.Repeat([]byte("a"), 1<<20) // 1 MiB
	// Hold queue so writer doesn't drain it; 17 MiB > maxPendingBytes (16 MiB).
	s.held = true
	for range 17 {
		s.send(chunk)
	}
	if ctx.Err() == nil {
		t.Fatal("expected socket context to be cancelled when pending bytes exceed budget")
	}
}

func TestWSAuthPhaseSecurityGates(t *testing.T) {
	e := newEnv(t)

	expectClosed := func(t *testing.T, ws *websocket.Conn) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _, err := ws.Read(ctx)
		if err == nil {
			t.Fatal("expected connection to be closed")
		}
	}

	t.Run("binary_frame", func(t *testing.T) {
		c := e.dial(t)
		_ = c.recv() // auth_required
		_ = c.ws.Write(context.Background(), websocket.MessageBinary, []byte{0x01, 0x02})
		expectClosed(t, c.ws)
	})

	t.Run("invalid_json", func(t *testing.T) {
		c := e.dial(t)
		_ = c.recv() // auth_required
		c.send(`{not json`)
		expectClosed(t, c.ws)
	})

	t.Run("oversized_auth", func(t *testing.T) {
		c := e.dial(t)
		_ = c.recv() // auth_required
		huge := fmt.Sprintf(`{"type":"auth","access_token":"%s"}`, strings.Repeat("x", httpapi.MaxUnauthenticatedBodySize+128))
		c.send(huge)
		expectClosed(t, c.ws)
	})

	t.Run("local_only_remote_rejected", func(t *testing.T) {
		h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
		m, err := auth.New(h, auth.Options{})
		if err != nil {
			t.Fatal(err)
		}
		lo := true
		u, err := m.CreateUser("LocalUser", []string{auth.GroupIDAdmin}, &lo)
		if err != nil {
			t.Fatal(err)
		}
		cid := "http://localhost/"
		rt, err := m.CreateRefreshToken(u, auth.RefreshTokenCreate{ClientID: &cid})
		if err != nil {
			t.Fatal(err)
		}
		tok, err := m.CreateAccessToken(rt, nil)
		if err != nil {
			t.Fatal(err)
		}
		conf := &httpapi.ServerConfig{
			UseXForwardedFor: true,
			TrustedProxies:   []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")},
		}
		srv := httpapi.NewServer(h, conf, httpapi.Options{Auth: m.HTTPAuth()})
		cfg := coreconfig.New(h, coreconfig.Options{})
		if _, err := Setup(h, Options{Auth: m, HTTP: srv, Config: cfg}); err != nil {
			t.Fatal(err)
		}
		h.Start()
		ts := httptest.NewServer(srv.Handler())
		t.Cleanup(ts.Close)

		wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + URL
		ws, _, err := websocket.Dial(context.Background(), wsURL, &websocket.DialOptions{
			HTTPHeader: http.Header{"X-Forwarded-For": {"8.8.8.8"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = ws.CloseNow() })
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, _, err := ws.Read(ctx); err != nil { // auth_required
			t.Fatal(err)
		}
		if err := ws.Write(ctx, websocket.MessageText, []byte(fmt.Sprintf(`{"type":"auth","access_token":%q}`, tok))); err != nil {
			t.Fatal(err)
		}
		_, msg, err := ws.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(msg), `"type":"auth_invalid"`) || !strings.Contains(string(msg), "remotely") {
			t.Fatalf("got %s, want auth_invalid remote rejection", msg)
		}
		expectClosed(t, ws)
	})
}
