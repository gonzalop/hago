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
	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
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
	// Level is the level gate of hago's inner log handler, kept at the
	// lowest enabled level across the root and per-logger overrides; nil
	// leaves it alone.
	Level *slog.LevelVar
	// YAML is the validated logger section (ConfigSchema); nil for none.
	YAML *pyval.Dict
	// Issues gets the renamed_loggers issue; nil skips it.
	Issues *registry.IssueRegistry
	// SetFilters installs the filters option on hago's log handler; nil
	// ignores it.
	SetFilters func(map[string][]*pyre.Regexp)
}

// Logger is the component.
type Logger struct {
	level *slog.LevelVar

	mu        sync.Mutex
	root      int64
	overrides map[string]int64 // logger name: level, as set_level sets them
}

// Setup applies the logger: YAML and registers logger/log_info and the
// set_default_level and set_level services.
//
// shortcut: per-integration levels from the frontend
// (logger/integration_log_level, .storage/core.logger) are not supported.
func Setup(h *core.Hass, cfg *coreconfig.Config, o Options) *Logger {
	l := &Logger{level: o.Level, root: levelInfo, overrides: map[string]int64{}}
	conf := o.YAML
	if conf == nil {
		conf = pyval.NewDict()
	}
	checkRenamedLoggers(conf, o.Issues)
	if lv, ok := conf.GetStr("default"); ok {
		l.setDefault(lv.(int64))
		_ = h.Bus.Fire(core.EventLoggingChanged, nil, core.OriginLocal, nil)
	}
	if o.SetFilters != nil {
		o.SetFilters(filters(conf))
	}
	// LoggerSettings.async_get_levels without stored settings: each YAML
	// level against the CRITICAL default.
	logs := section(conf, "logs")
	for i := range logs.Len() {
		k, v := logs.At(i)
		l.overrides[k.(string)] = chattiest(levelCritical, v.(int64))
	}
	l.syncLevel()
	_ = h.Bus.Fire(core.EventLoggingChanged, nil, core.OriginLocal, nil)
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
		l.syncLevel()
	})
	return l
}

func pyLevelToSlog(level int64) slog.Level {
	// logging's 10 (DEBUG) to 50 (CRITICAL) are slog's -4 to 12.
	return slog.Level((level - levelInfo) * 4 / 10)
}

func (l *Logger) syncLevel() {
	if l.level != nil {
		l.level.Set(l.Min())
	}
}

func (l *Logger) setDefault(level int64) {
	l.mu.Lock()
	l.root = level
	l.mu.Unlock()
	l.syncLevel()
}

// Effective returns the minimum slog.Level enabled for the named logger
// (implements systemlog.LevelPolicy).
func (l *Logger) Effective(name string) slog.Level {
	return pyLevelToSlog(l.effective(name))
}

// Min returns the lowest slog.Level enabled across the root and all overrides
// (implements systemlog.LevelPolicy).
func (l *Logger) Min() slog.Level {
	l.mu.Lock()
	minLv := l.root
	for _, lv := range l.overrides {
		if lv != 0 && lv < minLv {
			minLv = lv
		}
	}
	l.mu.Unlock()
	return pyLevelToSlog(minLv)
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
