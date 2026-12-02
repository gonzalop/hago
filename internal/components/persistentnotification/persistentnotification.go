// Package persistentnotification is the persistent_notification
// component: in-memory notifications, their services and websocket
// subscription.
package persistentnotification

import (
	"context"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "persistent_notification"

// Update types.
const (
	Current = "current"
	Added   = "added"
	Removed = "removed"
	Updated = "updated"
)

// Notifications holds the notifications of an instance.
type Notifications struct {
	hass *core.Hass

	mu    sync.Mutex
	order []string
	items map[string]*pyval.Dict
	subs  []*func(string, *pyval.Dict)

	// setupErrors are the components async_notify_setup_error listed,
	// in order, with their links.
	setupErrors [][2]string
}

// New returns an empty set of notifications; Setup adds the services and
// commands.
func New(h *core.Hass) *Notifications {
	return &Notifications{hass: h, items: map[string]*pyval.Dict{}}
}

// Create adds or replaces a notification (async_create); an empty id gets
// a random one.
func (n *Notifications) Create(message string, title *string, id string) {
	n.mu.Lock()
	typ, id, item := n.createLocked(message, title, id)
	n.mu.Unlock()
	n.send(typ, pyval.DictOf(id, item))
}

func (n *Notifications) createLocked(message string, title *string, id string) (string, string, *pyval.Dict) {
	if id == "" {
		id = auth.NewID()
	}
	var t any
	if title != nil {
		t = *title
	}
	item := pyval.DictOf("message", message, "notification_id", id, "title", t, "created_at", n.hass.Now().UTC())
	typ := Added
	if _, ok := n.items[id]; ok {
		typ = Updated
	} else {
		n.order = append(n.order, id)
	}
	n.items[id] = item
	return typ, id, item
}

// Notify is Create with the httpapi.Notifier signature.
func (n *Notifications) Notify(message, title, id string) { n.Create(message, &title, id) }

// NotifySetupError is setup.async_notify_setup_error: the "Invalid
// config" notification listing every component or platform that could
// not be set up, with its documentation link when known.
func (n *Notifications) NotifySetupError(component, link string) {
	n.mu.Lock()
	i := slices.IndexFunc(n.setupErrors, func(e [2]string) bool { return e[0] == component })
	switch {
	case i < 0:
		n.setupErrors = append(n.setupErrors, [2]string{component, link})
	case n.setupErrors[i][1] == "":
		n.setupErrors[i][1] = link
	}
	var b strings.Builder
	b.WriteString("The following integrations and platforms could not be set up:\n\n")
	for _, e := range n.setupErrors {
		part := e[0]
		if e[1] != "" {
			part = "[" + e[0] + "](" + e[1] + ")"
		}
		b.WriteString(" - " + part + " ([Show logs](/config/logs?filter=" + e[0] + "))\n")
	}
	b.WriteString("\nPlease check your config and [logs](/config/logs).")
	title := "Invalid config"
	typ, id, item := n.createLocked(b.String(), &title, "invalid_config")
	n.mu.Unlock()
	n.send(typ, pyval.DictOf(id, item))
}

// Dismiss removes a notification (async_dismiss).
func (n *Notifications) Dismiss(id string) {
	n.mu.Lock()
	item, ok := n.items[id]
	if ok {
		delete(n.items, id)
		for i, x := range n.order {
			if x == id {
				n.order = append(n.order[:i], n.order[i+1:]...)
				break
			}
		}
	}
	n.mu.Unlock()
	if ok {
		n.send(Removed, pyval.DictOf(id, item))
	}
}

// DismissAll removes every notification.
func (n *Notifications) DismissAll() {
	n.mu.Lock()
	all := n.snapshotLocked()
	n.order, n.items = nil, map[string]*pyval.Dict{}
	n.mu.Unlock()
	n.send(Removed, all)
}

// All returns the notifications by id, in creation order.
func (n *Notifications) All() *pyval.Dict {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.snapshotLocked()
}

func (n *Notifications) snapshotLocked() *pyval.Dict {
	d := pyval.NewDict()
	for _, id := range n.order {
		_ = d.Set(id, n.items[id])
	}
	return d
}

func (n *Notifications) send(typ string, items *pyval.Dict) {
	n.mu.Lock()
	subs := append([]*func(string, *pyval.Dict){}, n.subs...)
	n.mu.Unlock()
	for _, s := range subs {
		(*s)(typ, items)
	}
}

// Subscribe is async_register_callback: fn gets every update type with
// the notifications it concerns, by id.
func (n *Notifications) Subscribe(fn func(string, *pyval.Dict)) func() { return n.subscribe(fn) }

func (n *Notifications) subscribe(fn func(string, *pyval.Dict)) func() {
	p := &fn
	n.mu.Lock()
	n.subs = append(n.subs, p)
	n.mu.Unlock()
	return func() {
		n.mu.Lock()
		defer n.mu.Unlock()
		for i, q := range n.subs {
			if q == p {
				n.subs = append(n.subs[:i], n.subs[i+1:]...)
				return
			}
		}
	}
}

// Setup registers the services and websocket commands (async_setup).
func (n *Notifications) Setup(ws *wsapi.API) {
	str := schema.String
	reg := func(name string, fields []schema.Field, fn func(*pyval.Dict)) {
		var sch core.ServiceSchema
		if fields != nil {
			d := schema.NewDict(schema.PreventExtra, fields...)
			sch = func(data *pyval.Dict) (*pyval.Dict, error) {
				v, err := d.Validate(data)
				if err != nil {
					return nil, err
				}
				return v.(*pyval.Dict), nil
			}
		}
		n.hass.Services.Register(Domain, name, &core.Service{Schema: sch,
			Handler: func(_ context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
				fn(call.Data)
				return nil, nil
			}})
	}
	reg("create", []schema.Field{
		schema.F(schema.Required("message"), str), schema.F(schema.Optional("title"), str),
		schema.F(schema.Optional("notification_id"), str),
	}, func(d *pyval.Dict) {
		msg, _ := d.GetStr("message")
		var title *string
		if t, ok := d.GetStr("title"); ok {
			s := t.(string)
			title = &s
		}
		id, _ := d.GetStr("notification_id")
		s, _ := id.(string)
		n.Create(msg.(string), title, s)
	})
	reg("dismiss", []schema.Field{schema.F(schema.Required("notification_id"), str)}, func(d *pyval.Dict) {
		id, _ := d.GetStr("notification_id")
		n.Dismiss(id.(string))
	})
	reg("dismiss_all", nil, func(*pyval.Dict) { n.DismissAll() })

	ws.Register(&wsapi.Command{Type: "persistent_notification/get", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		n.mu.Lock()
		l := pyval.NewList()
		for _, id := range n.order {
			l.Items = append(l.Items, n.items[id])
		}
		n.mu.Unlock()
		c.SendResult(m.ID, l)
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "persistent_notification/subscribe", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		send := func(typ string, items *pyval.Dict) {
			c.SendEvent(m.ID, pyval.DictOf("type", typ, "notifications", items))
		}
		c.Subscribe(m.ID, n.subscribe(send))
		c.SendResult(m.ID, nil)
		n.mu.Lock()
		all := n.snapshotLocked()
		n.mu.Unlock()
		send(Current, all)
		return nil
	}})
}
