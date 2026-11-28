package recorder

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// TableUsage is the space used by one table, including its indexes.
type TableUsage struct {
	Table string
	Bytes int64
}

// EntityUsage is the estimated space the states and attributes of one entity use.
type EntityUsage struct {
	EntityID        *string
	States          int64
	StatesBytes     *int64
	AttributesBytes *int64
}

// StatisticUsage is the estimated space one statistic uses.
type StatisticUsage struct {
	StatisticID              *string
	Source                   *string
	Statistics               int64
	StatisticsShortTerm      int64
	StatisticsBytes          *int64
	StatisticsShortTermBytes *int64
}

// DatabaseUsage is the report returned by recorder/database_usage.
type DatabaseUsage struct {
	GeneratedAt time.Time
	Duration    float64
	TotalBytes  int64
	FreeBytes   *int64
	WALBytes    *int64
	Tables      []TableUsage // nil when engine cannot report per-table sizes
	Entities    []EntityUsage
	Statistics  []StatisticUsage
}

// ToDict serializes DatabaseUsage to the websocket payload format.
func (u *DatabaseUsage) ToDict() *pyval.Dict {
	d := pyval.NewDict()
	_ = d.Set("generated_at", u.GeneratedAt)
	_ = d.Set("duration", u.Duration)
	_ = d.Set("total_bytes", u.TotalBytes)
	_ = d.Set("free_bytes", optInt64(u.FreeBytes))
	_ = d.Set("wal_bytes", optInt64(u.WALBytes))
	if u.Tables == nil {
		_ = d.Set("tables", nil)
	} else {
		tables := make([]any, len(u.Tables))
		for i, t := range u.Tables {
			td := pyval.NewDict()
			_ = td.Set("table", t.Table)
			_ = td.Set("bytes", t.Bytes)
			tables[i] = td
		}
		_ = d.Set("tables", pyval.NewList(tables...))
	}
	entities := make([]any, len(u.Entities))
	for i, e := range u.Entities {
		ed := pyval.NewDict()
		_ = ed.Set("entity_id", optStr(e.EntityID))
		_ = ed.Set("states", e.States)
		_ = ed.Set("states_bytes", optInt64(e.StatesBytes))
		_ = ed.Set("attributes_bytes", optInt64(e.AttributesBytes))
		entities[i] = ed
	}
	_ = d.Set("entities", pyval.NewList(entities...))
	stats := make([]any, len(u.Statistics))
	for i, s := range u.Statistics {
		sd := pyval.NewDict()
		_ = sd.Set("statistic_id", optStr(s.StatisticID))
		_ = sd.Set("source", optStr(s.Source))
		_ = sd.Set("statistics", s.Statistics)
		_ = sd.Set("statistics_short_term", s.StatisticsShortTerm)
		_ = sd.Set("statistics_bytes", optInt64(s.StatisticsBytes))
		_ = sd.Set("statistics_short_term_bytes", optInt64(s.StatisticsShortTermBytes))
		stats[i] = sd
	}
	_ = d.Set("statistics", pyval.NewList(stats...))
	return d
}

func optInt64(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

func optStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

const sqliteDBStatQuery = `SELECT m.tbl_name, SUM(d.pgsize)
FROM dbstat AS d
JOIN sqlite_master AS m ON m.name = d.name
WHERE d.aggregate = TRUE
GROUP BY m.tbl_name`

// DatabaseUsage reports how much space entities and statistics use in the
// recorder database (recorder/database_usage.py:get_database_usage).
func (r *Recorder) DatabaseUsage(ctx context.Context) (*DatabaseUsage, error) {
	started := r.now()

	r.dbMu.RLock()
	defer r.dbMu.RUnlock()
	if !r.ok || r.db == nil || r.d == nil {
		return nil, errors.New("recorder database is not ready")
	}

	dialectName := r.d.name()
	txOpts := &sql.TxOptions{ReadOnly: true}
	if dialectName == "mysql" {
		txOpts.Isolation = sql.LevelRepeatableRead
	}
	tx, err := r.db.BeginTx(ctx, txOpts)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	states, err := queryNullIntCounts(ctx, tx, `SELECT metadata_id, COUNT(*) FROM states GROUP BY metadata_id`)
	if err != nil {
		return nil, err
	}
	statistics, err := queryNullIntCounts(ctx, tx, `SELECT metadata_id, COUNT(*) FROM statistics GROUP BY metadata_id`)
	if err != nil {
		return nil, err
	}
	shortTerm, err := queryNullIntCounts(ctx, tx, `SELECT metadata_id, COUNT(*) FROM statistics_short_term GROUP BY metadata_id`)
	if err != nil {
		return nil, err
	}

	var (
		tableBytes map[string]int64
		totalBytes int64
		freeBytes  *int64
		walBytes   *int64
	)
	switch dialectName {
	case "mysql":
		var fb int64
		tableBytes, totalBytes, fb, err = mysqlTableBytes(ctx, tx)
		if err != nil {
			return nil, err
		}
		freeBytes = &fb
	default:
		var fb int64
		tableBytes, totalBytes, fb, err = sqliteTableBytes(ctx, tx)
		if err != nil {
			return nil, err
		}
		freeBytes = &fb
		walBytes = sqliteWALBytes(r.sqlitePath)
	}

	var attributes map[sql.NullInt64]float64
	if tableBytes != nil {
		attributes, err = queryAttributeLengths(ctx, tx, dialectName)
		if err != nil {
			return nil, err
		}
	} else {
		hasOrphan, err := queryHasOrphanAttributes(ctx, tx)
		if err != nil {
			return nil, err
		}
		attributes = map[sql.NullInt64]float64{}
		if hasOrphan {
			attributes[sql.NullInt64{}] = 0
		}
	}

	entityIDs, err := queryEntityIDMap(ctx, tx)
	if err != nil {
		return nil, err
	}
	statMeta, err := queryStatMetaMap(ctx, tx)
	if err != nil {
		return nil, err
	}

	var totalStates, totalStats, totalShortTerm int64
	for _, n := range states {
		totalStates += n
	}
	var totalAttrs float64
	for _, n := range attributes {
		totalAttrs += n
	}
	for _, n := range statistics {
		totalStats += n
	}
	for _, n := range shortTerm {
		totalShortTerm += n
	}

	share := func(table string, part, total float64) *int64 {
		if tableBytes == nil {
			return nil
		}
		if part == 0 || total == 0 {
			var z int64
			return &z
		}
		v := int64(math.Round(float64(tableBytes[table]) * part / total))
		return &v
	}

	type optStrKey struct {
		valid bool
		val   string
	}
	entityStates := map[optStrKey]int64{}
	for id, n := range states {
		var k optStrKey
		if id.Valid {
			if eid, ok := entityIDs[id.Int64]; ok {
				k = optStrKey{valid: true, val: eid}
			}
		}
		entityStates[k] += n
	}
	entityAttrs := map[optStrKey]float64{}
	for id, n := range attributes {
		var k optStrKey
		if id.Valid {
			if eid, ok := entityIDs[id.Int64]; ok {
				k = optStrKey{valid: true, val: eid}
			}
		}
		entityAttrs[k] += n
	}
	entityKeys := make([]optStrKey, 0, len(entityStates)+len(entityAttrs))
	seenEntity := map[optStrKey]bool{}
	for k := range entityStates {
		seenEntity[k] = true
		entityKeys = append(entityKeys, k)
	}
	for k := range entityAttrs {
		if !seenEntity[k] {
			entityKeys = append(entityKeys, k)
		}
	}
	slices.SortFunc(entityKeys, func(a, b optStrKey) int {
		if a.valid != b.valid {
			if !a.valid {
				return -1
			}
			return 1
		}
		return strings.Compare(a.val, b.val)
	})
	entities := make([]EntityUsage, len(entityKeys))
	for i, k := range entityKeys {
		var eid *string
		if k.valid {
			s := k.val
			eid = &s
		}
		st := entityStates[k]
		entities[i] = EntityUsage{
			EntityID:        eid,
			States:          st,
			StatesBytes:     share("states", float64(st), float64(totalStates)),
			AttributesBytes: share("state_attributes", entityAttrs[k], totalAttrs),
		}
	}

	type statKey struct {
		valid  bool
		id     string
		source string
	}
	statRows := map[statKey]int64{}
	for id, n := range statistics {
		var k statKey
		if id.Valid {
			if m, ok := statMeta[id.Int64]; ok {
				k = statKey{valid: true, id: m.id, source: m.source}
			}
		}
		statRows[k] += n
	}
	statShortRows := map[statKey]int64{}
	for id, n := range shortTerm {
		var k statKey
		if id.Valid {
			if m, ok := statMeta[id.Int64]; ok {
				k = statKey{valid: true, id: m.id, source: m.source}
			}
		}
		statShortRows[k] += n
	}
	statKeys := make([]statKey, 0, len(statRows)+len(statShortRows))
	seenStat := map[statKey]bool{}
	for k := range statRows {
		seenStat[k] = true
		statKeys = append(statKeys, k)
	}
	for k := range statShortRows {
		if !seenStat[k] {
			statKeys = append(statKeys, k)
		}
	}
	slices.SortFunc(statKeys, func(a, b statKey) int {
		if a.valid != b.valid {
			if !a.valid {
				return -1
			}
			return 1
		}
		if c := strings.Compare(a.id, b.id); c != 0 {
			return c
		}
		return strings.Compare(a.source, b.source)
	})
	stats := make([]StatisticUsage, len(statKeys))
	for i, k := range statKeys {
		var sid, src *string
		if k.valid {
			s, sc := k.id, k.source
			sid, src = &s, &sc
		}
		sr := statRows[k]
		ssr := statShortRows[k]
		stats[i] = StatisticUsage{
			StatisticID:              sid,
			Source:                   src,
			Statistics:               sr,
			StatisticsShortTerm:      ssr,
			StatisticsBytes:          share("statistics", float64(sr), float64(totalStats)),
			StatisticsShortTermBytes: share("statistics_short_term", float64(ssr), float64(totalShortTerm)),
		}
	}

	var tables []TableUsage
	if tableBytes != nil {
		names := make([]string, 0, len(tableBytes))
		for name := range tableBytes {
			names = append(names, name)
		}
		slices.Sort(names)
		tables = make([]TableUsage, len(names))
		for i, name := range names {
			tables[i] = TableUsage{Table: name, Bytes: tableBytes[name]}
		}
	}

	generatedAt := r.now()
	return &DatabaseUsage{
		GeneratedAt: generatedAt,
		Duration:    generatedAt.Sub(started).Seconds(),
		TotalBytes:  totalBytes,
		FreeBytes:   freeBytes,
		WALBytes:    walBytes,
		Tables:      tables,
		Entities:    entities,
		Statistics:  stats,
	}, nil
}

func queryNullIntCounts(ctx context.Context, tx *sql.Tx, q string) (map[sql.NullInt64]int64, error) {
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[sql.NullInt64]int64{}
	for rows.Next() {
		var id sql.NullInt64
		var count int64
		if err := rows.Scan(&id, &count); err != nil {
			return nil, err
		}
		out[id] = count
	}
	return out, rows.Err()
}

func sqliteTableBytes(ctx context.Context, tx *sql.Tx) (map[string]int64, int64, int64, error) {
	var pageCount, pageSize, freePages int64
	if err := tx.QueryRowContext(ctx, "PRAGMA page_count").Scan(&pageCount); err != nil {
		return nil, 0, 0, err
	}
	if err := tx.QueryRowContext(ctx, "PRAGMA page_size").Scan(&pageSize); err != nil {
		return nil, 0, 0, err
	}
	if err := tx.QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&freePages); err != nil {
		return nil, 0, 0, err
	}
	rows, err := tx.QueryContext(ctx, sqliteDBStatQuery)
	if err != nil {
		if strings.Contains(err.Error(), "no such table") {
			return nil, pageCount * pageSize, freePages * pageSize, nil
		}
		return nil, 0, 0, err
	}
	defer func() { _ = rows.Close() }()
	tableBytes := map[string]int64{}
	for rows.Next() {
		var name string
		var size int64
		if err := rows.Scan(&name, &size); err != nil {
			return nil, 0, 0, err
		}
		tableBytes[name] = size
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, err
	}
	return tableBytes, pageCount * pageSize, freePages * pageSize, nil
}

func sqliteWALBytes(path string) *int64 {
	if path == "" {
		return nil
	}
	var size int64
	for _, suffix := range []string{"-wal", "-shm"} {
		if st, err := os.Stat(path + suffix); err == nil {
			size += st.Size()
		}
	}
	return &size
}

func mysqlTableBytes(ctx context.Context, tx *sql.Tx) (map[string]int64, int64, int64, error) {
	var ver string
	_ = tx.QueryRowContext(ctx, "SELECT VERSION()").Scan(&ver)
	isMariaDB := strings.Contains(strings.ToLower(ver), "mariadb")

	var prevExpiry sql.NullInt64
	if !isMariaDB {
		if err := tx.QueryRowContext(ctx, "SELECT @@SESSION.information_schema_stats_expiry").Scan(&prevExpiry); err == nil && prevExpiry.Valid {
			_, _ = tx.ExecContext(ctx, "SET SESSION information_schema_stats_expiry = 0")
			defer func() {
				_, _ = tx.ExecContext(ctx, "SET SESSION information_schema_stats_expiry = ?", prevExpiry.Int64)
			}()
		}
	}

	rows, err := tx.QueryContext(ctx, `SELECT table_name, COALESCE(data_length, 0) + COALESCE(index_length, 0), COALESCE(data_free, 0)
FROM information_schema.tables
WHERE table_schema = DATABASE() AND table_type = 'BASE TABLE'`)
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() { _ = rows.Close() }()

	tableBytes := map[string]int64{}
	var sumTable, sumFree, maxFree int64
	for rows.Next() {
		var name string
		var size, free int64
		if err := rows.Scan(&name, &size, &free); err != nil {
			return nil, 0, 0, err
		}
		tableBytes[name] = size
		sumTable += size
		sumFree += free
		if free > maxFree {
			maxFree = free
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, 0, err
	}

	var filePerTable int64
	if err := tx.QueryRowContext(ctx, "SELECT @@innodb_file_per_table").Scan(&filePerTable); err != nil {
		return nil, 0, 0, err
	}
	freeBytes := maxFree
	if filePerTable != 0 {
		freeBytes = sumFree
	}
	return tableBytes, sumTable + freeBytes, freeBytes, nil
}

func queryAttributeLengths(ctx context.Context, tx *sql.Tx, dialectName string) (map[sql.NullInt64]float64, error) {
	lenExpr := "LENGTH(CAST(sa.shared_attrs AS BLOB))"
	if dialectName == "mysql" {
		lenExpr = "LENGTH(sa.shared_attrs)"
	}
	q := `WITH refs AS (
	SELECT states.metadata_id + 0 AS metadata_id, states.attributes_id, COUNT(*) AS rows
	FROM states
	GROUP BY states.metadata_id + 0, states.attributes_id
),
weighted AS (
	SELECT metadata_id, attributes_id, rows,
		SUM(rows) OVER (PARTITION BY attributes_id) AS total
	FROM refs
),
sub AS (
	SELECT weighted.metadata_id AS owner,
		COALESCE(1.0 * ` + lenExpr + ` * weighted.rows / weighted.total, ` + lenExpr + `) AS length
	FROM state_attributes AS sa
	LEFT OUTER JOIN weighted ON weighted.attributes_id = sa.attributes_id
)
SELECT owner, COALESCE(SUM(length), 0) FROM sub GROUP BY owner`
	rows, err := tx.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[sql.NullInt64]float64{}
	for rows.Next() {
		var owner sql.NullInt64
		var length float64
		if err := rows.Scan(&owner, &length); err != nil {
			return nil, err
		}
		out[owner] = length
	}
	return out, rows.Err()
}

func queryHasOrphanAttributes(ctx context.Context, tx *sql.Tx) (bool, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT sa.attributes_id
FROM state_attributes AS sa
WHERE NOT EXISTS (SELECT 1 FROM states AS s WHERE s.attributes_id = sa.attributes_id)
LIMIT 1`).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func queryEntityIDMap(ctx context.Context, tx *sql.Tx) (map[int64]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT metadata_id, entity_id FROM states_meta`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var eid sql.NullString
		if err := rows.Scan(&id, &eid); err != nil {
			return nil, err
		}
		if eid.Valid {
			out[id] = eid.String
		}
	}
	return out, rows.Err()
}

type statMetaInfo struct {
	id     string
	source string
}

func queryStatMetaMap(ctx context.Context, tx *sql.Tx) (map[int64]statMetaInfo, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id, statistic_id, source FROM statistics_meta`)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[int64]statMetaInfo{}
	for rows.Next() {
		var id int64
		var sid, src sql.NullString
		if err := rows.Scan(&id, &sid, &src); err != nil {
			return nil, err
		}
		out[id] = statMetaInfo{id: sid.String, source: src.String}
	}
	return out, rows.Err()
}
