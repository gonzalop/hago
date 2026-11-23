package recorder

import (
	"context"
	"database/sql"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/entityfilter"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/ulid"
)

// The logbook queries of logbook/queries: events and state changes of a
// period as rows of one shape (queries/common.py's columns), plus the
// rows sharing their contexts. They run on the connection pool from any
// goroutine (HA: the recorder's executor).

// LogbookRow is a row of the logbook queries. A nil EventType is a state
// change (PSEUDO_EVENT_STATE_CHANGED).
type LogbookRow struct {
	RowID           int64 // 0: NULL
	EventType       *string
	EventData       *string
	TimeFired       *float64
	ContextID       []byte
	ContextUserID   []byte
	ContextParentID []byte
	State           *string
	EntityID        *string
	Icon            *string
	Attributes      *string
	ContextOnly     bool
}

// LogbookQuery is statement_for_request's (and action_calls_stmt's)
// arguments.
type LogbookQuery struct {
	Start, End time.Time
	EventTypes []string
	EntityIDs  []string
	DeviceIDs  []string
	// ContextID limits an unfiltered query to one context.
	ContextID string
	// ActionCalls is action_calls_stmt: the call_service events and the
	// rows of their contexts and parent contexts.
	ActionCalls bool
	// Filter is the logbook's sqlalchemy filter (nil: none).
	Filter *entityfilter.Config
}

// lbSQL builds one statement: its text and its bind values in order.
type lbSQL struct {
	my   bool // MySQL/MariaDB
	b    strings.Builder
	args []any
}

func (q *lbSQL) w(s ...string) {
	for _, x := range s {
		q.b.WriteString(x)
	}
}

func (q *lbSQL) arg(v any) string {
	q.args = append(q.args, v)
	return "?"
}

func (q *lbSQL) text(x string) string {
	if q.my {
		return "CAST(" + x + " AS CHAR)"
	}
	return "CAST(" + x + " AS TEXT)"
}

// jsonKey is JSONLiteral column["key"]: JSON_EXTRACT, which SQLite's
// dialect wraps in JSON_QUOTE.
func (q *lbSQL) jsonKey(col, key string) string {
	e := "JSON_EXTRACT(" + q.text(col) + `, '$."` + key + `"')`
	if q.my {
		return e
	}
	return "JSON_QUOTE(" + e + ")"
}

// jsonStr is JSON column["key"].as_string().
func (q *lbSQL) jsonStr(col, key string) string {
	e := "JSON_EXTRACT(" + q.text(col) + `, '$."` + key + `"')`
	if q.my {
		return "CASE " + e + " WHEN 'null' THEN NULL ELSE JSON_UNQUOTE(" + e + ") END"
	}
	return "CAST(" + e + " AS VARCHAR)"
}

func (q *lbSQL) hint(index string) string {
	if q.my {
		return " FORCE INDEX (" + index + ")"
	}
	return ""
}

const (
	sharedData = "event_data.shared_data"
	legacyData = "events.event_data"
)

func (q *lbSQL) entityInEvent() string    { return q.jsonKey(sharedData, "entity_id") }
func (q *lbSQL) oldEntityInEvent() string { return q.jsonKey(legacyData, "entity_id") }
func (q *lbSQL) deviceInEvent() string    { return q.jsonKey(sharedData, "device_id") }

func (q *lbSQL) in(col string, vals []string) string {
	if len(vals) == 0 {
		return "1 != 1"
	}
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = q.arg(v)
	}
	return col + " IN (" + strings.Join(parts, ", ") + ")"
}

func intIn(col string, ids []int64) string {
	if len(ids) == 0 {
		return "1 != 1"
	}
	return col + " IN (" + idArgs(ids) + ")"
}

const eventCols = "events.event_id AS row_id, event_types.event_type AS event_type, " +
	"CASE WHEN (event_data.shared_data IS NULL) THEN events.event_data ELSE event_data.shared_data END AS event_data, " +
	"events.time_fired_ts AS time_fired_ts, events.context_id_bin AS context_id_bin, " +
	"events.context_user_id_bin AS context_user_id_bin, events.context_parent_id_bin AS context_parent_id_bin"

const emptyStateCols = "NULL AS state, NULL AS entity_id, NULL AS icon, NULL AS attributes"

const stateEventCols = "states.state_id AS row_id, NULL AS event_type, NULL AS event_data, " +
	"states.last_updated_ts AS time_fired_ts, states.context_id_bin AS context_id_bin, " +
	"states.context_user_id_bin AS context_user_id_bin, states.context_parent_id_bin AS context_parent_id_bin"

const stateContextOnlyCols = "states.state AS state, states_meta.entity_id AS entity_id, NULL AS icon, NULL AS attributes"

const eventJoins = " LEFT OUTER JOIN event_types ON events.event_type_id = event_types.event_type_id" +
	" LEFT OUTER JOIN event_data ON events.data_id = event_data.data_id"

func (q *lbSQL) stateCols() string {
	return "states.state AS state, states_meta.entity_id AS entity_id, CASE WHEN (" +
		q.jsonKey("state_attributes.shared_attrs", "icon") + " IS NULL) THEN " + q.jsonStr("states.attributes", "icon") +
		" ELSE " + q.jsonStr("state_attributes.shared_attrs", "icon") + " END AS icon, " +
		"CASE WHEN (state_attributes.shared_attrs IS NULL) THEN states.attributes ELSE state_attributes.shared_attrs END AS attributes"
}

// eventsWithoutStates is select_events_without_states (extra: more
// criteria, nil none; a func so its bind values follow the times').
func (q *lbSQL) eventsWithoutStates(start, end float64, typeIDs []int64, extra func() string) {
	q.w("SELECT ", eventCols, ", ", emptyStateCols, ", NULL AS context_only FROM events", eventJoins,
		" WHERE events.time_fired_ts > ", q.arg(start), " AND events.time_fired_ts < ", q.arg(end), " AND ",
		intIn("events.event_type_id", typeIDs))
	if extra != nil {
		q.w(" AND ", extra())
	}
}

// states is select_states + apply_states_filters (hint: the MySQL index
// to force, extra: more criteria).
func (q *lbSQL) states(start, end float64, hint, extra string) {
	h := ""
	if hint != "" {
		h = q.hint(hint)
	}
	q.w("SELECT ", stateEventCols, ", ", q.stateCols(), ", NULL AS context_only FROM states", h,
		" LEFT OUTER JOIN states AS old_state ON states.old_state_id = old_state.state_id",
		" LEFT OUTER JOIN state_attributes ON states.attributes_id = state_attributes.attributes_id",
		" LEFT OUTER JOIN states_meta ON states.metadata_id = states_meta.metadata_id",
		" WHERE states.last_updated_ts > ", q.arg(start), " AND states.last_updated_ts < ", q.arg(end),
		" AND old_state.state_id IS NOT NULL AND states.state != old_state.state AND states.state IS NOT NULL",
		// _not_continuous_entity_matcher
		" AND ((states_meta.entity_id NOT LIKE 'proximity.%' AND states_meta.entity_id NOT LIKE 'counter.%'",
		" AND states_meta.entity_id NOT LIKE 'image.%' AND states_meta.entity_id NOT LIKE 'sensor.%')",
		" OR ((states_meta.entity_id LIKE 'sensor.%') AND (state_attributes.shared_attrs NOT LIKE '%\"unit_of_measurement\":%'",
		" OR states.attributes NOT LIKE '%\"unit_of_measurement\":%')))",
		" AND (states.last_updated_ts = states.last_changed_ts OR states.last_changed_ts IS NULL)")
	if extra != "" {
		q.w(" AND ", extra)
	}
}

// contextUnion is the context-only rows of the context ids in the CTE
// anon_1 (select_events_context_only, select_states_context_only).
func (q *lbSQL) contextUnion() {
	q.w(" UNION ALL SELECT ", eventCols, ", ", emptyStateCols, ", '1' AS context_only FROM anon_1 LEFT OUTER JOIN events",
		q.hint("ix_events_context_id_bin"), " ON anon_1.context_id_bin = events.context_id_bin", eventJoins,
		" UNION ALL SELECT ", stateEventCols, ", ", stateContextOnlyCols, ", '1' AS context_only FROM anon_1 LEFT OUTER JOIN states",
		q.hint("ix_states_context_id_bin"), " ON anon_1.context_id_bin = states.context_id_bin",
		" LEFT OUTER JOIN states_meta ON states.metadata_id = states_meta.metadata_id")
}

// eventContextIDs is select_events_context_id_subquery.
func (q *lbSQL) eventContextIDs(start, end float64, typeIDs []int64, extra func() string) {
	q.w("SELECT events.context_id_bin AS context_id_bin FROM events", eventJoins, " WHERE events.time_fired_ts > ", q.arg(start),
		" AND events.time_fired_ts < ", q.arg(end), " AND ", intIn("events.event_type_id", typeIDs))
	if extra != nil {
		q.w(" AND ", extra())
	}
}

func (q *lbSQL) stateContextIDs(start, end float64, metaIDs []int64) {
	q.w(" UNION ALL SELECT states.context_id_bin AS context_id_bin FROM states", q.hint("ix_states_metadata_id_last_updated_ts"),
		" WHERE states.last_updated_ts > ", q.arg(start), " AND states.last_updated_ts < ", q.arg(end), " AND ",
		intIn("states.metadata_id", metaIDs))
}

func jsonQuoted(ids []string) []string {
	out := make([]string, len(ids))
	for i, id := range ids {
		b, _ := pyval.Orjson(id)
		out[i] = string(b)
	}
	return out
}

// entityMatcher is apply_event_entity_id_matchers.
func (q *lbSQL) entityMatcher(ids []string) string {
	e, o := q.entityInEvent(), q.oldEntityInEvent()
	return e + " IS NOT NULL AND " + q.in(q.text(e), ids) + " OR " + o + " IS NOT NULL AND " + q.in(q.text(o), ids)
}

// deviceMatcher is apply_event_device_id_matchers.
func (q *lbSQL) deviceMatcher(ids []string) string {
	d := q.deviceInEvent()
	return d + " IS NOT NULL AND " + q.in(q.text(d), ids)
}

// build is statement_for_request (or action_calls_stmt).
func (q *lbSQL) build(lq LogbookQuery, typeIDs, metaIDs []int64) {
	start, end := ts(lq.Start), ts(lq.End)
	switch {
	case lq.ActionCalls:
		q.w("WITH anon_1 AS (SELECT anon_2.context_id_bin AS context_id_bin FROM (")
		q.eventContextIDs(start, end, typeIDs, nil)
		q.w(" UNION ALL SELECT events.context_parent_id_bin AS context_id_bin FROM events WHERE events.time_fired_ts > ", q.arg(start),
			" AND events.time_fired_ts < ", q.arg(end), " AND ", intIn("events.event_type_id", typeIDs),
			" AND events.context_parent_id_bin IS NOT NULL) AS anon_2 GROUP BY anon_2.context_id_bin) ")
		q.eventsWithoutStates(start, end, typeIDs, nil)
		q.contextUnion()
	case len(lq.EntityIDs) == 0 && len(lq.DeviceIDs) == 0:
		// all_stmt
		// ulid_to_bytes_or_none: an invalid context id is none.
		ctxID, hasCtx := ulid.ToBytes(lq.ContextID)
		switch {
		case hasCtx:
			q.eventsWithoutStates(start, end, typeIDs, func() string { return "events.context_id_bin = " + q.arg(ctxID) })
			q.w(" UNION ALL ")
			q.states(start, end, "", "")
			q.w(" AND states.context_id_bin = ", q.arg(ctxID))
		case lq.Filter != nil:
			ev := q.eventsFilter(*lq.Filter)
			q.eventsWithoutStates(start, end, typeIDs, nil)
			q.w(" AND ", ev.sql)
			q.args = append(q.args, ev.args...)
			q.w(" UNION ALL ")
			q.states(start, end, "ix_states_last_updated_ts", "")
			st := q.statesFilter(*lq.Filter)
			q.w(" AND ", st.sql)
			q.args = append(q.args, st.args...)
		default:
			q.eventsWithoutStates(start, end, typeIDs, nil)
			q.w(" UNION ALL ")
			q.states(start, end, "ix_states_last_updated_ts", "")
		}
	default:
		ents, devs := jsonQuoted(lq.EntityIDs), jsonQuoted(lq.DeviceIDs)
		matcher := func() string {
			switch {
			case len(ents) > 0 && len(devs) > 0:
				return "(" + q.entityMatcher(ents) + " OR " + q.deviceMatcher(devs) + ")"
			case len(ents) > 0:
				return "(" + q.entityMatcher(ents) + ")"
			default:
				return q.deviceMatcher(devs)
			}
		}
		q.w("WITH anon_1 AS (SELECT anon_2.context_id_bin AS context_id_bin FROM (")
		q.eventContextIDs(start, end, typeIDs, matcher)
		if len(ents) > 0 {
			q.stateContextIDs(start, end, metaIDs)
		}
		q.w(") AS anon_2 GROUP BY anon_2.context_id_bin) ")
		q.eventsWithoutStates(start, end, typeIDs, matcher)
		if len(ents) > 0 {
			// states_select_for_entity_ids
			q.w(" UNION ALL ")
			q.states(start, end, "ix_states_metadata_id_last_updated_ts", intIn("states.metadata_id", metaIDs))
		}
		q.contextUnion()
	}
	q.w(" ORDER BY time_fired_ts")
}

// boolSQL is a criterion: SQL text with its bind values, or a constant
// SQLAlchemy folds (or_(False), and the and/or/not of constants).
type boolSQL struct {
	sql   string
	args  []any
	konst int // 0: sql, 1: true, -1: false
}

var (
	sqlTrue  = boolSQL{konst: 1}
	sqlFalse = boolSQL{konst: -1}
)

func sqlOr(xs ...boolSQL) boolSQL {
	var parts []boolSQL
	for _, x := range xs {
		switch x.konst {
		case 1:
			return sqlTrue
		case 0:
			parts = append(parts, x)
		}
	}
	return joinSQL(parts, " OR ", sqlFalse)
}

func sqlAnd(xs ...boolSQL) boolSQL {
	var parts []boolSQL
	for _, x := range xs {
		switch x.konst {
		case -1:
			return sqlFalse
		case 0:
			parts = append(parts, x)
		}
	}
	return joinSQL(parts, " AND ", sqlTrue)
}

func joinSQL(parts []boolSQL, op string, empty boolSQL) boolSQL {
	switch len(parts) {
	case 0:
		return empty
	case 1:
		return parts[0]
	}
	var out boolSQL
	s := make([]string, len(parts))
	for i, p := range parts {
		s[i] = p.sql
		out.args = append(out.args, p.args...)
	}
	out.sql = "(" + strings.Join(s, op) + ")"
	return out
}

func sqlNot(x boolSQL) boolSQL {
	if x.konst != 0 {
		return boolSQL{konst: -x.konst}
	}
	return boolSQL{sql: "NOT " + x.sql, args: x.args}
}

// globToSQL is GLOB_TO_SQL_CHARS.
var globToSQL = strings.NewReplacer("*", "%", "?", "_", "%", `\%`, "_", `\_`, `\`, `\\`)

// filterFor is Filters._generate_filter_for_columns.
func (q *lbSQL) filterFor(f entityfilter.Config, cols []string, enc func(string) string) boolSQL {
	match := func(col, op string, v string, escape bool) boolSQL {
		s := "(" + col + " IS NOT NULL AND " + q.text(col) + " " + op + " ?"
		if escape {
			if q.my {
				s += ` ESCAPE '\\'`
			} else {
				s += ` ESCAPE '\'`
			}
		}
		return boolSQL{sql: s + ")", args: []any{v}}
	}
	entities := func(ids []string) boolSQL {
		if len(ids) == 0 {
			return sqlFalse
		}
		var ms []boolSQL
		for _, col := range cols {
			ph := make([]string, len(ids))
			args := make([]any, len(ids))
			for i, id := range ids {
				ph[i], args[i] = "?", enc(id)
			}
			ms = append(ms, boolSQL{sql: "(" + col + " IS NOT NULL AND " + q.text(col) + " IN (" + strings.Join(ph, ", ") + "))",
				args: args})
		}
		return sqlOr(ms...)
	}
	domains := func(ds []string) boolSQL {
		var ms []boolSQL
		for _, d := range ds {
			for _, col := range cols {
				ms = append(ms, match(col, "LIKE", enc(d+".%"), false))
			}
		}
		return sqlOr(ms...)
	}
	globs := func(gs []string) boolSQL {
		var ms []boolSQL
		for _, g := range gs {
			for _, col := range cols {
				ms = append(ms, match(col, "LIKE", globToSQL.Replace(enc(g)), true))
			}
		}
		return sqlOr(ms...)
	}
	iDomains, iEntities, iGlobs := domains(f.IncludeDomains), entities(f.IncludeEntities), globs(f.IncludeGlobs)
	eDomains, eEntities, eGlobs := domains(f.ExcludeDomains), entities(f.ExcludeEntities), globs(f.ExcludeGlobs)
	haveInclude := len(f.IncludeDomains)+len(f.IncludeEntities)+len(f.IncludeGlobs) > 0
	haveExclude := len(f.ExcludeDomains)+len(f.ExcludeEntities)+len(f.ExcludeGlobs) > 0
	switch {
	case haveInclude && !haveExclude:
		return sqlOr(iDomains, iEntities, iGlobs)
	case !haveInclude && haveExclude:
		return sqlNot(sqlOr(eDomains, eEntities, eGlobs))
	case len(f.IncludeDomains) > 0 || len(f.IncludeGlobs) > 0:
		return sqlOr(iEntities, sqlAnd(sqlNot(eEntities), sqlOr(iGlobs, sqlAnd(sqlNot(eGlobs), iDomains))))
	case len(f.ExcludeDomains) > 0 || len(f.ExcludeGlobs) > 0:
		return sqlOr(sqlNot(sqlOr(eDomains, eEntities, eGlobs)), iEntities)
	default:
		return iEntities
	}
}

func jsonDumps(s string) string {
	b, _ := pyval.Orjson(s)
	return string(b)
}

// eventsFilter is Filters.events_entity_filter.
func (q *lbSQL) eventsFilter(f entityfilter.Config) boolSQL {
	e, o := q.entityInEvent(), q.oldEntityInEvent()
	empty := boolSQL{sql: "((" + e + " = 'null' OR " + e + " IS NULL) AND (" + o + " = 'null' OR " + o + " IS NULL))"}
	return wrap(sqlOr(empty, q.filterFor(f, []string{e, o}, jsonDumps)))
}

// statesFilter is Filters.states_metadata_entity_filter.
func (q *lbSQL) statesFilter(f entityfilter.Config) boolSQL {
	return wrap(q.filterFor(f, []string{"states_meta.entity_id"}, func(s string) string { return s }))
}

// wrap makes a folded constant a criterion.
func wrap(x boolSQL) boolSQL {
	switch x.konst {
	case 1:
		return boolSQL{sql: "1 = 1"}
	case -1:
		return boolSQL{sql: "1 != 1"}
	}
	return x
}

// FilterHasConfig is Filters.has_config.
func FilterHasConfig(f entityfilter.Config) bool {
	return len(f.IncludeDomains)+len(f.IncludeEntities)+len(f.IncludeGlobs)+len(f.ExcludeDomains)+len(f.ExcludeEntities)+
		len(f.ExcludeGlobs) > 0
}

// eventTypeIDs is event_type_manager.get_many for the reader: the ids of
// the event types the database knows.
func eventTypeIDs(ctx context.Context, db *sql.DB, types []string) ([]int64, error) {
	var out []int64
	for chunk := range chunks(types, maxBindVars) {
		rows, err := db.QueryContext(ctx, "SELECT event_type_id, event_type FROM event_types WHERE event_type IN ("+
			placeholders(len(chunk))+")", anys(chunk)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var t string
			if err := rows.Scan(&id, &t); err != nil {
				_ = rows.Close()
				return nil, err
			}
			out = append(out, id)
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// LogbookRows runs the logbook statement of q (EventProcessor.get_events'
// query), oldest first.
func (r *Recorder) LogbookRows(ctx context.Context, lq LogbookQuery) ([]LogbookRow, error) {
	db, done, err := r.reader()
	if err != nil {
		return nil, err
	}
	defer done()
	var metaIDs []int64
	if len(lq.EntityIDs) > 0 {
		_, byEntity, err := metadataIDs(ctx, db, lq.EntityIDs)
		if err != nil {
			return nil, err
		}
		for _, id := range byEntity {
			metaIDs = append(metaIDs, id)
		}
	}
	typeIDs, err := eventTypeIDs(ctx, db, lq.EventTypes)
	if err != nil {
		return nil, err
	}
	if lq.Filter != nil && !FilterHasConfig(*lq.Filter) {
		lq.Filter = nil
	}
	q := &lbSQL{my: r.d.name() != "sqlite"}
	q.build(lq, typeIDs, metaIDs)
	rows, err := db.QueryContext(ctx, q.b.String(), q.args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []LogbookRow
	for rows.Next() {
		var x LogbookRow
		var rowID sql.NullInt64
		var typ, data, state, entityID, icon, attrs, only sql.NullString
		var tf sql.NullFloat64
		if err := rows.Scan(&rowID, &typ, &data, &tf, &x.ContextID, &x.ContextUserID, &x.ContextParentID, &state, &entityID,
			&icon, &attrs, &only); err != nil {
			return nil, err
		}
		x.RowID = rowID.Int64
		x.EventType, x.EventData, x.State, x.EntityID, x.Icon, x.Attributes = nullStr(typ), nullStr(data), nullStr(state),
			nullStr(entityID), nullStr(icon), nullStr(attrs)
		if tf.Valid {
			x.TimeFired = &tf.Float64
		}
		x.ContextOnly = only.Valid && only.String != ""
		out = append(out, x)
	}
	return out, rows.Err()
}

func nullStr(s sql.NullString) *string {
	if !s.Valid {
		return nil
	}
	return &s.String
}

// ContextUserIDs is select_context_user_ids_for_context_ids over chunks
// (_fetch_parent_user_ids): the user id of each context id that has one,
// keyed by the context id's bytes.
func (r *Recorder) ContextUserIDs(ctx context.Context, ids [][]byte) (map[string][]byte, error) {
	db, done, err := r.reader()
	if err != nil {
		return nil, err
	}
	defer done()
	out := map[string][]byte{}
	for chunk := range chunks(ids, maxBindVars/2) {
		ph := placeholders(len(chunk))
		args := append(anys(chunk), anys(chunk)...)
		rows, err := db.QueryContext(ctx, "SELECT events.context_id_bin, events.context_user_id_bin FROM events WHERE "+
			"events.context_id_bin IN ("+ph+") AND events.context_user_id_bin IS NOT NULL UNION ALL SELECT states.context_id_bin, "+
			"states.context_user_id_bin FROM states WHERE states.context_id_bin IN ("+ph+") AND states.context_user_id_bin IS NOT NULL",
			args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, user []byte
			if err := rows.Scan(&id, &user); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if id != nil && user != nil {
				out[string(id)] = user
			}
		}
		_ = rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
