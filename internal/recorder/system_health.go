package recorder

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// SystemHealthInfo returns recorder database health metrics matching HA's
// recorder.system_health component.
func (r *Recorder) SystemHealthInfo(ctx context.Context) (*pyval.Dict, error) {
	out := pyval.NewDict()
	select {
	case <-r.ready:
	default:
		r.dbMu.RLock()
		d := r.d
		start := r.recordingStart
		r.dbMu.RUnlock()
		if d != nil {
			_ = out.Set("database_engine", d.name())
		}
		_ = out.Set("current_recorder_run", start)
		return out, nil
	}

	r.dbMu.RLock()
	defer r.dbMu.RUnlock()
	if !r.ok || r.db == nil || r.d == nil {
		return nil, fmt.Errorf("recorder database is not ready")
	}

	dialectName := r.d.name()
	var oldest any
	if err := r.db.QueryRowContext(ctx, "SELECT MIN(start) FROM recorder_runs").Scan(&oldest); err == nil {
		if t, ok := parseSQLTime(oldest); ok {
			_ = out.Set("oldest_recorder_run", t)
		} else {
			_ = out.Set("oldest_recorder_run", r.recordingStart)
		}
	}
	_ = out.Set("current_recorder_run", r.recordingStart)

	if dbBytes, ok := r.estimatedDBBytes(ctx, dialectName); ok {
		_ = out.Set("estimated_db_size", fmt.Sprintf("%.2f MiB", float64(dbBytes)/1024/1024))
	}

	_ = out.Set("database_engine", dialectName)

	verQuery := "SELECT VERSION()"
	if dialectName == "sqlite" {
		verQuery = "SELECT sqlite_version()"
	}
	var version string
	if err := r.db.QueryRowContext(ctx, verQuery).Scan(&version); err == nil && version != "" {
		_ = out.Set("database_version", version)
	}
	return out, nil
}

func (r *Recorder) estimatedDBBytes(ctx context.Context, dialectName string) (int64, bool) {
	if dialectName == "sqlite" {
		if r.sqlitePath != "" {
			var total int64
			var found bool
			for _, suffix := range []string{"", "-wal"} {
				if st, err := os.Stat(r.sqlitePath + suffix); err == nil {
					total += st.Size()
					found = true
				}
			}
			if found {
				return total, true
			}
		}
		var total int64
		if err := r.db.QueryRowContext(ctx, "SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()").Scan(&total); err == nil {
			return total, true
		}
		return 0, false
	}
	if dialectName == "mysql" {
		var total int64
		if err := r.db.QueryRowContext(ctx, "SELECT COALESCE(SUM(data_length + index_length), 0) FROM information_schema.tables WHERE table_schema = DATABASE()").Scan(&total); err == nil {
			return total, true
		}
	}
	return 0, false
}

// Keep unused time import check satisfied cleanly if refactored.
var _ time.Time
