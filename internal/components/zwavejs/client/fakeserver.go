package client

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	"github.com/coder/websocket"
)

// FakeCommandError configures an error response from FakeServer.OnCommand.
type FakeCommandError struct {
	ErrorCode         string
	ZWaveErrorCode    *int
	ZWaveErrorMessage string
	Message           string
}

// RecordedCommand captures a command received by FakeServer.
type RecordedCommand struct {
	MessageID string
	Command   string
	Args      map[string]any
}

// FakeCommandHandler handles a command on FakeServer.
type FakeCommandHandler func(args map[string]any) (any, *FakeCommandError)

// FakeServer is an in-process mock zwave-js-server for unit and integration tests.
type FakeServer struct {
	srv *httptest.Server

	mu        sync.Mutex
	version   VersionInfo
	state     ServerState
	handlers  map[string]FakeCommandHandler
	commands  []RecordedCommand
	conns     map[*websocket.Conn]struct{}
	connCount int
	closed    bool
}

// NewFakeServer starts an in-process fake zwave-js-server.
func NewFakeServer(version VersionInfo, state ServerState) *FakeServer {
	if version.Type == "" {
		version.Type = "version"
	}
	if version.ServerVersion == "" {
		version.ServerVersion = "3.0.0"
	}
	if version.DriverVersion == "" {
		version.DriverVersion = "14.0.0"
	}
	if version.MaxSchemaVersion == 0 {
		version.MaxSchemaVersion = DefaultMaxSchemaVersion
	}

	fs := &FakeServer{
		version:  version,
		state:    state,
		handlers: make(map[string]FakeCommandHandler),
		conns:    make(map[*websocket.Conn]struct{}),
	}
	fs.srv = httptest.NewServer(http.HandlerFunc(fs.handleWS))
	return fs
}

// URL returns the ws:// URL of the fake server.
func (fs *FakeServer) URL() string {
	return "ws" + strings.TrimPrefix(fs.srv.URL, "http")
}

// Close shuts down the fake server and all active connections.
func (fs *FakeServer) Close() {
	fs.mu.Lock()
	fs.closed = true
	for conn := range fs.conns {
		_ = conn.CloseNow()
	}
	fs.conns = make(map[*websocket.Conn]struct{})
	fs.mu.Unlock()
	fs.srv.Close()
}

// OnCommand registers a custom handler for a command name.
func (fs *FakeServer) OnCommand(command string, fn FakeCommandHandler) {
	fs.mu.Lock()
	fs.handlers[command] = fn
	fs.mu.Unlock()
}

// SetState updates the state returned to future start_listening commands.
func (fs *FakeServer) SetState(state ServerState) {
	fs.mu.Lock()
	fs.state = state
	fs.mu.Unlock()
}

// Commands returns a snapshot of all commands received so far.
func (fs *FakeServer) Commands() []RecordedCommand {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return slices.Clone(fs.commands)
}

// ConnectionCount returns the total number of WebSocket connections accepted.
func (fs *FakeServer) ConnectionCount() int {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return fs.connCount
}

// DropConnections closes all currently active client connections to simulate
// a network disconnect or server restart.
func (fs *FakeServer) DropConnections() {
	fs.mu.Lock()
	conns := make([]*websocket.Conn, 0, len(fs.conns))
	for c := range fs.conns {
		conns = append(conns, c)
	}
	fs.mu.Unlock()
	for _, c := range conns {
		_ = c.Close(websocket.StatusGoingAway, "simulated disconnect")
	}
}

// PushEvent broadcasts an event frame to all currently connected clients.
func (fs *FakeServer) PushEvent(event map[string]any) error {
	raw, err := json.Marshal(map[string]any{
		"type":  "event",
		"event": event,
	})
	if err != nil {
		return err
	}
	fs.mu.Lock()
	conns := make([]*websocket.Conn, 0, len(fs.conns))
	for c := range fs.conns {
		conns = append(conns, c)
	}
	fs.mu.Unlock()

	for _, c := range conns {
		if err := c.Write(context.Background(), websocket.MessageText, raw); err != nil {
			return err
		}
	}
	return nil
}

func (fs *FakeServer) handleWS(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(defaultReadLimit)

	fs.mu.Lock()
	if fs.closed {
		fs.mu.Unlock()
		_ = conn.CloseNow()
		return
	}
	fs.conns[conn] = struct{}{}
	fs.connCount++
	ver := fs.version
	fs.mu.Unlock()

	defer func() {
		fs.mu.Lock()
		delete(fs.conns, conn)
		fs.mu.Unlock()
		_ = conn.CloseNow()
	}()

	// Send initial version frame immediately on connect.
	verBytes, err := json.Marshal(ver)
	if err != nil {
		return
	}
	if err := conn.Write(r.Context(), websocket.MessageText, verBytes); err != nil {
		return
	}

	for {
		_, data, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var req map[string]any
		if err := json.Unmarshal(data, &req); err != nil {
			continue
		}
		msgID, _ := req["messageId"].(string)
		cmd, _ := req["command"].(string)

		fs.mu.Lock()
		fs.commands = append(fs.commands, RecordedCommand{
			MessageID: msgID,
			Command:   cmd,
			Args:      req,
		})
		handler := fs.handlers[cmd]
		state := fs.state
		fs.mu.Unlock()

		var resp map[string]any
		if handler != nil {
			res, cmdErr := handler(req)
			if cmdErr != nil {
				resp = map[string]any{
					"type":      "result",
					"messageId": msgID,
					"success":   false,
					"errorCode": cmdErr.ErrorCode,
				}
				if cmdErr.ZWaveErrorCode != nil {
					resp["zwaveErrorCode"] = *cmdErr.ZWaveErrorCode
				}
				if cmdErr.ZWaveErrorMessage != "" {
					resp["zwaveErrorMessage"] = cmdErr.ZWaveErrorMessage
				}
				if cmdErr.Message != "" {
					resp["message"] = cmdErr.Message
				}
			} else {
				if res == nil {
					res = map[string]any{}
				}
				resp = map[string]any{
					"type":      "result",
					"messageId": msgID,
					"success":   true,
					"result":    res,
				}
			}
		} else {
			resp = fs.defaultResponse(msgID, cmd, state)
		}

		respBytes, err := json.Marshal(resp)
		if err != nil {
			return
		}
		if err := conn.Write(r.Context(), websocket.MessageText, respBytes); err != nil {
			return
		}
	}
}

func (fs *FakeServer) defaultResponse(msgID, cmd string, state ServerState) map[string]any {
	switch cmd {
	case "set_api_schema":
		return map[string]any{
			"type":      "result",
			"messageId": msgID,
			"success":   true,
			"result":    map[string]any{},
		}
	case "start_listening":
		return map[string]any{
			"type":      "result",
			"messageId": msgID,
			"success":   true,
			"result":    map[string]any{"state": state},
		}
	case "node.set_value", "multicast_group.set_value":
		return map[string]any{
			"type":      "result",
			"messageId": msgID,
			"success":   true,
			"result": map[string]any{
				"result": map[string]any{"status": int(SetValueStatusSuccess)},
			},
		}
	case "node.ping":
		return map[string]any{
			"type":      "result",
			"messageId": msgID,
			"success":   true,
			"result":    map[string]any{"responded": true},
		}
	case "node.poll_value":
		return map[string]any{
			"type":      "result",
			"messageId": msgID,
			"success":   true,
			"result":    map[string]any{"value": nil},
		}
	default:
		return map[string]any{
			"type":      "result",
			"messageId": msgID,
			"success":   true,
			"result":    map[string]any{},
		}
	}
}
