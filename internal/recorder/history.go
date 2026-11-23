package recorder

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// The history queries of recorder/history: the states of a period as the
// history API and a few integrations read them. They run on the
// connection pool from any goroutine (HA: the recorder's executor).

// SignificantDomains is SIGNIFICANT_DOMAINS: every state of these is
// significant, attribute changes too.
var SignificantDomains = map[string]bool{"climate": true, "device_tracker": true, "humidifier": true,
	"thermostat": true, "water_heater": true}

// NeedAttributeDomains is NEED_ATTRIBUTE_DOMAINS: minimal responses keep
// their attributes.
var NeedAttributeDomains = map[string]bool{"climate": true, "humidifier": true, "input_datetime": true,
	"thermostat": true, "water_heater": true}

// maxIDsForIndexedGroupBy is MAX_IDS_FOR_INDEXED_GROUP_BY.
const maxIDsForIndexedGroupBy = 999

// errNotReady is returned before the database is set up.
var errNotReady = errors.New("the recorder is not ready")

// HistoryQuery is get_significant_states' arguments.
type HistoryQuery struct {
	Start time.Time
	// End is end_time; zero is none.
	End                    time.Time
	EntityIDs              []string
	IncludeStartTimeState  bool
	SignificantChangesOnly bool
	MinimalResponse        bool
	NoAttributes           bool
	// Compressed is compressed_state_format (the websocket form).
	Compressed bool
}

// loadOldest is StatesManager.load_from_db.
func (r *Recorder) loadOldest() error {
	var v sql.NullFloat64
	err := r.db.QueryRowContext(r.ctx, "SELECT last_updated_ts FROM states ORDER BY last_updated_ts ASC LIMIT 1").Scan(&v)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	r.oldestMu.Lock()
	defer r.oldestMu.Unlock()
	r.oldest = nil
	if v.Valid {
		r.oldest = &v.Float64
	}
	return nil
}

// addOldest is StatesManager.add_pending's oldest_ts: the first pending
// state when there was none.
func (r *Recorder) addOldest(ts float64) {
	r.oldestMu.Lock()
	defer r.oldestMu.Unlock()
	if r.oldest == nil {
		r.oldest = &ts
	}
}

// OldestTS is states_manager.oldest_ts: the time stamp of the oldest
// state, ok false when there is none.
func (r *Recorder) OldestTS() (float64, bool) {
	r.oldestMu.Lock()
	defer r.oldestMu.Unlock()
	if r.oldest == nil {
		return 0, false
	}
	return *r.oldest, true
}

// HasStatesBefore is history's has_states_before: whether there may be
// states as old as t or older.
func (r *Recorder) HasStatesBefore(t time.Time) bool {
	oldest, ok := r.OldestTS()
	return ok && ts(t) >= oldest
}

// oldestPossible is _get_oldest_possible_ts.
func (r *Recorder) oldestPossible(t time.Time) (float64, bool) {
	oldest, ok := r.OldestTS()
	if ok && oldest < ts(t) {
		return oldest, true
	}
	return 0, false
}

// querier is a pool or a transaction.
type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// reader returns the pool for a query outside the recorder goroutine.
func (r *Recorder) reader() (*sql.DB, func(), error) {
	r.dbMu.RLock()
	if r.db == nil || r.d == nil {
		r.dbMu.RUnlock()
		return nil, nil, errNotReady
	}
	return r.db, r.dbMu.RUnlock, nil
}

func (r *Recorder) slowDependentSubquery() bool {
	m, ok := r.d.(*mysqlDialect)
	return ok && m.slowDependentSubquery
}

// metadataIDs is states_meta_manager.get_many(from_recorder=False): the
// result is keyed by the entity ids asked for (none when unknown) and by
// those the rows have, which differ in case on a case-insensitive
// collation (MariaDB).
func metadataIDs(ctx context.Context, db querier, entityIDs []string) (keys []string, ids map[string]int64, err error) {
	ids = map[string]int64{}
	seen := map[string]bool{}
	for _, e := range entityIDs {
		if !seen[e] {
			seen[e] = true
			keys = append(keys, e)
		}
	}
	for chunk := range chunks(keys, maxBindVars) {
		rows, err := db.QueryContext(ctx, "SELECT metadata_id, entity_id FROM states_meta WHERE entity_id IN ("+
			placeholders(len(chunk))+")", anys(chunk)...)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var id int64
			var e string
			if err := rows.Scan(&id, &e); err != nil {
				_ = rows.Close()
				return nil, nil, err
			}
			if !seen[e] {
				seen[e] = true
				keys = append(keys, e)
			}
			ids[e] = id
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
	}
	return keys, ids, nil
}

func chunks[T any](s []T, n int) func(func([]T) bool) {
	return func(yield func([]T) bool) {
		for len(s) > 0 {
			k := min(n, len(s))
			if !yield(s[:k]) {
				return
			}
			s = s[k:]
		}
	}
}

func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?, ", n), ", ")
}

func anys[T any](s []T) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func idArgs(ids []int64) string {
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	return strings.Join(parts, ", ")
}

// histRow is a row of the history queries (_FIELD_MAP and the optional
// columns of _row_field_indices).
type histRow struct {
	metadataID   int64
	state        *string
	lastUpdated  float64 // 0: a start time state's literal
	lastChanged  *float64
	lastReported *float64
	attrs        *string
	stateID      int64
}

// cols is _stmt_and_join_attributes's select list; start is the start time
// state variant with literal 0 times.
func cols(noAttributes, lastChanged, lastReported, start bool) string {
	c := "states.metadata_id, states.state, states.last_updated_ts"
	if start {
		c = "states.metadata_id, states.state, 0 AS last_updated_ts"
	}
	if lastChanged {
		if start {
			c += ", 0 AS last_changed_ts"
		} else {
			c += ", states.last_changed_ts"
		}
	}
	if lastReported {
		if start {
			c += ", 0 AS last_reported_ts"
		} else {
			c += ", states.last_reported_ts"
		}
	}
	if !noAttributes {
		// SHARED_ATTR_OR_LEGACY_ATTRIBUTES
		c += ", CASE WHEN (state_attributes.shared_attrs IS NULL) THEN states.attributes ELSE state_attributes.shared_attrs END AS attributes"
	}
	return c
}

// subCols is _select_from_subquery's select list.
func subCols(alias string, noAttributes, lastChanged, lastReported bool) string {
	c := alias + ".metadata_id, " + alias + ".state, " + alias + ".last_updated_ts"
	if lastChanged {
		c += ", " + alias + ".last_changed_ts"
	}
	if lastReported {
		c += ", " + alias + ".last_reported_ts"
	}
	if !noAttributes {
		c += ", " + alias + ".attributes"
	}
	return c
}

const joinAttrs = " LEFT OUTER JOIN state_attributes ON states.attributes_id = state_attributes.attributes_id"

func attrJoin(noAttributes bool) string {
	if noAttributes {
		return ""
	}
	return joinAttrs
}

// singleStartStmt is _get_single_entity_start_time_stmt.
func singleStartStmt(noAttributes, lastChanged bool) string {
	return "SELECT " + cols(noAttributes, lastChanged, false, true) + " FROM states" + attrJoin(noAttributes) +
		" WHERE states.last_updated_ts < ? AND states.metadata_id = ? ORDER BY states.last_updated_ts DESC LIMIT 1"
}

// startStmt is _get_start_time_state_stmt; args are its bind values.
func startStmt(epoch float64, single int64, ids []int64, noAttributes, lastChanged, slow bool) (string, []any) {
	if single != 0 {
		return singleStartStmt(noAttributes, lastChanged), []any{epoch, single}
	}
	in := idArgs(ids)
	if slow {
		// _get_start_time_state_for_entities_stmt_group_by
		return "SELECT " + cols(noAttributes, lastChanged, false, true) + " FROM states JOIN (SELECT states.metadata_id AS max_metadata_id, " +
				"max(states.last_updated_ts) AS max_last_updated FROM states WHERE states.last_updated_ts < ? AND states.metadata_id IN (" + in +
				") GROUP BY states.metadata_id) AS anon_1 ON states.metadata_id = anon_1.max_metadata_id AND states.last_updated_ts = " +
				"anon_1.max_last_updated" + attrJoin(noAttributes) + " WHERE states.last_updated_ts < ? AND states.metadata_id IN (" + in + ")",
			[]any{epoch, epoch}
	}
	// _get_start_time_state_for_entities_stmt_dependent_sub_query
	return "SELECT " + cols(noAttributes, lastChanged, false, true) + " FROM states_meta JOIN states ON states.last_updated_ts = " +
		"(SELECT s2.last_updated_ts FROM states AS s2 WHERE states_meta.metadata_id = s2.metadata_id AND s2.last_updated_ts < ? " +
		"ORDER BY s2.last_updated_ts DESC LIMIT 1) AND states.metadata_id = states_meta.metadata_id" + attrJoin(noAttributes) +
		" WHERE states_meta.metadata_id IN (" + in + ")", []any{epoch}
}

// significantStmt is _significant_states_stmt.
func significantStmt(startTS, endTS float64, single int64, ids, sigIDs []int64, sigOnly, noAttributes, includeStart, slow bool) (string, []any) {
	lastChanged := !sigOnly
	q := "SELECT " + cols(noAttributes, lastChanged, false, false) + " FROM states" + attrJoin(noAttributes) + " WHERE "
	var args []any
	if sigOnly {
		if len(sigIDs) > 0 {
			q += "(states.metadata_id IN (" + idArgs(sigIDs) + ") OR states.last_changed_ts = states.last_updated_ts OR states.last_changed_ts IS NULL) AND "
		} else {
			q += "(states.last_changed_ts = states.last_updated_ts OR states.last_changed_ts IS NULL) AND "
		}
	}
	q += "states.metadata_id IN (" + idArgs(ids) + ") AND states.last_updated_ts > ?"
	args = append(args, startTS)
	if endTS != 0 {
		q += " AND states.last_updated_ts < ?"
		args = append(args, endTS)
	}
	if !includeStart {
		return q + " ORDER BY states.metadata_id, states.last_updated_ts", args
	}
	sq, sargs := startStmt(startTS, single, ids, noAttributes, lastChanged, slow)
	u := "SELECT " + subCols("anon_2", noAttributes, lastChanged, false) + " FROM (" + sq + ") AS anon_2 UNION ALL SELECT " +
		subCols("anon_3", noAttributes, lastChanged, false) + " FROM (" + q + ") AS anon_3"
	return "SELECT " + subCols("anon_1", noAttributes, lastChanged, false) + " FROM (" + u + ") AS anon_1 ORDER BY anon_1.metadata_id, anon_1.last_updated_ts",
		append(sargs, args...)
}

// queryRows runs q and scans the columns cols selects.
func queryRows(ctx context.Context, db querier, q string, args []any, noAttributes, lastChanged, lastReported, stateID bool) ([]histRow, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []histRow
	for rows.Next() {
		var x histRow
		var state, attrs sql.NullString
		var lc, lr sql.NullFloat64
		var lu sql.NullFloat64
		dest := []any{&x.metadataID, &state, &lu}
		if lastChanged {
			dest = append(dest, &lc)
		}
		if lastReported {
			dest = append(dest, &lr)
		}
		if !noAttributes {
			dest = append(dest, &attrs)
		}
		if stateID {
			dest = append(dest, &x.stateID)
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		x.lastUpdated = lu.Float64
		if state.Valid {
			x.state = &state.String
		}
		if lc.Valid {
			x.lastChanged = &lc.Float64
		}
		if lr.Valid {
			x.lastReported = &lr.Float64
		}
		if attrs.Valid {
			x.attrs = &attrs.String
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// SignificantStates is get_significant_states: per entity, in the order
// asked for, its states in the period.
func (r *Recorder) SignificantStates(ctx context.Context, q HistoryQuery) (*pyval.Dict, error) {
	if len(q.EntityIDs) == 0 {
		return nil, errors.New("entity_ids must be provided")
	}
	db, done, err := r.reader()
	if err != nil {
		return nil, err
	}
	defer done()
	res, err := r.significantStates(ctx, db, q)
	if err != nil {
		return nil, err
	}
	out := pyval.NewDict()
	for _, e := range res.order {
		l := pyval.NewList()
		for _, s := range res.states[e] {
			if q.Compressed {
				l.Items = append(l.Items, s.compressed())
			} else {
				l.Items = append(l.Items, s.asDict())
			}
		}
		_ = out.Set(e, l)
	}
	return out, nil
}

// significantStates is get_significant_states_with_session.
func (r *Recorder) significantStates(ctx context.Context, db querier, q HistoryQuery) (*sortedResult, error) {
	keys, byEntity, err := metadataIDs(ctx, db, q.EntityIDs)
	if err != nil {
		return nil, err
	}
	var ids, sigIDs []int64
	for _, k := range keys {
		id, ok := byEntity[k]
		if !ok {
			continue
		}
		ids = append(ids, id)
		if q.SignificantChangesOnly && SignificantDomains[domainOf(k)] {
			sigIDs = append(sigIDs, id)
		}
	}
	if len(ids) == 0 {
		return &sortedResult{states: map[string][]*historyState{}}, nil
	}
	include := q.IncludeStartTimeState
	if include {
		if _, ok := r.oldestPossible(q.Start); !ok {
			include = false
		}
	}
	startTS := ts(q.Start)
	var endTS float64
	if !q.End.IsZero() {
		endTS = ts(q.End)
	}
	var single int64
	if len(ids) == 1 {
		single = ids[0]
	}
	slow := r.slowDependentSubquery()
	lastChanged := !q.SignificantChangesOnly
	var rows []histRow
	if !(include && slow) {
		stmt, args := significantStmt(startTS, endTS, single, ids, sigIDs, q.SignificantChangesOnly, q.NoAttributes, include, slow)
		if rows, err = queryRows(ctx, db, stmt, args, q.NoAttributes, lastChanged, false, false); err != nil {
			return nil, err
		}
	} else {
		for chunk := range chunks(ids, maxIDsForIndexedGroupBy) {
			stmt, args := significantStmt(startTS, endTS, single, chunk, sigIDs, q.SignificantChangesOnly, q.NoAttributes, include, slow)
			got, err := queryRows(ctx, db, stmt, args, q.NoAttributes, lastChanged, false, false)
			if err != nil {
				return nil, err
			}
			rows = append(rows, got...)
		}
	}
	var start *float64
	if include {
		start = &startTS
	}
	return r.sortedStates(rows, start, q.EntityIDs, byEntity, q.MinimalResponse, q.NoAttributes, false)
}

func domainOf(entityID string) string {
	d, _, _ := strings.Cut(entityID, ".")
	return d
}

// historyState is a LazyState or, with minimal_response, the state and
// time of the changes between the first and the last.
type historyState struct {
	entityID string
	state    *string
	attrs    *pyval.Dict // nil: not selected (decoded empty)
	lu       float64     // last_updated_ts or the start time
	lc, lr   *float64
	noAttrs  bool // row_to_compressed_state's no_attributes
	minimal  bool
}

func strOrEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func strOrNone(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// compressed is row_to_compressed_state (or a minimal row's {s, lu}).
func (s *historyState) compressed() *pyval.Dict {
	if s.minimal {
		return pyval.DictOf("s", strOrNone(s.state), "lu", s.lu)
	}
	d := pyval.DictOf("s", strOrNone(s.state))
	if !s.noAttrs {
		_ = d.Set("a", s.attributes())
	}
	_ = d.Set("lu", s.lu)
	if s.lc != nil && *s.lc != 0 && *s.lc != s.lu {
		_ = d.Set("lc", *s.lc)
	}
	return d
}

func (s *historyState) attributes() *pyval.Dict {
	if s.attrs == nil {
		return pyval.NewDict()
	}
	return s.attrs
}

// lastChanged is LazyState.last_changed_timestamp.
func (s *historyState) lastChanged() float64 {
	if s.lc != nil && *s.lc != 0 {
		return *s.lc
	}
	return s.lu
}

// lastReported is LazyState.last_reported_timestamp.
func (s *historyState) lastReported() float64 {
	if s.lr != nil && *s.lr != 0 {
		return *s.lr
	}
	return s.lu
}

// asDict is LazyState.as_dict (or a minimal row's {state, last_changed}).
func (s *historyState) asDict() *pyval.Dict {
	lu := core.IsoFormat(FromTS(s.lu))
	if s.minimal {
		return pyval.DictOf("state", strOrNone(s.state), "last_changed", lu)
	}
	lc := lu
	if s.lc == nil || *s.lc != s.lu {
		lc = core.IsoFormat(FromTS(s.lastChanged()))
	}
	return pyval.DictOf("entity_id", s.entityID, "state", strOrEmpty(s.state), "attributes", s.attributes(),
		"last_changed", lc, "last_updated", lu)
}

// coreState is the LazyState as a State (its context is empty).
func (s *historyState) coreState() *core.State {
	st, err := core.NewState(s.entityID, strOrEmpty(s.state), s.attributes(), FromTS(s.lastChanged()),
		FromTS(s.lastReported()), FromTS(s.lu), &core.Context{}, time.Time{})
	if err != nil {
		// A row of an entity id the state machine refuses.
		st = &core.State{EntityID: s.entityID, State: strOrEmpty(s.state), Attributes: s.attributes(),
			LastChanged: FromTS(s.lastChanged()), LastUpdated: FromTS(s.lu), Context: &core.Context{}}
		st.Domain, st.ObjectID, _ = strings.Cut(s.entityID, ".")
	}
	return st
}

// FromTS is dt_util.utc_from_timestamp.
func FromTS(f float64) time.Time {
	sec, frac := math.Modf(f)
	us := math.RoundToEven(frac * 1e6)
	return time.Unix(int64(sec), int64(us)*1000).UTC()
}

type sortedResult struct {
	order  []string
	states map[string][]*historyState
}

// sortedStates is _sorted_states_to_dict: rows sorted by entity and time
// to states per entity, the empty ones left out.
func (r *Recorder) sortedStates(rows []histRow, start *float64, entityIDs []string, byEntity map[string]int64,
	minimal, noAttributes, descending bool) (*sortedResult, error) {
	res := &sortedResult{states: map[string][]*historyState{}}
	for _, e := range entityIDs {
		if _, ok := res.states[e]; !ok {
			res.order = append(res.order, e)
			res.states[e] = nil
		}
	}
	byID := map[int64]string{}
	for e, id := range byEntity {
		byID[id] = e
	}
	type group struct {
		id   int64
		rows []histRow
	}
	var groups []group
	if len(entityIDs) == 1 {
		id, ok := byEntity[entityIDs[0]]
		if !ok {
			// The assert of the single entity path: the entity is known
			// only under another case.
			return nil, errors.New("metadata_id is None")
		}
		groups = []group{{id, rows}}
	} else {
		for _, row := range rows {
			if n := len(groups); n > 0 && groups[n-1].id == row.metadataID {
				groups[n-1].rows = append(groups[n-1].rows, row)
			} else {
				groups = append(groups, group{row.metadataID, []histRow{row}})
			}
		}
	}
	for _, g := range groups {
		entityID := byID[g.id]
		if _, ok := res.states[entityID]; !ok {
			return nil, fmt.Errorf("KeyError: %q", entityID)
		}
		cache := map[string]*pyval.Dict{}
		lazy := func(row histRow, noAttrs bool) *historyState {
			s := &historyState{entityID: entityID, state: row.state, lu: row.lastUpdated, lc: row.lastChanged,
				lr: row.lastReported, noAttrs: noAttrs}
			if s.lu == 0 && start != nil {
				s.lu = *start
			}
			s.attrs = r.decodeAttrs(row.attrs, cache)
			return s
		}
		if !minimal || NeedAttributeDomains[domainOf(entityID)] {
			for _, row := range g.rows {
				res.states[entityID] = append(res.states[entityID], lazy(row, false))
			}
			continue
		}
		list := res.states[entityID]
		rest := g.rows
		var prev *string
		if len(list) == 0 {
			if len(rest) == 0 {
				continue
			}
			list = append(list, lazy(rest[0], noAttributes))
			prev, rest = rest[0].state, rest[1:]
		}
		for _, row := range rest {
			if !sameState(row.state, prev) {
				prev = row.state
				list = append(list, &historyState{entityID: entityID, state: row.state, lu: row.lastUpdated, minimal: true})
			}
		}
		res.states[entityID] = list
	}
	if descending {
		for _, l := range res.states {
			for i, j := 0, len(l)-1; i < j; i, j = i+1, j-1 {
				l[i], l[j] = l[j], l[i]
			}
		}
	}
	order := res.order[:0]
	for _, e := range res.order {
		if len(res.states[e]) > 0 {
			order = append(order, e)
		}
	}
	res.order = order
	return res, nil
}

func sameState(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// decodeAttrs is decode_attributes_from_source.
func (r *Recorder) decodeAttrs(src *string, cache map[string]*pyval.Dict) *pyval.Dict {
	if src == nil || *src == "" || *src == "{}" {
		return pyval.NewDict()
	}
	if d, ok := cache[*src]; ok {
		return d
	}
	v, err := pyval.FromJSON([]byte(*src))
	d, ok := v.(*pyval.Dict)
	if err != nil || !ok {
		r.log.Error("Error converting row to state attributes: "+*src, "logger", "homeassistant.components.recorder.models.state_attributes")
		d = pyval.NewDict()
	}
	cache[*src] = d
	return d
}

// StateChangesDuringPeriod is state_changes_during_period: the changes of
// one entity in the period (limit 0: all), oldest first unless descending.
func (r *Recorder) StateChangesDuringPeriod(ctx context.Context, start, end time.Time, entityID string, noAttributes,
	descending bool, limit int, includeStart bool) (map[string][]*core.State, error) {
	if entityID == "" {
		return nil, errors.New("entity_id must be provided")
	}
	db, done, err := r.reader()
	if err != nil {
		return nil, err
	}
	defer done()
	_, byEntity, err := metadataIDs(ctx, db, []string{entityID})
	if err != nil {
		return nil, err
	}
	id, ok := byEntity[entityID]
	if !ok {
		return map[string][]*core.State{}, nil
	}
	lower := strings.ToLower(entityID)
	if includeStart {
		if _, ok := r.oldestPossible(start); !ok {
			includeStart = false
		}
	}
	startTS := ts(start)
	var endTS float64
	if !end.IsZero() {
		endTS = ts(end)
	}
	// _state_changed_during_period_stmt
	q := "SELECT " + cols(noAttributes, false, true, false) + ", states.state_id FROM states" + attrJoin(noAttributes) +
		" WHERE (states.last_changed_ts = states.last_updated_ts OR states.last_changed_ts IS NULL) AND states.last_updated_ts > ?" +
		" AND states.metadata_id = ?"
	args := []any{startTS, id}
	if endTS != 0 {
		q += " AND states.last_updated_ts < ?"
		args = append(args, endTS)
	}
	lim := ""
	if limit > 0 {
		lim = fmt.Sprintf(" LIMIT %d", limit)
	}
	if descending && limit > 0 {
		q = "SELECT anon_1.* FROM (" + q + " ORDER BY states.last_updated_ts DESC, states.state_id DESC" + lim +
			") AS anon_1 ORDER BY anon_1.last_updated_ts, anon_1.state_id"
	} else {
		q += " ORDER BY states.metadata_id, states.last_updated_ts, states.state_id" + lim
	}
	if includeStart {
		sq := "SELECT " + cols(noAttributes, false, true, true) + ", states.state_id FROM states" + attrJoin(noAttributes) +
			" WHERE states.last_updated_ts < ? AND states.metadata_id = ? ORDER BY states.last_updated_ts DESC, states.state_id DESC LIMIT 1"
		q = "SELECT " + subCols("anon_1", noAttributes, false, true) + " FROM (SELECT anon_2.* FROM (" + sq +
			") AS anon_2 UNION ALL SELECT anon_3.* FROM (" + q + ") AS anon_3) AS anon_1 ORDER BY anon_1.last_updated_ts, anon_1.state_id"
		args = append([]any{startTS, id}, args...)
	}
	rows, err := queryRows(ctx, db, q, args, noAttributes, false, true, !includeStart)
	if err != nil {
		return nil, err
	}
	var st *float64
	if includeStart {
		st = &startTS
	}
	// HA keys the id by the entity id given and looks it up lower case.
	res, err := r.sortedStates(rows, st, []string{lower}, map[string]int64{entityID: id}, false, noAttributes, descending)
	if err != nil {
		return nil, err
	}
	return res.coreStates(), nil
}

func (res *sortedResult) coreStates() map[string][]*core.State {
	out := map[string][]*core.State{}
	for _, e := range res.order {
		for _, s := range res.states[e] {
			out[e] = append(out[e], s.coreState())
		}
	}
	return out
}

// LastStateChanges is get_last_state_changes: the last n states of the
// entity, oldest first.
func (r *Recorder) LastStateChanges(ctx context.Context, n int, entityID string) (map[string][]*core.State, error) {
	db, done, err := r.reader()
	if err != nil {
		return nil, err
	}
	defer done()
	lower := strings.ToLower(entityID)
	_, byEntity, err := metadataIDs(ctx, db, []string{entityID})
	if err != nil {
		return nil, err
	}
	id, ok := byEntity[entityID]
	if !ok {
		return map[string][]*core.State{}, nil
	}
	var q string
	var args []any
	if n == 1 {
		// _get_last_state_changes_single_stmt
		q = "SELECT " + cols(false, false, false, false) + " FROM states JOIN (SELECT states.metadata_id AS max_metadata_id, " +
			"max(states.last_updated_ts) AS max_last_updated FROM states WHERE states.metadata_id = ? GROUP BY states.metadata_id) " +
			"AS anon_1 ON states.metadata_id = anon_1.max_metadata_id AND states.last_updated_ts = anon_1.max_last_updated" + joinAttrs +
			" ORDER BY states.state_id DESC"
		args = []any{id}
	} else {
		// _get_last_state_changes_multiple_stmt: the newest n by
		// last_updated_ts, newest state_id first.
		q = "SELECT " + cols(false, false, true, false) + " FROM states" + joinAttrs + " WHERE states.state_id IN (SELECT anon_1.state_id FROM " +
			"(SELECT states.state_id AS state_id FROM states WHERE states.metadata_id = ? ORDER BY states.last_updated_ts DESC LIMIT ?) AS anon_1) " +
			"ORDER BY states.state_id DESC"
		args = []any{id, n}
	}
	rows, err := queryRows(ctx, db, q, args, false, false, n > 1, false)
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	res, err := r.sortedStates(rows, nil, []string{lower}, map[string]int64{lower: id}, false, false, false)
	if err != nil {
		return nil, err
	}
	return res.coreStates(), nil
}
