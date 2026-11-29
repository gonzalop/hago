package recorder

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/units"
)

// The statistics queries of recorder/statistics.py.

// Types is a set of statistic types ("last_reset", "max", "mean", "min",
// "state", "sum", "change").
type Types uint8

// The statistic types.
const (
	TypeLastReset Types = 1 << iota
	TypeMax
	TypeMean
	TypeMin
	TypeState
	TypeSum
	TypeChange
)

var typeNames = []struct {
	t    Types
	name string
}{{TypeLastReset, "last_reset"}, {TypeMax, "max"}, {TypeMean, "mean"}, {TypeMin, "min"}, {TypeState, "state"},
	{TypeSum, "sum"}, {TypeChange, "change"}}

// ParseTypes is a set of type names (unknown ones are ignored).
func ParseTypes(names []string) Types {
	var t Types
	for _, n := range names {
		for _, x := range typeNames {
			if x.name == n {
				t |= x.t
			}
		}
	}
	return t
}

// statCol is a value column of the statistics tables.
type statCol int

const (
	colLastReset statCol = iota
	colMax
	colMean
	colMeanWeight
	colMin
	colState
	colSum
	colChange
	numCols
)

var colNames = [numCols]string{"last_reset", "max", "mean", "mean_weight", "min", "state", "sum", "change"}

// dbCols are the table columns of the value columns.
var dbCols = [numCols]string{"last_reset_ts", "max", "mean", "mean_weight", "min", "state", "sum", ""}

// typeCols is _type_column_mapping, in its order.
var typeCols = []struct {
	t    Types
	cols []statCol
}{{TypeLastReset, []statCol{colLastReset}}, {TypeMax, []statCol{colMax}}, {TypeMean, []statCol{colMean, colMeanWeight}},
	{TypeMin, []statCol{colMin}}, {TypeState, []statCol{colState}}, {TypeSum, []statCol{colSum}}}

// queryStatisticsCols is QUERY_STATISTICS (and _SHORT_TERM) after the ids.
var queryStatisticsCols = []statCol{colMean, colMin, colMax, colLastReset, colState, colSum}

// StatisticsRow is a StatisticsRow dict: Has says which values it has.
type StatisticsRow struct {
	Start, End float64
	has        uint8
	v          [numCols]*float64
}

func (s *StatisticsRow) set(c statCol, v *float64) {
	s.has |= 1 << c
	s.v[c] = v
}

func (s *StatisticsRow) del(c statCol) {
	s.has &^= 1 << c
	s.v[c] = nil
}

// Get is row.get(key) and whether the row has the key.
func (s *StatisticsRow) Get(key string) (*float64, bool) {
	for c, n := range colNames {
		if n == key {
			return s.v[c], s.has&(1<<c) != 0
		}
	}
	return nil, false
}

// Dict is the row as HA's dict.
func (s *StatisticsRow) Dict() *pyval.Dict {
	d := pyval.DictOf("start", s.Start, "end", s.End)
	for c := range numCols {
		if s.has&(1<<c) == 0 {
			continue
		}
		var v any
		if s.v[c] != nil {
			v = *s.v[c]
		}
		_ = d.Set(colNames[c], v)
	}
	return d
}

// dbStat is a row of a statistics query.
type dbStat struct {
	metadataID int64
	start      float64
	v          [numCols]sql.NullFloat64
}

func scanStats(rows *sql.Rows, cols []statCol) ([]dbStat, error) {
	defer func() { _ = rows.Close() }()
	var out []dbStat
	for rows.Next() {
		var x dbStat
		dest := []any{&x.metadataID, &x.start}
		for _, c := range cols {
			dest = append(dest, &x.v[c])
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// selectCols is _generate_select_columns_for_types_stmt's columns.
func selectCols(types Types) []statCol {
	var cols []statCol
	for _, tc := range typeCols {
		if types&tc.t != 0 {
			cols = append(cols, tc.cols...)
		}
	}
	return cols
}

func colList(table string, cols []statCol) string {
	var b strings.Builder
	b.WriteString(table + ".metadata_id, " + table + ".start_ts")
	for _, c := range cols {
		b.WriteString(", " + table + "." + dbCols[c])
	}
	return b.String()
}

// discardImpossible is _extract_metadata_and_discard_impossible_columns.
func discardImpossible(metadata map[string]MetaEntry, types Types) ([]int64, Types) {
	var ids []int64
	hasMean, hasSum := false, false
	for _, m := range metadata {
		ids = append(ids, m.ID)
		hasMean = hasMean || m.Meta.MeanType != MeanNone
		hasSum = hasSum || m.Meta.HasSum
	}
	if !hasMean {
		types &^= TypeMean | TypeMin | TypeMax
	}
	if !hasSum {
		types &^= TypeSum | TypeState
	}
	return ids, types
}

// converterFor is _get_unit_converter.
func converterFor(unitClass, from *string) *units.Converter {
	if c := UnitClassConverter(unitClass); c != nil && c.IsValid(from) {
		return c
	}
	return StatisticUnitConverter(from)
}

// stateUnit is the unit_of_measurement of the statistic's state (ok:
// the state exists).
func (r *Recorder) stateUnit(statisticID string) (unit *string, valid, ok bool) {
	if r.o.State == nil {
		return nil, false, false
	}
	s := r.o.State(statisticID)
	if s == nil {
		return nil, false, false
	}
	v, _ := s.Attributes.GetStr("unit_of_measurement")
	switch x := v.(type) {
	case nil:
		return nil, true, true
	case string:
		return &x, true, true
	}
	// A unit no converter has (HA: not hashable or not a unit).
	return nil, false, true
}

// DisplayUnit is get_display_unit.
func (r *Recorder) DisplayUnit(statisticID string, unitClass, statisticUnit *string) *string {
	conv := converterFor(unitClass, statisticUnit)
	if conv == nil {
		return statisticUnit
	}
	unit, valid, ok := r.stateUnit(statisticID)
	if !ok {
		return statisticUnit
	}
	if !valid || pyval.PtrEqual(unit, statisticUnit) || !conv.IsValid(unit) {
		return statisticUnit
	}
	return unit
}

// displayConverter is _get_statistic_to_display_unit_converter for the
// statistic (the state's unit unless units asks for one).
func (r *Recorder) displayConverter(m StatisticMetaData, requested map[string]string) func(*float64) *float64 {
	conv := converterFor(m.UnitClass, m.Unit)
	if conv == nil {
		return nil
	}
	display, valid := m.Unit, true
	if u, v, ok := r.stateUnit(m.StatisticID); ok {
		display, valid = u, v
	}
	if u, ok := requested[conv.UnitClass]; ok {
		display, valid = &u, true
	}
	if !valid || !conv.IsValid(display) || pyval.PtrEqual(display, m.Unit) {
		return nil
	}
	fn, err := conv.FactoryAllowNone(m.Unit, display)
	if err != nil {
		return nil
	}
	return fn
}

// reducer reduces one statistic's rows to a longer period.
type reducer func(statisticID string, rows []StatisticsRow) []StatisticsRow

// sortedToDict is _sorted_statistics_to_dict: rows of metadata_id order
// grouped by statistic, converted to the display unit when convert is
// set. With statistic ids, more than one statistic come in their order.
func (r *Recorder) sortedToDict(stats []dbStat, cols []statCol, statisticIDs []string, metadata map[string]MetaEntry,
	convert bool, duration float64, requested map[string]string, types Types, reduce reducer) ([]string, map[string][]StatisticsRow) {
	byID := map[int64]StatisticMetaData{}
	for _, m := range metadata {
		byID[m.ID] = m.Meta
	}
	wanted := map[statCol]bool{}
	for _, c := range cols {
		wanted[c] = false
	}
	for _, c := range selectCols(types) {
		if _, ok := wanted[c]; ok {
			wanted[c] = true
		}
	}
	var order []string
	result := map[string][]StatisticsRow{}
	for i := 0; i < len(stats); {
		j := i
		for j < len(stats) && stats[j].metadataID == stats[i].metadataID {
			j++
		}
		meta := byID[stats[i].metadataID]
		var conv func(*float64) *float64
		if convert {
			conv = r.displayConverter(meta, requested)
		}
		out := make([]StatisticsRow, 0, j-i)
		for _, db := range stats[i:j] {
			row := StatisticsRow{Start: db.start, End: db.start + duration}
			for _, c := range cols {
				if !wanted[c] {
					continue
				}
				v := nullF(db.v[c])
				if conv != nil && v != nil && c != colLastReset && c != colMeanWeight {
					v = conv(v)
				}
				row.set(c, v)
			}
			out = append(out, row)
		}
		if reduce != nil {
			out = reduce(meta.StatisticID, out)
		}
		if _, ok := result[meta.StatisticID]; !ok {
			order = append(order, meta.StatisticID)
		}
		result[meta.StatisticID] = out
		i = j
	}
	if statisticIDs != nil && len(result) > 1 {
		ordered := map[string][]StatisticsRow{}
		order = nil
		for _, id := range statisticIDs {
			if rows, ok := result[id]; ok {
				if _, dup := ordered[id]; !dup {
					order = append(order, id)
				}
				ordered[id] = rows
			}
		}
		return order, ordered
	}
	return order, result
}

// latestShortTerm is get_latest_short_term_statistics_with_session.
func (r *Recorder) latestShortTerm(ctx context.Context, db querier, statisticIDs []string, types Types,
	metadata map[string]MetaEntry) (map[string][]StatisticsRow, error) {
	if len(metadata) == 0 && len(statisticIDs) > 0 {
		var err error
		if metadata, err = r.metadata(ctx, db, metaFilter{ids: statisticIDs}); err != nil {
			return nil, err
		}
	}
	if len(metadata) == 0 {
		return map[string][]StatisticsRow{}, nil
	}
	ids, types := discardImpossible(metadata, types)
	var latest []int64
	for _, id := range ids {
		var x int64
		err := db.QueryRowContext(ctx, "SELECT statistics_short_term.id FROM statistics_short_term WHERE "+
			"statistics_short_term.metadata_id = ? ORDER BY statistics_short_term.start_ts DESC LIMIT ? OFFSET ?", id, 1, 0).Scan(&x)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		latest = append(latest, x)
	}
	if len(latest) == 0 {
		return map[string][]StatisticsRow{}, nil
	}
	var stats []dbStat
	for chunk := range chunks(latest, maxBindVars) {
		rows, err := db.QueryContext(ctx, "SELECT "+colList("statistics_short_term", queryStatisticsCols)+
			" FROM statistics_short_term WHERE statistics_short_term.id IN ("+placeholders(len(chunk))+")", anys(chunk)...)
		if err != nil {
			return nil, err
		}
		got, err := scanStats(rows, queryStatisticsCols)
		if err != nil {
			return nil, err
		}
		stats = append(stats, got...)
	}
	_, out := r.sortedToDict(stats, queryStatisticsCols, statisticIDs, metadata, false, shortTermDuration.Seconds(), nil,
		types, nil)
	return out, nil
}

// LatestShortTermStatistics is get_latest_short_term_statistics_by_ids
// in a session of its own: the newest short-term row of each statistic.
func (r *Recorder) LatestShortTermStatistics(ctx context.Context, statisticIDs []string, types Types) (
	map[string][]StatisticsRow, error) {
	db, done, err := r.reader()
	if err != nil {
		return nil, err
	}
	defer done()
	return r.latestShortTerm(ctx, db, statisticIDs, types, nil)
}

// LastStatistics is get_last_statistics (shortTerm: get_last_short_term_statistics):
// the statistic's newest n rows, newest first.
func (r *Recorder) LastStatistics(ctx context.Context, n int, statisticID string, convertUnits, shortTerm bool,
	types Types) (map[string][]StatisticsRow, error) {
	db, done, err := r.reader()
	if err != nil {
		return nil, err
	}
	defer done()
	ids := []string{statisticID}
	metadata, err := r.metadata(ctx, db, metaFilter{ids: ids})
	if err != nil || len(metadata) == 0 {
		return map[string][]StatisticsRow{}, err
	}
	metaIDs, types := discardImpossible(metadata, types)
	table, duration := "statistics", hourDuration
	if shortTerm {
		table, duration = "statistics_short_term", shortTermDuration
	}
	rows, err := db.QueryContext(ctx, "SELECT "+colList(table, queryStatisticsCols)+" FROM "+table+" WHERE "+table+
		".metadata_id = ? ORDER BY "+table+".metadata_id, "+table+".start_ts DESC LIMIT ? OFFSET ?", metaIDs[0], n, 0)
	if err != nil {
		return nil, err
	}
	stats, err := scanStats(rows, queryStatisticsCols)
	if err != nil || len(stats) == 0 {
		return map[string][]StatisticsRow{}, err
	}
	_, out := r.sortedToDict(stats, queryStatisticsCols, ids, metadata, convertUnits, duration.Seconds(), nil, types, nil)
	return out, nil
}

// Metadata is get_metadata: by statistic id, of the ids given (all when
// nil), of a type ("mean", "sum") and a source.
func (r *Recorder) Metadata(ctx context.Context, statisticIDs []string, statisticType string, source *string) (
	map[string]MetaEntry, error) {
	db, done, err := r.reader()
	if err != nil {
		return nil, err
	}
	defer done()
	if statisticIDs != nil && len(statisticIDs) == 0 {
		return map[string]MetaEntry{}, nil
	}
	return r.metadata(ctx, db, metaFilter{ids: statisticIDs, typ: statisticType, source: source})
}

// localDay and the other period starts are in the instance's time zone.
func (r *Recorder) loc() *time.Location {
	if r.o.TimeZone != nil {
		if l := r.o.TimeZone(); l != nil {
			return l
		}
	}
	return time.UTC
}

// PeriodBounds returns the start and end of the "day", "week", "month" or
// "year" around t in the instance's time zone (the _*_start_end_ts
// functions of the reduce_*_ts_factory functions).
func (r *Recorder) PeriodBounds(period string, t time.Time) (time.Time, time.Time) {
	return periodBounds(period, r.loc(), t)
}

// periodBounds returns the start and end of the period around t (the
// _*_start_end_ts functions of the reduce factories).
func periodBounds(period string, loc *time.Location, t time.Time) (time.Time, time.Time) {
	l := t.In(loc)
	y, m, d := l.Date()
	switch period {
	case "day":
		s := time.Date(y, m, d, 0, 0, 0, 0, loc)
		return s, time.Date(y, m, d+1, 0, 0, 0, 0, loc)
	case "week":
		wd := (int(l.Weekday()) + 6) % 7
		s := time.Date(y, m, d-wd, 0, 0, 0, 0, loc)
		return s, time.Date(y, m, d-wd+7, 0, 0, 0, 0, loc)
	case "month":
		return time.Date(y, m, 1, 0, 0, 0, 0, loc), time.Date(y, m+1, 1, 0, 0, 0, 0, loc)
	}
	return time.Date(y, 1, 1, 0, 0, 0, 0, loc), time.Date(y+1, 1, 1, 0, 0, 0, 0, loc)
}

// reduceStatistic is _reduce_statistic for a period.
func reduceStatistic(period string, loc *time.Location, types Types, metadata map[string]MetaEntry) reducer {
	bounds := func(ts0 float64) (float64, float64) {
		s, e := periodBounds(period, loc, FromTS(ts0))
		return ts(s), ts(e)
	}
	return func(statisticID string, rows []StatisticsRow) []StatisticsRow {
		if len(rows) == 0 {
			return rows
		}
		var out []StatisticsRow
		var maxV, minV []float64
		var meanV [][2]float64
		prev := rows[0]
		_, fakeStart := bounds(rows[len(rows)-1].Start)
		all := append(append([]StatisticsRow(nil), rows...), StatisticsRow{Start: fakeStart})
		for _, st := range all {
			lo, hi := bounds(prev.Start)
			if !(lo <= st.Start && st.Start < hi) {
				row := StatisticsRow{Start: lo, End: hi}
				if types&TypeMean != 0 {
					row.set(colMean, nil)
					row.set(colMeanWeight, nil)
					if len(meanV) > 0 {
						switch metadata[statisticID].Meta.MeanType {
						case MeanArithmetic:
							xs := make([]float64, len(meanV))
							for i, v := range meanV {
								xs[i] = v[0]
							}
							m := pyval.Sum(xs) / float64(len(xs))
							row.set(colMean, &m)
						case MeanCircular:
							m, w := WeightedCircularMean(meanV)
							row.set(colMean, &m)
							row.set(colMeanWeight, &w)
						}
					}
					meanV = nil
				}
				if types&TypeMin != 0 {
					row.set(colMin, pyMin(minV))
					minV = nil
				}
				if types&TypeMax != 0 {
					row.set(colMax, pyMax(maxV))
					maxV = nil
				}
				if types&TypeLastReset != 0 {
					row.set(colLastReset, prev.v[colLastReset])
				}
				if types&TypeState != 0 {
					row.set(colState, prev.v[colState])
				}
				if types&TypeSum != 0 {
					row.set(colSum, prev.v[colSum])
				}
				out = append(out, row)
			}
			if types&TypeMax != 0 && st.v[colMax] != nil {
				maxV = append(maxV, *st.v[colMax])
			}
			if types&TypeMean != 0 && st.v[colMean] != nil {
				w := 0.0
				if st.v[colMeanWeight] != nil {
					w = *st.v[colMeanWeight]
				}
				meanV = append(meanV, [2]float64{*st.v[colMean], w})
			}
			if types&TypeMin != 0 && st.v[colMin] != nil {
				minV = append(minV, *st.v[colMin])
			}
			prev = st
		}
		return out
	}
}

func pyMin(vs []float64) *float64 {
	if len(vs) == 0 {
		return nil
	}
	m := vs[0]
	for _, v := range vs[1:] {
		if v < m {
			m = v
		}
	}
	return &m
}

func pyMax(vs []float64) *float64 {
	if len(vs) == 0 {
		return nil
	}
	m := vs[0]
	for _, v := range vs[1:] {
		if v > m {
			m = v
		}
	}
	return &m
}

// StatisticsDuringPeriod is statistics_during_period: the rows of the
// statistics (all when ids is nil) from start (to end, unless zero) in
// periods of "5minute", "hour", "day", "week", "month" or "year",
// converted to the display units (or those units asks for by unit
// class). The ids are in the order of the result.
func (r *Recorder) StatisticsDuringPeriod(ctx context.Context, start, end time.Time, statisticIDs []string, period string,
	requested map[string]string, typesIn Types) ([]string, map[string][]StatisticsRow, error) {
	db, done, err := r.reader()
	if err != nil {
		return nil, nil, err
	}
	defer done()
	if statisticIDs != nil && len(statisticIDs) == 0 {
		return nil, map[string][]StatisticsRow{}, nil
	}
	metadata, err := r.metadata(ctx, db, metaFilter{ids: statisticIDs})
	if err != nil || len(metadata) == 0 {
		return nil, map[string][]StatisticsRow{}, err
	}
	types := typesIn &^ TypeChange
	if typesIn&TypeChange != 0 {
		types |= TypeSum
	}
	var metaIDs []int64
	if statisticIDs != nil {
		metaIDs, types = discardImpossible(metadata, types)
	}
	loc := r.loc()
	switch period {
	case "day", "week", "month", "year":
		start, _ = periodBounds(period, loc, start)
		if !end.IsZero() {
			_, end = periodBounds(period, loc, end)
		}
	}
	table, duration := "statistics", hourDuration
	if period == "5minute" {
		table, duration = "statistics_short_term", shortTermDuration
	}
	cols := selectCols(types)
	q := "SELECT " + colList(table, cols) + " FROM " + table + " WHERE " + table + ".start_ts >= ?"
	args := []any{ts(start)}
	if !end.IsZero() {
		q += " AND " + table + ".start_ts < ?"
		args = append(args, ts(end))
	}
	if len(metaIDs) > 0 {
		q += " AND " + table + ".metadata_id IN (" + placeholders(len(metaIDs)) + ")"
		args = append(args, anys(metaIDs)...)
	}
	q += " ORDER BY " + table + ".metadata_id, " + table + ".start_ts"
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, nil, err
	}
	stats, err := scanStats(rows, cols)
	if err != nil {
		return nil, nil, err
	}
	var reduce reducer
	switch period {
	case "day", "week", "month", "year":
		reduce = reduceStatistic(period, loc, types, metadata)
	}
	order, result := r.sortedToDict(stats, cols, statisticIDs, metadata, true, duration.Seconds(), requested, types, reduce)
	if len(result) == 0 {
		return nil, map[string][]StatisticsRow{}, nil
	}
	if typesIn&TypeChange != 0 {
		if err := r.augmentWithChange(ctx, db, start, requested, typesIn, table, metadata, result); err != nil {
			return nil, nil, err
		}
	}
	for _, rows := range result {
		for i := range rows {
			rows[i].del(colMeanWeight)
		}
	}
	return order, result, nil
}

// augmentWithChange is _augment_result_with_change.
func (r *Recorder) augmentWithChange(ctx context.Context, db querier, start time.Time, requested map[string]string,
	typesIn Types, table string, metadata map[string]MetaEntry, result map[string][]StatisticsRow) error {
	dropSum := typesIn&TypeSum == 0
	var ids []int64
	byMeta := map[int64]string{}
	for id := range result {
		ids = append(ids, metadata[id].ID)
		byMeta[metadata[id].ID] = id
	}
	prev, err := r.statisticsAtTime(ctx, db, ids, table, start)
	if err != nil {
		return err
	}
	prevSums := map[string]*float64{}
	for _, p := range prev {
		prevSums[byMeta[p.metadataID]] = nullF(p.v[colSum])
	}
	for id, rows := range result {
		prevSum := 0.0
		if p := prevSums[id]; p != nil {
			prevSum = *p
		}
		if conv := r.displayConverter(metadata[id].Meta, requested); conv != nil {
			if c := conv(&prevSum); c != nil {
				prevSum = *c
			}
		}
		for i := range rows {
			row := &rows[i]
			sum, ok := row.Get("sum")
			if !ok {
				continue
			}
			if dropSum {
				row.del(colSum)
			}
			if sum == nil {
				row.set(colChange, nil)
				continue
			}
			c := *sum - prevSum
			row.set(colChange, &c)
			prevSum = *sum
		}
	}
	return nil
}

// statisticsAtTime is _statistics_at_time with types {"sum"}: the last
// row before start of each statistic.
func (r *Recorder) statisticsAtTime(ctx context.Context, db querier, metadataIDs []int64, table string,
	start time.Time) ([]dbStat, error) {
	cols := []statCol{colSum}
	startTS := ts(start)
	sel := "SELECT " + colList(table, cols)
	if !r.slowDependentSubquery() {
		q := sel + " FROM statistics_meta JOIN " + table + " ON " + table + ".start_ts = (SELECT " + table + ".start_ts " +
			"FROM " + table + " WHERE statistics_meta.id = " + table + ".metadata_id AND " + table + ".start_ts < ? ORDER BY " +
			table + ".start_ts DESC LIMIT ? OFFSET ?) AND " + table + ".metadata_id = statistics_meta.id WHERE " + table +
			".metadata_id IN (" + placeholders(len(metadataIDs)) + ")"
		rows, err := db.QueryContext(ctx, q, append([]any{startTS, 1, 0}, anys(metadataIDs)...)...)
		if err != nil {
			return nil, err
		}
		return scanStats(rows, cols)
	}
	var out []dbStat
	for chunk := range chunks(metadataIDs, maxIDsForIndexedGroupBy) {
		q := sel + " FROM " + table + " JOIN (SELECT max(" + table + ".start_ts) AS max_start_ts, " + table +
			".metadata_id AS max_metadata_id FROM " + table + " WHERE " + table + ".start_ts < ? AND " + table +
			".metadata_id IN (" + placeholders(len(chunk)) + ") GROUP BY " + table + ".metadata_id) AS anon_1 ON " +
			table + ".start_ts = anon_1.max_start_ts AND " + table + ".metadata_id = anon_1.max_metadata_id"
		rows, err := db.QueryContext(ctx, q, append([]any{startTS}, anys(chunk)...)...)
		if err != nil {
			return nil, err
		}
		got, err := scanStats(rows, cols)
		if err != nil {
			return nil, err
		}
		out = append(out, got...)
	}
	return out, nil
}
