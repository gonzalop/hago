package template

import (
	"fmt"
	"log/slog"
	"math"
	"math/big"
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

// Undefined is Jinja's undefined value. Rendering, iterating or testing its
// truth succeeds (and is logged as a warning through the renderer's Log
// hook); any other use raises UndefinedError.
type Undefined struct {
	// Hint is the message used when the undefined value is misused.
	Hint string
	// Name is the missing variable or attribute name.
	Name string
	// Obj is the object the attribute was looked up on, if any.
	Obj     any
	hasObj  bool
	errKind string // exception raised on misuse; UndefinedError when empty
	cls     string // Python class name: Undefined, LoggingUndefined, StrictUndefined
	logHook func(slog.Level, string)
	strict  bool
}

// Message returns the UndefinedError message Jinja produces.
func (u *Undefined) Message() string {
	switch {
	case u.Hint != "":
		return u.Hint
	case !u.hasObj:
		return fmt.Sprintf("'%s' is undefined", u.Name)
	}
	return fmt.Sprintf("%s has no attribute %s", pyval.Repr(objectTypeRepr(u.Obj)), pyval.Repr(u.Name))
}

func (u *Undefined) fail() error {
	kind := u.errKind
	if kind == "" {
		kind = "UndefinedError"
	}
	return pyval.Errorf(kind, "%s", u.Message())
}

// failLogged is fail through LoggingUndefined._fail_with_undefined_error,
// which logs an error first. Jinja reaches it from attribute lookups and
// calls; operators use the base class method and do not log.
func (u *Undefined) failLogged() error {
	if !u.strict && u.logHook != nil {
		u.logHook(slog.LevelError, u.Message())
	}
	return u.fail()
}

func (u *Undefined) warn() error {
	if u.strict {
		return u.fail()
	}
	if u.logHook != nil {
		u.logHook(slog.LevelWarn, u.Message())
	}
	return nil
}

// PyType implements pyval.Typer.
func (u *Undefined) PyType() string {
	switch {
	case u.strict:
		return "StrictUndefined"
	case u.cls != "":
		return u.cls
	}
	return "Undefined"
}

// PyStr implements pyval.Stringer: str(undefined) is "".
func (u *Undefined) PyStr() string { return "" }

// PyRepr implements pyval.Reprer.
func (u *Undefined) PyRepr() string { return "Undefined" }

// PyEqual implements pyval.Equaler: undefined values only equal each other.
func (u *Undefined) PyEqual(other any) (eq, ok bool) {
	_, isUndef := other.(*Undefined)
	return isUndef, true
}

// PyHash implements pyval.Hasher.
func (u *Undefined) PyHash() (any, error) { return undefinedKey{}, nil }

type undefinedKey struct{}

// objectTypeRepr mirrors jinja2.utils.object_type_repr.
func objectTypeRepr(v any) string {
	switch m := v.(type) {
	case nil:
		return "None"
	case *Undefined:
		return "jinja2.runtime.Undefined object"
	case interface{ PyModule() string }:
		return m.PyModule() + "." + pyval.TypeName(v) + " object"
	}
	return pyval.TypeName(v) + " object"
}

// Namespace is the object created by namespace(); attributes can be assigned
// with {% set ns.attr = ... %}.
type Namespace struct {
	attrs *pyval.Dict
}

// PyType implements pyval.Typer.
func (n *Namespace) PyType() string { return "Namespace" }

// PyGetAttr implements pyval.Attrer.
func (n *Namespace) PyGetAttr(name string) (any, bool) { return n.attrs.GetStr(name) }

// PyGetItem implements pyval.Itemer.
func (n *Namespace) PyGetItem(key any) (any, error) {
	if s, ok := key.(string); ok {
		if v, ok := n.attrs.GetStr(s); ok {
			return v, nil
		}
	}
	return nil, pyval.Errorf("KeyError", "%s", pyval.Repr(key))
}

// PyRepr implements pyval.Reprer.
func (n *Namespace) PyRepr() string {
	var b strings.Builder
	b.WriteString("<Namespace {")
	for i, k := range n.attrs.Keys() {
		if i > 0 {
			b.WriteString(", ")
		}
		_, v := n.attrs.At(i)
		b.WriteString(pyval.Repr(k) + ": " + pyval.Repr(v))
	}
	b.WriteString("}>")
	return b.String()
}

// Range is Python's range object.
type Range struct{ Start, Stop, Step int64 }

// maxRange is jinja2.sandbox.MAX_RANGE.
const maxRange = 100000

// Len returns the number of elements.
func (r Range) Len() int {
	if r.Step > 0 && r.Start < r.Stop {
		span := uint64(r.Stop) - uint64(r.Start)
		step := uint64(r.Step)
		n := (span-1)/step + 1
		if n > math.MaxInt {
			return math.MaxInt
		}
		return int(n)
	}
	if r.Step < 0 && r.Start > r.Stop {
		span := uint64(r.Start) - uint64(r.Stop)
		step := uint64(-(r.Step + 1)) + 1
		n := (span-1)/step + 1
		if n > math.MaxInt {
			return math.MaxInt
		}
		return int(n)
	}
	return 0
}

// PyType implements pyval.Typer.
func (r Range) PyType() string { return "range" }

// PyLen implements pyval.Lener.
func (r Range) PyLen() int { return r.Len() }

// PyIter implements pyval.Iterable.
func (r Range) PyIter(yield func(any) bool) error {
	n := r.Len()
	for i := range n {
		if !yield(r.Start + int64(i)*r.Step) {
			break
		}
	}
	return nil
}

// PyContains implements pyval.Container.
func (r Range) PyContains(item any) (bool, error) {
	found := false
	_ = r.PyIter(func(v any) bool {
		found = pyval.Equal(v, item)
		return !found
	})
	return found, nil
}

// PyGetItem implements pyval.Itemer.
func (r Range) PyGetItem(key any) (any, error) {
	n := r.Len()
	if sl, ok := key.(pyval.SliceSpec); ok {
		start, stop, step, err := sl.Indices(n)
		if err != nil {
			return nil, err
		}
		var count int
		if step > 0 {
			if start < stop {
				count = int(uint64(stop-start-1)/uint64(step)) + 1
			}
		} else if start > stop {
			count = int(uint64(start-stop-1)/(uint64(0)-uint64(step))) + 1
		}
		if count == 0 {
			return Range{Start: r.Start + int64(start)*r.Step, Stop: r.Start + int64(start)*r.Step, Step: 1}, nil
		}
		newStart := r.Start + int64(start)*r.Step
		if count == 1 {
			newStop, err := rangeStopAfter(newStart, r.Step)
			if err != nil {
				return nil, err
			}
			return Range{Start: newStart, Stop: newStop, Step: r.Step}, nil
		}
		newStep, ok := mulInt64(r.Step, int64(step))
		if !ok {
			return nil, pyval.Errorf("OverflowError", "range step overflows int64")
		}
		last := newStart + int64(count-1)*newStep
		newStop, err := rangeStopAfter(last, newStep)
		if err != nil {
			return nil, err
		}
		return Range{
			Start: newStart,
			Stop:  newStop,
			Step:  newStep,
		}, nil
	}
	i, ok := pyval.AsIndex(key)
	if !ok {
		return nil, pyval.TypeError("range indices must be integers or slices, not %s", pyval.QualName(key))
	}
	if i < 0 {
		i += n
	}
	if i < 0 || i >= n {
		return nil, pyval.Errorf("IndexError", "range object index out of range")
	}
	return r.Start + int64(i)*r.Step, nil
}

// mulInt64 multiplies a and b, reporting false on int64 overflow.
func mulInt64(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	if (a == math.MinInt64 && b == -1) || (b == math.MinInt64 && a == -1) {
		return 0, false
	}
	p := a * b
	return p, p/b == a
}

// rangeStopAfter computes Stop = last + step without int64 overflow, clamping
// to MaxInt64/MinInt64 when last+step exceeds int64 bounds so Range.Len() stays exact.
func rangeStopAfter(last, step int64) (int64, error) {
	if step > 0 {
		if last > math.MaxInt64-step {
			if last == math.MaxInt64 {
				return 0, pyval.Errorf("OverflowError", "range stop overflows int64")
			}
			return math.MaxInt64, nil
		}
		return last + step, nil
	}
	if last < math.MinInt64-step {
		if last == math.MinInt64 {
			return 0, pyval.Errorf("OverflowError", "range stop overflows int64")
		}
		return math.MinInt64, nil
	}
	return last + step, nil
}

// PyEqual implements pyval.Equaler.
func (r Range) PyEqual(other any) (eq, ok bool) {
	o, isRange := other.(Range)
	if !isRange {
		return false, true
	}
	n := r.Len()
	if n != o.Len() {
		return false, true
	}
	return n == 0 || (r.Start == o.Start && (n == 1 || r.Step == o.Step)), true
}

// PyRepr implements pyval.Reprer.
func (r Range) PyRepr() string {
	if r.Step == 1 {
		return fmt.Sprintf("range(%d, %d)", r.Start, r.Stop)
	}
	return fmt.Sprintf("range(%d, %d, %d)", r.Start, r.Stop, r.Step)
}

// Generator is a one-shot iterator, as returned by filters such as map and
// select. Iterating it a second time yields nothing, as in Python.
type Generator struct {
	Name  string
	items []any
	used  bool
}

func newGenerator(name string, items []any) *Generator {
	return &Generator{Name: name, items: items}
}

// PyType implements pyval.Typer.
func (g *Generator) PyType() string { return "generator" }

// PyTruthy implements pyval.Truther: generators are always true.
func (g *Generator) PyTruthy() bool { return true }

// PyIter implements pyval.Iterable.
func (g *Generator) PyIter(yield func(any) bool) error {
	if g.used {
		return nil
	}
	g.used = true
	for i, item := range g.items {
		if !yield(item) {
			g.items = g.items[i+1:]
			g.used = false
			return nil
		}
	}
	g.items = nil
	return nil
}

// PyRepr implements pyval.Reprer. Python prints an address here; templates
// that render a generator directly are already non-deterministic.
func (g *Generator) PyRepr() string {
	if strings.HasSuffix(g.Name, " object") {
		return "<" + g.Name + ">"
	}
	return "<generator object " + g.Name + ">"
}

// loopContext is the "loop" variable inside for loops.
type loopContext struct {
	index0  int
	length  int
	items   []any
	depth0  int
	last    any
	changed bool
	recurse func(iter any) (string, error)
}

func (l *loopContext) PyType() string { return "LoopContext" }

func (l *loopContext) PyRepr() string {
	return fmt.Sprintf("<LoopContext %d/%d>", l.index0+1, l.length)
}

func (l *loopContext) PyGetAttr(name string) (any, bool) {
	i, n := l.index0, l.length
	switch name {
	case "index0":
		return int64(i), true
	case "index":
		return int64(i + 1), true
	case "revindex0":
		return int64(n - i - 1), true
	case "revindex":
		return int64(n - i), true
	case "first":
		return i == 0, true
	case "last":
		return i == n-1, true
	case "length":
		return int64(n), true
	case "depth0":
		return int64(l.depth0), true
	case "depth":
		return int64(l.depth0 + 1), true
	case "previtem":
		if i == 0 {
			return &Undefined{Hint: "there is no previous item"}, true
		}
		return l.items[i-1], true
	case "nextitem":
		if i == n-1 {
			return &Undefined{Hint: "there is no next item"}, true
		}
		return l.items[i+1], true
	case "cycle":
		return &pyval.Func{Name: "cycle", Fn: func(args []any, _ []pyval.Kwarg) (any, error) {
			if len(args) == 0 {
				return nil, pyval.TypeError("no items for cycling given")
			}
			return args[i%len(args)], nil
		}}, true
	case "changed":
		return &pyval.Func{Name: "changed", Fn: func(args []any, _ []pyval.Kwarg) (any, error) {
			v := pyval.Tuple(args)
			if l.changed && pyval.Equal(v, l.last) {
				return false, nil
			}
			l.last, l.changed = v, true
			return true, nil
		}}, true
	}
	return nil, false
}

func (l *loopContext) PyCall(args []any, _ []pyval.Kwarg) (any, error) {
	if l.recurse == nil {
		return nil, pyval.TypeError("The loop must have the 'recursive' marker to be called recursively.")
	}
	if len(args) != 1 {
		return nil, pyval.TypeError("loop() takes exactly one argument")
	}
	return l.recurse(args[0])
}

// cycler implements the cycler() global.
type cycler struct {
	items []any
	pos   int
}

func (c *cycler) PyType() string { return "Cycler" }

func (c *cycler) PyGetAttr(name string) (any, bool) {
	switch name {
	case "current":
		return c.items[c.pos], true
	case "next":
		return &pyval.Func{Name: "next", Fn: func([]any, []pyval.Kwarg) (any, error) {
			v := c.items[c.pos]
			c.pos = (c.pos + 1) % len(c.items)
			return v, nil
		}}, true
	case "reset":
		return &pyval.Func{Name: "reset", Fn: func([]any, []pyval.Kwarg) (any, error) {
			c.pos = 0
			return nil, nil
		}}, true
	}
	return nil, false
}

// joiner implements the joiner() global.
type joiner struct {
	sep  string
	used bool
}

func (j *joiner) PyType() string { return "Joiner" }

func (j *joiner) PyCall([]any, []pyval.Kwarg) (any, error) {
	if !j.used {
		j.used = true
		return "", nil
	}
	return j.sep, nil
}

// toInt64 converts a Python int argument to int64.
func toInt64(v any) (int64, bool) {
	switch v := v.(type) {
	case bool:
		if v {
			return 1, true
		}
		return 0, true
	case int64:
		return v, true
	case *big.Int:
		if v.IsInt64() {
			return v.Int64(), true
		}
	}
	return 0, false
}
