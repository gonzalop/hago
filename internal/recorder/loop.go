package recorder

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	// maxQueueBacklog and minAvailableMemory are MAX_QUEUE_BACKLOG_MIN_VALUE
	// and MIN_AVAILABLE_MEMORY_FOR_QUEUE_BACKLOG.
	maxQueueBacklog    = 65000
	minAvailableMemory = 256 * 1024 * 1024
	queueCheckInterval = 5 * time.Minute
	lruInterval        = 5 * time.Minute
)

// taskQueue is the recorder queue (unbounded like HA's SimpleQueue; the
// backlog watcher stops recording when it grows too far).
type taskQueue struct {
	mu     sync.Mutex
	items  []any
	signal chan struct{}
}

func newTaskQueue() *taskQueue { return &taskQueue{signal: make(chan struct{}, 1)} }

func (q *taskQueue) put(x any) {
	q.mu.Lock()
	q.items = append(q.items, x)
	q.mu.Unlock()
	select {
	case q.signal <- struct{}{}:
	default:
	}
}

// take returns what is queued, waiting for something.
func (q *taskQueue) take() []any {
	for {
		q.mu.Lock()
		items := q.items
		q.items = nil
		q.mu.Unlock()
		if len(items) > 0 {
			return items
		}
		<-q.signal
	}
}

func (q *taskQueue) len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.items)
}

// listen is async_initialize and async_register: every event the filters
// let through is queued from now on.
func (r *Recorder) listen() {
	bus := r.o.Bus
	if bus == nil {
		r.startedOnce.Do(func() { close(r.hassStarted) })
		return
	}
	exclude := map[string]bool{}
	for _, t := range r.o.ExcludeEventTypes {
		exclude[t] = true
	}
	filter := r.o.EntityFilter
	var unlisten []func()
	if rm, err := bus.Listen(core.MatchAll, func(ev *core.Event) {
		if exclude[ev.Type] {
			return
		}
		if filter == nil || ev.Data == nil {
			r.q.put(ev)
			return
		}
		v, _ := ev.Data.GetStr("entity_id")
		if !pyval.Truthy(v) {
			r.q.put(ev)
			return
		}
		switch x := v.(type) {
		case string:
			if filter(x) {
				r.q.put(ev)
			}
		case *pyval.List:
			for _, id := range x.Items {
				if s, ok := id.(string); ok && filter(s) {
					r.q.put(ev)
					return
				}
			}
		default:
			r.q.put(ev)
		}
	}, nil); err == nil {
		unlisten = append(unlisten, rm)
	}
	// entity_registry.async_setup: a renamed entity keeps its history and statistics.
	if rm, err := bus.Listen("entity_registry_updated", func(ev *core.Event) {
		old, _ := ev.Data.GetStr("old_entity_id")
		id, _ := ev.Data.GetStr("entity_id")
		o, _ := old.(string)
		n, _ := id.(string)
		r.RenameStatistic(o, n, nil)
		r.q.put(renameTask{old: o, new: n})
	}, func(d *pyval.Dict) bool {
		a, _ := d.GetStr("action")
		_, renamed := d.GetStr("old_entity_id")
		return a == "update" && renamed
	}); err == nil {
		unlisten = append(unlisten, rm)
	}
	unlisten = append(unlisten, bus.ListenOnce(core.EventHomeAssistantStarted, func(*core.Event) {
		r.startedOnce.Do(func() { close(r.hassStarted) })
	}))
	r.listenMu.Lock()
	r.unlisten = unlisten
	r.listenMu.Unlock()
}

// stopListeners is _async_stop_listeners (the timers stop with the loop).
func (r *Recorder) stopListeners() {
	r.listenMu.Lock()
	unlisten := r.unlisten
	r.unlisten = nil
	r.listenMu.Unlock()
	for _, f := range unlisten {
		f()
	}
}

// loop is _run_event_loop with the periodic tasks of
// _async_setup_periodic_tasks.
//
// shortcut: the timers run on the wall clock (HA: the event loop's).
func (r *Recorder) loop() {
	stop := make(chan struct{})
	defer close(stop)
	every := func(d time.Duration, task any) {
		go func() {
			t := time.NewTicker(d)
			defer t.Stop()
			for {
				select {
				case <-t.C:
					r.q.put(task)
				case <-stop:
					return
				}
			}
		}()
	}
	if r.o.CommitInterval > 0 {
		every(time.Duration(r.o.CommitInterval)*time.Second, commitTask{})
	}
	if r.d.name() != "sqlite" {
		every(keepAliveTime, keepAliveTask{})
	}
	if r.o.FiveMinute != nil {
		// _async_five_minute_tasks
		defer r.o.FiveMinute(func(time.Time) {
			r.q.put(adjustLRUTask{})
			r.q.put(statisticsTask{start: statisticsStartTime(r.now()), fire: true})
		})()
	} else {
		every(lruInterval, adjustLRUTask{})
	}
	if r.o.Nightly != nil {
		defer r.o.Nightly(r.nightly)()
	}
	go r.watchQueue(stop)
	r.adjustLRU()
	for {
		for _, it := range r.q.take() {
			if r.db == nil {
				if st, ok := it.(syncTask); ok {
					close(st.done)
				}
				return
			}
			switch x := it.(type) {
			case *core.Event:
				r.w.process(x)
			case commitTask:
				r.w.commit()
			case syncTask:
				r.w.commit()
				close(x.done)
			case databaseLockTask:
				r.w.commit()
				r.runLockDatabase(x)
			case renameTask:
				r.w.rename(x.old, x.new)
			case keepAliveTask:
				if _, err := r.db.ExecContext(r.ctx, "SELECT 1"); err != nil {
					r.log.Error("Error in database connectivity during keepalive", "logger", loggerCore, "error", err)
				}
			case adjustLRUTask:
				r.adjustLRU()
			case purgeTask:
				r.w.commit()
				r.runPurge(x)
			case purgeEntitiesTask:
				r.w.commit()
				r.runPurgeEntities(x)
			case cleanupTask:
				r.w.commit()
				r.periodicCleanups()
			case statisticsTask:
				r.w.commit()
				if !r.compileStatistics(x.start, x.fire) {
					r.q.put(x)
				}
			case compileMissingTask:
				r.w.commit()
				if !r.compileMissing() {
					r.q.put(x)
				}
			case clearStatisticsTask:
				r.w.commit()
				r.runClearStatistics(x)
			case updateStatisticsMetadataTask:
				r.w.commit()
				r.runUpdateStatisticsMetadata(x)
			case importStatisticsTask:
				r.w.commit()
				if !r.runImportStatistics(x) {
					r.q.put(x)
				}
			case adjustStatisticsTask:
				r.w.commit()
				if !r.runAdjustStatistics(x) {
					r.q.put(x)
				}
			case changeStatisticsUnitTask:
				r.w.commit()
				r.runChangeStatisticsUnit(x)
			case stopTask:
				return
			}
			if r.db == nil {
				return
			}
		}
	}
}

// adjustLRU is _adjust_lru_size.
func (r *Recorder) adjustLRU() {
	if r.o.EntityCount == nil {
		return
	}
	if n := r.o.EntityCount() * 2; n > 0 {
		r.w.attrIDs.grow(n)
	}
}

func (r *Recorder) runLockDatabase(t databaseLockTask) {
	conn, err := r.db.Conn(r.ctx)
	if err != nil {
		t.locked <- err
		return
	}
	defer func() { _ = conn.Close() }()

	if _, err := conn.ExecContext(r.ctx, "PRAGMA wal_checkpoint(TRUNCATE);"); err != nil {
		t.locked <- err
		return
	}
	if _, err := conn.ExecContext(r.ctx, "BEGIN IMMEDIATE;"); err != nil {
		t.locked <- err
		return
	}
	defer func() {
		endCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_, _ = conn.ExecContext(endCtx, "END;")
		cancel()
	}()

	r.log.Debug("Lock database", "logger", loggerUtil)
	t.locked <- nil

	tick := time.NewTicker(dbLockQueueCheckInterval)
	defer tick.Stop()
	for {
		select {
		case <-t.unlock:
			r.log.Debug("Unlock database", "logger", loggerUtil)
			return
		case <-r.stopping:
			r.log.Debug("Unlock database on shutdown", "logger", loggerUtil)
			return
		case <-tick.C:
			if n := r.q.len(); n >= maxQueueBacklog {
				r.log.Warn("Database queue backlog exceeded limit while locked for backup; releasing lock",
					"logger", loggerCore, "backlog", n)
				t.queueOverflow.Store(true)
				return
			}
		}
	}
}

// watchQueue is _async_check_queue: a backlog this long with little
// memory left stops the recording.
func (r *Recorder) watchQueue(stop chan struct{}) {
	t := time.NewTicker(queueCheckInterval)
	defer t.Stop()
	for {
		select {
		case <-t.C:
		case <-stop:
			return
		}
		n := r.q.len()
		if n < maxQueueBacklog || availableMemory() >= minAvailableMemory {
			continue
		}
		r.log.Error(fmt.Sprintf("The recorder backlog queue reached the maximum size of %d events; usually, the system is "+
			"CPU bound, I/O bound, or the database is corrupt due to a disk problem; The recorder will stop recording "+
			"events to avoid running out of memory", n), "logger", loggerCore)
		r.stopListeners()
		return
	}
}

// availableMemory is psutil's virtual_memory().available.
//
// shortcut: read from /proc/meminfo; elsewhere it counts as none left.
func availableMemory() int64 {
	f, err := os.Open("/proc/meminfo")
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "MemAvailable:"); ok {
			kb, _ := strconv.ParseInt(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			return kb * 1024
		}
	}
	return 0
}

// handleDatabaseError is _handle_database_error: a SQLite database found
// corrupt while recording is moved away and a new one started.
func (r *Recorder) handleDatabaseError(err error) bool {
	if r.sqlitePath == "" {
		return false
	}
	msg := err.Error()
	if !strings.Contains(msg, "malformed") && !strings.Contains(msg, "not a database") {
		return false
	}
	r.log.Error(fmt.Sprintf("Unrecoverable sqlite3 database corruption detected: %s", err), "logger", loggerCore)
	// _handle_sqlite_corruption
	r.w.reset()
	r.closeConnection()
	if err := r.moveAway(r.sqlitePath); err != nil {
		r.log.Error("Error moving away the database", "logger", loggerCore, "error", err)
	}
	r.runID = 0
	r.dbMu.Lock()
	r.recordingStart = r.now()
	r.dbMu.Unlock()
	if r.setupRecorder() {
		if err := r.setupRun(); err != nil {
			r.log.Error("Error setting up the run", "logger", loggerCore, "error", err)
		}
	}
	return true
}
