// Package client implements an authenticated Home Assistant Core WebSocket and REST client.
package client

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	defaultReadLimit      = 64 * 1024 * 1024 // 64 MiB for large entity/registry dumps
	defaultConnectTimeout = 10 * time.Second
	defaultPingInterval   = 30 * time.Second
	defaultPingTimeout    = 10 * time.Second
	defaultHTTPTimeout    = 30 * time.Second
	defaultInitialBackoff = 1 * time.Second
	defaultMaxBackoff     = 30 * time.Second
)

// EventHandler receives JSON event payloads for a WebSocket subscription in
// strict wire arrival order.
type EventHandler func(event json.RawMessage)

// Options configures a Client.
type Options struct {
	ReadLimit               int64
	ConnectTimeout          time.Duration
	PingInterval            time.Duration // 0 uses default (30s); <0 disables periodic keepalive pings.
	PingTimeout             time.Duration
	HTTPTimeout             time.Duration
	VerifySSL               *bool // nil or true verifies TLS certificates.
	ReconnectInitialBackoff time.Duration
	ReconnectMaxBackoff     time.Duration
	Logger                  *slog.Logger

	// OnConnected is invoked after WS auth succeeds and the read/event loops are running.
	OnConnected    func(ctx context.Context, haVersion string)
	OnDisconnected func(err error)
	OnAuthFailed   func(err error)
}

func (o Options) withDefaults() Options {
	if o.ReadLimit <= 0 {
		o.ReadLimit = defaultReadLimit
	}
	if o.ConnectTimeout <= 0 {
		o.ConnectTimeout = defaultConnectTimeout
	}
	if o.PingInterval == 0 {
		o.PingInterval = defaultPingInterval
	}
	if o.PingTimeout <= 0 {
		o.PingTimeout = defaultPingTimeout
	}
	if o.HTTPTimeout <= 0 {
		o.HTTPTimeout = defaultHTTPTimeout
	}
	if o.ReconnectInitialBackoff <= 0 {
		o.ReconnectInitialBackoff = defaultInitialBackoff
	}
	if o.ReconnectMaxBackoff <= 0 {
		o.ReconnectMaxBackoff = defaultMaxBackoff
	}
	if o.Logger == nil {
		o.Logger = slog.Default()
	}
	return o
}

func (o Options) verifySSL() bool {
	return o.VerifySSL == nil || *o.VerifySSL
}

// NormalizeURLs converts a Home Assistant base or WebSocket URL into a
// normalized HTTP base URL (no trailing slash) and WebSocket endpoint URL.
func NormalizeURLs(rawURL string) (httpBase, wsURL string, err error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", "", fmt.Errorf("%w: empty URL", ErrCannotConnect)
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return "", "", fmt.Errorf("%w: invalid URL %q: %w", ErrCannotConnect, rawURL, err)
	}
	var httpScheme, wsScheme string
	switch strings.ToLower(u.Scheme) {
	case "http", "ws":
		httpScheme, wsScheme = "http", "ws"
	case "https", "wss":
		httpScheme, wsScheme = "https", "wss"
	default:
		return "", "", fmt.Errorf("%w: unsupported URL scheme %q", ErrCannotConnect, u.Scheme)
	}
	if u.Host == "" {
		return "", "", fmt.Errorf("%w: missing host in URL %q", ErrCannotConnect, rawURL)
	}
	basePath := strings.TrimRight(u.Path, "/")
	basePath = strings.TrimSuffix(basePath, "/api/websocket")
	basePath = strings.TrimSuffix(basePath, "/api")
	basePath = strings.TrimRight(basePath, "/")

	httpBase = httpScheme + "://" + u.Host + basePath
	wsURL = wsScheme + "://" + u.Host + basePath + "/api/websocket"
	return httpBase, wsURL, nil
}

type commandResponse struct {
	result json.RawMessage
	err    error
}

type wsErrorPayload struct {
	Code                    string         `json:"code"`
	Message                 string         `json:"message"`
	TranslationDomain       string         `json:"translation_domain"`
	TranslationKey          string         `json:"translation_key"`
	TranslationPlaceholders map[string]any `json:"translation_placeholders"`
}

type incomingMessage struct {
	ID        int64           `json:"id"`
	Type      string          `json:"type"`
	HAVersion string          `json:"ha_version"`
	Message   string          `json:"message"`
	Success   bool            `json:"success"`
	Result    json.RawMessage `json:"result"`
	Error     *wsErrorPayload `json:"error"`
	Event     json.RawMessage `json:"event"`
}

type queuedEvent struct {
	sub *Subscription
	raw json.RawMessage
}

// Subscription represents an active HA WebSocket subscription.
type Subscription struct {
	id      int64
	client  *Client
	handler EventHandler

	mu     sync.Mutex
	closed bool
}

// ID returns the WebSocket message/subscription ID.
func (s *Subscription) ID() int64 {
	return s.id
}

// Unsubscribe cancels the subscription on the sidecar if still connected.
func (s *Subscription) Unsubscribe(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()

	s.client.subsMu.Lock()
	delete(s.client.subs, s.id)
	s.client.subsMu.Unlock()

	if !s.client.Connected() {
		return nil
	}
	_, err := s.client.Call(ctx, "unsubscribe_events", map[string]any{"subscription": s.id})
	if errors.Is(err, ErrNotConnected) || errors.Is(err, ErrConnectionClosed) {
		return nil
	}
	return err
}

func (s *Subscription) markClosed() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
}

func (s *Subscription) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

// Client is an authenticated Home Assistant Core WebSocket + REST client.
type Client struct {
	httpBase   string
	wsURL      string
	token      string
	opts       Options
	httpClient *http.Client

	mu         sync.RWMutex
	conn       *websocket.Conn
	haVersion  string
	connected  bool
	readDone   chan struct{}
	readErr    error
	connCancel context.CancelFunc

	writeMu sync.Mutex
	lastID  int64

	pendingMu sync.Mutex
	pending   map[int64]chan commandResponse

	subsMu sync.Mutex
	subs   map[int64]*Subscription

	evMu     sync.Mutex
	evQueue  []queuedEvent
	evNotify chan struct{}
}

// New creates a new Home Assistant client for rawURL using a long-lived access token.
func New(rawURL, token string, opts Options) (*Client, error) {
	httpBase, wsURL, err := NormalizeURLs(rawURL)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(token) == "" {
		return nil, &AuthError{Message: "empty access token"}
	}
	o := opts.withDefaults()
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if !o.verifySSL() {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true}
	}
	return &Client{
		httpBase: httpBase,
		wsURL:    wsURL,
		token:    token,
		opts:     o,
		httpClient: &http.Client{
			Timeout:   o.HTTPTimeout,
			Transport: tr,
		},
		pending: make(map[int64]chan commandResponse),
		subs:    make(map[int64]*Subscription),
	}, nil
}

// HTTPBaseURL returns the normalized HTTP(S) base URL (without trailing slash).
func (c *Client) HTTPBaseURL() string {
	return c.httpBase
}

// WSURL returns the normalized WebSocket endpoint URL (/api/websocket).
func (c *Client) WSURL() string {
	return c.wsURL
}

// HAVersion returns the remote Home Assistant version from the latest auth handshake.
func (c *Client) HAVersion() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.haVersion
}

// Connected reports whether the WebSocket connection is active and authenticated.
func (c *Client) Connected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.connected
}

// Connect dials /api/websocket, completes token authentication, and starts the
// background read, event dispatch, and keepalive loops.
func (c *Client) Connect(ctx context.Context) error {
	_, _, err := c.connectSession(ctx)
	return err
}

func (c *Client) connectSession(ctx context.Context) (context.Context, string, error) {
	dialCtx, cancel := context.WithTimeout(ctx, c.opts.ConnectTimeout)
	defer cancel()

	conn, _, err := websocket.Dial(dialCtx, c.wsURL, &websocket.DialOptions{
		HTTPClient: c.httpClient,
	})
	if err != nil {
		return nil, "", fmt.Errorf("%w: %w", ErrCannotConnect, err)
	}
	conn.SetReadLimit(c.opts.ReadLimit)

	// 1. Read auth_required.
	_, data, err := conn.Read(dialCtx)
	if err != nil {
		_ = conn.CloseNow()
		return nil, "", fmt.Errorf("%w: reading auth_required: %w", ErrCannotConnect, err)
	}
	var authReq incomingMessage
	if err := json.Unmarshal(data, &authReq); err != nil {
		_ = conn.CloseNow()
		return nil, "", fmt.Errorf("%w: invalid auth_required frame: %w", ErrCannotConnect, err)
	}
	if authReq.Type != "auth_required" {
		_ = conn.CloseNow()
		return nil, "", fmt.Errorf("%w: expected auth_required, got %q", ErrCannotConnect, authReq.Type)
	}

	// 2. Send auth frame.
	authFrame, err := json.Marshal(map[string]string{
		"type":         "auth",
		"access_token": c.token,
	})
	if err != nil {
		_ = conn.CloseNow()
		return nil, "", err
	}
	if err := conn.Write(dialCtx, websocket.MessageText, authFrame); err != nil {
		_ = conn.CloseNow()
		return nil, "", fmt.Errorf("%w: sending auth: %w", ErrCannotConnect, err)
	}

	// 3. Read auth_ok or auth_invalid.
	_, data, err = conn.Read(dialCtx)
	if err != nil {
		_ = conn.CloseNow()
		return nil, "", fmt.Errorf("%w: reading auth response: %w", ErrCannotConnect, err)
	}
	var authResp incomingMessage
	if err := json.Unmarshal(data, &authResp); err != nil {
		_ = conn.CloseNow()
		return nil, "", fmt.Errorf("%w: invalid auth response: %w", ErrCannotConnect, err)
	}
	switch authResp.Type {
	case "auth_ok":
	case "auth_invalid":
		_ = conn.Close(websocket.StatusNormalClosure, "")
		authErr := &AuthError{Message: authResp.Message}
		if c.opts.OnAuthFailed != nil {
			c.opts.OnAuthFailed(authErr)
		}
		return nil, "", authErr
	default:
		_ = conn.CloseNow()
		return nil, "", fmt.Errorf("%w: unexpected auth response %q", ErrCannotConnect, authResp.Type)
	}

	haVer := authResp.HAVersion
	if haVer == "" {
		haVer = authReq.HAVersion
	}

	readCtx, connCancel := context.WithCancel(context.Background())
	readDone := make(chan struct{})
	evNotify := make(chan struct{}, 1)

	c.writeMu.Lock()
	c.lastID = 0
	c.writeMu.Unlock()

	c.evMu.Lock()
	c.evQueue = nil
	c.evNotify = evNotify
	c.evMu.Unlock()

	c.mu.Lock()
	c.conn = conn
	c.haVersion = haVer
	c.connected = true
	c.readDone = readDone
	c.readErr = nil
	c.connCancel = connCancel
	c.mu.Unlock()

	go c.eventLoop(readCtx, evNotify)
	go c.readLoop(readCtx, conn, readDone)
	if c.opts.PingInterval > 0 {
		go c.pingLoop(readCtx, conn)
	}

	return readCtx, haVer, nil
}

// Wait blocks until the active connection drops or ctx is cancelled.
func (c *Client) Wait(ctx context.Context) error {
	c.mu.RLock()
	readDone := c.readDone
	c.mu.RUnlock()
	if readDone == nil {
		return ErrNotConnected
	}
	select {
	case <-ctx.Done():
		_ = c.Disconnect()
		return ctx.Err()
	case <-readDone:
		c.mu.RLock()
		err := c.readErr
		c.mu.RUnlock()
		if err != nil {
			return err
		}
		return ErrConnectionClosed
	}
}

// Run maintains a persistent authenticated connection to the sidecar with
// exponential backoff reconnects until ctx is cancelled or authentication fails.
func (c *Client) Run(ctx context.Context) error {
	backoff := c.opts.ReconnectInitialBackoff

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		sessionCtx, haVer, err := c.connectSession(ctx)
		if err == nil {
			backoff = c.opts.ReconnectInitialBackoff
			if c.opts.OnConnected != nil {
				c.opts.OnConnected(sessionCtx, haVer)
			}
			err = c.Wait(ctx)
			if c.opts.OnDisconnected != nil {
				c.opts.OnDisconnected(err)
			}
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		if errors.Is(err, ErrAuthFailed) {
			return err
		}

		c.opts.Logger.Debug("sidecar reconnect scheduled", "url", c.wsURL, "err", err, "backoff", backoff)
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
		backoff = min(backoff*2, c.opts.ReconnectMaxBackoff)
	}
}

// Disconnect closes the active WebSocket connection and fails any in-flight calls.
func (c *Client) Disconnect() error {
	c.mu.Lock()
	conn := c.conn
	cancel := c.connCancel
	readDone := c.readDone
	c.conn = nil
	c.connected = false
	c.connCancel = nil
	c.readDone = nil
	c.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	var err error
	if conn != nil {
		err = conn.Close(websocket.StatusNormalClosure, "")
		if err != nil {
			_ = conn.CloseNow()
		}
	}
	if readDone != nil {
		<-readDone
	}
	c.failAllPending(ErrConnectionClosed)
	c.clearSubscriptions()
	return err
}

// Call sends an authenticated WebSocket command and waits for its correlated result.
func (c *Client) Call(ctx context.Context, msgType string, args map[string]any) (json.RawMessage, error) {
	return c.sendAndAwait(ctx, msgType, args, nil)
}

// Ping sends an HA WebSocket ping frame and waits for the matching pong.
func (c *Client) Ping(ctx context.Context) error {
	_, err := c.Call(ctx, "ping", nil)
	return err
}

// Subscribe sends a subscription command (e.g. subscribe_entities, subscribe_events)
// and delivers incoming event frames to handler in wire arrival order.
func (c *Client) Subscribe(ctx context.Context, msgType string, args map[string]any, handler EventHandler) (*Subscription, error) {
	if handler == nil {
		return nil, errors.New("sidecar: Subscribe requires a non-nil EventHandler")
	}
	sub := &Subscription{client: c, handler: handler}
	_, err := c.sendAndAwait(ctx, msgType, args, sub)
	if err != nil {
		sub.markClosed()
		return nil, err
	}
	return sub, nil
}

func (c *Client) sendAndAwait(ctx context.Context, msgType string, args map[string]any, sub *Subscription) (json.RawMessage, error) {
	c.mu.RLock()
	conn := c.conn
	connected := c.connected
	c.mu.RUnlock()
	if !connected || conn == nil {
		return nil, ErrNotConnected
	}

	ch := make(chan commandResponse, 1)

	// Hold writeMu across ID assignment + frame write so HA's strict
	// monotonically increasing message id check is never violated by races.
	c.writeMu.Lock()
	c.mu.RLock()
	stillConnected := c.connected && c.conn == conn
	c.mu.RUnlock()
	if !stillConnected {
		c.writeMu.Unlock()
		return nil, ErrNotConnected
	}

	c.lastID++
	msgID := c.lastID
	payload := make(map[string]any, len(args)+2)
	maps.Copy(payload, args)
	payload["id"] = msgID
	payload["type"] = msgType

	raw, err := json.Marshal(payload)
	if err != nil {
		c.lastID--
		c.writeMu.Unlock()
		return nil, err
	}

	c.pendingMu.Lock()
	c.pending[msgID] = ch
	c.pendingMu.Unlock()

	if sub != nil {
		sub.id = msgID
		c.subsMu.Lock()
		c.subs[msgID] = sub
		c.subsMu.Unlock()
	}

	writeErr := conn.Write(ctx, websocket.MessageText, raw)
	c.writeMu.Unlock()

	cleanupPending := func() {
		c.pendingMu.Lock()
		delete(c.pending, msgID)
		c.pendingMu.Unlock()
	}
	cleanupSub := func() {
		if sub != nil {
			c.subsMu.Lock()
			delete(c.subs, msgID)
			c.subsMu.Unlock()
		}
	}

	if writeErr != nil {
		cleanupPending()
		cleanupSub()
		return nil, fmt.Errorf("%w: %w", ErrConnectionClosed, writeErr)
	}

	select {
	case resp := <-ch:
		if resp.err != nil {
			cleanupSub()
		}
		return resp.result, resp.err
	case <-ctx.Done():
		cleanupPending()
		cleanupSub()
		return nil, ctx.Err()
	}
}

func (c *Client) pingLoop(ctx context.Context, conn *websocket.Conn) {
	ticker := time.NewTicker(c.opts.PingInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		pingCtx, cancel := context.WithTimeout(ctx, c.opts.PingTimeout)
		err := c.Ping(pingCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			c.opts.Logger.Warn("sidecar keepalive ping failed", "url", c.wsURL, "err", err)
			c.mu.Lock()
			sameConn := c.conn == conn
			connCancel := c.connCancel
			if sameConn {
				c.readErr = fmt.Errorf("keepalive ping failed: %w", err)
			}
			c.mu.Unlock()
			if sameConn {
				if connCancel != nil {
					connCancel()
				}
				_ = conn.CloseNow()
			}
			return
		}
	}
}

func (c *Client) readLoop(ctx context.Context, conn *websocket.Conn, done chan struct{}) {
	defer func() {
		var connCancel context.CancelFunc
		var sameConn bool
		c.mu.Lock()
		if c.conn == conn {
			c.connected = false
			sameConn = true
			connCancel = c.connCancel
		}
		c.mu.Unlock()
		if sameConn {
			if connCancel != nil {
				connCancel()
			}
			_ = conn.CloseNow()
		}
		c.failAllPending(ErrConnectionClosed)
		c.clearSubscriptions()
		close(done)
	}()

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			c.mu.Lock()
			if c.readErr == nil {
				c.readErr = err
			}
			c.mu.Unlock()
			return
		}

		trimmed := bytes.TrimSpace(data)
		if len(trimmed) == 0 {
			continue
		}

		if trimmed[0] == '[' {
			var batch []incomingMessage
			if err := json.Unmarshal(trimmed, &batch); err != nil {
				c.opts.Logger.Warn("sidecar: malformed WS batch", "err", err)
				continue
			}
			for _, msg := range batch {
				c.dispatchIncoming(msg)
			}
			continue
		}

		var msg incomingMessage
		if err := json.Unmarshal(trimmed, &msg); err != nil {
			c.opts.Logger.Warn("sidecar: malformed WS message", "err", err)
			continue
		}
		c.dispatchIncoming(msg)
	}
}

func (c *Client) dispatchIncoming(msg incomingMessage) {
	switch msg.Type {
	case "result", "pong":
		c.resolvePending(msg)
	case "event":
		c.subsMu.Lock()
		sub := c.subs[msg.ID]
		c.subsMu.Unlock()
		if sub == nil || sub.isClosed() || len(msg.Event) == 0 {
			return
		}
		c.enqueueEvent(queuedEvent{sub: sub, raw: msg.Event})
	}
}

const maxEventQueueLen = 16384

func (c *Client) enqueueEvent(ev queuedEvent) {
	c.evMu.Lock()
	if len(c.evQueue) >= maxEventQueueLen {
		c.evMu.Unlock()
		c.opts.Logger.Warn("sidecar client event queue full, dropping event", "limit", maxEventQueueLen)
		return
	}
	c.evQueue = append(c.evQueue, ev)
	notify := c.evNotify
	c.evMu.Unlock()

	if notify != nil {
		select {
		case notify <- struct{}{}:
		default:
		}
	}
}

func (c *Client) eventLoop(ctx context.Context, notify <-chan struct{}) {
	for {
		c.evMu.Lock()
		batch := c.evQueue
		c.evQueue = nil
		c.evMu.Unlock()

		for _, ev := range batch {
			if ctx.Err() != nil {
				return
			}
			if ev.sub.isClosed() {
				continue
			}
			ev.sub.handler(ev.raw)
		}

		select {
		case <-ctx.Done():
			return
		case <-notify:
		}
	}
}

func (c *Client) resolvePending(msg incomingMessage) {
	c.pendingMu.Lock()
	ch, ok := c.pending[msg.ID]
	if ok {
		delete(c.pending, msg.ID)
	}
	c.pendingMu.Unlock()
	if !ok {
		return
	}

	if msg.Type == "pong" {
		ch <- commandResponse{}
		return
	}

	if !msg.Success {
		haErr := &HAError{ID: msg.ID}
		if msg.Error != nil {
			haErr.Code = msg.Error.Code
			haErr.Message = msg.Error.Message
			haErr.TranslationDomain = msg.Error.TranslationDomain
			haErr.TranslationKey = msg.Error.TranslationKey
			if len(msg.Error.TranslationPlaceholders) > 0 {
				haErr.TranslationPlaceholders = make(map[string]string, len(msg.Error.TranslationPlaceholders))
				for k, v := range msg.Error.TranslationPlaceholders {
					haErr.TranslationPlaceholders[k] = fmt.Sprint(v)
				}
			}
		}
		ch <- commandResponse{err: haErr}
		return
	}
	ch <- commandResponse{result: msg.Result}
}

func (c *Client) failAllPending(err error) {
	c.pendingMu.Lock()
	pending := c.pending
	c.pending = make(map[int64]chan commandResponse)
	c.pendingMu.Unlock()

	for _, ch := range pending {
		ch <- commandResponse{err: err}
	}
}

func (c *Client) clearSubscriptions() {
	c.subsMu.Lock()
	subs := c.subs
	c.subs = make(map[int64]*Subscription)
	c.subsMu.Unlock()

	for _, sub := range subs {
		sub.markClosed()
	}
}
