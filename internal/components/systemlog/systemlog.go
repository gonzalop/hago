// Package systemlog is the system_log component: warnings and errors
// logged by hago, de-duplicated, for the logs settings page.
package systemlog

import (
	"context"
	"log/slog"
	"path"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "system_log"

// maxEntries is DEFAULT_MAX_ENTRIES; maxMessages is LogEntry's deque.
const (
	maxEntries  = 50
	maxMessages = 5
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

// Store is DedupStore: entries by (logger, file, line), most recent last.
type Store struct {
	mu      sync.Mutex
	entries map[key]*entry
	order   []*entry // oldest first
}

// NewStore returns an empty store.
func NewStore() *Store { return &Store{entries: map[key]*entry{}} }

func (s *Store) add(name, file string, line int, level, msg string, at time.Time) {
	ts := float64(at.UnixMicro()) / 1e6
	k := key{name, file, line}
	s.mu.Lock()
	defer s.mu.Unlock()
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
	if len(s.order) > maxEntries {
		delete(s.entries, s.order[0].key)
		s.order = s.order[1:]
	}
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

		msgs := pyval.NewList()
		for _, m := range e.messages {
			msgs.Items = append(msgs.Items, m)
		}
		out.Items = append(out.Items, pyval.DictOf(
			"name", e.key.name, "message", msgs, "level", e.level,
			"source", pyval.NewList(e.key.file, int64(e.key.line)), "timestamp", e.lastAt, "exception", "",
			"count", e.count, "first_occurred", e.firstAt,
		))
	}
	return out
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
// record on (LogErrorHandler on the root logger).
type Handler struct {
	next  slog.Handler
	store *Store
	attrs []slog.Attr // from WithAttrs, for the logger name and message
}

// NewHandler wraps next.
func NewHandler(next slog.Handler, store *Store) *Handler { return &Handler{next: next, store: store} }

// Enabled implements slog.Handler.
func (h *Handler) Enabled(ctx context.Context, l slog.Level) bool {
	return l >= slog.LevelWarn || h.next.Enabled(ctx, l)
}

// Handle implements slog.Handler.
func (h *Handler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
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
		msg := r.Message
		if len(extra) > 0 {
			msg += " " + strings.Join(extra, " ")
		}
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
	return &Handler{next: h.next.WithAttrs(as), store: h.store, attrs: append(append([]slog.Attr{}, h.attrs...), as...)}
}

// WithGroup implements slog.Handler.
func (h *Handler) WithGroup(name string) slog.Handler {
	return &Handler{next: h.next.WithGroup(name), store: h.store, attrs: h.attrs}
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

// Setup registers system_log/list and the clear and write services.
//
// shortcut: no raw log stream (system_log/subscribe_raw_logs) and no
// system_log_event yet; Go errors carry no traceback, so exception is
// always empty.
func Setup(h *core.Hass, store *Store, ws *wsapi.API) {
	ws.Register(&wsapi.Command{Type: "system_log/list", Admin: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		c.SendResult(m.ID, store.list())
		return nil
	}})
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
