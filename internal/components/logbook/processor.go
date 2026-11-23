package logbook

import (
	"container/list"
	"context"
	"encoding/hex"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/recorder"
	"github.com/gonzalop/hago/internal/ulid"
)

// maxContextUserIDsCache is MAX_CONTEXT_USER_IDS_CACHE.
const maxContextUserIDsCache = 256

// row is a database row (recorder.LogbookRow) or an event as a row
// (EventAsRow, ev set).
type row struct {
	rowID       int64
	ev          *core.Event
	eventType   *string // nil: a state change
	eventData   *string
	timeFired   *float64
	ctxID       string // the bytes; "": NULL
	ctxUser     []byte
	ctxParent   string
	state       *string
	entityID    *string
	icon        *string
	attrsSrc    *string
	attrs       *pyval.Dict // EventAsRow's attributes
	contextOnly bool
}

func fromDB(x *recorder.LogbookRow) *row {
	return &row{rowID: x.RowID, eventType: x.EventType, eventData: x.EventData, timeFired: x.TimeFired,
		ctxID: string(x.ContextID), ctxUser: x.ContextUserID, ctxParent: string(x.ContextParentID), state: x.State,
		entityID: x.EntityID, icon: x.Icon, attrsSrc: x.Attributes, contextOnly: x.ContextOnly}
}

func ulidBytes(s string) string {
	if s == "" {
		return ""
	}
	b, _ := ulid.ToBytes(s)
	return string(b)
}

// uuidHexBytes is uuid_hex_to_bytes_or_none.
func uuidHexBytes(s string) []byte {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "urn:", ""), "uuid:", "")
	s = strings.ReplaceAll(strings.Trim(s, "{}"), "-", "")
	b, err := hex.DecodeString(s)
	if err != nil || len(b) != 16 {
		return nil
	}
	return b
}

// eventToRow is async_event_to_row.
func eventToRow(ev *core.Event) *row {
	c := ev.Context
	if c == nil {
		c = &core.Context{}
	}
	r := &row{ev: ev, ctxID: ulidBytes(c.ID), ctxUser: uuidHexBytes(c.UserID), ctxParent: ulidBytes(c.ParentID)}
	if ev.Type != core.EventStateChanged {
		t := ev.Type
		r.eventType = &t
		f := ts(ev.TimeFired)
		r.timeFired = &f
		return r
	}
	v, _ := ev.Data.GetStr("new_state")
	st := v.(*core.State)
	f := ts(st.LastUpdated)
	r.timeFired = &f
	s, e := st.State, st.EntityID
	r.state, r.entityID = &s, &e
	if icon, ok := st.Attributes.GetStr("icon"); ok && icon != nil {
		i := pyval.Str(icon)
		r.icon = &i
	}
	r.attrs = st.Attributes
	return r
}

func ts(t time.Time) float64 { return float64(t.UnixMicro()) / 1e6 }

// bytesToULID is bytes_to_ulid_or_none.
func bytesToULID(b string) any {
	if len(b) != 16 {
		return nil
	}
	return ulid.FromBytes([]byte(b))
}

// bytesToUUIDHex is bytes_to_uuid_hex_or_none.
func bytesToUUIDHex(b []byte) any {
	if len(b) != 16 {
		return nil
	}
	return hex.EncodeToString(b)
}

// LazyEvent is LazyEventPartialState: what a describer gets.
type LazyEvent struct {
	EventType string
	Data      *pyval.Dict
	r         *row
}

// ContextID is context_id: the ULID of the event's context (nil: none).
func (e *LazyEvent) ContextID() any { return bytesToULID(e.r.ctxID) }

// Describer is a describe_event callback: the entry of an event.
type Describer func(*LazyEvent) *pyval.Dict

type external struct {
	domain string
	fn     Describer
}

// lru is the LRU of the parent context user ids.
type lru struct {
	l *list.List
	m map[string]*list.Element
}

type lruItem struct {
	k string
	v []byte
}

func newLRU() *lru { return &lru{l: list.New(), m: map[string]*list.Element{}} }

func (c *lru) has(k string) bool { _, ok := c.m[k]; return ok }

func (c *lru) get(k string) []byte {
	if e, ok := c.m[k]; ok {
		c.l.MoveToFront(e)
		return e.Value.(*lruItem).v
	}
	return nil
}

func (c *lru) put(k string, v []byte) {
	if e, ok := c.m[k]; ok {
		e.Value.(*lruItem).v = v
		c.l.MoveToFront(e)
		return
	}
	c.m[k] = c.l.PushFront(&lruItem{k, v})
	if c.l.Len() > maxContextUserIDsCache {
		last := c.l.Back()
		c.l.Remove(last)
		delete(c.m, last.Value.(*lruItem).k)
	}
}

// processor is EventProcessor with its LogbookRun.
type processor struct {
	lb          *logbook
	eventTypes  []string
	entityIDs   []string
	deviceIDs   []string
	contextID   string
	actionCalls bool
	timestamp   bool
	includeName bool
	forLive     bool
	external    map[string]external

	mu        sync.Mutex
	lookup    map[string]*row // context_lookup ("" is None)
	memoize   bool
	userIDs   *lru
	dataCache map[string]*pyval.Dict
	names     map[string]string
}

func (lb *logbook) newProcessor(eventTypes, entityIDs, deviceIDs []string, contextID string, timestamp, includeName, forLive,
	actionCalls bool) *processor {
	return &processor{lb: lb, eventTypes: eventTypes, entityIDs: entityIDs, deviceIDs: deviceIDs, contextID: contextID,
		actionCalls: actionCalls, timestamp: timestamp, includeName: includeName, forLive: forLive, external: lb.externalEvents(),
		lookup: map[string]*row{}, memoize: true, userIDs: newLRU(), dataCache: map[string]*pyval.Dict{}, names: map[string]string{}}
}

// limitedSelect is limited_select.
func (p *processor) limitedSelect() bool {
	return len(p.entityIDs) > 0 || p.contextID != "" || len(p.deviceIDs) > 0
}

// switchToLive is switch_to_live.
func (p *processor) switchToLive() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.dataCache = map[string]*pyval.Dict{}
	p.lookup = map[string]*row{}
	p.memoize = false
}

// getEvents is get_events.
func (p *processor) getEvents(ctx context.Context, start, end time.Time) (*pyval.List, error) {
	q := recorder.LogbookQuery{Start: start, End: end, EventTypes: p.eventTypes, ActionCalls: p.actionCalls}
	if !p.actionCalls {
		q.EntityIDs, q.DeviceIDs, q.ContextID, q.Filter = p.entityIDs, p.deviceIDs, p.contextID, p.lb.sqlFilter
	}
	dbRows, err := p.lb.r.LogbookRows(ctx, q)
	if err != nil {
		return nil, err
	}
	rows := make([]*row, len(dbRows))
	for i := range dbRows {
		rows[i] = fromDB(&dbRows[i])
	}
	var parents map[string][]byte
	if len(p.entityIDs) > 0 || len(p.deviceIDs) > 0 {
		if parents, err = p.fetchParentUserIDs(ctx, rows); err != nil {
			return nil, err
		}
	}
	return p.humanify(rows, parents), nil
}

// fetchParentUserIDs is _fetch_parent_user_ids (nil: nothing pending).
func (p *processor) fetchParentUserIDs(ctx context.Context, rows []*row) (map[string][]byte, error) {
	p.mu.Lock()
	seen := map[string]bool{}
	var pending [][]byte
	for _, r := range rows {
		if r.ctxParent != "" && !p.userIDs.has(r.ctxParent) && !seen[r.ctxParent] {
			seen[r.ctxParent] = true
			pending = append(pending, []byte(r.ctxParent))
		}
	}
	p.mu.Unlock()
	if len(pending) == 0 {
		return nil, nil
	}
	got, err := p.lb.r.ContextUserIDs(ctx, pending)
	if err != nil {
		return nil, err
	}
	if p.forLive {
		p.mu.Lock()
		for k, v := range got {
			p.userIDs.put(k, v)
		}
		p.mu.Unlock()
	}
	return got, nil
}

// eventData is the LazyEventPartialState's data.
func (p *processor) eventData(r *row) *pyval.Dict {
	if r.ev != nil {
		return r.ev.Data
	}
	if r.eventData == nil || *r.eventData == "" {
		return pyval.NewDict()
	}
	if d, ok := p.dataCache[*r.eventData]; ok {
		return d
	}
	v, _ := pyval.FromJSON([]byte(*r.eventData))
	d, _ := v.(*pyval.Dict)
	if d == nil {
		d = pyval.NewDict()
	}
	p.dataCache[*r.eventData] = d
	return d
}

func (p *processor) lazy(r *row) *LazyEvent {
	t := ""
	if r.eventType != nil {
		t = *r.eventType
	}
	return &LazyEvent{EventType: t, Data: p.eventData(r), r: r}
}

// entityName is EntityNameCache.get.
func (p *processor) entityName(entityID string) string {
	if n, ok := p.names[entityID]; ok {
		return n
	}
	if s := p.lb.h.States.Get(entityID); s != nil {
		if fn, ok := s.Attributes.GetStr("friendly_name"); ok && pyval.Truthy(fn) {
			n := pyval.Str(fn)
			p.names[entityID] = n
			return n
		}
	}
	_, obj, _ := strings.Cut(entityID, ".")
	return strings.ReplaceAll(obj, "_", " ")
}

// exposedAttributes is _exposed_state_attributes.
func (p *processor) exposedAttributes(r *row, cache map[string]*pyval.Dict) *pyval.Dict {
	attrs := r.attrs
	if r.ev == nil {
		attrs = nil
		if r.attrsSrc != nil && *r.attrsSrc != "" {
			if d, ok := cache[*r.attrsSrc]; ok {
				attrs = d
			} else {
				v, _ := pyval.FromJSON([]byte(*r.attrsSrc))
				attrs, _ = v.(*pyval.Dict)
				cache[*r.attrsSrc] = attrs
			}
		}
	}
	if attrs == nil || attrs.Len() == 0 {
		return nil
	}
	if v, ok := attrs.GetStr("event_type"); ok {
		return pyval.DictOf("event_type", v)
	}
	return nil
}

// getContext is ContextAugmenter.get_context.
func (p *processor) getContext(ctxID string, r *row) *row {
	if ctxID != "" {
		if c := p.lookup[ctxID]; c != nil {
			return c
		}
	}
	if r != nil && r.ev != nil && r.ev.Context != nil {
		if o := r.ev.Context.OriginEvent(); o != nil {
			return eventToRow(o)
		}
	}
	return nil
}

// idsMatch is _rows_ids_match (an event as a row's id is its identity).
func idsMatch(a, b *row) bool {
	if a.ev != nil || b.ev != nil {
		return a.ev != nil && a.ev == b.ev
	}
	return a.rowID != 0 && a.rowID == b.rowID
}

// humanify is _humanify.
func (p *processor) humanify(rows []*row, parents map[string][]byte) *pyval.List {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := pyval.NewList()
	continuous := map[string]bool{}
	attrCache := map[string]*pyval.Dict{}
	for _, r := range rows {
		if p.memoize && r.ctxID != "" {
			if _, ok := p.lookup[r.ctxID]; !ok {
				p.lookup[r.ctxID] = r
			}
		}
		if p.forLive && len(r.ctxUser) > 0 && !p.userIDs.has(r.ctxID) {
			p.userIDs.put(r.ctxID, r.ctxUser)
		}
		if r.contextOnly {
			continue
		}
		var data *pyval.Dict
		switch {
		case r.eventType != nil && *r.eventType == core.EventCallService:
			if !p.actionCalls {
				continue
			}
			ed := p.eventData(r)
			sd, ok := ed.GetStr("service_data")
			if !ok {
				sd = pyval.NewDict()
			}
			data = pyval.DictOf("domain", get(ed, "domain"), "service", get(ed, "service"), "service_data", sd,
				"context_id", bytesToULID(r.ctxID))
		case r.eventType == nil:
			entityID := ""
			if r.entityID != nil {
				entityID = *r.entityID
			}
			isCont, ok := continuous[entityID]
			if !ok && domainOf(entityID) == "sensor" {
				isCont = p.lb.isSensorContinuous(entityID)
				continuous[entityID] = isCont
			}
			if isCont {
				continue
			}
			data = pyval.DictOf("state", strOrNone(r.state), "entity_id", strOrNone(r.entityID))
			if p.includeName {
				_ = data.Set("name", p.entityName(entityID))
			}
			if r.icon != nil && *r.icon != "" {
				_ = data.Set("icon", *r.icon)
			}
			if ex := p.exposedAttributes(r, attrCache); ex != nil {
				_ = data.Set("attributes", ex)
			}
		default:
			if x, ok := p.external[*r.eventType]; ok {
				data = x.fn(p.lazy(r))
				_ = data.Set("domain", x.domain)
				break
			}
			if *r.eventType != core.EventLogbookEntry {
				continue
			}
			ed := p.eventData(r)
			if ed.Len() == 0 {
				continue
			}
			domain := get(ed, "domain")
			entityID := get(ed, "entity_id")
			if domain == nil && entityID != nil {
				domain = domainOf(pyval.Str(entityID))
			}
			data = pyval.DictOf("name", get(ed, "name"), "message", get(ed, "message"), "domain", domain, "entity_id", entityID)
		}
		tf := ts(time.Now())
		if r.timeFired != nil {
			tf = *r.timeFired
		}
		if p.timestamp {
			_ = data.Set("when", tf)
		} else {
			_ = data.Set("when", core.IsoFormat(recorder.FromTS(tf)))
		}
		if len(r.ctxUser) > 0 {
			_ = data.Set("context_user_id", bytesToUUIDHex(r.ctxUser))
		}
		if c := p.getContext(r.ctxID, r); c != nil {
			augment := true
			if c == r || idsMatch(r, c) {
				augment = false
				if r.ctxParent != "" {
					if c = p.getContext(r.ctxParent, c); c != nil && c != r && !idsMatch(r, c) {
						augment = true
					}
				}
			}
			if augment {
				p.augment(data, c)
			}
		}
		if _, ok := data.GetStr("context_user_id"); !ok && r.ctxParent != "" {
			uid := p.userIDs.get(r.ctxParent)
			if uid == nil && parents != nil {
				uid = parents[r.ctxParent]
			}
			if uid == nil {
				if pr := p.lookup[r.ctxParent]; pr != nil {
					uid = pr.ctxUser
				}
			}
			if len(uid) > 0 {
				_ = data.Set("context_user_id", bytesToUUIDHex(uid))
			}
		}
		out.Items = append(out.Items, data)
	}
	return out
}

// augment is ContextAugmenter.augment.
func (p *processor) augment(data *pyval.Dict, c *row) {
	if c.entityID != nil && *c.entityID != "" {
		_ = data.Set("context_state", strOrNone(c.state))
		_ = data.Set("context_entity_id", *c.entityID)
		if p.includeName {
			_ = data.Set("context_entity_id_name", p.entityName(*c.entityID))
		}
		return
	}
	if c.eventType == nil {
		return
	}
	if *c.eventType == core.EventCallService {
		ed := p.eventData(c)
		_ = data.Set("context_domain", get(ed, "domain"))
		_ = data.Set("context_service", get(ed, "service"))
		_ = data.Set("context_event_type", *c.eventType)
		return
	}
	x, ok := p.external[*c.eventType]
	if !ok {
		return
	}
	_ = data.Set("context_event_type", *c.eventType)
	_ = data.Set("context_domain", x.domain)
	d := x.fn(p.lazy(c))
	if v := get(d, "name"); pyval.Truthy(v) {
		_ = data.Set("context_name", v)
	}
	if v := get(d, "message"); pyval.Truthy(v) {
		_ = data.Set("context_message", v)
	}
	if v := get(d, "source"); pyval.Truthy(v) {
		_ = data.Set("context_source", v)
	}
	e := get(d, "entity_id")
	if !pyval.Truthy(e) {
		return
	}
	_ = data.Set("context_entity_id", e)
	if p.includeName {
		_ = data.Set("context_entity_id_name", p.entityName(pyval.Str(e)))
	}
}

func get(d *pyval.Dict, k string) any {
	v, _ := d.GetStr(k)
	return v
}

func strOrNone(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func domainOf(entityID string) string {
	d, _, _ := strings.Cut(entityID, ".")
	return d
}
