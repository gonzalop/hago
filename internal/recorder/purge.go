package recorder

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Purging is purge.py, repack.py and periodic_db_cleanups, run by the
// recorder goroutine as HA's recorder thread runs PurgeTask,
// PurgeEntitiesTask and PerodicCleanupTask.
//
// The database is at schema 53 with its data migrations done (validateSchema),
// so states rows never carry the legacy event_id link: the legacy purge of
// purge_old_data (use_legacy_events_index) cannot apply.
//
// shortcut: the attributes/data ids still in use are found with one
// DISTINCT query on every engine (HA uses a correlated subquery instead on
// MariaDB releases with slow IN ranges); the rows found are the same.

const (
	// maxBindVars is DEFAULT_MAX_BIND_VARS.
	maxBindVars = 4000
	// statesBatchesPerPurge and eventsBatchesPerPurge are
	// DEFAULT_STATES_BATCHES_PER_PURGE and DEFAULT_EVENTS_BATCHES_PER_PURGE.
	statesBatchesPerPurge = 20
	eventsBatchesPerPurge = 15
)

// allTables is ALL_TABLES (OPTIMIZE TABLE).
var allTables = []string{"states", "state_attributes", "events", "event_data", "event_types", "recorder_runs",
	"schema_changes", "migration_changes", "states_meta", "statistics", "statistics_meta", "statistics_runs",
	"statistics_short_term"}

// The purge tasks.
type (
	// purgeTask is PurgeTask.
	purgeTask struct {
		before              time.Time
		repack, applyFilter bool
	}
	// purgeEntitiesTask is PurgeEntitiesTask.
	purgeEntitiesTask struct {
		filter func(string) bool
		before time.Time
	}
	// cleanupTask is PerodicCleanupTask.
	cleanupTask struct{}
)

// runPurge is PurgeTask.run: an unfinished purge is queued again.
func (r *Recorder) runPurge(t purgeTask) {
	if r.purgeOldData(t.before, t.repack, t.applyFilter) {
		r.periodicCleanups()
		return
	}
	r.q.put(t)
}

// runPurgeEntities is PurgeEntitiesTask.run.
func (r *Recorder) runPurgeEntities(t purgeEntitiesTask) {
	if !r.purgeEntityData(t.filter, t.before) {
		r.q.put(t)
	}
}

// nightly is async_nightly_tasks (04:12 local time).
func (r *Recorder) nightly(now time.Time) {
	if !r.o.AutoPurge {
		r.q.put(cleanupTask{})
		return
	}
	repack := r.o.AutoRepack && isSecondSunday(now)
	r.q.put(purgeTask{before: r.now().AddDate(0, 0, -r.o.KeepDays), repack: repack})
}

// isSecondSunday is is_second_sunday.
func isSecondSunday(t time.Time) bool {
	return t.Weekday() == time.Sunday && t.Day() >= 8 && t.Day() <= 14
}

// retryableMySQLErrors is RETRYABLE_MYSQL_ERRORS.
var retryableMySQLErrors = []uint16{1205, 1206, 1213}

// recorderIssuesURL is the issue tracker URL logged by
// filter_unique_constraint_integrity_error.
const recorderIssuesURL = "https://github.com/home-assistant/core/issues?q=is%3Aopen+is%3Aissue+label%3A%22integration%3A+recorder%22"

// isUniqueConstraintError reports whether err is a UNIQUE constraint violation
// for the active database dialect.
func (r *Recorder) isUniqueConstraintError(err error) bool {
	if err == nil || r.d == nil {
		return false
	}
	switch r.d.name() {
	case "sqlite":
		return strings.Contains(err.Error(), "UNIQUE constraint failed")
	case "mysql":
		var me *mysql.MySQLError
		return errors.As(err, &me) && me.Number == 1062
	}
	return false
}

// filterUniqueConstraintError is filter_unique_constraint_integrity_error:
// logs a warning and returns true when err is a UNIQUE constraint violation
// for rowType ("statistic", "state").
func (r *Recorder) filterUniqueConstraintError(err error, rowType string) bool {
	if !r.isUniqueConstraintError(err) {
		return false
	}
	r.log.Warn(fmt.Sprintf("Blocked attempt to insert duplicated %s rows, please report at %s", rowType, recorderIssuesURL),
		"logger", loggerUtil, "error", err)
	return true
}

// retryableJob is retryable_database_job: a job that fails with a
// retryable MySQL error is tried again after db_retry_wait, any other
// failure ends it.
//
// shortcut: every error other than the retryable ones is logged as HA
// logs an OperationalError (HA lets the others reach the task loop, which
// logs them with a traceback and reopens the session).
func (r *Recorder) retryableJob(description string, job func(tx *sql.Tx) (bool, error)) bool {
	return r.retryableJobFiltered(description, "", job)
}

// retryableJobFiltered is retryableJob with HA's
// filter_unique_constraint_integrity_error applied when uniqueRowType != "".
func (r *Recorder) retryableJobFiltered(description, uniqueRowType string, job func(tx *sql.Tx) (bool, error)) bool {
	done, err := r.inTx(job)
	if err == nil {
		return done
	}
	if uniqueRowType != "" && r.filterUniqueConstraintError(err, uniqueRowType) {
		return true
	}
	if r.handleDatabaseError(err) {
		return true
	}
	var me *mysql.MySQLError
	if r.d.name() == "mysql" && errors.As(err, &me) && slices.Contains(retryableMySQLErrors, me.Number) {
		r.log.Info(fmt.Sprintf("%s; %s not completed, retrying", me.Message, description), "logger", loggerUtil)
		select {
		case <-time.After(r.o.RetryWait):
		case <-r.ctx.Done():
		}
		return false
	}
	r.log.Error(fmt.Sprintf("Error executing %s: %s", description, err), "logger", loggerUtil)
	return true
}

// inTx is session_scope: the job's statements commit together.
func (r *Recorder) inTx(job func(tx *sql.Tx) (bool, error)) (bool, error) {
	tx, err := r.db.BeginTx(r.ctx, nil)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback() }()
	done, err := job(tx)
	if err != nil {
		return false, err
	}
	return done, tx.Commit()
}

// purgeOldData is purge_old_data.
func (r *Recorder) purgeOldData(before time.Time, repack, applyFilter bool) bool {
	r.log.Debug("Purging states and events before target "+before.Format("2006-01-02 15:04:05"), "logger", loggerPurge)
	finished := r.retryableJob("purge", func(tx *sql.Tx) (bool, error) {
		p := &purger{r: r, tx: tx}
		more, err := p.statesAndAttributes(before)
		if err != nil {
			return false, err
		}
		moreEvents, err := p.eventsAndData(before)
		if err != nil {
			return false, err
		}
		moreRuns, err := p.statisticsRuns(before)
		if err != nil {
			return false, err
		}
		moreShort, err := p.shortTermStatistics(before)
		if err != nil {
			return false, err
		}
		if more || moreEvents || moreRuns || moreShort {
			r.log.Debug("Purging hasn't fully completed yet", "logger", loggerPurge)
			return false, nil
		}
		if applyFilter {
			done, err := p.filteredData()
			if err != nil {
				return false, err
			}
			if !done {
				r.log.Debug("Cleanup filtered data hasn't fully completed yet", "logger", loggerPurge)
				return false, nil
			}
		}
		if err := p.oldEventTypes(); err != nil {
			return false, err
		}
		if err := p.oldEntityIDs(); err != nil {
			return false, err
		}
		return true, p.oldRecorderRuns(before)
	})
	if finished {
		// recorder_runs_manager and states_manager.load_from_db.
		if err := r.loadOldest(); err != nil {
			r.log.Error("Error loading the oldest state", "logger", loggerPurge, "error", err)
		}
	}
	if finished && repack {
		r.repack()
	}
	return finished
}

// purgeEntityData is purge_entity_data.
func (r *Recorder) purgeEntityData(filter func(string) bool, before time.Time) bool {
	return r.retryableJob("purge_entity_data", func(tx *sql.Tx) (bool, error) {
		p := &purger{r: r, tx: tx}
		metas, err := p.metadata(func(entityID string) bool { return filter != nil && filter(entityID) })
		if err != nil {
			return false, err
		}
		r.log.Debug(fmt.Sprintf("Purging entity data for %v", metas), "logger", loggerPurge)
		if len(metas) == 0 {
			return true, nil
		}
		done, err := p.filteredStates(metas, ts(before))
		if err != nil || !done {
			if err == nil {
				r.log.Debug("Purging entity data hasn't fully completed yet", "logger", loggerPurge)
			}
			return false, err
		}
		return true, p.oldEntityIDs()
	})
}

// repack is repack_database.
func (r *Recorder) repack() {
	var err error
	if r.d.name() == "sqlite" {
		r.log.Debug("Vacuuming SQL DB to free space", "logger", loggerRepack)
		_, err = r.db.ExecContext(r.ctx, "VACUUM")
	} else {
		r.log.Debug("Optimizing SQL DB to free space", "logger", loggerRepack)
		var rows *sql.Rows
		if rows, err = r.db.QueryContext(r.ctx, "OPTIMIZE TABLE "+strings.Join(allTables, ",")); err == nil {
			for rows.Next() {
			}
			err = errors.Join(rows.Err(), rows.Close())
		}
	}
	if err != nil {
		r.log.Error(fmt.Sprintf("Error executing repack: %s", err), "logger", loggerCore)
	}
}

// periodicCleanups is periodic_db_cleanups: a WAL checkpoint on SQLite.
func (r *Recorder) periodicCleanups() {
	if r.d.name() != "sqlite" {
		return
	}
	r.log.Debug("WAL checkpoint", "logger", loggerUtil)
	conn, err := r.db.Conn(r.ctx)
	if err == nil {
		defer func() { _ = conn.Close() }()
		if _, err = conn.ExecContext(r.ctx, "PRAGMA wal_checkpoint(TRUNCATE);"); err == nil {
			_, err = conn.ExecContext(r.ctx, "PRAGMA OPTIMIZE;")
		}
	}
	if err != nil {
		r.log.Error(fmt.Sprintf("Error executing periodic cleanups: %s", err), "logger", loggerCore)
	}
}

// purger runs the statements of one purge session and keeps the writer's
// caches in step with the rows it deletes.
type purger struct {
	r  *Recorder
	tx *sql.Tx
}

func (p *purger) ctx() context.Context { return p.r.ctx }

// ids runs a query of (id, nullable id) rows.
func (p *purger) ids(query string, args ...any) (ids, refs []int64, err error) {
	rows, err := p.tx.QueryContext(p.ctx(), query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id int64
		var ref sql.NullInt64
		if err := rows.Scan(&id, &ref); err != nil {
			return nil, nil, err
		}
		ids = append(ids, id)
		if ref.Valid && ref.Int64 != 0 {
			refs = append(refs, ref.Int64)
		}
	}
	return ids, refs, rows.Err()
}

// column runs a one-column query of ids.
func (p *purger) column(query string, args ...any) ([]int64, error) {
	rows, err := p.tx.QueryContext(p.ctx(), query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []int64
	for rows.Next() {
		var id sql.NullInt64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if id.Valid {
			out = append(out, id.Int64)
		}
	}
	return out, rows.Err()
}

// in runs query, whose "%s" is an IN list, for the ids in chunks of
// max_bind_vars (chunked_or_all); extra are the arguments after the list.
func (p *purger) in(query string, ids []int64, each func(*sql.Rows) error, extra ...any) (int64, error) {
	var n int64
	for c := range slices.Chunk(ids, maxBindVars) {
		args := make([]any, len(c), len(c)+len(extra))
		for i, id := range c {
			args[i] = id
		}
		args = append(args, extra...)
		q := fmt.Sprintf(query, strings.TrimSuffix(strings.Repeat("?,", len(c)), ","))
		if each == nil {
			res, err := p.tx.ExecContext(p.ctx(), q, args...)
			if err != nil {
				return n, err
			}
			k, _ := res.RowsAffected()
			n += k
			continue
		}
		rows, err := p.tx.QueryContext(p.ctx(), q, args...)
		if err != nil {
			return n, err
		}
		for rows.Next() {
			if err := each(rows); err != nil {
				_ = rows.Close()
				return n, err
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return n, err
		}
	}
	return n, nil
}

func (p *purger) debug(msg string) { p.r.log.Debug(msg, "logger", loggerPurge) }

// statesAndAttributes is _purge_states_and_attributes_ids.
func (p *purger) statesAndAttributes(before time.Time) (bool, error) {
	more := true
	attrs := map[int64]bool{}
	for range statesBatchesPerPurge {
		ids, refs, err := p.ids("SELECT state_id, attributes_id FROM states WHERE last_updated_ts < ? LIMIT ?",
			ts(before), maxBindVars)
		if err != nil {
			return false, err
		}
		p.debug(fmt.Sprintf("Selected %d state ids and %d attributes_ids to remove", len(ids), len(set(refs))))
		if len(ids) == 0 {
			more = false
			break
		}
		if err := p.stateIDs(ids); err != nil {
			return false, err
		}
		for _, id := range refs {
			attrs[id] = true
		}
	}
	if err := p.unusedAttributes(attrs); err != nil {
		return false, err
	}
	p.debug(fmt.Sprintf("After purging states and attributes_ids remaining=%s", pyBool(more)))
	return more, nil
}

// eventsAndData is _purge_events_and_data_ids.
func (p *purger) eventsAndData(before time.Time) (bool, error) {
	more := true
	data := map[int64]bool{}
	for range eventsBatchesPerPurge {
		ids, refs, err := p.ids("SELECT event_id, data_id FROM events WHERE time_fired_ts < ? LIMIT ?",
			ts(before), maxBindVars)
		if err != nil {
			return false, err
		}
		p.debug(fmt.Sprintf("Selected %d event ids and %d data_ids to remove", len(ids), len(set(refs))))
		if len(ids) == 0 {
			more = false
			break
		}
		if err := p.eventIDs(ids); err != nil {
			return false, err
		}
		for _, id := range refs {
			data[id] = true
		}
	}
	if err := p.unusedData(data); err != nil {
		return false, err
	}
	p.debug(fmt.Sprintf("After purging event and data_ids remaining=%s", pyBool(more)))
	return more, nil
}

// stateIDs is _purge_state_ids: states pointing at the purged ones lose
// their old_state_id first.
func (p *purger) stateIDs(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	n, err := p.in("UPDATE states SET old_state_id = NULL WHERE old_state_id IN (%s)", ids, nil)
	if err != nil {
		return err
	}
	p.debug(fmt.Sprintf("Updated %d states to remove old_state_id", n))
	if n, err = p.in("DELETE FROM states WHERE state_id IN (%s)", ids, nil); err != nil {
		return err
	}
	p.debug(fmt.Sprintf("Deleted %d states", n))
	// evict_purged_state_ids
	purged := set(ids)
	w := p.r.w
	for entityID, id := range w.lastCommitted {
		if purged[id] {
			delete(w.lastCommitted, entityID)
		}
	}
	return nil
}

// eventIDs is _purge_event_ids.
func (p *purger) eventIDs(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	n, err := p.in("DELETE FROM events WHERE event_id IN (%s)", ids, nil)
	if err == nil {
		p.debug(fmt.Sprintf("Deleted %d events", n))
	}
	return err
}

// unused returns the ids of candidates no row of table references by col
// (_select_unused_attributes_ids, _select_unused_event_data_ids).
func (p *purger) unused(table, col string, candidates map[int64]bool) ([]int64, error) {
	if len(candidates) == 0 {
		return nil, nil
	}
	ids := sortedIDs(candidates)
	seen := map[int64]bool{}
	_, err := p.in("SELECT DISTINCT "+col+" FROM "+table+" WHERE "+col+" IN (%s)", ids, func(rows *sql.Rows) error {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return err
		}
		seen[id] = true
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []int64
	for _, id := range ids {
		if !seen[id] {
			out = append(out, id)
		}
	}
	return out, nil
}

// unusedAttributes is _purge_unused_attributes_ids.
func (p *purger) unusedAttributes(candidates map[int64]bool) error {
	ids, err := p.unused("states", "attributes_id", candidates)
	if err != nil || len(candidates) == 0 {
		return err
	}
	p.debug(fmt.Sprintf("Selected %d shared attributes to remove", len(ids)))
	return p.attributesIDs(ids)
}

// attributesIDs is _purge_batch_attributes_ids.
func (p *purger) attributesIDs(ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	n, err := p.in("DELETE FROM state_attributes WHERE attributes_id IN (%s)", ids, nil)
	if err != nil {
		return err
	}
	p.debug(fmt.Sprintf("Deleted %d attribute states", n))
	p.r.w.attrIDs.evict(set(ids))
	return nil
}

// unusedData is _purge_unused_data_ids.
func (p *purger) unusedData(candidates map[int64]bool) error {
	ids, err := p.unused("events", "data_id", candidates)
	if err != nil || len(candidates) == 0 {
		return err
	}
	p.debug(fmt.Sprintf("Selected %d shared event data to remove", len(ids)))
	if len(ids) == 0 {
		return nil
	}
	n, err := p.in("DELETE FROM event_data WHERE data_id IN (%s)", ids, nil)
	if err != nil {
		return err
	}
	p.debug(fmt.Sprintf("Deleted %d data events", n))
	p.r.w.dataIDs.evict(set(ids))
	return nil
}

// statisticsRuns is _select_statistics_runs_to_purge and
// _purge_statistics_runs: the newest run is kept.
func (p *purger) statisticsRuns(before time.Time) (bool, error) {
	runs, err := p.column("SELECT run_id FROM statistics_runs WHERE start < ? LIMIT ?", p.r.d.timeValue(before), maxBindVars)
	if err != nil {
		return false, err
	}
	more := len(runs) == maxBindVars
	last, err := p.column("SELECT MAX(run_id) FROM statistics_runs")
	if err != nil {
		return false, err
	}
	p.debug(fmt.Sprintf("Selected %d statistic runs to remove", len(runs)))
	if len(last) == 1 && last[0] != 0 {
		if i := slices.Index(runs, last[0]); i >= 0 {
			runs = slices.Delete(runs, i, i+1)
		}
	}
	if len(runs) > 0 {
		n, err := p.in("DELETE FROM statistics_runs WHERE run_id IN (%s)", runs, nil)
		if err != nil {
			return false, err
		}
		p.debug(fmt.Sprintf("Deleted %d statistic runs", n))
	}
	return more, nil
}

// shortTermStatistics is _select_short_term_statistics_to_purge and
// _purge_short_term_statistics.
func (p *purger) shortTermStatistics(before time.Time) (bool, error) {
	ids, err := p.column("SELECT id FROM statistics_short_term WHERE start_ts < ? LIMIT ?", ts(before), maxBindVars)
	if err != nil {
		return false, err
	}
	p.debug(fmt.Sprintf("Selected %d short term statistics to remove", len(ids)))
	if len(ids) > 0 {
		n, err := p.in("DELETE FROM statistics_short_term WHERE id IN (%s)", ids, nil)
		if err != nil {
			return false, err
		}
		p.debug(fmt.Sprintf("Deleted %d short term statistics", n))
	}
	return len(ids) == maxBindVars, nil
}

// oldRecorderRuns is _purge_old_recorder_runs: ended runs before the
// target, never the current one.
func (p *purger) oldRecorderRuns(before time.Time) error {
	end := p.r.d.quote("end")
	res, err := p.tx.ExecContext(p.ctx(), "DELETE FROM recorder_runs WHERE "+end+" IS NOT NULL AND "+end+" < ? AND run_id != ?",
		p.r.d.timeValue(before), p.r.runID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	p.debug(fmt.Sprintf("Deleted %d recorder_runs", n))
	return nil
}

// named runs a query of (id, name) rows.
func (p *purger) named(query string) ([]int64, []string, error) {
	rows, err := p.tx.QueryContext(p.ctx(), query)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	var ids []int64
	var names []string
	for rows.Next() {
		var id int64
		var name sql.NullString
		if err := rows.Scan(&id, &name); err != nil {
			return nil, nil, err
		}
		ids, names = append(ids, id), append(names, name.String)
	}
	return ids, names, rows.Err()
}

// oldEventTypes is _purge_old_event_types: the types no event uses.
func (p *purger) oldEventTypes() error {
	ids, names, err := p.named("SELECT event_type_id, event_type FROM event_types WHERE NOT EXISTS " +
		"(SELECT 1 FROM events WHERE events.event_type_id = event_types.event_type_id)")
	if err != nil || len(ids) == 0 {
		return err
	}
	n, err := p.in("DELETE FROM event_types WHERE event_type_id IN (%s)", ids, nil)
	if err != nil {
		return err
	}
	p.debug(fmt.Sprintf("Deleted %d event types", n))
	for _, name := range names {
		delete(p.r.w.typeIDs, name)
	}
	return nil
}

// oldEntityIDs is _purge_old_entity_ids: the states_meta rows no state
// uses.
func (p *purger) oldEntityIDs() error {
	ids, names, err := p.named("SELECT metadata_id, entity_id FROM states_meta WHERE NOT EXISTS " +
		"(SELECT 1 FROM states WHERE states.metadata_id = states_meta.metadata_id)")
	if err != nil || len(ids) == 0 {
		return err
	}
	n, err := p.in("DELETE FROM states_meta WHERE metadata_id IN (%s)", ids, nil)
	if err != nil {
		return err
	}
	p.debug(fmt.Sprintf("Deleted %d states meta", n))
	for _, name := range names {
		delete(p.r.w.metaIDs, name)
		delete(p.r.w.lastCommitted, name)
	}
	return nil
}

// metadata returns the states_meta ids of the entities sel picks.
func (p *purger) metadata(sel func(string) bool) ([]int64, error) {
	ids, names, err := p.named("SELECT metadata_id, entity_id FROM states_meta")
	if err != nil {
		return nil, err
	}
	var out []int64
	for i, name := range names {
		if name != "" && sel(name) {
			out = append(out, ids[i])
		}
	}
	return out, nil
}

// filteredStates is _purge_filtered_states: up to max_bind_vars states of
// the entities before the time; true when there were none left.
func (p *purger) filteredStates(metas []int64, before float64) (bool, error) {
	var ids, attrs []int64
	_, err := p.in("SELECT state_id, attributes_id FROM states WHERE metadata_id IN (%s) AND last_updated_ts < ? LIMIT ?",
		metas, func(rows *sql.Rows) error {
			var id int64
			var attr sql.NullInt64
			if err := rows.Scan(&id, &attr); err != nil {
				return err
			}
			if len(ids) < maxBindVars {
				ids = append(ids, id)
				if attr.Valid {
					attrs = append(attrs, attr.Int64)
				}
			}
			return nil
		}, before, maxBindVars)
	if err != nil {
		return false, err
	}
	if len(ids) == 0 {
		return true, nil
	}
	p.debug(fmt.Sprintf("Selected %d state_ids to remove that should be filtered", len(ids)))
	if err := p.stateIDs(ids); err != nil {
		return false, err
	}
	unused, err := p.unused("states", "attributes_id", set(attrs))
	if err != nil {
		return false, err
	}
	p.debug(fmt.Sprintf("Selected %d shared attributes to remove", len(unused)))
	return false, p.attributesIDs(unused)
}

// filteredEvents is _purge_filtered_events.
func (p *purger) filteredEvents(types []int64, before float64) (bool, error) {
	var ids, data []int64
	_, err := p.in("SELECT event_id, data_id FROM events WHERE event_type_id IN (%s) AND time_fired_ts < ? LIMIT ?",
		types, func(rows *sql.Rows) error {
			var id int64
			var d sql.NullInt64
			if err := rows.Scan(&id, &d); err != nil {
				return err
			}
			if len(ids) < maxBindVars {
				ids = append(ids, id)
				if d.Valid {
					data = append(data, d.Int64)
				}
			}
			return nil
		}, before, maxBindVars)
	if err != nil {
		return false, err
	}
	if len(ids) == 0 {
		return true, nil
	}
	p.debug(fmt.Sprintf("Selected %d event_ids to remove that should be filtered", len(ids)))
	if err := p.eventIDs(ids); err != nil {
		return false, err
	}
	return false, p.unusedData(set(data))
}

// filteredData is _purge_filtered_data: the states and events the
// filters exclude, up to now; true when there were none left.
func (p *purger) filteredData() (bool, error) {
	p.debug("Cleanup filtered data")
	now := ts(p.r.o.Now())
	filter := p.r.o.EntityFilter
	more := false
	metas, err := p.metadata(func(entityID string) bool { return filter != nil && !filter(entityID) })
	if err != nil {
		return false, err
	}
	if len(metas) > 0 {
		done, err := p.filteredStates(metas, now)
		if err != nil {
			return false, err
		}
		more = more || !done
	}
	var types []int64
	for _, t := range p.r.o.ExcludeEventTypes {
		if id := p.r.w.eventTypeID(t); id != 0 {
			types = append(types, id)
		}
	}
	if len(types) > 0 {
		done, err := p.filteredEvents(types, now)
		if err != nil {
			return false, err
		}
		more = more || !done
	}
	return !more, nil
}

func set(ids []int64) map[int64]bool {
	m := make(map[int64]bool, len(ids))
	for _, id := range ids {
		m[id] = true
	}
	return m
}

func sortedIDs(m map[int64]bool) []int64 {
	out := make([]int64, 0, len(m))
	for id := range m {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

func pyBool(b bool) string {
	if b {
		return "True"
	}
	return "False"
}
