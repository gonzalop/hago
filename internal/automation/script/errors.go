package script

import (
	"errors"

	"github.com/gonzalop/hago/internal/automation/condition"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// ErrCancelled is asyncio.CancelledError: the run was stopped while it
// waited for a service call or a nested script.
var ErrCancelled = errors.New("CancelledError")

// abortScript is _AbortScript: the run stops on an error. cause is the
// exception it was raised from (__cause__), if any.
type abortScript struct {
	msg   string
	cause error
}

func (e *abortScript) Error() string { return e.msg }
func (e *abortScript) Unwrap() error { return e.cause }

// keyError is a KeyError: its str() is the key's repr.
type keyError struct{ key any }

func (e keyError) Error() string { return pyval.Repr(e.key) }

// conditionFail is _ConditionFail.
type conditionFail struct{}

func (conditionFail) Error() string { return "" }

// stopScript is _StopScript.
type stopScript struct {
	msg                  string
	response             any
	conversationResponse any
}

func (e *stopScript) Error() string { return e.msg }

func isHalt(err error) bool {
	switch err.(type) {
	case *abortScript, conditionFail, *stopScript:
		return true
	}
	return false
}

// isConfigurationError is CONFIGURATION_ERRORS: errors that stop the run
// even with continue_on_error.
func isConfigurationError(err error) bool {
	switch err.(type) {
	case *schema.Invalid, *template.Error, *core.ServiceNotFound, condition.Error:
		return true
	}
	return false
}

// isHomeAssistantError reports a HomeAssistantError (or subclass).
func isHomeAssistantError(err error) bool {
	if _, ok := err.(interface{ Translation() *core.Translation }); ok {
		return true
	}
	switch err.(type) {
	case *core.HomeAssistantError, *core.InvalidDeviceAutomationConfig, *core.TranslatedError, *core.ServiceValidationError, *core.ServiceNotFound,
		*core.Unauthorized, *core.MaxLengthExceeded, *template.Error, condition.Error:
		return true
	}
	return false
}
