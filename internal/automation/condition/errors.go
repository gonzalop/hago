package condition

import (
	"strconv"
	"strings"
)

// Error is exceptions.ConditionError: a failed condition evaluation, shown
// as an indented tree. It is a HomeAssistantError.
type Error interface {
	error
	output(indent int, out []string) []string
}

func indent(n int, msg string) string { return strings.Repeat("  ", n) + msg }

func str(e Error) string { return strings.Join(e.output(0, nil), "\n") }

// Message is ConditionErrorMessage.
type Message struct{ Type, Message string }

func (e *Message) Error() string { return str(e) }

func (e *Message) output(n int, out []string) []string {
	return append(out, indent(n, "In '"+e.Type+"' condition: "+e.Message))
}

// Index is ConditionErrorIndex: the error of one part of a condition.
type Index struct {
	Type         string
	Index, Total int
	Err          Error
}

func (e *Index) Error() string { return str(e) }

func (e *Index) output(n int, out []string) []string {
	if e.Total > 1 {
		out = append(out, indent(n, "In '"+e.Type+"' (item "+strconv.Itoa(e.Index+1)+" of "+strconv.Itoa(e.Total)+"):"))
	} else {
		out = append(out, indent(n, "In '"+e.Type+"':"))
	}
	return e.Err.output(n+1, out)
}

// Container is ConditionErrorContainer: the errors of several parts.
type Container struct {
	Type   string
	Errors []Error
}

func (e *Container) Error() string { return str(e) }

func (e *Container) output(n int, out []string) []string {
	for _, item := range e.Errors {
		out = item.output(n, out)
	}
	return out
}

// ClassName is the Python class name of a condition error.
func ClassName(e Error) string {
	switch e.(type) {
	case *Message:
		return "ConditionErrorMessage"
	case *Index:
		return "ConditionErrorIndex"
	}
	return "ConditionErrorContainer"
}

func msgf(typ, msg string) *Message { return &Message{Type: typ, Message: msg} }
