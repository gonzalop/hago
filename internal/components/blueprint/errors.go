package blueprint

import (
	"errors"
	"sort"
	"strings"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// ErrorKind identifies the HA BlueprintException subclass of an Error.
type ErrorKind uint8

// ErrorKind values matching HA BlueprintException subclasses.
const (
	ErrUnknown ErrorKind = iota
	ErrFailedToLoad
	ErrInvalidBlueprint
	ErrInvalidBlueprintInputs
	ErrMissingInput
	ErrFileAlreadyExists
	ErrBlueprintInUse
)

// Error is BlueprintException and its subclasses.
type Error struct {
	Kind          ErrorKind
	Domain        string
	BlueprintName string
	Msg           string
	Cause         error
}

func (e *Error) Error() string { return e.Msg }

func (e *Error) Unwrap() error { return &core.HomeAssistantError{Msg: e.Msg} }

// IsKind reports whether err is a blueprint *Error of kind k.
func IsKind(err error, k ErrorKind) bool {
	var bpErr *Error
	return errors.As(err, &bpErr) && bpErr.Kind == k
}

// HumanizeError formats schema.Invalid via wsapi.Humanize and leaves other
// errors as their Error() text.
func HumanizeError(data any, err error) string {
	if iv, ok := errors.AsType[*schema.Invalid](err); ok {
		return wsapi.Humanize(data, iv)
	}
	return err.Error()
}

func newFailedToLoad(domain, name string, cause error) *Error {
	return &Error{
		Kind:          ErrFailedToLoad,
		Domain:        domain,
		BlueprintName: name,
		Msg:           "Failed to load blueprint: " + cause.Error(),
		Cause:         cause,
	}
}

func newInvalidBlueprint(domain, name string, data any, err error) *Error {
	return &Error{
		Kind:          ErrInvalidBlueprint,
		Domain:        domain,
		BlueprintName: name,
		Msg:           "Invalid blueprint: " + HumanizeError(data, err),
		Cause:         err,
	}
}

func newInvalidBlueprintInputs(domain string, data any, err error) *Error {
	return &Error{
		Kind:   ErrInvalidBlueprintInputs,
		Domain: domain,
		Msg:    "Invalid blueprint inputs: " + HumanizeError(data, err),
		Cause:  err,
	}
}

func newMissingInput(domain, name string, inputNames []string) *Error {
	names := append([]string(nil), inputNames...)
	sort.Strings(names)
	return &Error{
		Kind:          ErrMissingInput,
		Domain:        domain,
		BlueprintName: name,
		Msg:           "Missing input " + strings.Join(names, ", "),
	}
}

func newFileAlreadyExists(domain, name string) *Error {
	return &Error{
		Kind:          ErrFileAlreadyExists,
		Domain:        domain,
		BlueprintName: name,
		Msg:           "Blueprint already exists",
	}
}

func newBlueprintInUse(domain, name string) *Error {
	return &Error{
		Kind:          ErrBlueprintInUse,
		Domain:        domain,
		BlueprintName: name,
		Msg:           "Blueprint in use",
	}
}
