package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
)

const (
	defaultReadLimit      = 64 * 1024 * 1024 // 64 MiB for large start_listening state dumps
	defaultConnectTimeout = 10 * time.Second
	defaultInitialBackoff = 1 * time.Second
	defaultMaxBackoff     = 30 * time.Second
)

// Options configures a Client.
type Options struct {
	MinSchemaVersion        int
	MaxSchemaVersion        int
	ReadLimit               int64
	ConnectTimeout          time.Duration
	ReconnectInitialBackoff time.Duration
	ReconnectMaxBackoff     time.Duration
	Logger                  *slog.Logger
	OnConnected             func(*Driver)
	OnDisconnected          func(error)
}

func (o Options) withDefaults() Options {
	if o.MinSchemaVersion == 0 {
		o.MinSchemaVersion = DefaultMinSchemaVersion
	}
	if o.MaxSchemaVersion == 0 {
		o.MaxSchemaVersion = DefaultMaxSchemaVersion
	}
	if o.ReadLimit <= 0 {
		o.ReadLimit = defaultReadLimit
	}
	if o.ConnectTimeout <= 0 {
		o.ConnectTimeout = defaultConnectTimeout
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

type commandResponse struct {
	result json.RawMessage
	err    error
}

type incomingMessage struct {
	Type              string          `json:"type"`
	MessageID         string          `json:"messageId"`
	Success           bool            `json:"success"`
	Result            json.RawMessage `json:"result"`
	ErrorCode         string          `json:"errorCode"`
	ZWaveErrorCode    *int            `json:"zwaveErrorCode"`
	ZWaveErrorMessage string          `json:"zwaveErrorMessage"`
	Message           string          `json:"message"`
	Event             json.RawMessage `json:"event"`
}

// Client is a schema-versioned WebSocket client for zwave-js-server.
type Client struct {
	url  string
	opts Options

	mu            sync.RWMutex
	conn          *websocket.Conn
	version       *VersionInfo
	schemaVersion int
	driver        *Driver
	connected     bool
	readDone      chan struct{}
	readErr       error
	connCancel    context.CancelFunc

	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[string]chan commandResponse
	nextMsgID atomic.Uint64
}

// New creates a new zwave-js-server WebSocket client for url (e.g. "ws://localhost:3000").
func New(url string, opts Options) *Client {
	return &Client{
		url:     url,
		opts:    opts.withDefaults(),
		pending: make(map[string]chan commandResponse),
	}
}

// URL returns the configured server WebSocket URL.
func (c *Client) URL() string {
	return c.url
}

// Version returns the server's VersionInfo from the last handshake, or nil.
func (c *Client) Version() *VersionInfo {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.version == nil {
		return nil
	}
	cp := *c.version
	return &cp
}

// SchemaVersion returns the negotiated API schema version.
func (c *Client) SchemaVersion() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.schemaVersion
}

// Driver returns the active Driver state model, or nil if not listening.
func (c *Client) Driver() *Driver {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.driver
}

// Connected reports whether the WebSocket connection is currently active.
func (c *Client) Connected() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.connected
}

// IsValidURL reports whether rawURL has a supported WebSocket scheme
// (ws://, wss://, or ws+unix:///path).
func IsValidURL(rawURL string) bool {
	if strings.HasPrefix(rawURL, "ws://") || strings.HasPrefix(rawURL, "wss://") {
		return true
	}
	_, ok := unixSocketPath(rawURL)
	return ok
}

func unixSocketPath(rawURL string) (string, bool) {
	var p string
	switch {
	case strings.HasPrefix(rawURL, "ws+unix://"):
		p = strings.TrimPrefix(rawURL, "ws+unix://")
	case strings.HasPrefix(rawURL, "ws+unix:"):
		p = strings.TrimPrefix(rawURL, "ws+unix:")
	default:
		return "", false
	}
	if p == "" || !strings.HasPrefix(p, "/") {
		return "", false
	}
	return p, true
}

func dialWS(ctx context.Context, rawURL string) (*websocket.Conn, error) {
	if sockPath, ok := unixSocketPath(rawURL); ok {
		tr := &http.Transport{
			DisableKeepAlives: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sockPath)
			},
		}
		conn, _, err := websocket.Dial(ctx, "ws://localhost/", &websocket.DialOptions{
			HTTPClient: &http.Client{Transport: tr},
		})
		return conn, err
	}
	conn, _, err := websocket.Dial(ctx, rawURL, nil)
	return conn, err
}

// GetServerVersion connects to url, reads the initial version frame, closes the
// connection, and returns the server's VersionInfo.
func GetServerVersion(ctx context.Context, url string) (*VersionInfo, error) {
	conn, err := dialWS(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCannotConnect, err)
	}
	defer func() {
		_ = conn.Close(websocket.StatusNormalClosure, "")
	}()
	conn.SetReadLimit(defaultReadLimit)

	_, data, err := conn.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("%w: reading version: %w", ErrCannotConnect, err)
	}
	var ver VersionInfo
	if err := json.Unmarshal(data, &ver); err != nil {
		return nil, fmt.Errorf("%w: invalid version frame: %w", ErrCannotConnect, err)
	}
	if ver.Type != "version" {
		return nil, fmt.Errorf("%w: expected version frame, got %q", ErrCannotConnect, ver.Type)
	}
	return &ver, nil
}

// Connect dials the zwave-js-server, verifies the version handshake, starts the
// background read loop, and negotiates the API schema version.
func (c *Client) Connect(ctx context.Context) error {
	dialCtx, cancel := context.WithTimeout(ctx, c.opts.ConnectTimeout)
	defer cancel()

	conn, err := dialWS(dialCtx, c.url)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCannotConnect, err)
	}
	conn.SetReadLimit(c.opts.ReadLimit)

	_, data, err := conn.Read(dialCtx)
	if err != nil {
		_ = conn.CloseNow()
		return fmt.Errorf("%w: reading version: %w", ErrCannotConnect, err)
	}
	var ver VersionInfo
	if err := json.Unmarshal(data, &ver); err != nil {
		_ = conn.CloseNow()
		return fmt.Errorf("%w: invalid version frame: %w", ErrCannotConnect, err)
	}
	if ver.Type != "version" {
		_ = conn.CloseNow()
		return fmt.Errorf("%w: expected version frame, got %q", ErrCannotConnect, ver.Type)
	}

	if ver.MaxSchemaVersion < c.opts.MinSchemaVersion || ver.MinSchemaVersion > c.opts.MaxSchemaVersion {
		_ = conn.Close(websocket.StatusNormalClosure, "incompatible schema version")
		return &InvalidServerVersionError{
			ServerVersion:    ver.ServerVersion,
			MinSchemaVersion: ver.MinSchemaVersion,
			MaxSchemaVersion: ver.MaxSchemaVersion,
			ClientMinSchema:  c.opts.MinSchemaVersion,
			ClientMaxSchema:  c.opts.MaxSchemaVersion,
		}
	}
	schema := min(c.opts.MaxSchemaVersion, ver.MaxSchemaVersion)

	readCtx, connCancel := context.WithCancel(context.Background())
	readDone := make(chan struct{})

	c.mu.Lock()
	c.conn = conn
	c.version = &ver
	c.schemaVersion = schema
	c.connected = true
	c.readDone = readDone
	c.readErr = nil
	c.connCancel = connCancel
	c.mu.Unlock()

	go c.readLoop(readCtx, conn, readDone)

	if _, err := c.SendCommand(dialCtx, "set_api_schema", map[string]any{
		"schemaVersion": schema,
	}); err != nil {
		_ = c.Disconnect()
		return fmt.Errorf("set_api_schema: %w", err)
	}
	return nil
}

// StartListening sends start_listening and initializes the Driver state model.
func (c *Client) StartListening(ctx context.Context) (*Driver, error) {
	raw, err := c.SendCommand(ctx, "start_listening", nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		State ServerState `json:"state"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("zwave_js: decode start_listening state: %w", err)
	}
	driver := NewDriver(payload.State)
	c.mu.Lock()
	c.driver = driver
	c.mu.Unlock()
	return driver, nil
}

// Listen starts listening for server events and blocks until ctx is cancelled or
// the connection drops.
func (c *Client) Listen(ctx context.Context) error {
	if _, err := c.StartListening(ctx); err != nil {
		return err
	}
	return c.Wait(ctx)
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

// Run maintains a persistent connection to zwave-js-server with exponential
// backoff reconnects until ctx is cancelled.
func (c *Client) Run(ctx context.Context) error {
	backoff := c.opts.ReconnectInitialBackoff

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		err := c.Connect(ctx)
		if err == nil {
			var driver *Driver
			driver, err = c.StartListening(ctx)
			if err == nil {
				backoff = c.opts.ReconnectInitialBackoff
				if c.opts.OnConnected != nil {
					c.opts.OnConnected(driver)
				}
				err = c.Wait(ctx)
				if c.opts.OnDisconnected != nil {
					c.opts.OnDisconnected(err)
				}
			} else {
				_ = c.Disconnect()
			}
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}

		// Do not spin forever on an incompatible server schema version.
		if _, ok := errors.AsType[*InvalidServerVersionError](err); ok {
			return err
		}

		c.opts.Logger.Debug("zwave_js reconnect scheduled", "url", c.url, "err", err, "backoff", backoff)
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

// Disconnect closes the active WebSocket connection and fails any in-flight commands.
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
	return err
}

// SendCommand sends a command frame and waits for the correlated result frame.
func (c *Client) SendCommand(ctx context.Context, command string, args map[string]any) (json.RawMessage, error) {
	c.mu.RLock()
	conn := c.conn
	connected := c.connected
	c.mu.RUnlock()
	if !connected || conn == nil {
		return nil, ErrNotConnected
	}

	msgID := strconv.FormatUint(c.nextMsgID.Add(1), 10)
	payload := make(map[string]any, len(args)+2)
	maps.Copy(payload, args)
	payload["messageId"] = msgID
	payload["command"] = command

	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	ch := make(chan commandResponse, 1)
	c.pendingMu.Lock()
	c.pending[msgID] = ch
	c.pendingMu.Unlock()

	cleanup := func() {
		c.pendingMu.Lock()
		delete(c.pending, msgID)
		c.pendingMu.Unlock()
	}

	c.writeMu.Lock()
	writeErr := conn.Write(ctx, websocket.MessageText, raw)
	c.writeMu.Unlock()
	if writeErr != nil {
		cleanup()
		return nil, fmt.Errorf("%w: %w", ErrConnectionClosed, writeErr)
	}

	select {
	case resp := <-ch:
		return resp.result, resp.err
	case <-ctx.Done():
		cleanup()
		return nil, ctx.Err()
	}
}

type eventQueue struct {
	mu     sync.Mutex
	cond   *sync.Cond
	items  []json.RawMessage
	closed bool
}

func newEventQueue() *eventQueue {
	q := &eventQueue{}
	q.cond = sync.NewCond(&q.mu)
	return q
}

func (q *eventQueue) push(ev json.RawMessage) {
	q.mu.Lock()
	if !q.closed {
		q.items = append(q.items, ev)
		q.cond.Signal()
	}
	q.mu.Unlock()
}

func (q *eventQueue) pop() (json.RawMessage, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for len(q.items) == 0 && !q.closed {
		q.cond.Wait()
	}
	if len(q.items) == 0 {
		return nil, false
	}
	ev := q.items[0]
	q.items[0] = nil
	q.items = q.items[1:]
	if len(q.items) == 0 {
		q.items = nil
	}
	return ev, true
}

func (q *eventQueue) close() {
	q.mu.Lock()
	q.closed = true
	q.items = nil
	q.cond.Broadcast()
	q.mu.Unlock()
}

func (c *Client) readLoop(ctx context.Context, conn *websocket.Conn, done chan struct{}) {
	eq := newEventQueue()
	eventDone := make(chan struct{})
	go func() {
		defer close(eventDone)
		for {
			ev, ok := eq.pop()
			if !ok {
				return
			}
			c.mu.RLock()
			driver := c.driver
			c.mu.RUnlock()
			if driver != nil {
				if err := driver.ReceiveEvent(ev); err != nil {
					c.opts.Logger.Warn("zwave_js: event dispatch failed", "err", err)
				}
			}
		}
	}()

	defer func() {
		c.mu.Lock()
		if c.conn == conn {
			c.connected = false
		}
		c.mu.Unlock()
		c.failAllPending(ErrConnectionClosed)
		eq.close()
		<-eventDone
		close(done)
	}()

	for {
		_, data, err := conn.Read(ctx)
		if err != nil {
			c.mu.Lock()
			c.readErr = err
			c.mu.Unlock()
			return
		}

		var msg incomingMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			c.opts.Logger.Warn("zwave_js: malformed message", "err", err)
			continue
		}

		switch msg.Type {
		case "result":
			c.resolvePending(msg)
		case "event":
			if len(msg.Event) > 0 {
				eq.push(msg.Event)
			}
		}
	}
}

func (c *Client) resolvePending(msg incomingMessage) {
	c.pendingMu.Lock()
	ch, ok := c.pending[msg.MessageID]
	if ok {
		delete(c.pending, msg.MessageID)
	}
	c.pendingMu.Unlock()
	if !ok {
		return
	}

	if !msg.Success {
		ch <- commandResponse{
			err: &FailedCommandError{
				MessageID:         msg.MessageID,
				ErrorCode:         msg.ErrorCode,
				ZWaveErrorCode:    msg.ZWaveErrorCode,
				ZWaveErrorMessage: msg.ZWaveErrorMessage,
				Message:           msg.Message,
			},
		}
		return
	}
	ch <- commandResponse{result: msg.Result}
}

func (c *Client) failAllPending(err error) {
	c.pendingMu.Lock()
	pending := c.pending
	c.pending = make(map[string]chan commandResponse)
	c.pendingMu.Unlock()

	for _, ch := range pending {
		ch <- commandResponse{err: err}
	}
}
