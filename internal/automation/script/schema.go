package script

import (
	"context"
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

// SetLogger is update_logger: the logger name the script logs on.
//
// shortcut: HA also updates the loggers of the nested scripts already
// made; here they keep the one they were made with.
func (s *Script) SetLogger(name string) {
	s.mu.Lock()
	s.logger = name
	s.mu.Unlock()
}

// WithEmptyStack is script_stack_cv.set([]): runs started with the
// returned context may start scripts already running in ctx's execution
// path.
func WithEmptyStack(ctx context.Context) context.Context {
	return context.WithValue(ctx, stackKey{}, []string(nil))
}

// IsHomeAssistantError reports whether err is a HomeAssistantError (or a
// subclass), as an automation's except clauses see it.
func IsHomeAssistantError(err error) bool { return isHomeAssistantError(err) }
