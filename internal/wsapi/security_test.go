package wsapi

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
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
