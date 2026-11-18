// Package logger is the logger component: log levels set by its services,
// reported by its websocket commands.
package logger

import (
	"log/slog"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "logger"

// levelInfo is logging.INFO, the root logger's level at start.
const levelInfo = 20

// severity is LOGSEVERITY.
var severity = map[string]int64{"CRITICAL": 50, "FATAL": 50, "ERROR": 40, "WARNING": 30, "WARN": 30,
	"INFO": 20, "DEBUG": 10, "NOTSET": 0}

// validLevel is VALID_LOG_LEVEL: a severity name to its level.
var validLevel = schema.All(schema.Upper,
	schema.In("CRITICAL", "FATAL", "ERROR", "WARNING", "WARN", "INFO", "DEBUG", "NOTSET"),
	func(v any) (any, error) { return severity[v.(string)], nil })

// Options configure Setup.
type Options struct {
	Auth *auth.Manager
	WS   *wsapi.API
	// Level is the level of hago's log output, which set_default_level
	// changes; nil leaves it alone.
	Level *slog.LevelVar
}

// Logger is the component.
type Logger struct {
	level *slog.LevelVar

	mu        sync.Mutex
	root      int64
	overrides map[string]int64 // logger name: level, as set_level sets them
}

// Setup registers logger/log_info and the set_default_level and set_level
// services.
//
// shortcut: hago's log records carry no logger names, so set_level only
// changes what logger/log_info reports, and only set_default_level changes
// hago's log output. Per-integration levels from the frontend
// (logger/integration_log_level) and the logger: YAML are not supported.
func Setup(h *core.Hass, cfg *coreconfig.Config, o Options) *Logger {
	l := &Logger{level: o.Level, root: levelInfo, overrides: map[string]int64{}}
	o.WS.Register(&wsapi.Command{Type: "logger/log_info", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		out := pyval.NewList()
		for _, d := range cfg.Components().All() {
			out.Items = append(out.Items, pyval.DictOf("domain", d, "level", l.effective("homeassistant.components."+d)))
		}
		c.SendResult(m.ID, out)
		return nil
	}})
	register := func(name string, sch schema.Validator, fn func(*pyval.Dict)) {
		o.Auth.RegisterAdminService(Domain, name, func(d *pyval.Dict) (*pyval.Dict, error) {
			v, err := sch(d)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		}, func(call *core.ServiceCall) error {
			fn(call.Data)
			return h.Bus.Fire(core.EventLoggingChanged, nil, core.OriginLocal, nil)
		})
	}
	register("set_default_level", schema.NewDict(schema.PreventExtra, schema.F(schema.Required("level"), validLevel)).Validate,
		func(d *pyval.Dict) {
			lv, _ := d.GetStr("level")
			l.setDefault(lv.(int64))
		})
	register("set_level", schema.StrKeyed(validLevel), func(d *pyval.Dict) {
		for i := range d.Len() {
			k, v := d.At(i)
			if k == "" { // getLogger("") is the root logger
				l.setDefault(v.(int64))
				continue
			}
			l.mu.Lock()
			l.overrides[k.(string)] = v.(int64)
			l.mu.Unlock()
		}
	})
	return l
}

func (l *Logger) setDefault(level int64) {
	l.mu.Lock()
	l.root = level
	l.mu.Unlock()
	if l.level != nil {
		// logging's 10 (DEBUG) to 50 (CRITICAL) are slog's -4 to 12.
		l.level.Set(slog.Level((level - levelInfo) * 4 / 10))
	}
}

// effective is Logger.getEffectiveLevel of the named logger: the level
// of the nearest one, up to the root, that has a level set.
func (l *Logger) effective(name string) int64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	for {
		if lv := l.overrides[name]; lv != 0 {
			return lv
		}
		i := strings.LastIndexByte(name, '.')
		if i < 0 {
			return l.root
		}
		name = name[:i]
	}
}
