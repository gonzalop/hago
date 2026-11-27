package core

import (
	"fmt"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// MaxLengthState is MAX_LENGTH_STATE_STATE.
const MaxLengthState = 255

// StateUnknown is STATE_UNKNOWN.
const StateUnknown = "unknown"

// validEntityID is HA's VALID_ENTITY_ID without lookarounds:
// domain and object id are [0-9a-z_]+ not starting or ending with "_",
// and the domain has no "__".
var slugPart = regexp.MustCompile(`^[0-9a-z_]+$`)

func validSlug(s string) bool {
	return s != "" && slugPart.MatchString(s) && s[0] != '_' && s[len(s)-1] != '_'
}

// ValidDomain reports whether domain is a valid integration domain.
func ValidDomain(domain string) bool {
	return validSlug(domain) && !strings.Contains(domain, "__")
}

// ValidEntityID reports whether id has the form <domain>.<object_id>.
func ValidEntityID(id string) bool {
	domain, object, ok := strings.Cut(id, ".")
	return ok && ValidDomain(domain) && validSlug(object)
}

// SplitEntityID splits an entity id into domain and object id.
func SplitEntityID(id string) (domain, objectID string, err error) {
	domain, objectID, _ = strings.Cut(id, ".")
	if domain == "" || objectID == "" {
		return "", "", fmt.Errorf("Invalid entity ID %s", id)
	}
	return domain, objectID, nil
}

// State is an entity's state. Apart from LastReported, which the state
// machine updates when the same state is written again, it is immutable.
type State struct {
	EntityID    string
	Domain      string
	ObjectID    string
	State       string
	Attributes  *pyval.Dict // read-only
	LastChanged time.Time
	LastUpdated time.Time
	Context     *Context
	// Unrecorded is state_info's unrecorded_attributes: the attributes the
	// recorder leaves out (MatchAll: all but a few). Read-only.
	Unrecorded []string

	lastReported atomic.Int64 // unix microseconds

	jsonOnce sync.Once
	json     []byte
}

// NewState builds a state; zero times default like State.__init__.
func NewState(entityID, state string, attrs *pyval.Dict, lastChanged, lastReported, lastUpdated time.Time, ctx *Context, now time.Time) (*State, error) {
	if !ValidEntityID(entityID) {
		return nil, &InvalidEntityFormatError{EntityID: entityID}
	}
	if attrs == nil {
		attrs = pyval.NewDict()
	}
	if lastReported.IsZero() {
		lastReported = now
	}
	if lastUpdated.IsZero() {
		lastUpdated = lastReported
	}
	if lastChanged.IsZero() {
		lastChanged = lastUpdated
	}
	if ctx == nil {
		ctx = NewContext("", "")
	}
	domain, object, _ := SplitEntityID(entityID)
	s := &State{
		EntityID: entityID, Domain: domain, ObjectID: object, State: state,
		Attributes: attrs, LastChanged: lastChanged, LastUpdated: lastUpdated, Context: ctx,
	}
	s.lastReported.Store(lastReported.UnixMicro())
	return s, nil
}

// LastReported is the last time this state was written, changed or not.
func (s *State) LastReported() time.Time {
	return time.UnixMicro(s.lastReported.Load()).UTC()
}

// expire returns a shallow copy of s whose Context drops its origin_event
// reference. StateMachine passes the expired copy as old_state in
// state_changed events so the new state's Context.origin does not pin an
// unbounded chain of every previous state and event (matching HA's State.expire,
// without mutating s in place for concurrent readers).
func (s *State) expire() *State {
	if s == nil {
		return nil
	}
	cp := &State{
		EntityID:    s.EntityID,
		Domain:      s.Domain,
		ObjectID:    s.ObjectID,
		State:       s.State,
		Attributes:  s.Attributes,
		LastChanged: s.LastChanged,
		LastUpdated: s.LastUpdated,
		Unrecorded:  s.Unrecorded,
	}
	if s.Context != nil {
		cp.Context = &Context{
			ID:       s.Context.ID,
			UserID:   s.Context.UserID,
			ParentID: s.Context.ParentID,
		}
	}
	cp.lastReported.Store(s.lastReported.Load())
	return cp
}

// Name returns the friendly name or the object id with spaces.
func (s *State) Name() string {
	if v, ok := s.Attributes.GetStr("friendly_name"); ok && pyval.Truthy(v) {
		return pyval.Str(v)
	}
	return strings.ReplaceAll(s.ObjectID, "_", " ")
}

// AsDict returns State.as_dict in HA's key order.
func (s *State) AsDict() *pyval.Dict {
	return pyval.DictOf(
		"entity_id", s.EntityID,
		"state", s.State,
		"attributes", s.Attributes,
		"last_changed", IsoFormat(s.LastChanged),
		"last_reported", IsoFormat(s.LastReported()),
		"last_updated", IsoFormat(s.LastUpdated),
		"context", s.Context.AsDict(),
	)
}

// PyJSON implements pyval.JSONMarshaler.
func (s *State) PyJSON() any { return s.AsDict() }

// JSON returns the orjson encoding of AsDict, computed once like HA's
// cached as_dict_json.
func (s *State) JSON() ([]byte, error) {
	var err error
	s.jsonOnce.Do(func() { s.json, err = pyval.Orjson(s.AsDict()) })
	return s.json, err
}

// CompressedState returns the "subscribe_entities" form: s, a, c, lc and lu
// (lu only when it differs from lc); c is just the id when the context has
// no parent and no user.
func (s *State) CompressedState() *pyval.Dict {
	var ctx any = s.Context.ID
	if s.Context.ParentID != "" || s.Context.UserID != "" {
		ctx = s.Context.AsDict()
	}
	lc := Timestamp(s.LastChanged)
	d := pyval.DictOf("s", s.State, "a", s.Attributes, "c", ctx, "lc", lc)
	if lu := Timestamp(s.LastUpdated); lu != lc {
		_ = d.Set("lu", lu)
	}
	return d
}

// InvalidEntityFormatError is raised for malformed entity ids.
type InvalidEntityFormatError struct{ EntityID string }

func (e *InvalidEntityFormatError) Error() string {
	return fmt.Sprintf("Invalid entity id encountered: %s. Format should be <domain>.<object_id>", e.EntityID)
}

// InvalidStateError is raised for states longer than MaxLengthState.
type InvalidStateError struct{ Len int }

func (e *InvalidStateError) Error() string {
	return fmt.Sprintf("Invalid state with length %d. State max length is 255 characters.", e.Len)
}

// StateFromDict is State.from_dict: nil unless d has entity_id and state.
// Unparseable times fall back to the defaults, as HA's None does.
func StateFromDict(d *pyval.Dict, now time.Time) (*State, error) {
	if d == nil {
		return nil, nil
	}
	id, ok1 := d.GetStr("entity_id")
	st, ok2 := d.GetStr("state")
	if !ok1 || !ok2 {
		return nil, nil
	}
	ts := func(key string) time.Time {
		v, _ := d.GetStr(key)
		s, _ := v.(string)
		t, _ := ParseDatetime(s)
		return t
	}
	var ctx *Context
	if c, _ := d.GetStr("context"); c != nil {
		if cd, ok := c.(*pyval.Dict); ok && cd.Len() > 0 {
			g := func(k string) string {
				v, _ := cd.GetStr(k)
				s, _ := v.(string)
				return s
			}
			ctx = &Context{ID: g("id"), UserID: g("user_id"), ParentID: g("parent_id")}
			if ctx.ID == "" {
				ctx = NewContext(ctx.UserID, ctx.ParentID)
			}
		}
	}
	attrs, _ := d.GetStr("attributes")
	ad, _ := attrs.(*pyval.Dict)
	ids, _ := id.(string)
	sts, _ := st.(string)
	return NewState(ids, sts, ad, ts("last_changed"), ts("last_reported"), ts("last_updated"), ctx, now)
}
