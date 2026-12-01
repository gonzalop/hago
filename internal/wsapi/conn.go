package wsapi

import (
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// authCloseDelay is AUTH_CLOSE_DELAY: how long a command that revoked its
// own token has to send its reply before the socket closes.
const authCloseDelay = 2 * time.Second

// maxAsyncPerConn bounds concurrent Async: true command goroutines per connection.
const maxAsyncPerConn = 64

// redactKeys is REDACT_KEYS.
var redactKeys = map[string]bool{
	"access_token": true, "password": true, "api_password": true, "current_password": true,
	"new_password": true, "client_secret": true, "refresh_token": true, "token": true, "auth_token": true,
}

// Conn is an authenticated connection (ActiveConnection).
type Conn struct {
	API            *API
	Hass           *core.Hass
	User           *auth.User
	RefreshTokenID string
	Log            *slog.Logger
	// Remote is the client's address (connection.remote); it may be
	// invalid.
	Remote netip.Addr

	sock  *socket
	local func([]byte) // the sink of a LocalConn

	mu        sync.Mutex
	subs      map[any]func()
	features  *pyval.Dict
	deferring int
	revoked   bool // the token was revoked while a command deferred the close
	closed    bool
	asyncSem  chan struct{}

	lastID int64 // only touched by the reader goroutine
}

// Context returns a new context for the connection's user.
func (c *Conn) Context() *core.Context { return core.NewContext(c.User.ID, "") }

// RunContext returns a Go context cancelled when the underlying socket closes.
func (c *Conn) RunContext() context.Context {
	if c.sock != nil && c.sock.ctx != nil {
		return c.sock.ctx
	}
	return context.Background()
}

func (c *Conn) asyncSemaphore() chan struct{} {
	c.mu.Lock()
	if c.asyncSem == nil {
		c.asyncSem = make(chan struct{}, maxAsyncPerConn)
	}
	sem := c.asyncSem
	c.mu.Unlock()
	return sem
}

// Send queues a message: *pyval.Dict or pre-encoded JSON bytes.
func (c *Conn) Send(msg any) {
	c.mu.Lock()
	drop := c.closed || (c.revoked && c.deferring == 0)
	c.mu.Unlock()
	if drop {
		return
	}
	var b []byte
	switch m := msg.(type) {
	case []byte:
		b = m
	case *pyval.Dict:
		b = marshal(m)
	default:
		panic("wsapi: Send of unsupported type")
	}
	if c.sock == nil {
		c.local(b)
		return
	}
	c.sock.send(b)
}

// SendResult sends a success result.
func (c *Conn) SendResult(id int64, result any) { c.Send(ResultMessage(id, result)) }

// SendEvent sends an event message.
func (c *Conn) SendEvent(id int64, event any) { c.Send(EventMessage(id, event)) }

// SendError sends an error result.
func (c *Conn) SendError(id int64, code, message string) {
	c.Send(ErrorMessage(id, code, message, nil))
}

// SendErrorTr sends an error result with a translation key.
func (c *Conn) SendErrorTr(id int64, code, message string, tr *core.Translation) {
	c.Send(ErrorMessage(id, code, message, tr))
}

// Subscribe records a subscription under key; it is cancelled by
// unsubscribe_events or when the connection closes.
func (c *Conn) Subscribe(key any, unsub func()) {
	c.mu.Lock()
	closed := c.closed
	if !closed {
		c.subs[key] = unsub
	}
	c.mu.Unlock()
	if closed {
		unsub()
	}
}

// Unsubscribe cancels the subscription under key and reports whether there
// was one.
func (c *Conn) Unsubscribe(key any) bool {
	c.mu.Lock()
	unsub, ok := c.subs[key]
	delete(c.subs, key)
	c.mu.Unlock()
	if ok {
		unsub()
	}
	return ok
}

// SupportedFeatures returns the features the client announced.
func (c *Conn) SupportedFeatures() *pyval.Dict {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.features
}

func (c *Conn) setSupportedFeatures(f *pyval.Dict) {
	c.mu.Lock()
	c.features = f
	c.mu.Unlock()
	if _, ok := f.GetStr("coalesce_messages"); c.sock != nil {
		c.sock.coalesce.Store(ok)
	}
}

// DeferAuthClose runs fn; if it revokes the connection's own token, the
// socket closes only after fn has replied (async_defer_auth_close).
func (c *Conn) DeferAuthClose(fn func()) {
	c.mu.Lock()
	c.deferring++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.deferring--
		revoked := c.revoked && c.deferring == 0
		c.mu.Unlock()
		if revoked && c.sock != nil {
			c.Hass.CallLater(authCloseDelay, func(time.Time) { c.sock.cancel() })
		}
	}()
	fn()
}

// authRevoked closes the connection when its refresh token is removed.
func (c *Conn) authRevoked() {
	c.mu.Lock()
	if c.deferring == 0 {
		c.mu.Unlock()
		if c.sock != nil {
			c.sock.cancel()
		}
		return
	}
	c.revoked = true
	c.mu.Unlock()
	c.unsubscribeAll("auth")
}

func (c *Conn) unsubscribeAll(keep any) {
	c.mu.Lock()
	var unsubs []func()
	for k, u := range c.subs {
		if k != keep {
			unsubs = append(unsubs, u)
			delete(c.subs, k)
		}
	}
	c.mu.Unlock()
	for _, u := range unsubs {
		func() {
			defer func() {
				if r := recover(); r != nil {
					c.Log.Error("Error unsubscribing from subscription", "panic", r)
				}
			}()
			u()
		}()
	}
}

// close is async_handle_close.
func (c *Conn) close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	c.unsubscribeAll(nil)
}

// handle is async_handle for one decoded message.
func (c *Conn) handle(raw any) {
	c.mu.Lock()
	revoked := c.revoked
	c.mu.Unlock()
	if revoked {
		return
	}
	d, _ := raw.(*pyval.Dict)
	var id int64
	var typ string
	valid := d != nil
	if valid {
		idv, _ := d.GetStr("id")
		tv, _ := d.GetStr("type")
		var ok bool
		id, ok = idv.(int64)
		typ, _ = tv.(string)
		valid = ok && id > 0 && typ != ""
	}
	if !valid {
		red := redact(raw)
		c.Log.Error("Received invalid command: " + pyval.Repr(red))
		var rid any = int64(0)
		if rd, ok := red.(*pyval.Dict); ok {
			rid, _ = rd.GetStr("id")
		}
		c.Send(ErrorMessage(rid, ErrInvalidFormat, "Message incorrectly formatted.", nil))
		return
	}
	if id <= c.lastID {
		c.SendError(id, ErrIDReuse, "Identifier values have to increase.")
		return
	}
	cmd := c.API.command(typ)
	if cmd == nil {
		c.Log.Info("Received unknown command: " + typ)
		c.API.countUnknown(typ)
		c.SendError(id, ErrUnknownCommand, "Unknown command.")
		return
	}
	if err := c.dispatch(cmd, id, d); err != nil {
		c.handleException(d, err)
	}
	c.lastID = id
}

func (c *Conn) dispatch(cmd *Command, id int64, d *pyval.Dict) error {
	data := d
	if cmd.schema == nil {
		if d.Len() > 2 {
			return schema.Errorf("extra keys not allowed")
		}
	} else {
		v, err := cmd.schema(d)
		if err != nil {
			return err
		}
		data = v.(*pyval.Dict)
	}
	if cmd.Admin && !c.User.IsAdmin() {
		return &core.Unauthorized{}
	}
	if cmd.User != nil && !c.checkUser(id, cmd.User) {
		return nil
	}
	msg := &Msg{ID: id, Data: data}
	if !cmd.Async {
		return c.run(cmd, msg)
	}
	sem := c.asyncSemaphore()
	select {
	case sem <- struct{}{}:
	default:
		c.SendError(id, "too_many_requests", "Too many concurrent async commands.")
		return nil
	}
	go func() {
		defer func() { <-sem }()
		if err := c.run(cmd, msg); err != nil {
			c.handleException(d, err)
		}
	}()
	return nil
}

// run calls the handler, turning a panic into an error as Python's
// exception handling would.
func (c *Conn) run(cmd *Command, msg *Msg) (err error) {
	defer func() {
		if r := recover(); r != nil {
			c.Log.Error("Panic in websocket command", "type", cmd.Type, "panic", r)
			err = errors.New("")
		}
	}()
	return cmd.Handler(c, msg)
}

// checkUser is ws_require_user's check_current_user.
func (c *Conn) checkUser(id int64, u *UserCheck) bool {
	fail := func(code, msg string) bool {
		c.SendError(id, code, msg)
		return false
	}
	switch {
	case u.OnlyOwner && !c.User.IsOwner():
		return fail("only_owner", "Only allowed as owner")
	case u.OnlySystemUser && !c.User.SystemGenerated:
		return fail("only_system_user", "Only allowed as system user")
	case u.NoSystemUser && c.User.SystemGenerated:
		return fail("not_system_user", "Not allowed as system user")
	case !u.AllowInactive && !c.User.IsActive():
		return fail("only_active_user", "Only allowed as active user")
	}
	return true
}

// handleException is async_handle_exception.
func (c *Conn) handleException(d *pyval.Dict, err error) {
	red := redact(d).(*pyval.Dict)
	id, _ := d.GetStr("id")
	code := ErrUnknownError
	var text string
	var tr *core.Translation
	var iv *schema.Invalid
	switch {
	case isType[*core.Unauthorized](err):
		code, text = ErrUnauthorized, "Unauthorized"
	case errors.As(err, &iv):
		code, text = ErrInvalidFormat, Humanize(red, iv)
	case errors.Is(err, context.DeadlineExceeded):
		code, text = ErrTimeout, "Timeout"
	default:
		if ok, t := HAError(err); ok {
			code, text, tr = ErrHomeAssistantError, err.Error(), t
		}
	}
	unknown := text == ""
	if unknown {
		text = "Unknown error"
	}
	c.Send(ErrorMessage(id, code, text, tr))
	msg := "Error handling message: " + text + " (" + code + ") " + c.description()
	if unknown {
		var attrs []any
		if typ, ok := d.GetStr("type"); ok {
			attrs = append(attrs, "type", typ)
		}
		if err != nil && err.Error() != "" {
			attrs = append(attrs, "err", err)
		}
		c.Log.Error(msg, attrs...)
		return
	}
	c.Log.Error(msg)
}

func (c *Conn) description() string {
	if n := c.User.Name(); n != nil {
		return *n
	}
	return ""
}

// HAError reports whether err is a HomeAssistantError in HA and returns
// its translation key, if any.
func HAError(err error) (bool, *core.Translation) {
	var sv *core.ServiceValidationError
	var snf *core.ServiceNotFound
	var tr interface{ Translation() *core.Translation }
	switch {
	case errors.As(err, &tr):
		return true, tr.Translation()
	case errors.As(err, &sv):
		if sv.TranslationKey == "" {
			return true, nil
		}
		return true, &core.Translation{Domain: sv.TranslationDomain, Key: sv.TranslationKey, Placeholders: sv.Placeholders, Order: sv.Order}
	case errors.As(err, &snf):
		return true, &core.Translation{Domain: "homeassistant", Key: "service_not_found",
			Placeholders: map[string]string{"domain": snf.Domain, "service": snf.Service},
			Order:        []string{"domain", "service"}}
	case isType[*core.HomeAssistantError](err), isType[*core.Unauthorized](err),
		isType[*core.ConfigEntryError](err),
		isType[*core.ConfigEntryNotReady](err), isType[*core.ConfigEntryAuthFailed](err):
		return true, nil
	}
	return false, nil
}

func isType[T error](err error) bool {
	var t T
	return errors.As(err, &t)
}

// redact is async_redact_data with REDACT_KEYS.
func redact(v any) any {
	switch x := v.(type) {
	case *pyval.List:
		out := pyval.NewList()
		for _, it := range x.Items {
			out.Items = append(out.Items, redact(it))
		}
		return out
	case *pyval.Dict:
		out := pyval.NewDict()
		for i := range x.Len() {
			k, val := x.At(i)
			switch vv := val.(type) {
			case nil:
			case string:
				if vv != "" && isRedactKey(k) {
					val = "**REDACTED**"
				}
			default:
				if isRedactKey(k) {
					val = "**REDACTED**"
				} else {
					val = redact(val)
				}
			}
			_ = out.Set(k, val)
		}
		return out
	}
	return v
}

func isRedactKey(k any) bool {
	s, ok := k.(string)
	return ok && redactKeys[s]
}

// Humanize is probatio's humanize_error: each error with the offending
// value, sorted when there are several.
func Humanize(data any, err *schema.Invalid) string {
	if len(err.Errors) > 1 {
		lines := make([]string, 0, len(err.Errors))
		for _, e := range err.Errors {
			lines = append(lines, Humanize(data, e))
		}
		sort.Strings(lines)
		return strings.Join(lines, "\n")
	}
	if len(err.Errors) == 1 {
		err = err.Errors[0]
	}
	offending := pyval.Repr(nestedGet(data, err.Path))
	if len(offending) > 500 {
		offending = offending[:497] + "..."
	}
	return err.Error() + ". Got " + offending
}

func nestedGet(data any, path []any) any {
	for _, p := range path {
		switch d := data.(type) {
		case *pyval.Dict:
			// A group is probatio's VirtualPathComponent: a str of the
			// group's name (shown as <name>), looked up as such.
			if g, isGroup := p.(schema.Group); isGroup {
				p = string(g)
			}
			v, ok := d.Get(p)
			if !ok {
				return nil
			}
			data = v
		case *pyval.List:
			i, ok := p.(int)
			if i64, is64 := p.(int64); is64 {
				i, ok = int(i64), true
			}
			if !ok || i < -len(d.Items) || i >= len(d.Items) {
				return nil
			}
			if i < 0 {
				i += len(d.Items)
			}
			data = d.Items[i]
		case string:
			i, ok := p.(int)
			if i64, is64 := p.(int64); is64 {
				i, ok = int(i64), true
			}
			rs := []rune(d)
			if !ok || i < -len(rs) || i >= len(rs) {
				return nil
			}
			if i < 0 {
				i += len(rs)
			}
			data = string(rs[i])
		default:
			return nil
		}
	}
	return data
}
