package wsapi

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	// maxPendingMsg is MAX_PENDING_MSG: a client this far behind is dropped.
	maxPendingMsg = 4096
	// maxPendingBytes caps total buffered outgoing bytes per connection.
	maxPendingBytes = 16 << 20
	// pendingMsgPeak and pendingMsgPeakTime: a client staying over the peak
	// for that long is dropped.
	pendingMsgPeak     = 1024
	pendingMsgPeakTime = 10 * time.Second
	// authMessageTimeout is AUTH_MESSAGE_TIMEOUT.
	authMessageTimeout = 10 * time.Second
	// heartbeat is the aiohttp WebSocketResponse heartbeat HA sets; a pong
	// must arrive within half of it.
	heartbeat = 55 * time.Second
	// maxMsgSize is aiohttp's default max_msg_size.
	maxMsgSize = 4 << 20
)

// disconnect is websocket_api's Disconnect.
type disconnect string

func (d disconnect) Error() string { return string(d) }

// socket is one websocket (WebSocketHandler): the outgoing queue and the
// writer that drains it.
type socket struct {
	api  *API
	ws   *websocket.Conn
	log  *slog.Logger
	ctx  context.Context
	stop context.CancelFunc

	coalesce atomic.Bool

	mu         sync.Mutex
	queue      [][]byte
	queueBytes int
	closing    bool
	held       bool // the reader is handling a frame; replies wait for it
	ready      chan struct{}
	peakCancel func()
}

// cancel ends the connection; nothing queued after it is sent (_cancel).
func (s *socket) cancel() {
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	s.stop()
}

// handshakeError validates the upgrade request as aiohttp's _handshake.
func handshakeError(r *http.Request) string {
	h := r.Header
	if strings.ToLower(strings.TrimSpace(h.Get("Upgrade"))) != "websocket" {
		return fmt.Sprintf("No WebSocket UPGRADE hdr: %s\n Can \"Upgrade\" only to \"WebSocket\".", pyNone(h.Values("Upgrade")))
	}
	if !strings.Contains(strings.ToLower(h.Get("Connection")), "upgrade") {
		return "No CONNECTION upgrade hdr: " + pyNone(h.Values("Connection"))
	}
	switch v := h.Get("Sec-WebSocket-Version"); v {
	case "13", "8", "7":
	default:
		return "Unsupported version: " + v
	}
	keys := h.Values("Sec-WebSocket-Key")
	if len(keys) == 0 {
		return "Handshake error: None"
	}
	if k, err := base64.StdEncoding.DecodeString(keys[0]); err != nil || len(k) != 16 {
		return "Handshake error: " + pyval.Repr(keys[0])
	}
	return ""
}

func pyNone(v []string) string {
	if len(v) == 0 {
		return "None"
	}
	return v[0]
}

// serve is WebsocketAPIView.get.
func (a *API) serve(w http.ResponseWriter, r *http.Request) error {
	if msg := handshakeError(r); msg != "" {
		return &httpapi.StatusError{Code: http.StatusBadRequest, Text: msg}
	}
	var originPatterns []string
	if a.http != nil {
		for _, o := range a.http.CORSOrigins() {
			if o = strings.TrimRight(strings.TrimSpace(o), "/"); o != "" {
				originPatterns = append(originPatterns, o)
			}
		}
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{OriginPatterns: originPatterns})
	if err != nil {
		a.log.Debug("websocket accept failed", "err", err)
		return nil
	}
	// Cap pre-auth reads before buffering a full 4 MiB frame; +1 preserves the
	// explicit >MaxUnauthenticatedBodySize check in authPhase.
	ws.SetReadLimit(httpapi.MaxUnauthenticatedBodySize + 1)
	ctx, cancel := context.WithCancel(context.WithoutCancel(r.Context()))
	s := &socket{api: a, ws: ws, ctx: ctx, stop: cancel, ready: make(chan struct{}, 1),
		log: a.log.With("connid", fmt.Sprintf("%p", ws))}
	s.handle(r)
	return nil
}

func (s *socket) handle(r *http.Request) {
	defer s.cancel()
	unsubStop, _ := s.api.hass.Bus.Listen(core.EventHomeAssistantStop, func(*core.Event) { s.cancel() }, nil)
	defer unsubStop()
	go s.heartbeat()

	conn, err := s.authPhase(r)
	var writerDone chan struct{}
	if err == nil {
		s.ws.SetReadLimit(maxMsgSize)
		writerDone = make(chan struct{})
		go func() {
			defer close(writerDone)
			s.writer()
		}()
		err = s.commandPhase(conn)
	}
	var d disconnect
	switch {
	case err == nil, errors.Is(err, context.Canceled):
	case errors.As(err, &d) && conn == nil:
		s.log.Debug("Disconnected during auth phase: " + string(d))
	case errors.As(err, &d):
		s.log.Warn("Disconnected: " + string(d))
	default:
		s.log.Debug("Connection closed", "err", err)
	}
	if conn != nil {
		conn.close()
	}
	s.mu.Lock()
	s.closing = true
	s.mu.Unlock()
	s.cancel()
	s.wake()
	if writerDone != nil {
		<-writerDone
	}
	_ = s.ws.Close(websocket.StatusNormalClosure, "")
}

// heartbeat pings the client; a missing pong closes the connection.
func (s *socket) heartbeat() {
	t := time.NewTicker(heartbeat)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
		}
		ctx, cancel := context.WithTimeout(s.ctx, heartbeat/2)
		err := s.ws.Ping(ctx)
		cancel()
		if err != nil {
			s.cancel()
			return
		}
	}
}

// read returns the next text message; binary messages come back as
// websocket.MessageBinary.
func (s *socket) read(ctx context.Context) (websocket.MessageType, []byte, error) {
	typ, b, err := s.ws.Read(ctx)
	if err == nil {
		return typ, b, nil
	}
	if websocket.CloseStatus(err) != -1 {
		return 0, nil, context.Canceled // the client closed
	}
	if s.ctx.Err() != nil {
		return 0, nil, context.Canceled
	}
	return 0, nil, err
}

func (s *socket) authPhase(r *http.Request) (*Conn, error) {
	if err := s.write(authRequiredMessage()); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(s.ctx, authMessageTimeout)
	typ, b, err := s.read(ctx)
	cancel()
	switch {
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		return nil, disconnect(fmt.Sprintf("Did not receive auth message within %d seconds", int(authMessageTimeout.Seconds())))
	case errors.Is(err, context.Canceled):
		return nil, disconnect("Received close message during auth phase")
	case err != nil:
		return nil, disconnect("Received error message during auth phase: " + err.Error())
	case typ != websocket.MessageText:
		return nil, disconnect("Received non-Text message of type WSMsgType.BINARY during auth phase")
	case len(b) > httpapi.MaxUnauthenticatedBodySize:
		return nil, disconnect("Received too large message during auth phase")
	}
	msg, err := pyval.FromJSON(b)
	if err != nil {
		return nil, disconnect("Received invalid JSON during auth phase")
	}
	return s.authenticate(r, msg)
}

var authSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("type"), schema.Literal("auth")),
	schema.F(schema.Exclusive("api_password", "auth"), schema.Str),
	schema.F(schema.Exclusive("access_token", "auth"), schema.Str),
)

func authRequiredMessage() []byte {
	b, _ := pyval.Orjson(pyval.DictOf("type", "auth_required", "ha_version", compat.HAVersion))
	return b
}

func authInvalid(message string) []byte {
	b, _ := pyval.Orjson(pyval.DictOf("type", "auth_invalid", "message", message))
	return b
}

// authenticate is AuthPhase.async_handle.
func (s *socket) authenticate(r *http.Request, msg any) (*Conn, error) {
	v, err := authSchema.Validate(msg)
	if err != nil {
		var iv *schema.Invalid
		errors.As(err, &iv)
		text := "Auth message incorrectly formatted: " + Humanize(msg, iv)
		s.log.Warn(text)
		_ = s.write(authInvalid(text))
		return nil, disconnect("")
	}
	a := s.api
	token, _ := v.(*pyval.Dict).GetStr("access_token")
	if ts, _ := token.(string); ts != "" {
		if rt := a.auth.ValidateAccessToken(ts); rt != nil {
			if why := httpapi.UserNotAllowedDoAuth(rt.User, r); why != "" {
				_ = s.write(authInvalid(why))
				a.http.ProcessWrongLogin(r)
				return nil, disconnect("")
			}
			ra := httpapi.Info(r).Remote
			remote := ra.String()
			a.auth.LogAccessTokenUsage(rt, &remote)
			c := &Conn{API: a, Hass: a.hass, User: rt.User, RefreshTokenID: rt.ID, Log: s.log, Remote: ra,
				sock: s, subs: map[any]func(){}, features: pyval.NewDict()}
			c.subs["auth"] = a.auth.RegisterRevokeCallback(rt.ID, c.authRevoked)
			b, _ := pyval.Orjson(pyval.DictOf("type", "auth_ok", "ha_version", compat.HAVersion))
			if err := s.write(b); err != nil {
				c.close()
				return nil, err
			}
			a.http.ProcessSuccessLogin(r)
			return c, nil
		}
	}
	_ = s.write(authInvalid("Invalid access token or password"))
	a.http.ProcessWrongLogin(r)
	return nil, disconnect("")
}

// commandPhase reads commands until the socket closes.
func (s *socket) commandPhase(c *Conn) error {
	for {
		typ, b, err := s.read(s.ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return err
			}
			// aiohttp reports a close frame or the end of the stream as
			// CLOSE/CLOSED, which ends the loop quietly.
			if websocket.CloseStatus(err) != -1 || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return nil
			}
			return disconnect("Received error message during command phase: " + err.Error())
		}
		if typ == websocket.MessageBinary {
			if len(b) < 1 {
				return disconnect("Received invalid binary message.")
			}
			// No component registers binary handlers yet.
			s.log.Error(fmt.Sprintf("Received binary message for non-existing handler %d", b[0]))
			continue
		}
		v, err := pyval.FromJSON(b)
		if err != nil {
			return disconnect("Received invalid JSON.")
		}
		// The replies to one frame go out together, as HA's writer only
		// runs once the loop is done with the frame.
		s.setHeld(true)
		if l, ok := v.(*pyval.List); ok {
			for _, m := range l.Items {
				c.handle(m)
			}
		} else {
			c.handle(v)
		}
		s.setHeld(false)
	}
}

// write sends one frame directly (auth phase).
func (s *socket) write(b []byte) error {
	return s.ws.Write(s.ctx, websocket.MessageText, b)
}

// send queues a message (_send_message).
func (s *socket) send(b []byte) {
	s.mu.Lock()
	if s.closing {
		s.mu.Unlock()
		return
	}
	s.queue = append(s.queue, b)
	s.queueBytes += len(b)
	n := len(s.queue)
	qb := s.queueBytes
	if n >= maxPendingMsg || qb > maxPendingBytes {
		s.mu.Unlock()
		if n >= maxPendingMsg {
			s.log.Error(fmt.Sprintf("Client unable to keep up with pending messages. Reached %d pending messages. "+
				"The system's load is too high or an integration is misbehaving; Last message was: %s", maxPendingMsg, b))
		} else {
			s.log.Error(fmt.Sprintf("Client unable to keep up with pending messages. Reached %d pending bytes (limit %d).", qb, maxPendingBytes))
		}
		s.cancel()
		return
	}
	var stopPeak func()
	switch {
	case n <= pendingMsgPeak && s.peakCancel != nil:
		stopPeak, s.peakCancel = s.peakCancel, nil
	case n > pendingMsgPeak && s.peakCancel == nil:
		s.peakCancel = s.api.hass.CallLater(pendingMsgPeakTime, s.checkPeak)
	}
	s.mu.Unlock()
	if stopPeak != nil {
		stopPeak()
	}
	s.wake()
}

func (s *socket) setHeld(h bool) {
	s.mu.Lock()
	s.held = h
	s.mu.Unlock()
	if !h {
		s.wake()
	}
}

func (s *socket) wake() {
	select {
	case s.ready <- struct{}{}:
	default:
	}
}

// checkPeak is _check_write_peak.
func (s *socket) checkPeak(time.Time) {
	s.mu.Lock()
	s.peakCancel = nil
	over := len(s.queue) >= pendingMsgPeak
	var last []byte
	if over {
		last = s.queue[len(s.queue)-1]
	}
	s.mu.Unlock()
	if !over {
		return
	}
	s.log.Error(fmt.Sprintf("Client unable to keep up with pending messages. Stayed over %d for %d seconds. "+
		"The system's load is too high or an integration is misbehaving; Last message was: %s",
		pendingMsgPeak, int(pendingMsgPeakTime.Seconds()), last))
	s.cancel()
}

// writer drains the queue, joining queued messages into one JSON array
// once the client announced coalesce_messages.
func (s *socket) writer() {
	defer func() {
		s.mu.Lock()
		if s.peakCancel != nil {
			s.peakCancel()
			s.peakCancel = nil
		}
		s.mu.Unlock()
	}()
	for {
		s.mu.Lock()
		batch, closing := s.queue, s.closing
		if s.held && !closing {
			batch = nil
		} else {
			s.queue = nil
			s.queueBytes = 0
		}
		s.mu.Unlock()
		if closing {
			return // HA drops what is still queued
		}
		if len(batch) == 0 {
			select {
			case <-s.ready:
				continue
			case <-s.ctx.Done():
				return
			}
		}
		if s.coalesce.Load() && len(batch) > 1 {
			n := 1
			for _, m := range batch {
				n += len(m) + 1
			}
			out := make([]byte, 0, n)
			out = append(out, '[')
			for i, m := range batch {
				if i > 0 {
					out = append(out, ',')
				}
				out = append(out, m...)
			}
			batch = [][]byte{append(out, ']')}
		}
		for _, m := range batch {
			if err := s.write(m); err != nil {
				s.cancel()
				return
			}
		}
	}
}
