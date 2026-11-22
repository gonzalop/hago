package script

import (
	"time"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/schema"
)

// maxExceededChoices is _MAX_EXCEEDED_CHOICES.
var maxExceededChoices = []any{"CRITICAL", "FATAL", "ERROR", "WARNING", "WARN", "INFO", "DEBUG", "NOTSET", "SILENT"}

// ModeFields are the keys make_script_schema adds to a schema: mode
// (defaultMode), max and max_exceeded.
func ModeFields(defaultMode string) []schema.Field {
	return []schema.Field{
		schema.F(schema.Default("mode", defaultMode), schema.In(ModeParallel, ModeQueued, ModeRestart, ModeSingle)),
		schema.F(schema.Default("max", int64(DefaultMax)), schema.All(schema.CoerceInt, schema.Range(schema.RangeOpts{Min: int64(2)}))),
		schema.F(schema.Default("max_exceeded", DefaultMaxExceeded), schema.All(schema.Upper, schema.In(maxExceededChoices...))),
	}
}

// V returns the validators of the instance (cv.SCRIPT_SCHEMA and the
// others bound to its template environment).
func (e *Engine) V() *cv.V { return e.validatorsCV() }

// SetLastTriggered sets last_triggered (a restored value).
func (s *Script) SetLastTriggered(t time.Time) {
	s.mu.Lock()
	s.lastTriggered = t
	s.mu.Unlock()
}
