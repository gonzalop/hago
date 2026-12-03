package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/compat"
)

// FakeWSError configures an error response from FakeServer WS handlers.
type FakeWSError struct {
	Code                    string
	Message                 string
	TranslationDomain       string
	TranslationKey          string
	TranslationPlaceholders map[string]any
}

// RecordedWSCommand captures a WebSocket command received by FakeServer.
type RecordedWSCommand struct {
	ID   int64
	Type string
	Raw  map[string]any
}

// FakeWSHandler handles a non-ping WebSocket command or subscription on FakeServer.
// If it handles a subscription and wants to push initial events after result, it
// can call reply-triggered helpers or use OnSubscribe.
type FakeWSHandler func(args map[string]any) (any, *FakeWSError)

// FakeSubscribeHandler handles a subscription WebSocket command on FakeServer.
// It returns optional initial event payloads (sent right after the success result)
// and/or an error.
type FakeSubscribeHandler func(subID int64, args map[string]any) (initialEvents []any, err *FakeWSError)

type fakeConn struct {
	ws      *websocket.Conn
	writeMu sync.Mutex

	mu     sync.Mutex
	lastID int64
	subs   map[int64]string
}

func (fc *fakeConn) writeJSON(ctx context.Context, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	fc.writeMu.Lock()
	defer fc.writeMu.Unlock()
	return fc.ws.Write(ctx, websocket.MessageText, raw)
}

// FakeServer is an in-process fake Home Assistant WebSocket + REST server for tests.
type FakeServer struct {
	srv *httptest.Server

	mu         sync.Mutex
	token      string
	haVersion  string
	wsHandlers map[string]FakeWSHandler
	subHandler map[string]FakeSubscribeHandler
	httpRoutes map[string]http.HandlerFunc
	commands   []RecordedWSCommand
	conns      map[*fakeConn]struct{}
	connCount  int
	closed     bool
	rejectWS   bool
}

// NewFakeServer starts an in-process fake HTTP + WebSocket HA server requiring token.
func NewFakeServer(token string) *FakeServer {
	return newFakeServer(token, false)
}

// NewTLSFakeServer starts an in-process fake HTTPS + WSS HA server with a
// self-signed certificate (for testing VerifySSL=false).
func NewTLSFakeServer(token string) *FakeServer {
	return newFakeServer(token, true)
}

func newFakeServer(token string, useTLS bool) *FakeServer {
	fs := &FakeServer{
		token:      token,
		haVersion:  compat.PinnedVersion,
		wsHandlers: make(map[string]FakeWSHandler),
		subHandler: make(map[string]FakeSubscribeHandler),
		httpRoutes: make(map[string]http.HandlerFunc),
		conns:      make(map[*fakeConn]struct{}),
	}
	mux := http.HandlerFunc(fs.serveHTTP)
	if useTLS {
		fs.srv = httptest.NewTLSServer(mux)
	} else {
		fs.srv = httptest.NewServer(mux)
	}
	return fs
}

// URL returns the base HTTP(S) URL of the fake server.
func (fs *FakeServer) URL() string {
	return fs.srv.URL
}

// WSURL returns the ws(s)://.../api/websocket URL of the fake server.
func (fs *FakeServer) WSURL() string {
	_, wsURL, _ := NormalizeURLs(fs.srv.URL)
	return wsURL
}

// SetHAVersion sets the ha_version reported in auth_required / auth_ok frames.
func (fs *FakeServer) SetHAVersion(v string) {
	fs.mu.Lock()
	fs.haVersion = v
	fs.mu.Unlock()
}

// SetToken updates the expected Bearer / WebSocket access token.
func (fs *FakeServer) SetToken(token string) {
	fs.mu.Lock()
	fs.token = token
	fs.mu.Unlock()
}

// OnWS registers a WebSocket command handler for msgType.
func (fs *FakeServer) OnWS(msgType string, fn FakeWSHandler) {
	fs.mu.Lock()
	fs.wsHandlers[msgType] = fn
	fs.mu.Unlock()
}

// OnSubscribe registers a WebSocket subscription handler for msgType.
func (fs *FakeServer) OnSubscribe(msgType string, fn FakeSubscribeHandler) {
	fs.mu.Lock()
	fs.subHandler[msgType] = fn
	fs.mu.Unlock()
}

// OnHTTP registers an authenticated HTTP REST handler for method + exact path.
func (fs *FakeServer) OnHTTP(method, path string, fn http.HandlerFunc) {
	fs.mu.Lock()
	fs.httpRoutes[strings.ToUpper(method)+" "+path] = fn
	fs.mu.Unlock()
}

// EmitEvent pushes an event frame to all active subscriptions of msgType.
func (fs *FakeServer) EmitEvent(msgType string, payload any) {
	fs.mu.Lock()
	conns := make([]*fakeConn, 0, len(fs.conns))
	for fc := range fs.conns {
		conns = append(conns, fc)
	}
	fs.mu.Unlock()

	for _, fc := range conns {
		fc.mu.Lock()
		var subIDs []int64
		for id, typ := range fc.subs {
			if typ == msgType {
				subIDs = append(subIDs, id)
			}
		}
		fc.mu.Unlock()
		for _, subID := range subIDs {
			_ = fc.writeJSON(context.Background(), map[string]any{
				"id":    subID,
				"type":  "event",
				"event": payload,
			})
		}
	}
}

// EmitCoalesced pushes multiple frames in a single JSON array WS message to all active connections.
func (fs *FakeServer) EmitCoalesced(frames []any) {
	fs.mu.Lock()
	conns := make([]*fakeConn, 0, len(fs.conns))
	for fc := range fs.conns {
		conns = append(conns, fc)
	}
	fs.mu.Unlock()

	for _, fc := range conns {
		_ = fc.writeJSON(context.Background(), frames)
	}
}

// ActiveSubscriptionIDs returns all active subscription IDs across connections for msgType.
func (fs *FakeServer) ActiveSubscriptionIDs(msgType string) []int64 {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	var ids []int64
	for fc := range fs.conns {
		fc.mu.Lock()
		for id, typ := range fc.subs {
			if typ == msgType {
				ids = append(ids, id)
			}
		}
		fc.mu.Unlock()
	}
	slices.Sort(ids)
	return ids
}

// Commands returns a snapshot of all WS commands received (excluding auth/ping).
func (fs *FakeServer) Commands() []RecordedWSCommand {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return slices.Clone(fs.commands)
}

// ConnectionCount returns total WS connections accepted.
func (fs *FakeServer) ConnectionCount() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.connCount
}

// SetRejectWS causes FakeServer to reject new WS connections with 503 when true.
func (fs *FakeServer) SetRejectWS(reject bool) {
	fs.mu.Lock()
	fs.rejectWS = reject
	fs.mu.Unlock()
}

// DropConnections force-closes all active WS connections.
func (fs *FakeServer) DropConnections() {
	fs.mu.Lock()
	conns := make([]*fakeConn, 0, len(fs.conns))
	for fc := range fs.conns {
		conns = append(conns, fc)
	}
	fs.mu.Unlock()

	for _, fc := range conns {
		_ = fc.ws.CloseNow()
	}
}

// Close shuts down all active connections and the underlying httptest server.
func (fs *FakeServer) Close() {
	fs.mu.Lock()
	fs.closed = true
	conns := make([]*fakeConn, 0, len(fs.conns))
	for fc := range fs.conns {
		conns = append(conns, fc)
	}
	fs.conns = make(map[*fakeConn]struct{})
	fs.mu.Unlock()

	for _, fc := range conns {
		_ = fc.ws.CloseNow()
	}
	fs.srv.Close()
}

func (fs *FakeServer) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/websocket" {
		fs.handleWS(w, r)
		return
	}

	fs.mu.Lock()
	token := fs.token
	handler := fs.httpRoutes[r.Method+" "+r.URL.Path]
	fs.mu.Unlock()

	if r.Header.Get("Authorization") != "Bearer "+token {
		http.Error(w, "401: Unauthorized", http.StatusUnauthorized)
		return
	}
	if handler == nil {
		http.Error(w, "404: Not Found", http.StatusNotFound)
		return
	}
	handler(w, r)
}

func (fs *FakeServer) handleWS(w http.ResponseWriter, r *http.Request) {
	fs.mu.Lock()
	reject := fs.closed || fs.rejectWS
	fs.mu.Unlock()
	if reject {
		http.Error(w, "503: Service Unavailable", http.StatusServiceUnavailable)
		return
	}
	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	ws.SetReadLimit(defaultReadLimit)

	fs.mu.Lock()
	if fs.closed {
		fs.mu.Unlock()
		_ = ws.CloseNow()
		return
	}
	token := fs.token
	haVer := fs.haVersion
	fs.mu.Unlock()

	ctx := r.Context()
	fc := &fakeConn{ws: ws, subs: make(map[int64]string)}

	if err := fc.writeJSON(ctx, map[string]any{
		"type":       "auth_required",
		"ha_version": haVer,
	}); err != nil {
		_ = ws.CloseNow()
		return
	}

	_, data, err := ws.Read(ctx)
	if err != nil {
		_ = ws.CloseNow()
		return
	}
	var authMsg struct {
		Type        string `json:"type"`
		AccessToken string `json:"access_token"`
	}
	if err := json.Unmarshal(data, &authMsg); err != nil || authMsg.Type != "auth" || authMsg.AccessToken != token {
		_ = fc.writeJSON(ctx, map[string]any{
			"type":    "auth_invalid",
			"message": "Invalid access token or password",
		})
		_ = ws.Close(websocket.StatusNormalClosure, "")
		return
	}

	if err := fc.writeJSON(ctx, map[string]any{
		"type":       "auth_ok",
		"ha_version": haVer,
	}); err != nil {
		_ = ws.CloseNow()
		return
	}

	fs.mu.Lock()
	fs.connCount++
	fs.conns[fc] = struct{}{}
	fs.mu.Unlock()

	defer func() {
		fs.mu.Lock()
		delete(fs.conns, fc)
		fs.mu.Unlock()
		_ = ws.CloseNow()
	}()

	for {
		_, data, err := ws.Read(ctx)
		if err != nil {
			return
		}
		var raw map[string]any
		if err := json.Unmarshal(data, &raw); err != nil {
			return
		}
		idFloat, ok := raw["id"].(float64)
		msgType, _ := raw["type"].(string)
		if !ok || idFloat <= 0 || msgType == "" {
			_ = fc.writeJSON(ctx, map[string]any{
				"id":      raw["id"],
				"type":    "result",
				"success": false,
				"error": map[string]any{
					"code":    "invalid_format",
					"message": "Message incorrectly formatted",
				},
			})
			continue
		}
		msgID := int64(idFloat)

		fc.mu.Lock()
		if msgID <= fc.lastID {
			fc.mu.Unlock()
			_ = fc.writeJSON(ctx, map[string]any{
				"id":      msgID,
				"type":    "result",
				"success": false,
				"error": map[string]any{
					"code":    "id_reuse",
					"message": fmt.Sprintf("Identifier values have to increase (got %d, last %d)", msgID, fc.lastID),
				},
			})
			continue
		}
		fc.lastID = msgID
		fc.mu.Unlock()

		if msgType == "ping" {
			_ = fc.writeJSON(ctx, map[string]any{
				"id":   msgID,
				"type": "pong",
			})
			continue
		}

		fs.mu.Lock()
		fs.commands = append(fs.commands, RecordedWSCommand{ID: msgID, Type: msgType, Raw: raw})
		subFn := fs.subHandler[msgType]
		wsFn := fs.wsHandlers[msgType]
		fs.mu.Unlock()

		if msgType == "unsubscribe_events" {
			subIDF, _ := raw["subscription"].(float64)
			fc.mu.Lock()
			delete(fc.subs, int64(subIDF))
			fc.mu.Unlock()
			_ = fc.writeJSON(ctx, map[string]any{
				"id":      msgID,
				"type":    "result",
				"success": true,
				"result":  nil,
			})
			continue
		}

		if subFn != nil {
			initial, wsErr := subFn(msgID, raw)
			if wsErr != nil {
				fc.writeError(ctx, msgID, wsErr)
				continue
			}
			fc.mu.Lock()
			fc.subs[msgID] = msgType
			fc.mu.Unlock()
			_ = fc.writeJSON(ctx, map[string]any{
				"id":      msgID,
				"type":    "result",
				"success": true,
				"result":  nil,
			})
			for _, ev := range initial {
				_ = fc.writeJSON(ctx, map[string]any{
					"id":    msgID,
					"type":  "event",
					"event": ev,
				})
			}
			continue
		}

		if wsFn == nil {
			fc.writeError(ctx, msgID, &FakeWSError{
				Code:    "unknown_command",
				Message: "Unknown command.",
			})
			continue
		}

		res, wsErr := wsFn(raw)
		if wsErr != nil {
			fc.writeError(ctx, msgID, wsErr)
			continue
		}
		_ = fc.writeJSON(ctx, map[string]any{
			"id":      msgID,
			"type":    "result",
			"success": true,
			"result":  res,
		})
	}
}

func (fc *fakeConn) writeError(ctx context.Context, msgID int64, wsErr *FakeWSError) {
	errObj := map[string]any{
		"code":    wsErr.Code,
		"message": wsErr.Message,
	}
	if wsErr.TranslationKey != "" {
		errObj["translation_domain"] = wsErr.TranslationDomain
		errObj["translation_key"] = wsErr.TranslationKey
		errObj["translation_placeholders"] = wsErr.TranslationPlaceholders
	}
	_ = fc.writeJSON(ctx, map[string]any{
		"id":      msgID,
		"type":    "result",
		"success": false,
		"error":   errObj,
	})
}
