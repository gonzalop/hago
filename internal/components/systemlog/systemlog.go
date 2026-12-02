// Package systemlog is the system_log component: warnings and errors
// logged by hago, de-duplicated, for the logs settings page.
package systemlog

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "system_log"

// defaultMaxEntries is DEFAULT_MAX_ENTRIES; maxMessages is LogEntry's
// deque.
const (
	defaultMaxEntries = 50
	maxMessages       = 5
)

// eventSystemLog is EVENT_SYSTEM_LOG.
const eventSystemLog = "system_log_event"

// ConfigSchema is CONFIG_SCHEMA: the validated system_log section, with
// its defaults when absent.
func ConfigSchema(c any) (any, error) {
	sec, ok := c.(*pyval.Dict).GetStr(Domain)
	if !ok {
		sec = pyval.NewDict()
	}
	out, err := sectionSchema.Validate(sec)
	if err != nil {
		return nil, schema.Prepend(err, Domain)
	}
	return out, nil
}

var sectionSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Default("max_entries", int64(defaultMaxEntries)), schema.PositiveInt),
	schema.F(schema.Default("fire_event", false), schema.Boolean),
)

type key struct {
	name, file string
	line       int
}

// entry is LogEntry.
type entry struct {
	key      key
	level    string
	messages []string
	firstAt  float64
	lastAt   float64
	count    int64
}

// LevelPolicy resolves per-logger minimum slog levels (from the logger component).
type LevelPolicy interface {
	// Effective returns the minimum slog.Level enabled for the named logger.
	Effective(name string) slog.Level
	// Min returns the lowest slog.Level enabled across the root and all overrides.
	Min() slog.Level
}

const (
	rawBacklogLines    = 1000
	wsConnectionLogger = "homeassistant.components.websocket_api.http.connection"
)

type rawLine struct {
	logger string
	line   string
}

type rawSub struct {
	loggers []string
	send    func([]string)
}

// Store is DedupStore: entries by (logger, file, line), most recent last.
type Store struct {
	mu      sync.Mutex
	entries map[key]*entry
	order   []*entry // oldest first
	max     int
	// fire, when set, gets each new record as system_log_event data.
	fire func(*pyval.Dict)
	// filters are the logger: filters, by logger name.
	filters atomic.Pointer[map[string][]*pyre.Regexp]
	// levels is the optional per-logger level policy.
	levels atomic.Pointer[LevelPolicy]
	// rawMu guards the raw log ring buffer and raw stream subscribers.
	rawMu     sync.Mutex
	rawBuf    []rawLine
	rawSubs   map[uint64]rawSub
	rawNextID uint64
}

// SetLevelPolicy installs a per-logger level policy on the store's handlers.
func (s *Store) SetLevelPolicy(p LevelPolicy) {
	if p == nil {
		s.levels.Store(nil)
		return
	}
	s.levels.Store(&p)
}

// SetFilters sets the logger filters (the logger: filters option): a
// record of a logger with a pattern that matches its message is dropped,
// as a filter on that logging.Logger does (not on its children).
func (s *Store) SetFilters(f map[string][]*pyre.Regexp) { s.filters.Store(&f) }

func (s *Store) filtered(name, msg string) bool {
	f := s.filters.Load()
	if f == nil {
		return false
	}
	for _, p := range (*f)[name] {
		if m, err := p.Search(msg); err == nil && m != nil {
			return true
		}
	}
	return false
}

// NewStore returns an empty store of DEFAULT_MAX_ENTRIES.
func NewStore() *Store { return &Store{entries: map[key]*entry{}, max: defaultMaxEntries} }

// configure sets max_entries and fire_event, dropping the oldest entries
// past the new limit.
func (s *Store) configure(maxEntries int, fire func(*pyval.Dict)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.max, s.fire = maxEntries, fire
	s.trim()
}

func (s *Store) trim() {
	for len(s.order) > s.max {
		delete(s.entries, s.order[0].key)
		s.order = s.order[1:]
	}
}

func (s *Store) add(name, file string, line int, level, msg string, at time.Time) {
	ts := float64(at.UnixMicro()) / 1e6
	k := key{name, file, line}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fire != nil {
		fire := s.fire
		data := (&entry{key: k, level: level, messages: []string{msg}, firstAt: ts, lastAt: ts, count: 1}).dict()
		// Not under the lock, and not from the logging call: a listener
		// may log.
		go fire(data)
	}
	if e, ok := s.entries[k]; ok {
		e.count++
		e.lastAt = ts
		seen := false
		for _, m := range e.messages {
			seen = seen || m == msg
		}
		if !seen {
			e.messages = append(e.messages, msg)
			if len(e.messages) > maxMessages {
				e.messages = e.messages[1:]
			}
		}
		for i, x := range s.order { // move_to_end
			if x == e {
				s.order = append(append(s.order[:i:i], s.order[i+1:]...), e)
				break
			}
		}
		return
	}
	e := &entry{key: k, level: level, messages: []string{msg}, firstAt: ts, lastAt: ts, count: 1}
	s.entries[k] = e
	s.order = append(s.order, e)
	s.trim()
}

func (s *Store) clear() {
	s.mu.Lock()
	s.entries, s.order = map[key]*entry{}, nil
	s.mu.Unlock()
}

// list is DedupStore.to_list: newest first.
func (s *Store) list() *pyval.List {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := pyval.NewList()
	for _, e := range slices.Backward(s.order) {
		out.Items = append(out.Items, e.dict())
	}
	return out
}

// dict is LogEntry.to_dict.
func (e *entry) dict() *pyval.Dict {
	msgs := pyval.NewList()
	for _, m := range e.messages {
		msgs.Items = append(msgs.Items, m)
	}
	return pyval.DictOf(
		"name", e.key.name, "message", msgs, "level", e.level,
		"source", pyval.NewList(e.key.file, int64(e.key.line)), "timestamp", e.lastAt, "exception", "",
		"count", e.count, "first_occurred", e.firstAt,
	)
}

// levelName is logging's level name of a slog level.
func levelName(l slog.Level) string {
	switch {
	case l >= slog.LevelError+4:
		return "CRITICAL"
	case l >= slog.LevelError:
		return "ERROR"
	case l >= slog.LevelWarn:
		return "WARNING"
	case l >= slog.LevelInfo:
		return "INFO"
	}
	return "DEBUG"
}

// Handler records warnings and errors in a Store, then passes every
// record the logger filters and per-logger levels keep on (LogErrorHandler
// on the root logger).
type Handler struct {
	next       slog.Handler
	store      *Store
	attrs      []slog.Attr // from WithAttrs, for the logger name and message
	loggerName string      // cached logger/component name from WithAttrs, "" if unset
}

// NewHandler wraps next.
func NewHandler(next slog.Handler, store *Store) *Handler { return &Handler{next: next, store: store} }

// Enabled implements slog.Handler.
func (h *Handler) Enabled(ctx context.Context, l slog.Level) bool {
	if p := h.store.levels.Load(); p != nil {
		if h.loggerName != "" {
			if l < (*p).Effective(h.loggerName) {
				return false
			}
		} else if l < (*p).Min() {
			return false
		}
	}
	return l >= slog.LevelWarn || h.next.Enabled(ctx, l)
}

// Handle implements slog.Handler.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	name := "hago"
	var extra []string
	add := func(a slog.Attr) bool {
		switch a.Key {
		case "component":
			name = "homeassistant.components." + a.Value.String()
		case "logger":
			name = a.Value.String()
		case "connid":
		default:
			extra = append(extra, a.Key+"="+a.Value.String())
		}
		return true
	}
	for _, a := range h.attrs {
		add(a)
	}
	r.Attrs(add)
	p := h.store.levels.Load()
	if p != nil && r.Level < (*p).Effective(name) {
		return nil
	}
	msg := r.Message
	if len(extra) > 0 {
		msg += " " + strings.Join(extra, " ")
	}
	if h.store.filtered(name, msg) {
		return nil
	}
	h.store.appendRaw(name, levelName(r.Level), msg, r.Time)
	if r.Level >= slog.LevelWarn {
		file, line := source(r.PC)
		h.store.add(name, file, line, levelName(r.Level), msg, r.Time)
	}
	if !h.next.Enabled(ctx, r.Level) {
		return nil
	}
	return h.next.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.
func (h *Handler) WithAttrs(as []slog.Attr) slog.Handler {
	name := h.loggerName
	for _, a := range as {
		switch a.Key {
		case "component":
			name = "homeassistant.components." + a.Value.String()
		case "logger":
			name = a.Value.String()
		}
	}
	return &Handler{
		next:       h.next.WithAttrs(as),
		store:      h.store,
		attrs:      append(append([]slog.Attr{}, h.attrs...), as...),
		loggerName: name,
	}
}

// WithGroup implements slog.Handler.
func (h *Handler) WithGroup(name string) slog.Handler {
	return &Handler{next: h.next.WithGroup(name), store: h.store, attrs: h.attrs, loggerName: h.loggerName}
}

// source is the logging call site, relative to the module.
func source(pc uintptr) (string, int) {
	if pc == 0 {
		return "", 0
	}
	f, _ := runtime.CallersFrames([]uintptr{pc}).Next()
	file := f.File
	if i := strings.Index(file, "/internal/"); i >= 0 {
		file = file[i+1:]
	} else {
		file = path.Base(file)
	}
	return file, f.Line
}

func matchesLoggers(name string, loggers []string) bool {
	if len(loggers) == 0 {
		return true
	}
	for _, lg := range loggers {
		if name == lg || strings.HasPrefix(name, lg+".") {
			return true
		}
	}
	return false
}

func (s *Store) appendRaw(name, level, msg string, at time.Time) {
	if name == wsConnectionLogger || strings.HasPrefix(name, wsConnectionLogger+".") {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	line := fmt.Sprintf("%s %s [%s] %s", at.Format("2006-01-02 15:04:05.000"), level, name, msg)
	s.rawMu.Lock()
	s.rawBuf = append(s.rawBuf, rawLine{logger: name, line: line})
	if len(s.rawBuf) > rawBacklogLines {
		s.rawBuf = s.rawBuf[len(s.rawBuf)-rawBacklogLines:]
	}
	var toNotify []func([]string)
	for _, sub := range s.rawSubs {
		if matchesLoggers(name, sub.loggers) {
			toNotify = append(toNotify, sub.send)
		}
	}
	s.rawMu.Unlock()
	for _, fn := range toNotify {
		fn([]string{line})
	}
}

func (s *Store) subscribeRaw(loggers []string, send func([]string)) ([]string, func()) {
	s.rawMu.Lock()
	if s.rawSubs == nil {
		s.rawSubs = map[uint64]rawSub{}
	}
	s.rawNextID++
	id := s.rawNextID
	s.rawSubs[id] = rawSub{loggers: loggers, send: send}
	backlog := make([]string, 0, len(s.rawBuf))
	for _, rl := range s.rawBuf {
		if matchesLoggers(rl.logger, loggers) {
			backlog = append(backlog, rl.line)
		}
	}
	s.rawMu.Unlock()
	return backlog, func() {
		s.rawMu.Lock()
		delete(s.rawSubs, id)
		s.rawMu.Unlock()
	}
}

func integrationRawLoggers(domain string) ([]string, bool) {
	raw, ok := metadata.File(domain, "manifest.json")
	if !ok {
		return nil, false
	}
	loggers := []string{"homeassistant.components." + domain}
	var m struct {
		Loggers []string `json:"loggers"`
	}
	if json.Unmarshal(raw, &m) == nil {
		for _, lg := range m.Loggers {
			if lg != "" && !slices.Contains(loggers, lg) {
				loggers = append(loggers, lg)
			}
		}
	}
	return loggers, true
}

// Setup applies the validated section (ConfigSchema; nil for the
// defaults) and registers system_log/list, system_log/subscribe_raw, and
// the clear and write services.
//
// shortcut: Go errors carry no traceback, so exception is always empty.
// The store keeps what was logged before Setup (HA's handler starts at setup).
func Setup(h *core.Hass, store *Store, ws *wsapi.API, conf *pyval.Dict) {
	if conf == nil {
		v, _ := ConfigSchema(pyval.NewDict())
		conf = v.(*pyval.Dict)
	}
	maxEntries, _ := conf.GetStr("max_entries")
	var fire func(*pyval.Dict)
	if f, _ := conf.GetStr("fire_event"); f == true {
		fire = func(d *pyval.Dict) { _ = h.Bus.Fire(eventSystemLog, d, core.OriginLocal, nil) }
	}
	store.configure(int(maxEntries.(int64)), fire)
	ws.Register(&wsapi.Command{Type: "system_log/list", Admin: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		c.SendResult(m.ID, store.list())
		return nil
	}})
	ws.Register(&wsapi.Command{
		Type:  "system_log/subscribe_raw",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Optional("integration"), schema.Str),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			var loggers []string
			if dom := m.Str("integration"); dom != "" {
				lgs, ok := integrationRawLoggers(dom)
				if !ok {
					c.SendError(m.ID, wsapi.ErrNotFound, "Integration not found")
					return nil
				}
				loggers = lgs
			}
			var mu sync.Mutex
			collecting := true
			var pending []string
			sendLines := func(lines []string) {
				if len(lines) == 0 {
					return
				}
				items := make([]any, len(lines))
				for i, l := range lines {
					items[i] = l
				}
				c.SendEvent(m.ID, pyval.NewList(items...))
			}
			backlog, unsub := store.subscribeRaw(loggers, func(lines []string) {
				mu.Lock()
				if collecting {
					pending = append(pending, lines...)
					mu.Unlock()
					return
				}
				mu.Unlock()
				sendLines(lines)
			})
			c.Subscribe(m.ID, unsub)
			c.SendResult(m.ID, nil)
			mu.Lock()
			initial := append(backlog, pending...)
			pending = nil
			if len(initial) > 0 {
				sendLines(initial)
			}
			collecting = false
			mu.Unlock()
			return nil
		},
	})
	clearSchema := schema.NewDict(schema.PreventExtra)
	h.Services.Register(Domain, "clear", &core.Service{
		Schema: func(d *pyval.Dict) (*pyval.Dict, error) {
			v, err := clearSchema.Validate(d)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		Handler: func(context.Context, *core.ServiceCall) (*pyval.Dict, error) { store.clear(); return nil, nil },
	})
	writeSchema := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("message"), schema.String),
		schema.F(schema.Default("level", "error"), schema.In("debug", "info", "warning", "error", "critical")),
		schema.F(schema.Optional("logger"), schema.String),
	)
	levels := map[string]slog.Level{"debug": slog.LevelDebug, "info": slog.LevelInfo, "warning": slog.LevelWarn,
		"error": slog.LevelError, "critical": slog.LevelError + 4}
	h.Services.Register(Domain, "write", &core.Service{
		Schema: func(d *pyval.Dict) (*pyval.Dict, error) {
			v, err := writeSchema.Validate(d)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			msg, _ := call.Data.GetStr("message")
			lv, _ := call.Data.GetStr("level")
			name := Domain + ".external"
			if n, ok := call.Data.GetStr("logger"); ok {
				name = n.(string)
			}
			h.Log.Log(ctx, levels[lv.(string)], msg.(string), "logger", name)
			return nil, nil
		},
	})
}
