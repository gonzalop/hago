package recorder

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/units"
)

// The statistics compiler of recorder/statistics.py: every 5 minutes the
// recorder platforms (sensor) compile short-term statistics, each full
// hour is summarized into long-term statistics, and the periods missed
// while not running are compiled at start.

const loggerStatistics = "homeassistant.components.recorder.statistics"

// EventRecorder5MinStatisticsGenerated and
// EventRecorderHourlyStatisticsGenerated are fired after a compile.
const (
	EventRecorder5MinStatisticsGenerated   = "recorder_5min_statistics_generated"
	EventRecorderHourlyStatisticsGenerated = "recorder_hourly_statistics_generated"
)

const (
	shortTermDuration = 5 * time.Minute
	hourDuration      = time.Hour
)

// MeanType is StatisticMeanType.
type MeanType int

// The StatisticMeanType values.
const (
	MeanNone       MeanType = 0
	MeanArithmetic MeanType = 1
	MeanCircular   MeanType = 2
)

// String is the enum member's name.
func (m MeanType) String() string {
	switch m {
	case MeanArithmetic:
		return "ARITHMETIC"
	case MeanCircular:
		return "CIRCULAR"
	}
	return "NONE"
}

// StatisticMetaData is StatisticMetaData.
type StatisticMetaData struct {
	MeanType    MeanType
	HasSum      bool
	Name        *string
	Source      string
	StatisticID string
	UnitClass   *string
	// Unit is unit_of_measurement.
	Unit *string
	// HasMean is the legacy has_mean an import gives (nil: NULL); only
	// a new row stores it.
	HasMean *bool
}

// MetaEntry is a (metadata_id, StatisticMetaData) tuple.
type MetaEntry struct {
	ID   int64
	Meta StatisticMetaData
}

// StatisticData is StatisticData: nil fields are left out.
type StatisticData struct {
	Start                                  time.Time
	Mean, MeanWeight, Min, Max, State, Sum *float64
	LastReset                              *time.Time
}

// StatisticResult is StatisticResult.
type StatisticResult struct {
	Meta StatisticMetaData
	Stat StatisticData
}

// PlatformCompiledStatistics is PlatformCompiledStatistics.
type PlatformCompiledStatistics struct {
	Stats []StatisticResult
	// CurrentMetadata is the metadata the platform read, by statistic id.
	CurrentMetadata map[string]MetaEntry
}

// Platform is a recorder platform that compiles statistics
// (compile_statistics).
type Platform interface {
	CompileStatistics(s *Session, start, end time.Time) (*PlatformCompiledStatistics, error)
}

// Session is the database session a platform compiles or validates in: when
// backed by a compile transaction it sees the rows written so far.
type Session struct {
	r   *Recorder
	db  querier
	ctx context.Context
}

// FullSignificantStates is get_full_significant_states_with_session: the
// states of the entities in the period, with the one at its start.
func (s *Session) FullSignificantStates(start, end time.Time, entityIDs []string, significantChangesOnly bool) (
	map[string][]*core.State, error) {
	res, err := s.r.significantStates(s.ctx, s.db, HistoryQuery{Start: start, End: end, EntityIDs: entityIDs,
		IncludeStartTimeState: true, SignificantChangesOnly: significantChangesOnly})
	if err != nil {
		return nil, err
	}
	return res.coreStates(), nil
}

// Metadata is get_metadata_with_session(statistic_ids=…).
func (s *Session) Metadata(statisticIDs []string) (map[string]MetaEntry, error) {
	if len(statisticIDs) == 0 {
		return map[string]MetaEntry{}, nil
	}
	return s.r.metadata(s.ctx, s.db, metaFilter{ids: statisticIDs})
}

// MetadataBySource is get_metadata_with_session(statistic_source=…).
func (s *Session) MetadataBySource(source string) (map[string]MetaEntry, error) {
	return s.r.metadata(s.ctx, s.db, metaFilter{source: &source})
}

// LatestShortTermStatistics is get_latest_short_term_statistics_with_session.
func (s *Session) LatestShortTermStatistics(statisticIDs []string, types Types, metadata map[string]MetaEntry) (
	map[string][]StatisticsRow, error) {
	return s.r.latestShortTerm(s.ctx, s.db, statisticIDs, types, metadata)
}

// EntityFilter is the recorder's entity filter (nil: every entity).
func (r *Recorder) EntityFilter() func(string) bool { return r.o.EntityFilter }

// IsEntityRecorded is is_entity_recorded.
func (r *Recorder) IsEntityRecorded(entityID string) bool {
	return r.o.EntityFilter == nil || r.o.EntityFilter(entityID)
}

type platformEntry struct {
	domain string
	p      Platform
}

// platforms is recorder_platforms, in the order they were added.
type platforms struct {
	mu   sync.Mutex
	list []platformEntry
}

// RegisterPlatform adds the recorder platform of an integration
// (_async_add_recorder_platform).
func (r *Recorder) RegisterPlatform(domain string, p Platform) {
	r.plat.mu.Lock()
	defer r.plat.mu.Unlock()
	for i, e := range r.plat.list {
		if e.domain == domain {
			r.plat.list[i].p = p
			return
		}
	}
	r.plat.list = append(r.plat.list, platformEntry{domain, p})
}

func (r *Recorder) platformList() []platformEntry {
	r.plat.mu.Lock()
	defer r.plat.mu.Unlock()
	return append([]platformEntry(nil), r.plat.list...)
}

// The unit converters of statistics.py.
var (
	primaryUnitConverters = []*units.Converter{units.ApparentPower, units.Area, units.BloodGlucoseConcentration,
		units.Conductivity, units.DataRate, units.Distance, units.Duration, units.ElectricCurrent,
		units.ElectricPotential, units.Energy, units.EnergyDistance, units.Frequency, units.Information, units.Mass,
		units.MassVolumeConcentration, units.Power, units.Pressure, units.RadiationConcentration,
		units.ReactiveEnergy, units.ReactivePower, units.Speed, units.Temperature, units.UnitlessRatio,
		units.Volume, units.VolumeFlowRate}
	secondaryUnitConverters = []*units.Converter{units.CarbonMonoxideConcentration,
		units.NitrogenDioxideConcentration, units.NitrogenMonoxideConcentration, units.OzoneConcentration,
		units.SulphurDioxideConcentration, units.TemperatureDelta}
	statisticUnitToConverter = map[string]*units.Converter{}
	unitClassToConverter     = map[string]*units.Converter{}
)

func init() {
	for _, c := range primaryUnitConverters {
		for _, u := range c.ValidUnits {
			statisticUnitToConverter[unitKey(u)] = c
		}
		unitClassToConverter[c.UnitClass] = c
	}
	for _, c := range secondaryUnitConverters {
		unitClassToConverter[c.UnitClass] = c
	}
}

func unitKey(u *string) string {
	if u == nil {
		return "\x00None"
	}
	return *u
}

// StatisticUnitConverter is STATISTIC_UNIT_TO_UNIT_CONVERTER.get(unit).
func StatisticUnitConverter(unit *string) *units.Converter {
	return statisticUnitToConverter[unitKey(unit)]
}

// UnitClassConverter is UNIT_CLASS_TO_UNIT_CONVERTER.get(unit_class).
func UnitClassConverter(unitClass *string) *units.Converter {
	if unitClass == nil {
		return nil
	}
	return unitClassToConverter[*unitClass]
}

// pySum is Python's sum() of floats (Neumaier's compensated sum).
func pySum(vs []float64) float64 {
	var sum, c float64
	for _, x := range vs {
		t := sum + x
		if math.Abs(sum) >= math.Abs(x) {
			c += (sum - t) + x
		} else {
			c += (x - t) + sum
		}
		sum = t
	}
	if c != 0 && !math.IsInf(c, 0) && !math.IsNaN(c) {
		sum += c
	}
	return sum
}

// PyMod is Python's float %.
func PyMod(x, y float64) float64 {
	m := math.Mod(x, y)
	if m != 0 {
		if (y < 0) != (m < 0) {
			m += y
		}
	} else {
		m = math.Copysign(0, y)
	}
	return m
}

var (
	pi       = math.Pi
	degToRad = pi / 180
	radToDeg = 180 / pi
)

// WeightedCircularMean is weighted_circular_mean: the mean and its
// weight.
func WeightedCircularMean(values [][2]float64) (float64, float64) {
	var s, c float64
	for _, v := range values {
		rad := v[0] * degToRad
		s += math.Sin(rad) * v[1]
		c += math.Cos(rad) * v[1]
	}
	return PyMod(radToDeg*math.Atan2(s, c), 360), math.Sqrt(math.Pow(s, 2) + math.Pow(c, 2))
}

// metaFilter is the filters of _generate_get_metadata_stmt.
type metaFilter struct {
	ids []string
	// typ is statistic_type ("mean", "sum" or "").
	typ    string
	source *string
}

// metadata is StatisticsMetaManager.get_many (without the cache): by
// statistic id.
//
// shortcut: no LRU of the metadata; every call reads the table.
func (r *Recorder) metadata(ctx context.Context, db querier, f metaFilter) (map[string]MetaEntry, error) {
	q := "SELECT statistics_meta.id, statistics_meta.statistic_id, statistics_meta.source, " +
		"statistics_meta.unit_of_measurement, statistics_meta.has_sum, statistics_meta.name, statistics_meta.mean_type, " +
		"statistics_meta.unit_class FROM statistics_meta"
	var where []string
	var args []any
	if len(f.ids) > 0 {
		where = append(where, "statistics_meta.statistic_id IN ("+placeholders(len(f.ids))+")")
		args = append(args, anys(f.ids)...)
	}
	if f.source != nil {
		where = append(where, "statistics_meta.source = ?")
		args = append(args, *f.source)
	}
	switch f.typ {
	case "mean":
		where = append(where, "statistics_meta.mean_type != ?")
		args = append(args, int(MeanNone))
	case "sum":
		where = append(where, "statistics_meta.has_sum = 1")
	}
	if len(where) > 0 {
		q += " WHERE " + strings.Join(where, " AND ")
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := map[string]MetaEntry{}
	for rows.Next() {
		var id int64
		var sid string
		var source, unit, name, unitClass sql.NullString
		var hasSum sql.NullBool
		var meanType sql.NullInt64
		if err := rows.Scan(&id, &sid, &source, &unit, &hasSum, &name, &meanType, &unitClass); err != nil {
			return nil, err
		}
		mt := MeanType(meanType.Int64)
		if !meanType.Valid || mt < MeanNone || mt > MeanCircular {
			v := "None"
			if meanType.Valid {
				v = fmt.Sprint(meanType.Int64)
			}
			r.log.Warn(fmt.Sprintf("Invalid mean type found for statistic_id: %s, mean_type: %s. Skipping", sid, v),
				"logger", "homeassistant.components.recorder.table_managers.statistics_meta")
			continue
		}
		out[sid] = MetaEntry{ID: id, Meta: StatisticMetaData{MeanType: mt, HasSum: hasSum.Bool, Name: nullStr(name),
			Source: source.String, StatisticID: sid, Unit: nullStr(unit), UnitClass: nullStr(unitClass)}}
	}
	return out, rows.Err()
}

func strArg(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func boolArg(b *bool) any {
	if b == nil {
		return nil
	}
	return *b
}

func eqStr(a, b *string) bool { return a == b || (a != nil && b != nil && *a == *b) }

// updateOrAddMeta is StatisticsMetaManager.update_or_add: the metadata
// id, and whether the metadata was added or changed.
func (r *Recorder) updateOrAddMeta(ctx context.Context, tx *sql.Tx, m StatisticMetaData, old map[string]MetaEntry) (
	int64, bool, error) {
	o, ok := old[m.StatisticID]
	if !ok {
		res, err := tx.ExecContext(ctx, "INSERT INTO statistics_meta (statistic_id, source, unit_of_measurement, unit_class, "+
			"has_mean, has_sum, name, mean_type) VALUES (?, ?, ?, ?, ?, ?, ?, ?)",
			m.StatisticID, m.Source, strArg(m.Unit), strArg(m.UnitClass), boolArg(m.HasMean), m.HasSum, strArg(m.Name),
			int(m.MeanType))
		if err != nil {
			return 0, false, err
		}
		id, err := res.LastInsertId()
		return id, true, err
	}
	if o.Meta.MeanType == m.MeanType && o.Meta.HasSum == m.HasSum && eqStr(o.Meta.Name, m.Name) &&
		eqStr(o.Meta.UnitClass, m.UnitClass) && eqStr(o.Meta.Unit, m.Unit) {
		return o.ID, false, nil
	}
	if _, err := tx.ExecContext(ctx, "UPDATE statistics_meta SET mean_type = ?, has_sum = ?, name = ?, unit_class = ?, "+
		"unit_of_measurement = ? WHERE statistics_meta.statistic_id = ?",
		int(m.MeanType), m.HasSum, strArg(m.Name), strArg(m.UnitClass), strArg(m.Unit), m.StatisticID); err != nil {
		return 0, false, err
	}
	return o.ID, true, nil
}

func floatArg(f *float64) any {
	if f == nil {
		return nil
	}
	return *f
}

const insertStatisticsCols = " (created, created_ts, metadata_id, start, start_ts, mean, mean_weight, min, max, " +
	"last_reset, last_reset_ts, state, sum) VALUES (NULL, ?, ?, NULL, ?, ?, ?, ?, ?, NULL, ?, ?, ?)"

// insertStatistics is _insert_statistics (from_stats).
func insertStatistics(ctx context.Context, tx *sql.Tx, table string, metadataID int64, s StatisticData, now float64) error {
	var lastReset any
	if s.LastReset != nil {
		lastReset = ts(*s.LastReset)
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO "+table+insertStatisticsCols, now, metadataID, ts(s.Start),
		floatArg(s.Mean), floatArg(s.MeanWeight), floatArg(s.Min), floatArg(s.Max), lastReset, floatArg(s.State),
		floatArg(s.Sum))
	return err
}

// statisticsTask is StatisticsTask.
type statisticsTask struct {
	start time.Time
	fire  bool
}

// compileMissingTask is CompileMissingStatisticsTask.
type compileMissingTask struct{}

// compileStatistics is compile_statistics: false when the task is to be
// run again.
func (r *Recorder) compileStatistics(start time.Time, fire bool) bool {
	var fired []string
	done := r.retryableJobFiltered("compile statistics", "statistic", func(tx *sql.Tx) (bool, error) {
		var err error
		fired, _, err = r.compilePeriod(tx, start, fire)
		return true, err
	})
	r.fireStatistics(fired)
	return done
}

func (r *Recorder) fireStatistics(events []string) {
	if r.o.Bus == nil {
		return
	}
	for _, e := range events {
		_ = r.o.Bus.Fire(e, nil, core.OriginLocal, nil)
	}
}

// compileMissing is compile_missing_statistics: the periods from the
// last run (at most keep_days back) up to the current one, committed
// every 12 hours of data and when metadata changed.
func (r *Recorder) compileMissing() bool {
	now := r.now()
	lastPeriod := now.Truncate(shortTermDuration)
	// Commit every 12 hours of data.
	const commitInterval = 60 / 5 * 12
	for {
		more := false
		var fired []string
		done := r.retryableJobFiltered("compile missing statistics", "statistic", func(tx *sql.Tx) (bool, error) {
			fired = nil
			start := now.AddDate(0, 0, -r.o.KeepDays).Truncate(time.Hour)
			var last any
			if err := tx.QueryRowContext(r.ctx, "SELECT max(statistics_runs.start) AS max_1 FROM statistics_runs").Scan(&last); err != nil {
				return false, err
			}
			if t, ok := parseSQLTime(last); ok {
				if t = t.Add(shortTermDuration); t.After(start) {
					start = t
				}
			}
			periods := 0
			for start.Before(lastPeriod) {
				periods++
				end := start.Add(shortTermDuration)
				r.log.Debug(fmt.Sprintf("Compiling missing statistics for %s-%s", pyDatetime(start), pyDatetime(end)),
					"logger", loggerStatistics)
				ev, modified, err := r.compilePeriod(tx, start, !end.Before(lastPeriod))
				if err != nil {
					fired = nil
					more = false
					return false, err
				}
				fired = append(fired, ev...)
				start = end
				if periods == commitInterval || modified {
					more = start.Before(lastPeriod)
					return true, nil
				}
			}
			return true, nil
		})
		r.fireStatistics(fired)
		if !done || !more {
			return done
		}
	}
}

// pyDatetime is str() of an aware UTC datetime.
func pyDatetime(t time.Time) string {
	if t.Nanosecond() == 0 {
		return t.UTC().Format("2006-01-02 15:04:05+00:00")
	}
	return t.UTC().Format("2006-01-02 15:04:05.000000+00:00")
}

// compilePeriod is _compile_statistics: the events to fire once
// committed, and whether metadata was added or changed.
//
// shortcut: no platform supplies custom equivalent units, and the latest
// short-term rows are looked up each time (no run cache).
func (r *Recorder) compilePeriod(tx *sql.Tx, start time.Time, fire bool) ([]string, bool, error) {
	start = start.UTC()
	end := start.Add(shortTermDuration)
	ctx := r.ctx
	var exists int64
	err := tx.QueryRowContext(ctx, "SELECT statistics_runs.run_id FROM statistics_runs WHERE statistics_runs.start = ?",
		r.d.timeValue(start)).Scan(&exists)
	switch {
	case err == nil:
		r.log.Debug(fmt.Sprintf("Statistics already compiled for %s-%s", pyDatetime(start), pyDatetime(end)),
			"logger", loggerStatistics)
		return nil, false, nil
	case err != sql.ErrNoRows:
		return nil, false, err
	}
	r.log.Debug(fmt.Sprintf("Compiling statistics for %s-%s", pyDatetime(start), pyDatetime(end)), "logger", loggerStatistics)
	s := &Session{r: r, db: tx, ctx: ctx}
	var stats []StatisticResult
	current := map[string]MetaEntry{}
	for _, e := range r.platformList() {
		c, err := e.p.CompileStatistics(s, start, end)
		if err != nil {
			return nil, false, err
		}
		stats = append(stats, c.Stats...)
		maps.Copy(current, c.CurrentMetadata)
	}
	modified := false
	now := ts(r.o.Now())
	for _, st := range stats {
		id, changed, err := r.updateOrAddMeta(ctx, tx, st.Meta, current)
		if err != nil {
			return nil, false, err
		}
		modified = modified || changed
		if err := insertStatistics(ctx, tx, "statistics_short_term", id, st.Stat, now); err != nil {
			return nil, false, err
		}
	}
	if start.Minute() == 50 {
		for _, e := range r.platformList() {
			if v, ok := e.p.(StatisticsValidator); ok {
				if err := v.UpdateStatisticsIssues(s); err != nil {
					return nil, false, err
				}
			}
		}
	}
	if start.Minute() == 55 {
		if err := r.compileHourly(tx, start); err != nil {
			return nil, false, err
		}
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO statistics_runs (start) VALUES (?)", r.d.timeValue(start)); err != nil {
		return nil, false, err
	}
	var events []string
	if fire {
		events = append(events, EventRecorder5MinStatisticsGenerated)
		if start.Minute() == 55 {
			events = append(events, EventRecorderHourlyStatisticsGenerated)
		}
	}
	return events, modified, nil
}

// The statements of _compile_hourly_statistics_summary_mean_stmt and
// _compile_hourly_statistics_last_sum_stmt.
const (
	circularSin = "sum(sin(radians(statistics_short_term.mean)) * statistics_short_term.mean_weight)"
	circularCos = "sum(cos(radians(statistics_short_term.mean)) * statistics_short_term.mean_weight)"

	hourlySummaryMeanStmt = "SELECT statistics_short_term.metadata_id, min(statistics_short_term.min) AS min_1, " +
		"max(statistics_short_term.max) AS max_1, CASE WHEN (statistics_meta.mean_type = ?) THEN " +
		"avg(statistics_short_term.mean) WHEN (statistics_meta.mean_type = ?) THEN degrees(atan2(" + circularSin + ", " +
		circularCos + ")) END AS anon_1, CASE WHEN (statistics_meta.mean_type = ?) THEN sqrt(power(" + circularSin +
		", ?) + power(" + circularCos + ", ?)) END AS anon_2, statistics_meta.mean_type FROM statistics_short_term " +
		"JOIN statistics_meta ON statistics_short_term.metadata_id = statistics_meta.id WHERE " +
		"statistics_short_term.start_ts >= ? AND statistics_short_term.start_ts < ? GROUP BY " +
		"statistics_short_term.metadata_id, statistics_meta.mean_type ORDER BY statistics_short_term.metadata_id"

	hourlyLastSumStmt = "SELECT anon_1.metadata_id, anon_1.start_ts, anon_1.last_reset_ts, anon_1.state, anon_1.sum, " +
		"anon_1.rownum FROM (SELECT statistics_short_term.metadata_id AS metadata_id, statistics_short_term.start_ts AS " +
		"start_ts, statistics_short_term.last_reset_ts AS last_reset_ts, statistics_short_term.state AS state, " +
		"statistics_short_term.sum AS sum, row_number() OVER (PARTITION BY statistics_short_term.metadata_id ORDER BY " +
		"statistics_short_term.start_ts DESC) AS rownum FROM statistics_short_term WHERE statistics_short_term.start_ts >= ? " +
		"AND statistics_short_term.start_ts < ?) AS anon_1 WHERE anon_1.rownum = ? ORDER BY anon_1.metadata_id"
)

type hourlySummary struct {
	mean, meanWeight, min, max sql.NullFloat64
	lastReset, state, sum      sql.NullFloat64
}

func nullF(n sql.NullFloat64) *float64 {
	if !n.Valid {
		return nil
	}
	return &n.Float64
}

// compileHourly is _compile_hourly_statistics: the hour's short-term
// statistics summarized (mean, min and max by the database, the sum of
// the last of the hour).
func (r *Recorder) compileHourly(tx *sql.Tx, start time.Time) error {
	ctx := r.ctx
	startTime := start.Truncate(time.Hour)
	startTS := ts(startTime)
	endTS := ts(startTime.Add(hourDuration))
	summary := map[int64]*hourlySummary{}
	var order []int64
	rows, err := tx.QueryContext(ctx, hourlySummaryMeanStmt, int(MeanArithmetic), int(MeanCircular), int(MeanCircular), 2, 2,
		startTS, endTS)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var meanType sql.NullInt64
		s := &hourlySummary{}
		if err := rows.Scan(&id, &s.min, &s.max, &s.mean, &s.meanWeight, &meanType); err != nil {
			_ = rows.Close()
			return err
		}
		if MeanType(meanType.Int64) == MeanCircular && s.mean.Valid {
			// Normalize the circular mean to be in the range [0, 360).
			s.mean.Float64 = PyMod(s.mean.Float64, 360)
		}
		summary[id] = s
		order = append(order, id)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = tx.QueryContext(ctx, hourlyLastSumStmt, startTS, endTS, 1)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var st, rownum sql.NullFloat64
		var lastReset, state, sum sql.NullFloat64
		if err := rows.Scan(&id, &st, &lastReset, &state, &sum, &rownum); err != nil {
			_ = rows.Close()
			return err
		}
		s, ok := summary[id]
		if !ok {
			s = &hourlySummary{}
			summary[id] = s
			order = append(order, id)
		}
		s.lastReset, s.state, s.sum = lastReset, state, sum
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	now := ts(r.o.Now())
	for _, id := range order {
		s := summary[id]
		if _, err := tx.ExecContext(ctx, "INSERT INTO statistics"+insertStatisticsCols, now, id, startTS, floatArg(nullF(s.mean)),
			floatArg(nullF(s.meanWeight)), floatArg(nullF(s.min)), floatArg(nullF(s.max)), floatArg(nullF(s.lastReset)),
			floatArg(nullF(s.state)), floatArg(nullF(s.sum))); err != nil {
			return err
		}
	}
	return nil
}
