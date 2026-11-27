package recorder

import (
	"context"
	"database/sql"
	"fmt"
	"hash/fnv"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/ulid"
)

// The writer is the event part of HA's recorder thread: events queued by
// the bus listener are turned into rows of an open session (the ORM
// session of core.Recorder) that is flushed and committed every
// commit_interval. Rows reuse the ids of states_meta, event_types,
// state_attributes and event_data rows found in the session, the caches
// or the database, so that the rows are the ones HA writes.
//
// shortcut: states_meta and event_types ids are cached without bound (HA:
// LRUs), the startup batch does not preload the caches, and the event
// types found missing are not remembered (all three only save queries).
// shortcut: every commit error is retried (HA: only OperationalError and
// InternalError).

const (
	// maxStateAttrsBytes and maxEventDataBytes are db_schema's limits.
	maxStateAttrsBytes = 16384
	maxEventDataBytes  = 32768
	// sharedCacheSize is the LRU size of state_attributes and event_data
	// (CACHE_SIZE); adjustLRUSize grows it with the entity count.
	sharedCacheSize = 2048
	// keepAliveTime is KEEPALIVE_TIME (MySQL only).
	keepAliveTime = 30 * time.Second
	// defaultWALLimit is the SQLite WAL threshold for wal_checkpoint(TRUNCATE).
	defaultWALLimit = 64 << 20
)

// allDomainExcludeAttrs is ALL_DOMAIN_EXCLUDE_ATTRS.
var allDomainExcludeAttrs = map[string]bool{"attribution": true, "restored": true, "supported_features": true}

// matchAllKeep is _MATCH_ALL_KEEP: what an unrecorded MATCH_ALL keeps.
var matchAllKeep = map[string]bool{"device_class": true, "unit_of_measurement": true, "friendly_name": true, "state_class": true}

// Queue items besides *core.Event (RecorderTask).
type (
	commitTask    struct{}
	keepAliveTask struct{}
	stopTask      struct{}
	adjustLRUTask struct{}
	// syncTask commits and closes done (SynchronizeTask).
	syncTask struct{ done chan struct{} }
	// renameTask is UpdateStatesMetadataTask.
	renameTask struct{ old, new string }
	// databaseLockTask checkpoints the WAL and holds BEGIN IMMEDIATE until
	// unlock is closed (DatabaseLockTask).
	databaseLockTask struct {
		locked        chan error
		unlock        chan struct{}
		queueOverflow *atomic.Bool
	}
)

// Rows of the session. id is set when the row is flushed.
type (
	metaRow struct {
		entityID string
		id       int64
	}
	typeRow struct {
		eventType string
		id        int64
	}
	sharedRow struct {
		shared string
		hash   uint32
		id     int64
	}
	stateRow struct {
		state                         *string
		metadataID                    int64
		meta                          *metaRow
		attributesID                  int64
		attrs                         *sharedRow
		oldStateID                    int64
		old                           *stateRow
		lastUpdated                   float64
		lastChanged, lastReported     *float64
		ctxID, ctxUserID, ctxParentID []byte
		originIdx                     int
		added                         bool
		id                            int64
	}
	eventRow struct {
		eventTypeID                   int64
		eventType                     *typeRow
		dataID                        int64
		data                          *sharedRow
		timeFired                     float64
		ctxID, ctxUserID, ctxParentID []byte
		originIdx                     int
	}
)

// session is the event session: what is added but not committed, in
// add order (the order the ORM inserts each table in).
type session struct {
	metas        []*metaRow
	metaBy       map[string]*metaRow
	types        []*typeRow
	typeBy       map[string]*typeRow
	attrs        []*sharedRow
	attrsBy      map[string]*sharedRow
	data         []*sharedRow
	dataBy       map[string]*sharedRow
	states       []*stateRow
	events       []*eventRow
	pendingState map[string]*stateRow // StatesManager._pending
	lastReported map[int64]float64    // committed state_id -> last_reported_ts
	endRun       bool                 // _end_session's recorder_runs update
	dirty        bool                 // _event_session_has_pending_writes
}

func newSession() *session {
	return &session{metaBy: map[string]*metaRow{}, typeBy: map[string]*typeRow{}, attrsBy: map[string]*sharedRow{},
		dataBy: map[string]*sharedRow{}, pendingState: map[string]*stateRow{}, lastReported: map[int64]float64{}}
}

// writer holds the table managers' caches and the session; only the
// recorder goroutine uses it.
type writer struct {
	r *Recorder
	s *session
	// Committed ids (the managers' _id_map).
	metaIDs       map[string]int64
	typeIDs       map[string]int64
	attrIDs       *lru
	dataIDs       *lru
	lastCommitted map[string]int64 // StatesManager._last_committed_id
}

func newWriter(r *Recorder) *writer {
	w := &writer{r: r}
	w.reset()
	return w
}

// reset is _close_event_session's manager reset and a new session.
func (w *writer) reset() {
	w.s = newSession()
	w.metaIDs, w.typeIDs, w.lastCommitted = map[string]int64{}, map[string]int64{}, map[string]int64{}
	size := sharedCacheSize
	if w.attrIDs != nil {
		size = w.attrIDs.size
	}
	w.attrIDs, w.dataIDs = newLRU(size), newLRU(size)
}

// ts is datetime.timestamp() (and time.time() for the event times):
// whole microseconds divided once, as timedelta.total_seconds() does
// (float64 of the nanoseconds would round twice).
func ts(t time.Time) float64 { return float64(t.UnixMicro()) / 1e6 }

func ulidBytes(s string) []byte {
	if s == "" {
		return nil
	}
	b, _ := ulid.ToBytes(s)
	return b
}

// uuidHexBytes is uuid_hex_to_bytes_or_none.
func uuidHexBytes(s string) []byte {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(strings.ReplaceAll(s, "urn:", ""), "uuid:", "")
	s = strings.ReplaceAll(strings.Trim(s, "{}"), "-", "")
	if len(s) != 32 {
		return nil
	}
	out := make([]byte, 16)
	for i := range out {
		hi, ok1 := hexVal(s[2*i])
		lo, ok2 := hexVal(s[2*i+1])
		if !ok1 || !ok2 {
			return nil
		}
		out[i] = hi<<4 | lo
	}
	return out
}

func hexVal(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func originIdx(o core.EventOrigin) int {
	if o == core.OriginRemote {
		return 1
	}
	return 0
}

func fnv1a32(b []byte) uint32 {
	h := fnv.New32a()
	_, _ = h.Write(b)
	return h.Sum32()
}

// process is _process_one_event.
func (w *writer) process(ev *core.Event) {
	if w.r.disabled.Load() {
		return
	}
	if ev.Type == core.EventStateChanged {
		w.processState(ev)
	} else {
		w.processEvent(ev)
	}
	if w.r.o.CommitInterval == 0 {
		w.commit()
	}
}

// processEvent is _process_non_state_changed_event_into_session.
func (w *writer) processEvent(ev *core.Event) {
	ctx := ev.Context
	if ctx == nil {
		ctx = &core.Context{}
	}
	row := &eventRow{timeFired: ts(ev.TimeFired), ctxID: ulidBytes(ctx.ID), ctxUserID: uuidHexBytes(ctx.UserID),
		ctxParentID: ulidBytes(ctx.ParentID), originIdx: originIdx(ev.Origin)}
	s := w.s
	if t := s.typeBy[ev.Type]; t != nil {
		row.eventType = t
	} else if id := w.eventTypeID(ev.Type); id != 0 {
		row.eventTypeID = id
	} else {
		t := &typeRow{eventType: ev.Type}
		s.types = append(s.types, t)
		s.typeBy[ev.Type] = t
		s.dirty = true
		row.eventType = t
	}
	if ev.Data == nil || ev.Data.Len() == 0 {
		s.events = append(s.events, row)
		s.dirty = true
		return
	}
	b, err := pyval.Orjson(ev.Data)
	if err != nil {
		w.r.log.Warn(fmt.Sprintf("Event is not JSON serializable: %s: %s", ev.Repr(), err), "logger", loggerCore)
		return
	}
	if len(b) > maxEventDataBytes {
		w.r.log.Warn(fmt.Sprintf("Event data for %s exceed maximum size of %d bytes. This can cause database performance "+
			"issues; Event data will not be stored", ev.Type, maxEventDataBytes), "logger", loggerDBSchema)
		b = []byte("{}")
	}
	shared := string(b)
	if d := s.dataBy[shared]; d != nil {
		row.data = d
	} else if id := w.sharedID(w.dataIDs, "SELECT data_id, shared_data FROM event_data WHERE hash = ?", shared, b); id != 0 {
		row.dataID = id
	} else {
		d := &sharedRow{shared: shared, hash: fnv1a32(b)}
		s.data = append(s.data, d)
		s.dataBy[shared] = d
		row.data = d
	}
	s.events = append(s.events, row)
	s.dirty = true
}

// processState is _process_state_changed_event_into_session.
func (w *writer) processState(ev *core.Event) {
	newV, _ := ev.Data.GetStr("new_state")
	oldV, _ := ev.Data.GetStr("old_state")
	idV, _ := ev.Data.GetStr("entity_id")
	entityID, _ := idV.(string)
	newState, _ := newV.(*core.State)
	oldState, _ := oldV.(*core.State)
	removed := newState == nil

	ctx := ev.Context
	if ctx == nil {
		ctx = &core.Context{}
	}
	// States.from_event
	row := &stateRow{ctxID: ulidBytes(ctx.ID), ctxUserID: uuidHexBytes(ctx.UserID), ctxParentID: ulidBytes(ctx.ParentID),
		originIdx: originIdx(ev.Origin)}
	if removed {
		row.lastUpdated = ts(ev.TimeFired)
	} else {
		st := newState.State
		row.state = &st
		row.lastUpdated = ts(newState.LastUpdated)
		if !newState.LastChanged.Equal(newState.LastUpdated) {
			v := ts(newState.LastChanged)
			row.lastChanged = &v
		}
		if lr := newState.LastReported(); !lr.Equal(newState.LastUpdated) {
			v := ts(lr)
			row.lastReported = &v
		}
	}

	s := w.s
	if pending := s.pendingState[entityID]; pending != nil {
		delete(s.pendingState, entityID)
		row.old = pending
		if oldState != nil {
			v := ts(oldState.LastReported())
			pending.lastReported = &v
		}
	} else if id, ok := w.lastCommitted[entityID]; ok {
		delete(w.lastCommitted, entityID)
		row.oldStateID = id
		if oldState != nil {
			s.lastReported[id] = ts(oldState.LastReported())
		}
	}
	if removed {
		row.state = nil
	} else {
		s.pendingState[entityID] = row
		w.r.addOldest(row.lastUpdated)
	}

	b, ok := w.sharedAttrs(newState)
	if entityID == "" || !ok {
		// shortcut: HA's ORM would still insert this state through the
		// next state's old_state relationship.
		return
	}

	if m := s.metaBy[entityID]; m != nil {
		row.meta = m
	} else if id := w.metadataID(entityID); id != 0 {
		row.metadataID = id
	} else if removed {
		return
	} else {
		m := &metaRow{entityID: entityID}
		s.metas = append(s.metas, m)
		s.metaBy[entityID] = m
		s.dirty = true
		row.meta = m
	}

	shared := string(b)
	if a := s.attrsBy[shared]; a != nil {
		row.attrs = a
	} else if id := w.sharedID(w.attrIDs, "SELECT attributes_id, shared_attrs FROM state_attributes WHERE hash = ?", shared, b); id != 0 {
		row.attributesID = id
	} else {
		a := &sharedRow{shared: shared, hash: fnv1a32(b)}
		s.attrs = append(s.attrs, a)
		s.attrsBy[shared] = a
		row.attrs = a
	}
	w.addState(row)
}

// addState adds the row, after its old state when that was never added
// (the ORM's save-update cascade).
func (w *writer) addState(row *stateRow) {
	if row.old != nil && !row.old.added {
		w.addState(row.old)
	}
	row.added = true
	w.s.states = append(w.s.states, row)
	w.s.dirty = true
}

// sharedAttrs is shared_attrs_bytes_from_event (ok false: not JSON
// serializable).
func (w *writer) sharedAttrs(st *core.State) ([]byte, bool) {
	if st == nil {
		return []byte("{}"), true
	}
	exclude := func(k string) bool { return allDomainExcludeAttrs[k] }
	if len(st.Unrecorded) > 0 {
		if slices.Contains(st.Unrecorded, core.MatchAll) {
			exclude = func(k string) bool { return !matchAllKeep[k] }
		} else {
			exclude = func(k string) bool { return allDomainExcludeAttrs[k] || slices.Contains(st.Unrecorded, k) }
		}
	}
	attrs := pyval.NewDict()
	if st.Attributes != nil {
		for i := range st.Attributes.Len() {
			k, v := st.Attributes.At(i)
			if ks, ok := k.(string); ok && exclude(ks) {
				continue
			}
			_ = attrs.Set(k, v)
		}
	}
	b, err := pyval.Orjson(attrs)
	if err != nil {
		w.r.log.Warn(fmt.Sprintf("State is not JSON serializable: %s: %s", stateStr(st), err), "logger", loggerCore)
		return nil, false
	}
	if len(b) > maxStateAttrsBytes {
		w.r.log.Warn(fmt.Sprintf("State attributes for %s exceed maximum size of %d bytes. This can cause database "+
			"performance issues; Attributes will not be stored", st.EntityID, maxStateAttrsBytes), "logger", loggerDBSchema)
		return []byte("{}"), true
	}
	return b, true
}

// stateStr is State.__repr__.
func stateStr(st *core.State) string {
	return fmt.Sprintf("<state %s=%s; %s @ %s>", st.EntityID, st.State, pyval.Str(st.Attributes), core.IsoFormat(st.LastChanged))
}

// metadataID is StatesMetaManager.get(from_recorder=True): 0 if unknown.
func (w *writer) metadataID(entityID string) int64 {
	if id, ok := w.metaIDs[entityID]; ok {
		return id
	}
	var id int64
	err := w.r.db.QueryRowContext(w.r.ctx, "SELECT metadata_id FROM states_meta WHERE entity_id = ?", entityID).Scan(&id)
	if err == nil {
		w.metaIDs[entityID] = id
	}
	return id
}

// eventTypeID is EventTypeManager.get(from_recorder=True): 0 if unknown.
func (w *writer) eventTypeID(eventType string) int64 {
	if id, ok := w.typeIDs[eventType]; ok {
		return id
	}
	var id int64
	err := w.r.db.QueryRowContext(w.r.ctx, "SELECT event_type_id FROM event_types WHERE event_type = ?", eventType).Scan(&id)
	if err == nil {
		w.typeIDs[eventType] = id
	}
	return id
}

// sharedID is the cache, then the hash lookup, of StateAttributesManager
// and EventDataManager: 0 if unknown.
func (w *writer) sharedID(cache *lru, query, shared string, b []byte) int64 {
	if id, ok := cache.get(shared); ok {
		return id
	}
	rows, err := w.r.db.QueryContext(w.r.ctx, query, int64(fnv1a32(b)))
	if err != nil {
		return 0
	}
	defer func() { _ = rows.Close() }()
	var found int64
	for rows.Next() {
		var id int64
		var text sql.NullString
		if rows.Scan(&id, &text) != nil {
			continue
		}
		cache.put(text.String, id)
		if text.String == shared {
			found = id
		}
	}
	return found
}

// commit is _commit_event_session_or_retry.
func (w *writer) commit() {
	if !w.s.dirty {
		return
	}
	for tries := 1; ; tries++ {
		err := w.flush()
		if err == nil {
			endRun := w.s.endRun
			w.postCommit()
			if !endRun {
				w.r.boundWAL()
			}
			return
		}
		if w.r.handleDatabaseError(err) {
			return
		}
		if tries >= w.r.o.MaxRetries {
			w.r.log.Error(fmt.Sprintf("Error executing query: %s", err), "logger", loggerCore)
			// _reopen_event_session: the session and the caches go.
			w.reset()
			return
		}
		w.r.log.Error(fmt.Sprintf("%s: Error executing query: %s. (retrying in %d seconds)", connectivityErr, err,
			int(w.r.o.RetryWait/time.Second)), "logger", loggerCore)
		select {
		case <-time.After(w.r.o.RetryWait):
		case <-w.r.ctx.Done():
		}
	}
}

const connectivityErr = "Error in database connectivity during commit"

// flush inserts the session's rows table by table, each in add order,
// sets the pending last_reported_ts and commits.
func (w *writer) flush() error {
	r, s := w.r, w.s
	ctx := context.WithoutCancel(r.ctx)
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	insert := func(q string, args ...any) (int64, error) {
		res, err := tx.ExecContext(ctx, q, args...)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	for _, m := range s.metas {
		if m.id, err = insert("INSERT INTO states_meta (entity_id) VALUES (?)", m.entityID); err != nil {
			return err
		}
	}
	for _, a := range s.attrs {
		if a.id, err = insert("INSERT INTO state_attributes (hash, shared_attrs) VALUES (?, ?)", int64(a.hash), a.shared); err != nil {
			return err
		}
	}
	for _, t := range s.types {
		if t.id, err = insert("INSERT INTO event_types (event_type) VALUES (?)", t.eventType); err != nil {
			return err
		}
	}
	for _, d := range s.data {
		if d.id, err = insert("INSERT INTO event_data (hash, shared_data) VALUES (?, ?)", int64(d.hash), d.shared); err != nil {
			return err
		}
	}
	for _, e := range s.events {
		typeID, dataID := nullID(e.eventTypeID), nullID(e.dataID)
		if e.eventType != nil {
			typeID = e.eventType.id
		}
		if e.data != nil {
			dataID = e.data.id
		}
		if _, err = insert("INSERT INTO events (origin_idx, time_fired_ts, data_id, context_id_bin, context_user_id_bin, "+
			"context_parent_id_bin, event_type_id) VALUES (?, ?, ?, ?, ?, ?, ?)", e.originIdx, e.timeFired, dataID,
			e.ctxID, e.ctxUserID, e.ctxParentID, typeID); err != nil {
			return err
		}
	}
	for _, st := range insertOrder(s.states) {
		metaID, attrsID, oldID := nullID(st.metadataID), nullID(st.attributesID), nullID(st.oldStateID)
		if st.meta != nil {
			metaID = st.meta.id
		}
		if st.attrs != nil {
			attrsID = st.attrs.id
		}
		if st.old != nil {
			oldID = st.old.id
		}
		if st.id, err = insert("INSERT INTO states (state, last_changed_ts, last_reported_ts, last_updated_ts, old_state_id, "+
			"attributes_id, origin_idx, context_id_bin, context_user_id_bin, context_parent_id_bin, metadata_id) "+
			"VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)", st.state, st.lastChanged, st.lastReported, st.lastUpdated, oldID,
			attrsID, st.originIdx, st.ctxID, st.ctxUserID, st.ctxParentID, metaID); err != nil {
			return err
		}
	}
	for _, id := range slices.Sorted(maps.Keys(s.lastReported)) {
		if _, err := tx.ExecContext(ctx, "UPDATE states SET last_reported_ts = ? WHERE state_id = ?", s.lastReported[id], id); err != nil {
			return err
		}
	}
	if s.endRun && r.runID != 0 {
		if _, err := tx.ExecContext(ctx, "UPDATE recorder_runs SET "+r.d.quote("end")+" = ? WHERE run_id = ?",
			r.d.timeValue(r.now()), r.runID); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// insertOrder is the order the ORM inserts the states in: states refer
// to their old state, so the unit of work sorts them level by level
// (sqlalchemy.util.topological.sort_as_subsets), each level in add order.
func insertOrder(states []*stateRow) []*stateRow {
	todo := slices.Clone(states)
	left := make(map[*stateRow]bool, len(states))
	for _, st := range states {
		left[st] = true
	}
	out := make([]*stateRow, 0, len(states))
	for len(todo) > 0 {
		start := len(out)
		for _, st := range todo {
			if st.old == nil || !left[st.old] {
				out = append(out, st)
			}
		}
		for _, st := range out[start:] {
			delete(left, st)
		}
		todo = slices.DeleteFunc(todo, func(st *stateRow) bool { return !left[st] })
	}
	return out
}

// nullID is a foreign key: 0 is NULL.
func nullID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

// postCommit is post_commit_pending of every manager.
func (w *writer) postCommit() {
	s := w.s
	for entityID, st := range s.pendingState {
		w.lastCommitted[entityID] = st.id
	}
	for _, m := range s.metas {
		w.metaIDs[m.entityID] = m.id
	}
	for _, t := range s.types {
		w.typeIDs[t.eventType] = t.id
	}
	for _, a := range s.attrs {
		w.attrIDs.put(a.shared, a.id)
	}
	for _, d := range s.data {
		w.dataIDs.put(d.shared, d.id)
	}
	if s.endRun {
		w.r.runID = 0
	}
	w.s = newSession()
}

// rename is update_states_metadata.
func (w *writer) rename(old, renamed string) {
	w.commit()
	if w.metadataID(renamed) != 0 {
		w.r.log.Warn(fmt.Sprintf("Cannot migrate history for entity_id `%s` to `%s` because the new entity_id is already in use",
			old, renamed), "logger", loggerEntityRegistry)
		return
	}
	if _, err := w.r.db.ExecContext(w.r.ctx, "UPDATE states_meta SET entity_id = ? WHERE entity_id = ?", renamed, old); err != nil {
		if !w.r.filterUniqueConstraintError(err, "state") {
			w.r.log.Error("Error executing query", "logger", loggerCore, "error", err)
		}
	}
	delete(w.metaIDs, old)
}

// lru is the table managers' LRU of shared text to id.
type lru struct {
	size  int
	items map[string]*lruItem
	head  lruItem // sentinel: head.next is the most recent
}

type lruItem struct {
	key        string
	id         int64
	prev, next *lruItem
}

func newLRU(size int) *lru {
	l := &lru{size: size, items: map[string]*lruItem{}}
	l.head.prev, l.head.next = &l.head, &l.head
	return l
}

func (l *lru) unlink(it *lruItem) { it.prev.next, it.next.prev = it.next, it.prev }

func (l *lru) front(it *lruItem) {
	it.prev, it.next = &l.head, l.head.next
	l.head.next.prev = it
	l.head.next = it
}

func (l *lru) get(k string) (int64, bool) {
	it, ok := l.items[k]
	if !ok {
		return 0, false
	}
	l.unlink(it)
	l.front(it)
	return it.id, true
}

func (l *lru) put(k string, id int64) {
	if it, ok := l.items[k]; ok {
		it.id = id
		l.unlink(it)
		l.front(it)
		return
	}
	it := &lruItem{key: k, id: id}
	l.items[k] = it
	l.front(it)
	for len(l.items) > l.size {
		last := l.head.prev
		l.unlink(last)
		delete(l.items, last.key)
	}
}

// evict is evict_purged: the entries of purged ids go.
func (l *lru) evict(ids map[int64]bool) {
	for k, it := range l.items {
		if ids[it.id] {
			l.unlink(it)
			delete(l.items, k)
		}
	}
}

// grow is adjust_lru_size: the size only grows.
func (l *lru) grow(n int) {
	if n > l.size {
		l.size = n
	}
}
