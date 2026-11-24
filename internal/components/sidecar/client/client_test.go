package client

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestNormalizeURLs(t *testing.T) {
	tests := []struct {
		in       string
		wantHTTP string
		wantWS   string
		wantErr  bool
	}{
		{"http://ha.local:8123", "http://ha.local:8123", "ws://ha.local:8123/api/websocket", false},
		{"https://ha.local/", "https://ha.local", "wss://ha.local/api/websocket", false},
		{"http://ha.local:8123/api/websocket", "http://ha.local:8123", "ws://ha.local:8123/api/websocket", false},
		{"wss://ha.local:8123/hass/api/websocket/", "https://ha.local:8123/hass", "wss://ha.local:8123/hass/api/websocket", false},
		{"ws://127.0.0.1:8123/api/", "http://127.0.0.1:8123", "ws://127.0.0.1:8123/api/websocket", false},
		{"", "", "", true},
		{"ftp://ha.local", "", "", true},
		{"http:///no-host", "", "", true},
	}

	for _, tc := range tests {
		gotHTTP, gotWS, err := NormalizeURLs(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("NormalizeURLs(%q) err = %v, wantErr %v", tc.in, err, tc.wantErr)
			continue
		}
		if err != nil {
			continue
		}
		if gotHTTP != tc.wantHTTP || gotWS != tc.wantWS {
			t.Errorf("NormalizeURLs(%q) = (%q, %q), want (%q, %q)", tc.in, gotHTTP, gotWS, tc.wantHTTP, tc.wantWS)
		}
	}
}

func TestClientAuthAndVersion(t *testing.T) {
	fs := NewFakeServer("good-token")
	fs.SetHAVersion("2026.12.0")
	defer fs.Close()

	c, err := New(fs.URL(), "good-token", Options{PingInterval: -1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Connect(t.Context()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = c.Disconnect() }()

	if !c.Connected() {
		t.Fatal("expected Connected() == true")
	}
	if got := c.HAVersion(); got != "2026.12.0" {
		t.Fatalf("HAVersion() = %q, want %q", got, "2026.12.0")
	}

	var authFailed atomic.Bool
	bad, err := New(fs.URL(), "bad-token", Options{
		PingInterval: -1,
		OnAuthFailed: func(error) { authFailed.Store(true) },
	})
	if err != nil {
		t.Fatalf("New bad: %v", err)
	}
	err = bad.Run(t.Context())
	if !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("Run with bad token err = %v, want ErrAuthFailed", err)
	}
	if !authFailed.Load() {
		t.Fatal("expected OnAuthFailed callback to fire")
	}
}

func TestClientCallConcurrencyAndErrors(t *testing.T) {
	fs := NewFakeServer("tok")
	defer fs.Close()

	fs.OnWS("echo", func(args map[string]any) (any, *FakeWSError) {
		return args["val"], nil
	})
	fs.OnWS("fail_tr", func(_ map[string]any) (any, *FakeWSError) {
		return nil, &FakeWSError{
			Code:              "home_assistant_error",
			Message:           "Valve jammed",
			TranslationDomain: "valve",
			TranslationKey:    "jammed",
			TranslationPlaceholders: map[string]any{
				"entity_id": "valve.main",
				"code":      42,
			},
		}
	})

	c, err := New(fs.URL(), "tok", Options{PingInterval: -1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Connect(t.Context()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = c.Disconnect() }()

	// Concurrent calls must serialize id allocation and writes cleanly (FakeServer enforces strict id > lastID).
	const workers = 20
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Go(func() {
			raw, callErr := c.Call(t.Context(), "echo", map[string]any{"val": i})
			if callErr != nil {
				errs <- callErr
				return
			}
			var got int
			if uErr := json.Unmarshal(raw, &got); uErr != nil || got != i {
				errs <- errors.New("unexpected echo result")
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent Call failed: %v", err)
	}

	_, err = c.Call(t.Context(), "fail_tr", nil)
	var haErr *HAError
	if !errors.As(err, &haErr) {
		t.Fatalf("expected *HAError, got %v", err)
	}
	if haErr.Code != "home_assistant_error" || haErr.Message != "Valve jammed" {
		t.Fatalf("unexpected HAError: %+v", haErr)
	}
	tr := haErr.Translation()
	if tr == nil || tr.Domain != "valve" || tr.Key != "jammed" || tr.Placeholders["entity_id"] != "valve.main" || tr.Placeholders["code"] != "42" {
		t.Fatalf("unexpected translation metadata: %+v", tr)
	}
}

func TestClientSubscribeCoalescedAndCallbackCall(t *testing.T) {
	fs := NewFakeServer("tok")
	defer fs.Close()

	fs.OnSubscribe("subscribe_entities", func(_ int64, _ map[string]any) ([]any, *FakeWSError) {
		return []any{map[string]any{"seq": 1}}, nil
	})
	fs.OnWS("callback_ack", func(args map[string]any) (any, *FakeWSError) {
		return map[string]any{"ok": true, "seq": args["seq"]}, nil
	})

	c, err := New(fs.URL(), "tok", Options{PingInterval: -1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Connect(t.Context()); err != nil {
		t.Fatalf("Connect: %v", err)
	}
	defer func() { _ = c.Disconnect() }()

	var (
		mu       sync.Mutex
		seqs     []int
		ackSeqs  []int
		done4Seq = make(chan struct{})
	)

	sub, err := c.Subscribe(t.Context(), "subscribe_entities", nil, func(raw json.RawMessage) {
		var payload struct {
			Seq int `json:"seq"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return
		}
		// Calling back into c.Call inside EventHandler must not deadlock readLoop.
		ackRaw, callErr := c.Call(t.Context(), "callback_ack", map[string]any{"seq": payload.Seq})
		var ack struct {
			Seq int `json:"seq"`
		}
		if callErr == nil {
			_ = json.Unmarshal(ackRaw, &ack)
		}

		mu.Lock()
		seqs = append(seqs, payload.Seq)
		if callErr == nil {
			ackSeqs = append(ackSeqs, ack.Seq)
		}
		if len(seqs) == 4 {
			close(done4Seq)
		}
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	fs.EmitEvent("subscribe_entities", map[string]any{"seq": 2})
	fs.EmitCoalesced([]any{
		map[string]any{"id": sub.ID(), "type": "event", "event": map[string]any{"seq": 3}},
		map[string]any{"id": sub.ID(), "type": "event", "event": map[string]any{"seq": 4}},
	})

	select {
	case <-done4Seq:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for 4 ordered subscription events")
	}

	mu.Lock()
	gotSeqs := slices.Clone(seqs)
	gotAck := slices.Clone(ackSeqs)
	mu.Unlock()

	want := []int{1, 2, 3, 4}
	if !slices.Equal(gotSeqs, want) {
		t.Fatalf("seqs = %v, want %v", gotSeqs, want)
	}
	if !slices.Equal(gotAck, want) {
		t.Fatalf("ackSeqs = %v, want %v", gotAck, want)
	}

	if err := sub.Unsubscribe(t.Context()); err != nil {
		t.Fatalf("Unsubscribe: %v", err)
	}
	// Idempotent unsubscribe.
	if err := sub.Unsubscribe(t.Context()); err != nil {
		t.Fatalf("second Unsubscribe: %v", err)
	}
	if ids := fs.ActiveSubscriptionIDs("subscribe_entities"); len(ids) != 0 {
		t.Fatalf("expected active subscriptions cleared, got %v", ids)
	}
}

func TestClientPingAndReconnect(t *testing.T) {
	fs := NewFakeServer("tok")
	defer fs.Close()

	connectedCh := make(chan int, 4)
	disconnectedCh := make(chan error, 4)
	var count atomic.Int32

	c, err := New(fs.URL(), "tok", Options{
		PingInterval:            25 * time.Millisecond,
		PingTimeout:             500 * time.Millisecond,
		ReconnectInitialBackoff: 15 * time.Millisecond,
		ReconnectMaxBackoff:     50 * time.Millisecond,
		OnConnected: func(ctx context.Context, _ string) {
			if ctx == nil || ctx.Err() != nil {
				t.Errorf("expected active session context")
			}
			connectedCh <- int(count.Add(1))
		},
		OnDisconnected: func(err error) {
			disconnectedCh <- err
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	runCtx, cancel := context.WithCancel(t.Context())
	defer cancel()
	runDone := make(chan error, 1)
	go func() {
		runDone <- c.Run(runCtx)
	}()

	select {
	case n := <-connectedCh:
		if n != 1 {
			t.Fatalf("first connect count = %d, want 1", n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for initial connection")
	}

	if err := c.Ping(t.Context()); err != nil {
		t.Fatalf("Ping: %v", err)
	}

	// Simulate sidecar restart / drop.
	fs.DropConnections()

	select {
	case <-disconnectedCh:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for OnDisconnected")
	}

	select {
	case n := <-connectedCh:
		if n != 2 {
			t.Fatalf("reconnect count = %d, want 2", n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for reconnect")
	}

	cancel()
	if err := <-runDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("Run exit err = %v, want context.Canceled", err)
	}
}

func TestClientRESTAndTLS(t *testing.T) {
	fs := NewTLSFakeServer("secret")
	defer fs.Close()

	fs.OnHTTP(http.MethodGet, "/api/states", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`[{"entity_id":"weather.home"}]`))
	})
	fs.OnHTTP(http.MethodPost, "/api/services/light/turn_on", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	fs.OnHTTP(http.MethodDelete, "/api/config/config_entries/entry/e1", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"require_restart":false}`))
	})
	fs.OnHTTP(http.MethodGet, "/api/camera_proxy/camera.front", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write([]byte("JPEGDATA"))
	})

	// Strict TLS verification fails against httptest self-signed cert.
	strict, err := New(fs.URL(), "secret", Options{PingInterval: -1})
	if err != nil {
		t.Fatalf("New strict: %v", err)
	}
	if err := strict.Connect(t.Context()); err == nil {
		_ = strict.Disconnect()
		t.Fatal("expected TLS failure with VerifySSL=true")
	}
	if _, err := strict.Get(t.Context(), "/api/states"); err == nil {
		t.Fatal("expected REST TLS failure with VerifySSL=true")
	}

	// VerifySSL=false succeeds for both WS and REST.
	verifyFalse := false
	c, err := New(fs.URL(), "secret", Options{PingInterval: -1, VerifySSL: &verifyFalse})
	if err != nil {
		t.Fatalf("New VerifySSL=false: %v", err)
	}
	if err := c.Connect(t.Context()); err != nil {
		t.Fatalf("Connect TLS: %v", err)
	}
	defer func() { _ = c.Disconnect() }()

	got, err := c.Get(t.Context(), "/api/states")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(got) != `[{"entity_id":"weather.home"}]` {
		t.Fatalf("Get body = %q", string(got))
	}

	posted, err := c.Post(t.Context(), "api/services/light/turn_on", map[string]any{"entity_id": "light.bed"})
	if err != nil {
		t.Fatalf("Post: %v", err)
	}
	if string(posted) != `{"entity_id":"light.bed"}` {
		t.Fatalf("Post body = %q", string(posted))
	}

	deleted, err := c.Delete(t.Context(), "/api/config/config_entries/entry/e1")
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if string(deleted) != `{"require_restart":false}` {
		t.Fatalf("Delete body = %q", string(deleted))
	}

	resp, err := c.DoRaw(t.Context(), http.MethodGet, "/api/camera_proxy/camera.front", nil, nil)
	if err != nil {
		t.Fatalf("DoRaw: %v", err)
	}
	rawBytes, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.Header.Get("Content-Type") != "image/jpeg" || string(rawBytes) != "JPEGDATA" {
		t.Fatalf("DoRaw = (%q, %q)", resp.Header.Get("Content-Type"), string(rawBytes))
	}

	// 404 returns HTTPStatusError.
	_, err = c.Get(t.Context(), "/api/missing")
	var statusErr *HTTPStatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 HTTPStatusError, got %v", err)
	}

	// 401 returns ErrAuthFailed.
	unauth, err := New(fs.URL(), "wrong", Options{PingInterval: -1, VerifySSL: &verifyFalse})
	if err != nil {
		t.Fatalf("New unauth: %v", err)
	}
	if _, err := unauth.Get(t.Context(), "/api/states"); !errors.Is(err, ErrAuthFailed) {
		t.Fatalf("expected ErrAuthFailed on 401, got %v", err)
	}
}
