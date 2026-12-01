package bootstrap

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

func matchAll(v any) (any, error) { return v, nil }

func varsMap(v any) map[string]any {
	d, ok := v.(*pyval.Dict)
	if !ok || d == nil {
		return nil
	}
	out := make(map[string]any, d.Len())
	for i := range d.Len() {
		k, val := d.At(i)
		if ks, ok := k.(string); ok {
			out[ks] = val
		}
	}
	return out
}

func sendAutomationError(c *wsapi.Conn, id int64, err error) {
	if _, ok := errors.AsType[*schema.Invalid](err); ok {
		c.SendError(id, "invalid_format", err.Error())
		return
	}
	if te, ok := errors.AsType[*core.TranslatedError](err); ok {
		c.SendErrorTr(id, "home_assistant_error", err.Error(), &te.Tr)
		return
	}
	c.SendError(id, "home_assistant_error", err.Error())
}

// registerAutomationWS registers the 5 automation/script editor WebSocket
// commands from HA Core's websocket_api/commands.py: subscribe_trigger,
// test_condition, subscribe_condition, execute_script, and validate_config.
func registerAutomationWS(ws *wsapi.API, eng *script.Engine, log *slog.Logger) {
	if ws == nil || eng == nil {
		return
	}
	if log == nil {
		log = slog.Default()
	}

	// subscribe_trigger
	ws.Register(&wsapi.Command{
		Type:  "subscribe_trigger",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("trigger"), eng.CV.Trigger),
			schema.F(schema.Optional("variables"), schema.Mapping),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			trigList, _ := m.Get("trigger").(*pyval.List)
			validated, err := eng.Trig.ValidateList(trigList)
			if err != nil {
				sendAutomationError(c, m.ID, err)
				return nil
			}
			forward := func(vars *pyval.Dict, hctx *core.Context) {
				var ctxVal any
				if hctx != nil {
					ctxVal = hctx.AsDict()
				}
				c.SendEvent(m.ID, pyval.DictOf("variables", vars, "context", ctxVal))
			}
			unsub, err := eng.Trig.Initialize(validated, forward, "websocket_api", "websocket_api",
				func(lvl slog.Level, msg string) { log.Log(context.Background(), lvl, msg) },
				varsMap(m.Get("variables")))
			if err != nil {
				sendAutomationError(c, m.ID, err)
				return nil
			}
			if unsub == nil {
				unsub = func() {}
			}
			c.Subscribe(m.ID, unsub)
			c.SendResult(m.ID, nil)
			return nil
		},
	})

	// test_condition
	ws.Register(&wsapi.Command{
		Type:  "test_condition",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("condition"), eng.CV.Condition),
			schema.F(schema.Optional("variables"), schema.Mapping),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			condDict, _ := m.Get("condition").(*pyval.Dict)
			validated, err := eng.Cond.Validate(condDict)
			if err != nil {
				sendAutomationError(c, m.ID, err)
				return nil
			}
			checker, err := eng.Cond.FromConfig(validated)
			if err != nil {
				sendAutomationError(c, m.ID, err)
				return nil
			}
			res, err := checker.Check(context.Background(), varsMap(m.Get("variables")))
			if err != nil {
				sendAutomationError(c, m.ID, err)
				return nil
			}
			c.SendResult(m.ID, pyval.DictOf("result", res.PyValue()))
			return nil
		},
	})

	// subscribe_condition
	ws.Register(&wsapi.Command{
		Type:  "subscribe_condition",
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("condition"), eng.CV.Condition),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			condDict, _ := m.Get("condition").(*pyval.Dict)
			validated, err := eng.Cond.Validate(condDict)
			if err != nil {
				sendAutomationError(c, m.ID, err)
				return nil
			}
			checker, err := eng.Cond.FromConfig(validated)
			if err != nil {
				sendAutomationError(c, m.ID, err)
				return nil
			}

			var mu sync.Mutex
			var last *pyval.Dict
			closed := false
			evaluate := func() {
				mu.Lock()
				defer mu.Unlock()
				if closed {
					return
				}
				var next *pyval.Dict
				res, checkErr := checker.Check(context.Background(), nil)
				if checkErr != nil {
					next = pyval.DictOf("error", checkErr.Error())
				} else {
					next = pyval.DictOf("result", res.PyValue())
				}
				if last != nil && pyval.Equal(last, next) {
					return
				}
				last = next
				c.SendEvent(m.ID, next)
			}

			var unsubState, unsubTick func()
			c.Subscribe(m.ID, func() {
				mu.Lock()
				closed = true
				us, ut := unsubState, unsubTick
				unsubState, unsubTick = nil, nil
				mu.Unlock()
				if us != nil {
					us()
				}
				if ut != nil {
					ut()
				}
			})
			mu.Lock()
			if closed {
				mu.Unlock()
				return nil
			}
			unsubState, _ = eng.Hass.Bus.Listen(core.EventStateChanged, func(*core.Event) {
				evaluate()
			}, nil)
			unsubTick = eng.Hass.TrackTimeInterval(time.Second, func(time.Time) {
				evaluate()
			})
			c.SendResult(m.ID, nil)
			mu.Unlock()
			evaluate()
			return nil
		},
	})

	// execute_script
	ws.Register(&wsapi.Command{
		Type:  "execute_script",
		Admin: true,
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Required("sequence"), eng.CV.Script),
			schema.F(schema.Optional("variables"), schema.Mapping),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			seqList, _ := m.Get("sequence").(*pyval.List)
			validated, err := eng.ValidateActions(seqList)
			if err != nil {
				sendAutomationError(c, m.ID, err)
				return nil
			}
			hctx := c.Context()
			sc := eng.New(validated, "websocket_api script", "websocket_api", script.Options{})
			defer sc.Stop(context.Background())

			varsDict, _ := m.Get("variables").(*pyval.Dict)
			res, err := sc.Run(context.Background(), varsDict, hctx, nil)
			if err != nil {
				return err
			}
			var resp any
			if res != nil {
				resp = res.ServiceResponse
			}
			c.SendResult(m.ID, pyval.DictOf("context", hctx.AsDict(), "response", resp))
			return nil
		},
	})

	// validate_config
	ws.Register(&wsapi.Command{
		Type:  "validate_config",
		Async: true,
		Fields: []schema.Field{
			schema.F(schema.Optional("triggers"), matchAll),
			schema.F(schema.Optional("conditions"), matchAll),
			schema.F(schema.Optional("actions"), matchAll),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			out := pyval.NewDict()
			check := func(key string, staticVal schema.Validator, dynVal func(*pyval.List) (*pyval.List, error)) {
				if !m.Has(key) {
					return
				}
				v, err := staticVal(m.Get(key))
				if err == nil {
					if l, ok := v.(*pyval.List); ok {
						_, err = dynVal(l)
					}
				}
				if err != nil {
					_ = out.Set(key, pyval.DictOf("valid", false, "error", err.Error()))
				} else {
					_ = out.Set(key, pyval.DictOf("valid", true, "error", nil))
				}
			}
			check("triggers", eng.CV.Trigger, eng.Trig.ValidateList)
			check("conditions", eng.CV.Conditions, eng.Cond.ValidateList)
			check("actions", eng.CV.Script, eng.ValidateActions)
			c.SendResult(m.ID, out)
			return nil
		},
	})
}
