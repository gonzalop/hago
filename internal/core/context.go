package core

import (
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/ulid"
)

// Context identifies the cause of an event, state change or service call.
// Empty UserID/ParentID mean null.
type Context struct {
	ID       string
	UserID   string
	ParentID string

	// origin is origin_event: the first event fired with the context.
	origin atomic.Pointer[Event]
}

// OriginEvent is origin_event: the first event dispatched with the
// context, nil before any.
func (c *Context) OriginEvent() *Event { return c.origin.Load() }

// NewContext returns a context with a fresh ULID.
func NewContext(userID, parentID string) *Context {
	return &Context{ID: ulid.Now(), UserID: userID, ParentID: parentID}
}

func contextAt(t time.Time) *Context { return &Context{ID: ulid.At(t)} }

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// AsDict returns {"id", "parent_id", "user_id"} in HA's key order.
func (c *Context) AsDict() *pyval.Dict {
	return pyval.DictOf("id", c.ID, "parent_id", nullable(c.ParentID), "user_id", nullable(c.UserID))
}

// PyJSON implements pyval.JSONMarshaler.
func (c *Context) PyJSON() any { return c.AsDict() }
