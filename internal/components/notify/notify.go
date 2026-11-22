// Package notify is the notify domain (homeassistant/components/notify):
// notification entities whose state is the ISO timestamp of the last sent
// notification, restored across restarts, plus the persistent_notification
// notify service.
//
// shortcut: no legacy notify platforms or notify.notify service (only
// NotifyEntity/send_message and notify.persistent_notification), no
// migrate_notify repair flows, and no conditions, triggers, intents or llm.
package notify

import (
	"context"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the notify domain.
const Domain = "notify"

// ScanInterval is the default component scan interval of notify.
const ScanInterval = 30 * time.Second

// Features (NotifyEntityFeature).
const (
	FeatureTitle int64 = 1
)

// Services (NotifyService).
const (
	ServiceNotify                 = "notify"
	ServicePersistentNotification = "persistent_notification"
	ServiceSendMessage            = "send_message"
)

// Service arguments (NotifyServiceArgument / ATTR_*).
const (
	AttrData    = "data"
	AttrMessage = "message"
	AttrTarget  = "target"
	AttrTitle   = "title"
)

// ServiceSchema is NOTIFY_SERVICE_SCHEMA.
var ServiceSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required(AttrMessage), schema.String),
	schema.F(schema.Optional(AttrTitle), schema.String),
	schema.F(schema.Optional(AttrTarget), schema.All(schema.EnsureList, schema.ListOf(schema.String))),
	schema.F(schema.Optional(AttrData), schema.Mapping),
)

// Sender handles send_message (async_send_message).
type Sender interface {
	SendMessage(ctx context.Context, message string, title *string) error
}

// Entity is the base of notify entities (NotifyEntity), a restore entity
// whose state is the ISO timestamp of the last sent notification. Embed
// it and implement Sender. Notify entities do not poll unless
// Attr.ShouldPoll is set.
type Entity struct {
	entity.Base
	entity.Restore

	lastNotified *string // __last_notified_isoformat
}

// ShouldPoll is false unless Attr.ShouldPoll is set (_attr_should_poll).
func (e *Entity) ShouldPoll() bool {
	v, ok := e.Attr.ShouldPoll.Get()
	return ok && v
}

// SupportedFeatures is NotifyEntityFeature(0) by default.
func (e *Entity) SupportedFeatures() *int64 {
	if sf := e.Attr.SupportedFeatures; sf != nil {
		return sf
	}
	zero := int64(0)
	return &zero
}

// State is the ISO timestamp of the last notification, or nil (final).
func (e *Entity) State() any {
	if e.lastNotified == nil {
		return nil
	}
	return *e.lastNotified
}

// AddedToHass restores the last notification timestamp
// (async_internal_added_to_hass). An integration that implements its own
// AddedToHass must call this one.
func (e *Entity) AddedToHass(context.Context) error {
	if st := e.LastState(); st != nil && st.State != entity.StateUnavailable {
		s := st.State
		e.Mutate(func() { e.lastNotified = &s })
	}
	return nil
}

// RecordNotification records the current UTC time as the last notification
// timestamp and writes state (_async_record_notification).
func (e *Entity) RecordNotification() {
	var target entity.Entity = e
	if s := e.Self(); s != nil {
		target = s
	}
	e.record(target)
}

func (e *Entity) record(target entity.Entity) {
	now := core.IsoFormat(e.Hass().Now().UTC())
	entity.Apply(target, func() { e.lastNotified = &now })
}

// HandleSendMessage sends the message and, on success, records the
// notification timestamp (_async_send_message). e is the entity as added.
func HandleSendMessage(ctx context.Context, e entity.Entity, message string, title *string) error {
	b, ok := baseOf(e)
	if !ok {
		return entity.ErrNotImplemented
	}
	s, ok := e.(Sender)
	if !ok {
		return entity.ErrNotImplemented
	}
	if err := s.SendMessage(ctx, message, title); err != nil {
		return err
	}
	b.record(e)
	return nil
}

type notifyEntity interface{ notify() *Entity }

func (e *Entity) notify() *Entity { return e }

func baseOf(e entity.Entity) (*Entity, bool) {
	if n, ok := e.(notifyEntity); ok {
		return n.notify(), true
	}
	return nil, false
}

// Setup creates the notify component and registers send_message and
// persistent_notification (async_setup).
func Setup(m *entity.Manager) *entity.Component {
	c := m.NewComponent(Domain, ScanInterval)
	c.RegisterEntityService(ServiceSendMessage, entity.Service{
		Fields: []schema.Field{
			schema.F(schema.Required(AttrMessage), schema.String),
			schema.F(schema.Optional(AttrTitle), schema.String),
		},
		Func: func(ctx context.Context, e entity.Entity, call *core.ServiceCall) (any, error) {
			msg, _ := call.Data.GetStr(AttrMessage)
			s, _ := msg.(string)
			var title *string
			if t, ok := call.Data.GetStr(AttrTitle); ok && t != nil {
				ts, _ := t.(string)
				title = &ts
			}
			return nil, HandleSendMessage(ctx, e, s, title)
		},
	})
	m.Hass().Services.Register(Domain, ServicePersistentNotification, &core.Service{
		Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
			v, err := ServiceSchema.Validate(data)
			if err != nil {
				return nil, err
			}
			return v.(*pyval.Dict), nil
		},
		Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
			msg, _ := call.Data.GetStr(AttrMessage)
			args := pyval.DictOf("message", msg)
			if t, ok := call.Data.GetStr(AttrTitle); ok && t != nil {
				_ = args.Set("title", t)
			}
			if d, ok := call.Data.GetStr(AttrData); ok {
				if dm, ok := d.(*pyval.Dict); ok {
					if nid, ok := dm.GetStr("notification_id"); ok && nid != nil {
						_ = args.Set("notification_id", pyval.Str(nid))
					}
				}
			}
			return m.Hass().Services.Call(ctx, "persistent_notification", "create", args,
				core.CallOptions{Blocking: true, Context: call.Context})
		},
	})
	return c
}
