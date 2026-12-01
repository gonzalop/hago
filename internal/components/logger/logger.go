// Package logger is the logger component: log levels set by its services,
// reported by its websocket commands.
package logger

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyre"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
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

type storedSetting struct {
	Level       string
	Persistence string
	Type        string
}

// Logger is the component.
type Logger struct {
	h     *core.Hass
	level *slog.LevelVar
	store *storage.Store

	mu        sync.Mutex
	root      int64
	overrides map[string]int64         // logger name: level, as set_level sets them
	stored    map[string]storedSetting // domain/module -> stored setting
}

var (
	wsLevelValidator       = schema.In("CRITICAL", "FATAL", "ERROR", "WARNING", "WARN", "INFO", "DEBUG", "NOTSET")
	wsPersistenceValidator = schema.In("none", "once", "permanent")
)

func integrationLoggers(domain string) ([]string, bool) {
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

func (l *Logger) loadStored() {
	if l.store == nil {
		return
	}
	v, err := l.store.Load()
	if err != nil || v == nil {
		return
	}
	d, _ := v.(*pyval.Dict)
	if d == nil {
		return
	}
	logsVal, _ := d.GetStr("logs")
	logs, _ := logsVal.(*pyval.Dict)
	if logs == nil {
		return
	}
	changed := false
	for i := range logs.Len() {
		k, sv := logs.At(i)
		ks, _ := k.(string)
		sd, _ := sv.(*pyval.Dict)
		if ks == "" || sd == nil {
			continue
		}
		lv, _ := sd.GetStr("level")
		ps, _ := sd.GetStr("persistence")
		tp, _ := sd.GetStr("type")
		lvs, _ := lv.(string)
		pss, _ := ps.(string)
		tps, _ := tp.(string)
		if _, ok := severity[lvs]; !ok {
			continue
		}
		if pss == "once" {
			pss = "none"
			changed = true
		}
		if tps != "integration" && tps != "module" {
			tps = "module"
		}
		l.stored[ks] = storedSetting{Level: lvs, Persistence: pss, Type: tps}
	}
	if changed {
		_ = l.saveStoredLocked()
	}
}

func (l *Logger) saveStoredLocked() error {
	if l.store == nil {
		return nil
	}
	logs := pyval.NewDict()
	for k, s := range l.stored {
		if s.Persistence != "once" && s.Persistence != "permanent" {
			continue
		}
		_ = logs.Set(k, pyval.DictOf("level", s.Level, "persistence", s.Persistence, "type", s.Type))
	}
	return l.store.Save(pyval.DictOf("logs", logs))
}

func (l *Logger) updateSetting(target string, loggers []string, setting storedSetting) error {
	l.mu.Lock()
	if setting.Level == "NOTSET" {
		delete(l.stored, target)
	} else {
		l.stored[target] = setting
	}
	err := l.saveStoredLocked()
	lv := severity[setting.Level]
	for _, lg := range loggers {
		l.overrides[lg] = lv
	}
	l.mu.Unlock()
	if err != nil {
		return err
	}
	l.syncLevel()
	_ = l.h.Bus.Fire(core.EventLoggingChanged, nil, core.OriginLocal, nil)
	return nil
}

// Setup applies the logger: YAML and stored core.logger settings, and registers
// logger/log_info, logger/integration_log_level, logger/log_level, and the
// set_default_level and set_level services.
func Setup(h *core.Hass, cfg *coreconfig.Config, o Options) *Logger {
	l := &Logger{
		h:         h,
		level:     o.Level,
		store:     storage.New(h, 1, 1, "core.logger", storage.Options{}),
		root:      levelInfo,
		overrides: map[string]int64{},
		stored:    map[string]storedSetting{},
	}
	l.loadStored()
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
	// Combine stored settings and YAML logs (LoggerSettings.async_get_levels).
	for target, s := range l.stored {
		lv := severity[s.Level]
		if s.Type == "integration" {
			if lgs, ok := integrationLoggers(target); ok {
				for _, lg := range lgs {
					l.overrides[lg] = lv
				}
				continue
			}
			l.overrides["homeassistant.components."+target] = lv
		} else {
			l.overrides[target] = lv
		}
	}
	logs := section(conf, "logs")
	for i := range logs.Len() {
		k, v := logs.At(i)
		ks := k.(string)
		cur, exists := l.overrides[ks]
		if !exists {
			cur = levelCritical
		}
		l.overrides[ks] = chattiest(cur, v.(int64))
	}
	l.syncLevel()
	if len(l.overrides) > 0 {
		_ = h.Bus.Fire(core.EventLoggingChanged, nil, core.OriginLocal, nil)
	}
	o.WS.Register(&wsapi.Command{Type: "logger/log_info", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		seen := map[string]bool{}
		out := pyval.NewList()
		for _, d := range cfg.Components().All() {
			seen[d] = true
			out.Items = append(out.Items, pyval.DictOf("domain", d, "level", l.effective("homeassistant.components."+d)))
		}
		l.mu.Lock()
		for dom, s := range l.stored {
			if s.Type == "integration" && !seen[dom] {
				seen[dom] = true
				out.Items = append(out.Items, pyval.DictOf("domain", dom, "level", l.effectiveLocked("homeassistant.components."+dom)))
			}
		}
		l.mu.Unlock()
		c.SendResult(m.ID, out)
		return nil
	}})
	o.WS.Register(&wsapi.Command{
		Type:  "logger/integration_log_level",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("integration"), schema.Str),
			schema.F(schema.Required("level"), wsLevelValidator),
			schema.F(schema.Required("persistence"), wsPersistenceValidator),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			dom := m.Str("integration")
			lgs, ok := integrationLoggers(dom)
			if !ok && !cfg.Components().Has(dom) {
				c.SendError(m.ID, wsapi.ErrNotFound, "Integration not found")
				return nil
			}
			if !ok {
				lgs = []string{"homeassistant.components." + dom}
			}
			if err := l.updateSetting(dom, lgs, storedSetting{
				Level:       m.Str("level"),
				Persistence: m.Str("persistence"),
				Type:        "integration",
			}); err != nil {
				return err
			}
			c.SendResult(m.ID, nil)
			return nil
		},
	})
	o.WS.Register(&wsapi.Command{
		Type:  "logger/log_level",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("module"), schema.Str),
			schema.F(schema.Required("level"), wsLevelValidator),
			schema.F(schema.Required("persistence"), wsPersistenceValidator),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			mod := m.Str("module")
			if err := l.updateSetting(mod, []string{mod}, storedSetting{
				Level:       m.Str("level"),
				Persistence: m.Str("persistence"),
				Type:        "module",
			}); err != nil {
				return err
			}
			c.SendResult(m.ID, nil)
			return nil
		},
	})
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
	return l.effectiveLocked(name)
}

func (l *Logger) effectiveLocked(name string) int64 {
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
