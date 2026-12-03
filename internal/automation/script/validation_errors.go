package script

import (
	"errors"
	"fmt"
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const maxHumanizedErrors = 10

// ValidationError is a single validation error and its full path in the config
// (HA's ValidationErrorInfo).
type ValidationError struct {
	Err  error
	Path []any
}

// Message returns the error message without the path.
func (v ValidationError) Message() string {
	if iv, ok := v.Err.(*schema.Invalid); ok {
		if len(iv.Errors) == 0 {
			return iv.Msg
		}
		return iv.Error()
	}
	return v.Err.Error()
}

// String returns the error message with its rendered path.
func (v ValidationError) String() string {
	msg := v.Message()
	if len(v.Path) == 0 {
		return msg
	}
	return msg + " at '" + schema.RenderPath(v.Path) + "'"
}

// IterValidationErrors flattens err into located ValidationError records,
// prepending prefix to each error's path.
func IterValidationErrors(err error, prefix ...any) []ValidationError {
	if err == nil {
		return nil
	}
	if iv, ok := errors.AsType[*schema.Invalid](err); ok {
		leaves := iv.Leaves()
		out := make([]ValidationError, 0, len(leaves))
		for _, leaf := range leaves {
			path := make([]any, 0, len(prefix)+len(leaf.Path))
			path = append(path, prefix...)
			path = append(path, leaf.Path...)
			out = append(out, ValidationError{Err: leaf, Path: path})
		}
		return out
	}
	path := append([]any(nil), prefix...)
	return []ValidationError{{Err: err, Path: path}}
}

// HumanizeValidationErrors formats errs against data in order (HA's
// humanize_validation_errors).
func HumanizeValidationErrors(data any, errs ...ValidationError) string {
	limit := min(len(errs), maxHumanizedErrors)
	lines := make([]string, 0, limit+1)
	for _, info := range errs[:limit] {
		lines = append(lines, humanizeOne(data, info))
	}
	if left := len(errs) - maxHumanizedErrors; left > 0 {
		s := "s"
		if left == 1 {
			s = ""
		}
		lines = append(lines, fmt.Sprintf("… and %d more error%s", left, s))
	}
	return strings.Join(lines, "\n")
}

func humanizeOne(data any, info ValidationError) string {
	_, isInvalid := info.Err.(*schema.Invalid)
	if len(info.Path) == 0 && !isInvalid {
		return info.String()
	}
	path := info.Path
	if len(path) > 0 {
		if _, isGroup := path[len(path)-1].(schema.Group); isGroup {
			path = path[:len(path)-1]
		}
	}
	offending := pyval.Repr(schema.NestedGet(data, path))
	if len(offending) > 500 {
		offending = offending[:497] + "..."
	}
	return info.String() + ". Got " + offending
}

// CollectBlockErrors validates each item of a triggers/conditions/actions block
// and collects all validation errors with their paths (HA's
// async_validate_block_collect_errors).
func (e *Engine) CollectBlockErrors(kind string, raw any) []ValidationError {
	var items []any
	isList := false
	switch v := raw.(type) {
	case *pyval.List:
		items = v.Items
		isList = true
	case *pyval.Dict:
		items = []any{v}
	default:
		return nil
	}
	cv := e.V()
	var out []ValidationError
	for i, item := range items {
		var prefix []any
		if isList {
			prefix = []any{int64(i)}
		}
		switch kind {
		case "triggers":
			v, err := cv.Trigger(item)
			if err != nil {
				out = append(out, IterValidationErrors(err, prefix...)...)
				continue
			}
			l := v.(*pyval.List)
			for _, t := range l.Items {
				if _, err := e.Trig.Validate(t); err != nil {
					out = append(out, IterValidationErrors(err, prefix...)...)
				}
			}
		case "conditions":
			v, err := cv.Condition(item)
			if err != nil {
				out = append(out, IterValidationErrors(err, prefix...)...)
				continue
			}
			if _, err := e.Cond.Validate(v.(*pyval.Dict)); err != nil {
				out = append(out, IterValidationErrors(err, prefix...)...)
			}
		case "actions":
			v, err := cv.Script(item)
			if err != nil {
				out = append(out, IterValidationErrors(err, prefix...)...)
				continue
			}
			l := v.(*pyval.List)
			for _, a := range l.Items {
				if _, err := e.ValidateAction(a.(*pyval.Dict)); err != nil {
					out = append(out, IterValidationErrors(err, prefix...)...)
				}
			}
		}
	}
	return out
}
