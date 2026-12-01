package recorder

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/units"
)

// The statistics operations behind the recorder's websocket commands:
// list_statistic_ids, statistic_during_period, validate_statistics,
// update_statistics_issues, and the clear, update-metadata, import,
// adjust and change-unit jobs.

// StatisticIDsLister is a recorder platform's list_statistic_ids: the
// statistics it would compile (statisticIDs nil: all; statisticType
// "mean", "sum" or "").
type StatisticIDsLister interface {
	ListStatisticIDs(statisticIDs []string, statisticType string) []StatisticMetaData
}

// StatisticsValidator is a recorder platform's validate_statistics (the
// issues by statistic id, each a {"type", "data"} dict) and
// update_statistics_issues.
type StatisticsValidator interface {
	ValidateStatistics(ctx context.Context) (*pyval.Dict, error)
	UpdateStatisticsIssues(s *Session) error
}

// ValidStatisticID is valid_statistic_id: <domain>:<object id>, both slugs.
func ValidStatisticID(id string) bool {
	// VALID_STATISTIC_ID ends in $, which matches before a final newline.
	id = strings.TrimSuffix(id, "\n")
	domain, object, ok := strings.Cut(id, ":")
	return ok && validStatisticPart(domain) && validStatisticPart(object) && !strings.Contains(id, "__")
}

func validStatisticPart(s string) bool {
	if s == "" || s[0] == '_' || s[len(s)-1] == '_' {
		return false
	}
	for _, c := range []byte(s) {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c == '_') {
			return false
		}
	}
	return true
}

// sortedMeta is the metadata in metadata id order (the table's).
func sortedMeta(m map[string]MetaEntry) []MetaEntry {
	out := make([]MetaEntry, 0, len(m))
	for _, e := range m {
		out = append(out, e)
	}
	slices.SortFunc(out, func(a, b MetaEntry) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// ListStatisticIDs is list_statistic_ids: the statistics in the database
// (in metadata id order), then those the platforms would add, as the
// websocket API's dicts.
func (r *Recorder) ListStatisticIDs(ctx context.Context, statisticIDs []string, statisticType string) (*pyval.List, error) {
	db, done, err := r.reader()
	if err != nil {
		return nil, err
	}
	defer done()
	meta := map[string]MetaEntry{}
	if statisticIDs == nil || len(statisticIDs) > 0 {
		if meta, err = r.metadata(ctx, db, metaFilter{ids: statisticIDs, typ: statisticType}); err != nil {
			return nil, err
		}
	}
	out := pyval.NewList()
	add := func(m StatisticMetaData, display *string) {
		out.Items = append(out.Items, pyval.DictOf("statistic_id", m.StatisticID, "display_unit_of_measurement",
			pyval.Ptr(display), "has_mean", m.MeanType == MeanArithmetic, "mean_type", int64(m.MeanType),
			"has_sum", m.HasSum, "name", pyval.Ptr(m.Name), "source", m.Source,
			"statistics_unit_of_measurement", pyval.Ptr(m.Unit), "unit_class", pyval.Ptr(m.UnitClass)))
	}
	for _, e := range sortedMeta(meta) {
		add(e.Meta, r.DisplayUnit(e.Meta.StatisticID, e.Meta.UnitClass, e.Meta.Unit))
	}
	missing := len(statisticIDs) == 0
	for _, id := range statisticIDs {
		if _, ok := meta[id]; !ok {
			missing = true
		}
	}
	if !missing {
		return out, nil
	}
	for _, pe := range r.platformList() {
		l, ok := pe.p.(StatisticIDsLister)
		if !ok {
			continue
		}
		for _, m := range l.ListStatisticIDs(statisticIDs, statisticType) {
			// The database has a higher priority than the integration.
			if _, ok := meta[m.StatisticID]; ok {
				continue
			}
			meta[m.StatisticID] = MetaEntry{Meta: m}
			add(m, m.Unit)
		}
	}
	return out, nil
}

// ValidateStatistics is validate_statistics: the platforms' issues by
// statistic id.
func (r *Recorder) ValidateStatistics(ctx context.Context) (*pyval.Dict, error) {
	out := pyval.NewDict()
	for _, pe := range r.platformList() {
		v, ok := pe.p.(StatisticsValidator)
		if !ok {
			continue
		}
		d, err := v.ValidateStatistics(ctx)
		if err != nil {
			return nil, err
		}
		for i := range d.Len() {
			k, x := d.At(i)
			_ = out.Set(k, x)
		}
	}
	return out, nil
}

// UpdateStatisticsIssues is update_statistics_issues.
func (r *Recorder) UpdateStatisticsIssues(ctx context.Context) error {
	db, done, err := r.reader()
	if err != nil {
		return err
	}
	defer done()
	s := &Session{r: r, db: db, ctx: ctx}
	for _, pe := range r.platformList() {
		if v, ok := pe.p.(StatisticsValidator); ok {
			if err := v.UpdateStatisticsIssues(s); err != nil {
				return err
			}
		}
	}
	return nil
}

// tableDuration is the period of a statistics table's rows.
func tableDuration(table string) time.Duration {
	if table == "statistics_short_term" {
		return shortTermDuration
	}
	return hourDuration
}

// edgeStatistic is _first_statistic (asc) and _last_statistic.
func edgeStatistic(ctx context.Context, db querier, table string, metadataID int64, order string) (*time.Time, error) {
	var start float64
	err := db.QueryRowContext(ctx, "SELECT "+table+".start_ts FROM "+table+" WHERE "+table+".metadata_id = ? ORDER BY "+
		table+".start_ts "+order+" LIMIT ? OFFSET ?", metadataID, 1, 0).Scan(&start)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	t := FromTS(start)
	return &t, nil
}

// periodFilter is the start_ts filters of a sub-period.
func periodFilter(table string, start, end *time.Time) (string, []any) {
	var q string
	var args []any
	if start != nil {
		q += " AND " + table + ".start_ts >= ?"
		args = append(args, ts(*start))
	}
	if end != nil {
		q += " AND " + table + ".start_ts < ?"
		args = append(args, ts(*end))
	}
	return q, args
}

// maxMeanMin is _MaxMinMeanStatisticSubPeriod.
type maxMeanMin struct {
	max, min, meanAcc, duration *float64
	circular                    [][2]float64
}

// subPeriod is _get_max_mean_min_statistic_in_sub_period.
//
// shortcut: with no column to select (only a mean asked of a statistic
// without one) nothing is queried; HA's select() has no columns.
func subPeriod(ctx context.Context, db querier, acc *maxMeanMin, start, end *time.Time, table string, types Types,
	meta MetaEntry) error {
	var cols []string
	var args []any
	var dest []any
	var mx, avg, count, cmean, cweight, mn sql.NullFloat64
	if types&TypeMax != 0 {
		cols = append(cols, "max("+table+".max) AS max")
		dest = append(dest, &mx)
	}
	mt := meta.Meta.MeanType
	if types&TypeMean != 0 {
		switch mt {
		case MeanArithmetic:
			cols = append(cols, "avg("+table+".mean) AS avg", "count("+table+".mean) AS count")
			dest = append(dest, &avg, &count)
		case MeanCircular:
			sin := "sum(sin(radians(" + table + ".mean)) * " + table + ".mean_weight)"
			cos := "sum(cos(radians(" + table + ".mean)) * " + table + ".mean_weight)"
			cols = append(cols, "degrees(atan2("+sin+", "+cos+")) AS mean",
				"sqrt(power("+sin+", ?) + power("+cos+", ?)) AS mean_weight")
			args = append(args, 2, 2)
			dest = append(dest, &cmean, &cweight)
		}
	}
	if types&TypeMin != 0 {
		cols = append(cols, "min("+table+".min) AS min")
		dest = append(dest, &mn)
	}
	if len(cols) == 0 {
		return nil
	}
	f, fargs := periodFilter(table, start, end)
	q := "SELECT " + strings.Join(cols, ", ") + " FROM " + table + " WHERE " + table + ".metadata_id = ?" + f
	args = append(append(args, meta.ID), fargs...)
	if err := db.QueryRowContext(ctx, q, args...).Scan(dest...); err != nil {
		return err
	}
	if mx.Valid {
		if acc.max == nil || mx.Float64 > *acc.max {
			acc.max = &mx.Float64
		}
	}
	if types&TypeMean != 0 {
		switch mt {
		case MeanArithmetic:
			d := count.Float64 * tableDuration(table).Seconds()
			if avg.Valid {
				acc.duration = addF(acc.duration, d)
				acc.meanAcc = addF(acc.meanAcc, avg.Float64*d)
			}
		case MeanCircular:
			if cmean.Valid && cweight.Valid {
				acc.circular = append(acc.circular, [2]float64{cmean.Float64, cweight.Float64})
			}
		}
	}
	if mn.Valid {
		if acc.min == nil || mn.Float64 < *acc.min {
			acc.min = &mn.Float64
		}
	}
	return nil
}

func addF(p *float64, v float64) *float64 {
	x := v
	if p != nil {
		x = *p + v
	}
	return &x
}

// statPeriods are the head (5-minute), main (hourly) and tail (5-minute)
// sub-periods of statistic_during_period.
type statPeriods struct {
	headStart, headEnd, mainStart, mainEnd, tailStart, tailEnd *time.Time
	tailOnly                                                   bool
}

// StatisticDuringPeriod is statistic_during_period: the max, mean, min
// and change (types; zero: all) of a statistic from start to end (nil:
// open), combining the hourly and 5-minute statistics, in the display
// unit (or the one units asks for by unit class).
func (r *Recorder) StatisticDuringPeriod(ctx context.Context, start, end *time.Time, statisticID string, types Types,
	requested map[string]string) (*pyval.Dict, error) {
	if types == 0 {
		types = TypeMax | TypeMean | TypeMin | TypeChange
	}
	db, done, err := r.reader()
	if err != nil {
		return nil, err
	}
	defer done()
	metadata, err := r.metadata(ctx, db, metaFilter{ids: []string{statisticID}})
	if err != nil {
		return nil, err
	}
	meta, ok := metadata[statisticID]
	if !ok {
		return pyval.NewDict(), nil
	}
	oldest, err := edgeStatistic(ctx, db, "statistics", meta.ID, "ASC")
	if err != nil {
		return nil, err
	}
	var oldest5 *time.Time
	if !ValidStatisticID(statisticID) {
		if oldest5, err = edgeStatistic(ctx, db, "statistics_short_term", meta.ID, "ASC"); err != nil {
			return nil, err
		}
	}
	now := r.now()
	if end != nil && end.After(now) {
		end = &now
	}
	var p statPeriods
	p.tailOnly = start != nil && end != nil && end.Sub(*start) < hourDuration
	switch {
	case !p.tailOnly && oldest != nil && oldest5 != nil && oldest5.Sub(*oldest) < hourDuration &&
		(start == nil || start.Before(*oldest5)):
		// To improve the accuracy of statistics added within the
		// recorder's retention period.
		p.headStart, p.headEnd = oldest5, new(oldest5.Truncate(time.Hour).Add(hourDuration))
	case !p.tailOnly && start != nil && start.Minute() != 0:
		p.headStart, p.headEnd = start, new(start.Truncate(time.Hour).Add(hourDuration))
	}
	switch {
	case end == nil:
		last, err := edgeStatistic(ctx, db, "statistics", meta.ID, "DESC")
		if err != nil {
			return nil, err
		}
		if last != nil {
			p.tailStart = new(last.Add(hourDuration))
		} else {
			p.tailStart = new(now.Truncate(time.Hour))
		}
	case p.tailOnly:
		p.tailStart, p.tailEnd = start, end
	case end.Minute() != 0:
		p.tailStart, p.tailEnd = new(end.Truncate(time.Hour)), end
	}
	if !p.tailOnly {
		p.mainStart, p.mainEnd = start, end
		if p.headEnd != nil {
			p.mainStart = p.headEnd
		}
		if p.tailStart != nil {
			p.mainEnd = p.tailStart
		}
	}
	result := pyval.NewDict()
	if types&(TypeMax|TypeMean|TypeMin) != 0 {
		var acc maxMeanMin
		if p.tailStart != nil {
			if err := subPeriod(ctx, db, &acc, p.tailStart, p.tailEnd, "statistics_short_term", types, meta); err != nil {
				return nil, err
			}
		}
		if !p.tailOnly {
			if err := subPeriod(ctx, db, &acc, p.mainStart, p.mainEnd, "statistics", types, meta); err != nil {
				return nil, err
			}
		}
		if p.headStart != nil {
			if err := subPeriod(ctx, db, &acc, p.headStart, p.headEnd, "statistics_short_term", types, meta); err != nil {
				return nil, err
			}
		}
		if types&TypeMax != 0 {
			_ = result.Set("max", pyval.Ptr(acc.max))
		}
		if types&TypeMean != 0 {
			var mean *float64
			switch meta.Meta.MeanType {
			case MeanCircular:
				if len(acc.circular) > 0 {
					m, _ := WeightedCircularMean(acc.circular)
					mean = &m
				}
			case MeanArithmetic:
				if acc.meanAcc != nil && acc.duration != nil {
					m := *acc.meanAcc / *acc.duration
					mean = &m
				}
			}
			_ = result.Set("mean", pyval.Ptr(mean))
		}
		if types&TypeMin != 0 {
			_ = result.Set("min", pyval.Ptr(acc.min))
		}
	}
	if types&TypeChange != 0 {
		oldestSum := tp0()
		if start != nil {
			if oldestSum, err = oldestSumStatistic(ctx, db, p, oldest, oldest5, meta.ID); err != nil {
				return nil, err
			}
		}
		newestSum, err := newestSumStatistic(ctx, db, p, meta.ID)
		if err != nil {
			return nil, err
		}
		var change *float64
		if oldestSum != nil && newestSum != nil {
			c := *newestSum - *oldestSum
			change = &c
		}
		_ = result.Set("change", pyval.Ptr(change))
	}
	conv := r.displayConverter(meta.Meta, requested)
	if conv == nil {
		return result, nil
	}
	out := pyval.NewDict()
	for i := range result.Len() {
		k, v := result.At(i)
		var f *float64
		if x, ok := v.(float64); ok {
			f = &x
		}
		if k == "change" {
			f = convertChange(conv, f)
		} else if f != nil {
			f = conv(f)
		}
		_ = out.Set(k, pyval.Ptr(f))
	}
	return out, nil
}

func tp0() *float64 { z := 0.0; return &z }

// convertChange is _convert_change: a change does not get the
// converter's offset (10 °C more is 18 °F more).
func convertChange(conv func(*float64) *float64, change *float64) *float64 {
	if change == nil {
		return nil
	}
	c := conv(change)
	if c == nil {
		return nil
	}
	offset := conv(tp0())
	if offset == nil {
		// Zero has no value in an inverse unit, such as km/kWh.
		return c
	}
	x := *c - *offset
	return &x
}

// sumQuery is the newest or oldest non-NULL sum of a table.
func sumQuery(ctx context.Context, db querier, table string, metadataID int64, filter string, args []any,
	order string) (*float64, error) {
	var sum float64
	err := db.QueryRowContext(ctx, "SELECT "+table+".sum FROM "+table+" WHERE "+table+".metadata_id = ? AND "+table+
		".sum IS NOT NULL"+filter+" ORDER BY "+table+".start_ts "+order+" LIMIT ? OFFSET ?",
		append(append([]any{metadataID}, args...), 1, 0)...).Scan(&sum)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &sum, nil
}

// oldestSumInSubPeriod is _get_oldest_sum_statistic_in_sub_period: the
// sum of the row before the period's first full one.
func oldestSumInSubPeriod(ctx context.Context, db querier, start *time.Time, table string, metadataID int64) (*float64, error) {
	var filter string
	var args []any
	if start != nil {
		d := tableDuration(table)
		period := start.Add(d - time.Microsecond).Truncate(d)
		filter = " AND " + table + ".start_ts >= ?"
		args = append(args, ts(period.Add(-d)))
	}
	return sumQuery(ctx, db, table, metadataID, filter, args, "ASC")
}

// oldestSumStatistic is _get_oldest_sum_statistic.
func oldestSumStatistic(ctx context.Context, db querier, p statPeriods, oldest, oldest5 *time.Time,
	metadataID int64) (*float64, error) {
	if !p.tailOnly && p.mainStart != nil && oldest != nil {
		if p.mainStart.Truncate(time.Hour).Add(-hourDuration).Before(*oldest) {
			return tp0(), nil
		}
	}
	if p.headStart != nil && oldest5 != nil && (oldest == nil || oldest5.Before(*oldest) || !oldest5.After(*p.headStart)) {
		s, err := oldestSumInSubPeriod(ctx, db, p.headStart, "statistics_short_term", metadataID)
		if err != nil || s != nil {
			return s, err
		}
	}
	if !p.tailOnly {
		s, err := oldestSumInSubPeriod(ctx, db, p.mainStart, "statistics", metadataID)
		if err != nil || s != nil {
			return s, err
		}
		return tp0(), nil
	}
	if p.tailStart != nil {
		s, err := oldestSumInSubPeriod(ctx, db, p.tailStart, "statistics_short_term", metadataID)
		if err != nil || s != nil {
			return s, err
		}
	}
	return tp0(), nil
}

// newestSumStatistic is _get_newest_sum_statistic.
func newestSumStatistic(ctx context.Context, db querier, p statPeriods, metadataID int64) (*float64, error) {
	newest := func(start, end *time.Time, table string) (*float64, error) {
		f, args := periodFilter(table, start, end)
		return sumQuery(ctx, db, table, metadataID, f, args, "DESC")
	}
	if p.tailStart != nil {
		s, err := newest(p.tailStart, p.tailEnd, "statistics_short_term")
		if err != nil || s != nil {
			return s, err
		}
	}
	if !p.tailOnly {
		s, err := newest(p.mainStart, p.mainEnd, "statistics")
		if err != nil || s != nil {
			return s, err
		}
	}
	if p.headStart != nil {
		return newest(p.headStart, p.headEnd, "statistics_short_term")
	}
	return nil, nil
}

// clearStatisticsTask is ClearStatisticsTask.
type clearStatisticsTask struct {
	ids        []string
	start, end *time.Time
	done       func()
}

// ClearStatistics queues ClearStatisticsTask: the statistics of ids are
// removed (with start and end: the rows overlapping that range); done
// runs after it.
func (r *Recorder) ClearStatistics(ids []string, start, end *time.Time, done func()) {
	r.q.put(clearStatisticsTask{ids: ids, start: start, end: end, done: done})
}

// runClearStatistics is clear_statistics and clear_statistics_range.
//
// shortcut: a failure is logged (HA's session_scope raises it into the
// task loop, which logs it and goes on).
func (r *Recorder) runClearStatistics(t clearStatisticsTask) {
	_, err := r.inTx(func(tx *sql.Tx) (bool, error) {
		if len(t.ids) == 0 {
			return true, nil
		}
		if t.start == nil || t.end == nil {
			_, err := tx.ExecContext(r.ctx, "DELETE FROM statistics_meta WHERE statistics_meta.statistic_id IN ("+
				placeholders(len(t.ids))+")", anys(t.ids)...)
			return true, err
		}
		meta, err := r.metadata(r.ctx, tx, metaFilter{ids: t.ids})
		if err != nil || len(meta) == 0 {
			return true, err
		}
		var ids []int64
		for _, m := range meta {
			ids = append(ids, m.ID)
		}
		for _, table := range []string{"statistics_short_term", "statistics"} {
			if _, err := tx.ExecContext(r.ctx, "DELETE FROM "+table+" WHERE "+table+".metadata_id IN ("+
				placeholders(len(ids))+") AND "+table+".start_ts > ? AND "+table+".start_ts < ?",
				append(anys(ids), ts(t.start.Add(-tableDuration(table))), ts(*t.end))...); err != nil {
				return false, err
			}
		}
		return true, nil
	})
	if err != nil {
		r.log.Error(fmt.Sprintf("Error executing clear statistics: %s", err), "logger", loggerCore)
	}
	if t.done != nil {
		t.done()
	}
}

// updateStatisticsMetadataTask is UpdateStatisticsMetadataTask: updates
// unit_class/unit_of_measurement and/or renames statistic_id.
type updateStatisticsMetadataTask struct {
	id              string
	newID           string
	updateUnit      bool
	unitClass, unit *string
	done            func()
}

// UpdateStatisticsMetadata checks the unit (async_update_statistics_metadata)
// and queues UpdateStatisticsMetadataTask; unitClassSet false is a
// missing unit_class, which is taken from the unit.
func (r *Recorder) UpdateStatisticsMetadata(id string, unitClass *string, unitClassSet bool, unit *string,
	done func()) error {
	if !unitClassSet {
		unitClass = nil
		if c := StatisticUnitConverter(unit); c != nil {
			unitClass = &c.UnitClass
		}
	}
	if err := checkUnitClass(unitClass, unit); err != nil {
		return err
	}
	r.q.put(updateStatisticsMetadataTask{id: id, updateUnit: true, unitClass: unitClass, unit: unit, done: done})
	return nil
}

// RenameStatistic queues UpdateStatisticsMetadataTask to rename a recorder
// statistic_id from oldID to newID (async_update_statistics_metadata with
// new_statistic_id).
func (r *Recorder) RenameStatistic(oldID, newID string, done func()) {
	r.q.put(updateStatisticsMetadataTask{id: oldID, newID: newID, done: done})
}

// checkUnitClass is the unit class check of async_update_statistics_metadata
// and _async_import_statistics.
func checkUnitClass(unitClass, unit *string) error {
	if unitClass == nil {
		return nil
	}
	c := UnitClassConverter(unitClass)
	if c == nil {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Unsupported unit_class: '%s'", *unitClass)}
	}
	if !c.IsValid(unit) {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Unsupported unit_of_measurement '%s' for unit_class '%s'",
			pyval.Deref(unit, "None"), *unitClass)}
	}
	return nil
}

// runUpdateStatisticsMetadata is update_statistics_metadata
// (update_unit_of_measurement and update_statistic_id).
//
// shortcut: a failure is logged, as in runClearStatistics.
func (r *Recorder) runUpdateStatisticsMetadata(t updateStatisticsMetadataTask) {
	if t.updateUnit {
		_, err := r.inTx(func(tx *sql.Tx) (bool, error) {
			_, err := tx.ExecContext(r.ctx, "UPDATE statistics_meta SET unit_of_measurement=?, unit_class=? WHERE "+
				"statistics_meta.statistic_id = ?", pyval.Ptr(t.unit), pyval.Ptr(t.unitClass), t.id)
			return true, err
		})
		if err != nil {
			r.log.Error(fmt.Sprintf("Error executing update statistics metadata: %s", err), "logger", loggerCore)
		}
	}
	if t.newID != "" {
		_, err := r.inTx(func(tx *sql.Tx) (bool, error) {
			var existing int
			err := tx.QueryRowContext(r.ctx, "SELECT 1 FROM statistics_meta WHERE statistic_id = ?", t.newID).Scan(&existing)
			if err == nil {
				r.log.Error(fmt.Sprintf("Cannot rename statistic_id `%s` to `%s` because the new statistic_id is already in use",
					t.id, t.newID), "logger", loggerStatisticsMeta)
				return false, nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return false, err
			}
			_, err = tx.ExecContext(r.ctx, "UPDATE statistics_meta SET statistic_id = ? WHERE statistic_id = ? AND source = ?",
				t.newID, t.id, Domain)
			return true, err
		})
		if err != nil && !r.filterUniqueConstraintError(err, "statistic") {
			r.log.Error(fmt.Sprintf("Error executing update statistics metadata: %s", err), "logger", loggerCore)
		}
	}
	if t.done != nil {
		t.done()
	}
}

// ImportNaive says which datetimes of an imported row are naive.
type ImportNaive struct{ Start, LastReset bool }

// importStatisticsTask is ImportStatisticsTask (into statistics).
type importStatisticsTask struct {
	meta  StatisticMetaData
	stats []StatisticData
}

// ImportStatistics is async_import_statistics (an entity's statistic) and
// async_add_external_statistics (<domain>:<id>) from the websocket API:
// the checks, then ImportStatisticsTask. unitClassSet false is a missing
// unit_class, which is taken from the unit; the starts must be aware.
func (r *Recorder) ImportStatistics(meta StatisticMetaData, unitClassSet bool, stats []StatisticData,
	naive []ImportNaive) error {
	if core.ValidEntityID(meta.StatisticID) {
		if meta.Source == "" || meta.Source != Domain {
			return &core.HomeAssistantError{Msg: "Invalid source"}
		}
	} else {
		if !ValidStatisticID(meta.StatisticID) {
			return &core.HomeAssistantError{Msg: "Invalid statistic_id"}
		}
		domain, _, _ := strings.Cut(meta.StatisticID, ":")
		if meta.Source == "" || meta.Source != domain {
			return &core.HomeAssistantError{Msg: "Invalid source"}
		}
	}
	if !unitClassSet {
		meta.UnitClass = nil
		if c := StatisticUnitConverter(meta.Unit); c != nil {
			meta.UnitClass = &c.UnitClass
		}
	}
	if err := checkUnitClass(meta.UnitClass, meta.Unit); err != nil {
		return err
	}
	for i := range stats {
		st := stats[i].Start
		if i < len(naive) && naive[i].Start {
			return &core.HomeAssistantError{Msg: "Naive timestamp: no or invalid timezone info provided"}
		}
		if st.Minute() != 0 || st.Second() != 0 || st.Nanosecond() != 0 {
			return &core.HomeAssistantError{Msg: "Invalid timestamp: timestamps must be from the top of the hour " +
				"(minutes and seconds = 0)"}
		}
		stats[i].Start = st.UTC()
		if stats[i].LastReset != nil {
			if i < len(naive) && naive[i].LastReset {
				return &core.HomeAssistantError{Msg: "Naive timestamp"}
			}
			stats[i].LastReset = new(stats[i].LastReset.UTC())
		}
	}
	r.q.put(importStatisticsTask{meta: meta, stats: stats})
	return nil
}

// runImportStatistics is import_statistics (_import_statistics_with_session):
// false when it is to be run again.
func (r *Recorder) runImportStatistics(t importStatisticsTask) bool {
	const table = "statistics"
	return r.retryableJobFiltered("statistics", "statistic", func(tx *sql.Tx) (bool, error) {
		old, err := r.metadata(r.ctx, tx, metaFilter{ids: []string{t.meta.StatisticID}})
		if err != nil {
			return false, err
		}
		metadataID, _, err := r.updateOrAddMeta(r.ctx, tx, t.meta, old)
		if err != nil {
			return false, err
		}
		now := float64(time.Now().UnixMicro()) / 1e6
		starts := make([]float64, len(t.stats))
		for i, s := range t.stats {
			starts[i] = ts(s.Start)
		}
		existing := map[float64]int64{}
		for chunk := range chunks(starts, maxBindVars-1) {
			rows, err := tx.QueryContext(r.ctx, "SELECT "+table+".start_ts, "+table+".id FROM "+table+" WHERE "+table+
				".metadata_id = ? AND "+table+".start_ts IN ("+placeholders(len(chunk))+")",
				append([]any{metadataID}, anys(chunk)...)...)
			if err != nil {
				return false, err
			}
			for rows.Next() {
				var st float64
				var id int64
				if err := rows.Scan(&st, &id); err != nil {
					_ = rows.Close()
					return false, err
				}
				existing[st] = id
			}
			_ = rows.Close()
			if err := rows.Err(); err != nil {
				return false, err
			}
		}
		// The rows are inserted first (SQLAlchemy's flush), then the
		// existing ones updated; a start given twice takes the later values.
		var inserts []StatisticData
		insertAt := map[float64]int{}
		updates := map[int64]StatisticData{}
		var updateOrder []int64
		for i, s := range t.stats {
			if id, ok := existing[starts[i]]; ok {
				if _, seen := updates[id]; !seen {
					updateOrder = append(updateOrder, id)
				}
				updates[id] = s
			} else if j, ok := insertAt[starts[i]]; ok {
				s.MeanWeight = inserts[j].MeanWeight
				inserts[j] = s
			} else {
				insertAt[starts[i]] = len(inserts)
				inserts = append(inserts, s)
			}
		}
		for _, s := range inserts {
			if err := insertStatistics(r.ctx, tx, table, metadataID, s, now); err != nil {
				return false, err
			}
		}
		for _, id := range updateOrder {
			s := updates[id]
			var lastReset any
			if s.LastReset != nil {
				lastReset = ts(*s.LastReset)
			}
			if _, err := tx.ExecContext(r.ctx, "UPDATE "+table+" SET mean=?, min=?, max=?, last_reset_ts=?, state=?, sum=? "+
				"WHERE "+table+".id = ?", pyval.Ptr(s.Mean), pyval.Ptr(s.Min), pyval.Ptr(s.Max), lastReset, pyval.Ptr(s.State),
				pyval.Ptr(s.Sum), id); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

// adjustStatisticsTask is AdjustStatisticsTask.
type adjustStatisticsTask struct {
	id     string
	start  time.Time
	adjust float64
	unit   *string
}

// AdjustSumStatistics queues AdjustStatisticsTask: adjustment (in unit)
// is added to the sums from start.
func (r *Recorder) AdjustSumStatistics(id string, start time.Time, adjustment float64, unit *string) {
	r.q.put(adjustStatisticsTask{id: id, start: start, adjust: adjustment, unit: unit})
}

// runAdjustStatistics is adjust_statistics: false when it is to be run
// again.
func (r *Recorder) runAdjustStatistics(t adjustStatisticsTask) bool {
	return r.retryableJob("adjust_statistics", func(tx *sql.Tx) (bool, error) {
		meta, err := r.metadata(r.ctx, tx, metaFilter{ids: []string{t.id}})
		if err != nil {
			return false, err
		}
		m, ok := meta[t.id]
		if !ok {
			return true, nil
		}
		adj := t.adjust
		if !pyval.PtrEqual(t.unit, m.Meta.Unit) {
			if c := converterFor(m.Meta.UnitClass, m.Meta.Unit); c != nil {
				f, err := c.Factory(t.unit, m.Meta.Unit)
				if err != nil {
					return false, err
				}
				if adj, err = f(adj); err != nil {
					return false, err
				}
			}
		}
		// The hourly rows from the hour's start: replace(minute=0) keeps
		// the seconds.
		hourStart := t.start.Add(-time.Duration(t.start.Minute()) * time.Minute)
		for _, x := range []struct {
			table string
			start time.Time
		}{{"statistics_short_term", t.start}, {"statistics", hourStart}} {
			if _, err := tx.ExecContext(r.ctx, "UPDATE "+x.table+" SET sum=("+x.table+".sum + ?) WHERE "+x.table+
				".metadata_id = ? AND "+x.table+".start_ts >= ?", adj, m.ID, ts(x.start)); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

// UnitClassConverters are the converters of UNIT_CLASS_TO_UNIT_CONVERTER,
// in its order.
func UnitClassConverters() []*units.Converter {
	return append(append([]*units.Converter(nil), primaryUnitConverters...), secondaryUnitConverters...)
}

// CanConvertUnits is can_convert_units.
func CanConvertUnits(unitClass, from, to *string) bool {
	c := converterFor(unitClass, from)
	return c != nil && c.IsValid(from) && c.IsValid(to)
}

// changeStatisticsUnitTask is ChangeStatisticsUnitTask.
type changeStatisticsUnitTask struct {
	id       string
	new, old *string
}

// ChangeStatisticsUnit is async_change_statistics_unit: the checks, then
// ChangeStatisticsUnitTask (all rows converted to the new unit).
func (r *Recorder) ChangeStatisticsUnit(ctx context.Context, id string, newUnit, oldUnit *string) error {
	meta, err := r.Metadata(ctx, []string{id}, "", nil)
	if err != nil {
		return err
	}
	m, ok := meta[id]
	if !ok {
		return &core.HomeAssistantError{Msg: "No metadata found for " + id}
	}
	if !CanConvertUnits(m.Meta.UnitClass, oldUnit, newUnit) {
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Can't convert %s to %s", pyval.Deref(oldUnit, "None"), pyval.Deref(newUnit, "None"))}
	}
	r.q.put(changeStatisticsUnitTask{id: id, new: newUnit, old: oldUnit})
	return nil
}

// runChangeStatisticsUnit is change_statistics_unit.
//
// shortcut: a failure is logged, as in runClearStatistics.
func (r *Recorder) runChangeStatisticsUnit(t changeStatisticsUnitTask) {
	_, err := r.inTx(func(tx *sql.Tx) (bool, error) {
		meta, err := r.metadata(r.ctx, tx, metaFilter{ids: []string{t.id}})
		if err != nil {
			return false, err
		}
		m, ok := meta[t.id]
		// Guard against the statistics being removed or updated before
		// the job runs.
		if !ok || m.Meta.Source != Domain || !pyval.PtrEqual(m.Meta.Unit, t.old) {
			r.log.Warn("Could not change statistics unit for "+t.id, "logger", loggerStatistics)
			return true, nil
		}
		c := converterFor(m.Meta.UnitClass, t.old)
		if c == nil || !c.IsValid(t.old) || !c.IsValid(t.new) {
			return false, &core.HomeAssistantError{}
		}
		if pyval.PtrEqual(t.old, t.new) {
			r.log.Warn(fmt.Sprintf("Statistics unit of measurement for %s is already %s", t.id, pyval.Deref(t.new, "None")),
				"logger", loggerStatistics)
			return true, nil
		}
		conv, err := c.FactoryAllowNone(t.old, t.new)
		if err != nil {
			return false, err
		}
		for _, table := range []string{"statistics", "statistics_short_term"} {
			if err := convertTable(r.ctx, tx, table, m.ID, conv); err != nil {
				return false, err
			}
		}
		_, err = tx.ExecContext(r.ctx, "UPDATE statistics_meta SET unit_of_measurement=?, unit_class=? WHERE "+
			"statistics_meta.statistic_id = ?", pyval.Ptr(t.new), pyval.Ptr(m.Meta.UnitClass), t.id)
		return true, err
	})
	if err != nil {
		r.log.Error(fmt.Sprintf("Error executing change statistics unit: %s", err), "logger", loggerCore)
	}
}

// convertTable is _change_statistics_unit_for_table.
func convertTable(ctx context.Context, tx *sql.Tx, table string, metadataID int64, conv func(*float64) *float64) error {
	rows, err := tx.QueryContext(ctx, "SELECT "+table+".id, "+table+".mean, "+table+".min, "+table+".max, "+table+
		".state, "+table+".sum FROM "+table+" WHERE "+table+".metadata_id = ?", metadataID)
	if err != nil {
		return err
	}
	type row struct {
		id int64
		v  [5]sql.NullFloat64
	}
	var all []row
	for rows.Next() {
		var x row
		if err := rows.Scan(&x.id, &x.v[0], &x.v[1], &x.v[2], &x.v[3], &x.v[4]); err != nil {
			_ = rows.Close()
			return err
		}
		all = append(all, x)
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	if len(all) == 0 {
		return nil
	}
	stmt, err := tx.PrepareContext(ctx, "UPDATE "+table+" SET mean=?, min=?, max=?, state=?, sum=? WHERE "+table+".id = ?")
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	var args [6]any
	for _, x := range all {
		for i, v := range x.v {
			f := nullF(v)
			if f != nil {
				f = conv(f)
			}
			args[i] = pyval.Ptr(f)
		}
		args[5] = x.id
		if _, err := stmt.ExecContext(ctx, args[:]...); err != nil {
			return err
		}
	}
	return nil
}

// Info is the recorder/info result.
func (r *Recorder) Info() *pyval.Dict {
	r.listenMu.Lock()
	recording := r.unlisten != nil
	r.listenMu.Unlock()
	running := true
	select {
	case <-r.done:
		running = false
	default:
	}
	return pyval.DictOf("backlog", int64(r.q.len()), "db_in_default_location", r.url == DefaultURL(r.o.ConfigDir),
		"max_backlog", int64(maxQueueBacklog),
		"migration_in_progress", r.migrationInProgress.Load(),
		"migration_is_live", r.migrationIsLive.Load(),
		"recording", recording, "thread_running", running)
}
