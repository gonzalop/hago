package template

import (
	"crypto/md5" //nolint:gosec // template md5() hashes user data on request
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"hash"
	"math"
	"strings"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/slug"
)

// HostFunc is a global function implemented by the host that needs the
// current Renderer. It is bound to the renderer when a render starts.
type HostFunc struct {
	Name string
	Fn   func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error)
}

type boundFunc struct {
	f *HostFunc
	r *Renderer
}

func (b *boundFunc) PyType() string { return "function" }

func (b *boundFunc) PyRepr() string { return "<function " + b.f.Name + ">" }

func (b *boundFunc) PyCall(args []any, kwargs []pyval.Kwarg) (any, error) {
	return b.f.Fn(b.r, args, kwargs)
}

// Source returns the source of the template being rendered.
func (r *Renderer) Source() string { return r.source }

// NoDefault is HA's raise_no_default: the error for a forgiving function
// that failed and was given no default.
func (r *Renderer) NoDefault(function string, value any) error {
	s, _ := r.Str(value)
	return pyval.ValueError("Template error: %s got invalid input '%s' when rendering template '%s' but no default was specified", function, s, r.source)
}

// noDefaultSentinel marks an omitted "default" argument.
type noDefaultSentinel struct{}

var missing any = noDefaultSentinel{}

// hostFn is the signature of functions registered with define.
type hostFn = func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error)

// define registers fn as a global, filter and/or test. As a filter the piped
// value is the first positional argument.
func (e *Env) define(name string, fn hostFn, global, filter, test bool) {
	if global {
		e.Globals[name] = &HostFunc{Name: name, Fn: fn}
	}
	if filter {
		e.Filters[name] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
			return fn(r, append([]any{v}, args...), kwargs)
		}
	}
	if test {
		e.Tests[name] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (bool, error) {
			res, err := fn(r, append([]any{v}, args...), kwargs)
			if err != nil {
				return false, err
			}
			return pyval.Truthy(res), nil
		}
	}
}

// NewHAEnv returns an environment configured like Home Assistant's
// TemplateEnvironment without a hass instance: Jinja built-ins plus the
// extensions that do not depend on the state machine.
func NewHAEnv() *Env {
	e := NewEnv()
	e.UndefinedClass = "LoggingUndefined"
	registerMath(e)
	registerTypeCast(e)
	registerString(e)
	registerBase64Crypto(e)
	registerDatetime(e)
	registerCollection(e)
	registerFunctional(e)
	registerSerialization(e)
	registerRegex(e)
	registerVersion(e)
	return e
}

// callBuiltinFilter is used to expose a Jinja filter as a global.
func (r *Renderer) callBuiltinFilter(name string, v any, kwargs []pyval.Kwarg) (any, error) {
	return builtinFilters[name](r, v, nil, kwargs)
}

var builtinFilters = func() map[string]FilterFunc {
	e := &Env{Filters: map[string]FilterFunc{}}
	registerBuiltinFilters(e)
	return e.Filters
}()

func registerMath(e *Env) {
	e.Globals["e"] = math.E
	e.Globals["pi"] = math.Pi
	e.Globals["tau"] = math.Pi * 2
	unary := func(name string, f func(float64) (float64, bool)) {
		e.define(name, func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind(name, args, kwargs, []string{"value", "default"}, pyval.Required, missing)
			if err != nil {
				return nil, err
			}
			x, err := pyFloat(a[0])
			if err == nil {
				if res, ok := f(x); ok {
					return res, nil
				}
			}
			if a[1] == missing {
				return nil, r.NoDefault(name, a[0])
			}
			return a[1], nil
		}, true, true, false)
	}
	finite := func(f func(float64) float64) func(float64) (float64, bool) {
		return func(x float64) (float64, bool) {
			res := f(x)
			// CPython raises ValueError for domain errors (NaN from a
			// non-NaN input) and for infinite inputs to sin/cos/tan.
			return res, !(math.IsNaN(res) && !math.IsNaN(x))
		}
	}
	unary("sin", finite(math.Sin))
	unary("cos", finite(math.Cos))
	unary("tan", finite(math.Tan))
	unary("asin", finite(math.Asin))
	unary("acos", finite(math.Acos))
	unary("atan", finite(math.Atan))
	unary("sqrt", finite(math.Sqrt))

	e.define("log", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("log", args, kwargs, []string{"value", "base", "default"}, pyval.Required, math.E, missing)
		if err != nil {
			return nil, err
		}
		fail := func(v any) (any, error) {
			if a[2] == missing {
				return nil, r.NoDefault("log", v)
			}
			return a[2], nil
		}
		base, err := pyFloat(a[1])
		if err != nil {
			return fail(a[1])
		}
		x, err := pyFloat(a[0])
		if err != nil {
			return fail(a[0])
		}
		res, ok := pyLog(x, base)
		if !ok {
			return fail(a[0])
		}
		return res, nil
	}, true, true, false)

	e.define("atan2", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		def := missing
		for _, k := range kwargs {
			if k.Name != "default" {
				return nil, pyval.TypeError("arc_tangent2() got an unexpected keyword argument '%s'", k.Name)
			}
			def = k.Value
		}
		orig := pyval.Tuple(args)
		vals := args
		if n := len(args); n >= 1 && n <= 2 && isListOrTuple(args[0]) {
			if n == 2 && def == missing {
				def = args[1]
			}
			vals, _ = pyval.ToSlice(args[0])
		} else if n == 3 && def == missing {
			def = args[2]
		}
		fail := func() (any, error) {
			if def == missing {
				return nil, r.NoDefault("atan2", orig)
			}
			return def, nil
		}
		if len(vals) < 2 {
			return nil, pyval.Errorf("IndexError", "tuple index out of range")
		}
		y, err1 := pyFloat(vals[0])
		x, err2 := pyFloat(vals[1])
		if err1 != nil || err2 != nil {
			return fail()
		}
		return math.Atan2(y, x), nil
	}, true, true, false)

	stat := func(name string, iterOnlyListTuple bool, fn func([]any) (any, error)) {
		e.define(name, func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			def := missing
			for _, k := range kwargs {
				if k.Name != "default" {
					return nil, pyval.TypeError("%s() got an unexpected keyword argument '%s'", name, k.Name)
				}
				def = k.Value
			}
			if len(args) == 0 {
				return nil, pyval.TypeError("%s expected at least 1 argument, got 0", name)
			}
			var data any
			switch {
			case name == "statistical_mode" && len(args) == 1 && isIterable(args[0]):
				data = args[0]
			case (iterOnlyListTuple && isListOrTuple(args[0])) || (!iterOnlyListTuple && isIterable(args[0])):
				data = args[0]
				if len(args) > 1 && def == missing {
					def = args[1]
				}
			case len(args) == 1:
				return nil, pyval.TypeError("'%s' object is not iterable", pyval.QualName(args[0]))
			default:
				data = pyval.Tuple(args)
			}
			items, err := r.ToSlice(data)
			if err == nil {
				var res any
				if res, err = fn(items); err == nil {
					return res, nil
				}
			}
			if pe, ok := err.(*pyval.Error); ok && (pe.Kind == "TypeError" || pe.Kind == "StatisticsError") {
				if def == missing {
					return nil, r.NoDefault(name, pyval.Tuple(args))
				}
				return def, nil
			}
			return nil, err
		}, true, true, false)
	}
	stat("average", false, statsFmean)
	stat("median", false, statsMedian)
	stat("statistical_mode", true, statsMode)

	for _, name := range []string{"min", "max"} {
		e.Globals[name] = &HostFunc{Name: name, Fn: func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			switch len(args) {
			case 0:
				return nil, pyval.TypeError("%s expected at least 1 argument, got 0", name)
			case 1:
				if !isIterable(args[0]) {
					return nil, pyval.TypeError("'%s' object is not iterable", pyval.QualName(args[0]))
				}
				return r.callBuiltinFilter(name, args[0], kwargs)
			}
			return r.callBuiltinFilter(name, pyval.Tuple(args), kwargs)
		}}
	}

	for name, op := range map[string]string{"bitwise_and": "&", "bitwise_or": "|", "bitwise_xor": "^"} {
		e.define(name, func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind(name, args, kwargs, []string{"first_value", "second_value"}, pyval.Required, pyval.Required)
			if err != nil {
				return nil, err
			}
			if err := checkUndefined(a...); err != nil {
				return nil, err
			}
			return pyval.Binary(op, a[0], a[1])
		}, true, true, false)
	}

	for name, op := range map[string]string{"add": "+", "multiply": "*"} {
		e.define(name, func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind(name, args, kwargs, []string{"value", "amount", "default"}, pyval.Required, pyval.Required, missing)
			if err != nil {
				return nil, err
			}
			x, err := pyFloat(a[0])
			var res any
			if err == nil {
				res, err = pyval.Binary(op, x, a[1])
			}
			if err == nil {
				return res, nil
			}
			if pe, ok := err.(*pyval.Error); ok && (pe.Kind == "ValueError" || pe.Kind == "TypeError" || pe.Kind == "OverflowError") {
				if a[2] == missing {
					return nil, r.NoDefault(name, a[0])
				}
				return a[2], nil
			}
			return nil, err
		}, false, true, false)
	}

	e.define("round", forgivingRound, false, true, false)
	e.define("clamp", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("clamp", args, kwargs, []string{"value", "min_value", "max_value"}, pyval.Required, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		v, err := numericArgs(a, []string{"value", "min_value", "max_value"})
		if err != nil {
			return nil, err
		}
		return pyMax(v[1], pyMin(v[2], v[0])), nil
	}, true, true, false)
	e.define("wrap", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("wrap", args, kwargs, []string{"value", "min_value", "max_value"}, pyval.Required, pyval.Required, pyval.Required)
		if err != nil {
			return nil, err
		}
		v, err := numericArgs(a, []string{"value", "min_value", "max_value"})
		if err != nil {
			return nil, err
		}
		size := v[2] - v[1]
		if size == 0 {
			return v[1], nil
		}
		m, _ := pyval.Binary("%", v[0]-v[1], size)
		res := m.(float64) + v[1]
		if size > 0 && res >= v[2] {
			return v[1], nil
		}
		return res, nil
	}, true, true, false)
	e.define("remap", remap, true, true, false)
}

// pyLog is math.log(x, base) with CPython's error cases.
func pyLog(x, base float64) (float64, bool) {
	lx, ok := logOne(x)
	if !ok {
		return 0, false
	}
	lb, ok := logOne(base)
	if !ok || lb == 0 {
		return 0, false
	}
	return lx / lb, true
}

func logOne(x float64) (float64, bool) {
	if math.IsNaN(x) {
		return x, true
	}
	if x <= 0 {
		return 0, false
	}
	return math.Log(x), true
}

func pyMin(a, b float64) float64 {
	if b < a {
		return b
	}
	return a
}

func pyMax(a, b float64) float64 {
	if b > a {
		return b
	}
	return a
}

func numericArgs(a []any, names []string) ([]float64, error) {
	out := make([]float64, len(a))
	for i, v := range a {
		f, err := pyFloat(v)
		if err != nil {
			parts := make([]string, len(a))
			for j, n := range names {
				parts[j] = n + "=" + pyval.Repr(a[j])
			}
			return nil, pyval.ValueError("function requires numeric arguments, got %s", strings.Join(parts, ", "))
		}
		out[i] = f
	}
	return out, nil
}

func forgivingRound(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("forgiving_round", args, kwargs, []string{"value", "precision", "method", "default"}, pyval.Required, int64(0), "common", missing)
	if err != nil {
		return nil, err
	}
	fail := func() (any, error) {
		if a[3] == missing {
			return nil, r.NoDefault("round", a[0])
		}
		return a[3], nil
	}
	precision, ok := pyval.AsIndex(a[1])
	if !ok {
		return fail()
	}
	x, err := pyFloat(a[0])
	if err != nil {
		return fail()
	}
	multiplier := math.Pow(10, float64(precision))
	var v float64
	switch a[2] {
	case "ceil":
		v = math.Ceil(x*multiplier) / multiplier
	case "floor":
		v = math.Floor(x*multiplier) / multiplier
	case "half":
		v = math.RoundToEven(x*2) / 2
	default:
		v = pyval.Round(x, precision)
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return fail()
	}
	if precision == 0 {
		return truncFloat(v), nil
	}
	return v, nil
}

func remap(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
	names := []string{"value", "in_min", "in_max", "out_min", "out_max"}
	if len(args) > 5 {
		return nil, pyval.TypeError("remap() takes 5 positional arguments but %d were given", len(args))
	}
	var pos []pyval.Kwarg
	steps, edges := any(int64(0)), any("none")
	for _, k := range kwargs {
		switch k.Name {
		case "steps":
			steps = k.Value
		case "edges":
			edges = k.Value
		default:
			pos = append(pos, k)
		}
	}
	a, err := bind("remap", args, pos, names, pyval.Required, pyval.Required, pyval.Required, pyval.Required, pyval.Required)
	if err != nil {
		return nil, err
	}
	v, err := numericArgs(a, names)
	if err != nil {
		return nil, err
	}
	value, inMin, inMax, outMin, outMax := v[0], v[1], v[2], v[3], v[4]
	inEq := func() error {
		return pyval.ValueError("in_min=%s must not equal in_max=%s", pyval.Repr(a[1]), pyval.Repr(a[2]))
	}
	switch edges {
	case "clamp":
		value = pyMax(inMin, pyMin(inMax, value))
	case "wrap":
		if inMin == inMax {
			return nil, inEq()
		}
		m, _ := pyval.Binary("%", value-inMin, inMax-inMin)
		value = m.(float64) + inMin
	case "mirror":
		if inMin == inMax {
			return nil, inEq()
		}
		size := inMax - inMin
		offset := value - inMin
		period := math.Floor(offset / size)
		pos := offset - period*size
		if math.Mod(period, 2) != 0 {
			pos = size - pos
		}
		value = inMin + pos
	}
	st, _ := pyval.AsFloat(steps)
	st = math.Max(st, 0)
	if st == 0 && inMin == outMin && inMax == outMax {
		return value, nil
	}
	if inMax-inMin == 0 {
		return nil, pyval.Errorf("ZeroDivisionError", "division by zero")
	}
	normalized := (value - inMin) / (inMax - inMin)
	if st != 0 {
		normalized = math.RoundToEven(normalized*st) / st
	}
	res := outMin + normalized*(outMax-outMin)
	if edges == "clamp" {
		lo, hi := math.Min(outMin, outMax), math.Max(outMin, outMax)
		return pyMax(lo, pyMin(hi, res)), nil
	}
	return res, nil
}

func isListOrTuple(v any) bool {
	switch v.(type) {
	case *pyval.List, pyval.Tuple:
		return true
	}
	return false
}

func isIterable(v any) bool {
	switch v.(type) {
	case string, *pyval.List, pyval.Tuple, *pyval.Dict, *pyval.Set, pyval.Iterable, pyval.Bytes:
		return true
	}
	return false
}

func statsFloats(items []any) ([]float64, error) {
	out := make([]float64, len(items))
	for i, it := range items {
		f, ok := pyval.AsFloat(it)
		if !ok {
			return nil, pyval.TypeError("must be real number, not %s", pyval.QualName(it))
		}
		out[i] = f
	}
	return out, nil
}

// statsFmean is statistics.fmean.
func statsFmean(items []any) (any, error) {
	fs, err := statsFloats(items)
	if err != nil {
		return nil, err
	}
	if len(fs) == 0 {
		return nil, pyval.Errorf("StatisticsError", "fmean requires at least one data point")
	}
	sum, err := pyval.Fsum(fs)
	if err != nil {
		return nil, err
	}
	return sum / float64(len(fs)), nil
}

// statsMedian is statistics.median.
func statsMedian(items []any) (any, error) {
	if len(items) == 0 {
		return nil, pyval.Errorf("StatisticsError", "no median for empty data")
	}
	sorted := append([]any(nil), items...)
	if err := sortItems(sorted, sorted, false); err != nil {
		return nil, err
	}
	n := len(sorted)
	if n%2 == 1 {
		return sorted[n/2], nil
	}
	s, err := pyval.Binary("+", sorted[n/2-1], sorted[n/2])
	if err != nil {
		return nil, err
	}
	return pyval.Binary("/", s, int64(2))
}

// statsMode is statistics.mode.
func statsMode(items []any) (any, error) {
	if len(items) == 0 {
		return nil, pyval.Errorf("StatisticsError", "no mode for empty data")
	}
	counts := pyval.NewDict()
	for _, it := range items {
		c, _ := counts.Get(it)
		n, _ := c.(int64)
		if err := counts.Set(it, n+1); err != nil {
			return nil, err
		}
	}
	best, bestN := any(nil), int64(-1)
	for i := range counts.Len() {
		k, v := counts.At(i)
		if v.(int64) > bestN {
			best, bestN = k, v.(int64)
		}
	}
	return best, nil
}

func registerTypeCast(e *Env) {
	e.define("bool", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("forgiving_boolean", args, kwargs, []string{"value", "default"}, pyval.Required, missing)
		if err != nil {
			return nil, err
		}
		if b, ok := CVBoolean(a[0]); ok {
			return b, nil
		}
		if a[1] == missing {
			return nil, r.NoDefault("bool", a[0])
		}
		return a[1], nil
	}, true, true, false)
	e.define("float", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("forgiving_float", args, kwargs, []string{"value", "default"}, pyval.Required, missing)
		if err != nil {
			return nil, err
		}
		if f, err := pyFloat(a[0]); err == nil {
			return f, nil
		}
		if a[1] == missing {
			return nil, r.NoDefault("float", a[0])
		}
		return a[1], nil
	}, true, true, false)
	e.define("int", func(r *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("forgiving_int", args, kwargs, []string{"value", "default", "base"}, pyval.Required, missing, int64(10))
		if err != nil {
			return nil, err
		}
		res, err := filterInt(r, a[0], []any{a[1], a[2]}, nil)
		if err != nil {
			return nil, err
		}
		if res == missing {
			return nil, r.NoDefault("int", a[0])
		}
		return res, nil
	}, true, true, false)
	e.define("is_number", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("is_number", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		f, err := pyFloat(a[0])
		return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0), nil
	}, true, true, true)
	e.Tests["string_like"] = func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (bool, error) {
		switch v.(type) {
		case string, pyval.Bytes:
			return true, nil
		}
		return false, nil
	}
}

// CVBoolean is homeassistant.helpers.config_validation.boolean; ok is false
// for values it rejects.
func CVBoolean(v any) (b, ok bool) {
	switch x := v.(type) {
	case bool:
		return x, true
	case string:
		switch strings.ToLower(strings.TrimFunc(x, isPyStripSpace)) {
		case "1", "true", "yes", "on", "enable":
			return true, true
		case "0", "false", "no", "off", "disable":
			return false, true
		}
	case int64, float64:
		f, _ := pyval.AsFloat(x)
		return f != 0, true
	}
	if pyval.IsInt(v) {
		return true, true
	}
	return false, false
}

func registerString(e *Env) {
	e.Filters["ordinal"] = func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
		s := pyval.Str(v)
		last, err := pyIntStr(s[max(len(s)-1, 0):])
		if err != nil {
			return nil, err
		}
		lastTwo, err := pyIntStr(lastRunes(s, 2))
		if err != nil {
			return nil, err
		}
		suffixes := []string{"th", "st", "nd", "rd", "th", "th", "th", "th", "th", "th"}
		m := lastTwo % 100
		if m < 0 {
			m += 100
		}
		if m >= 11 && m <= 13 {
			return s + "th", nil
		}
		return s + suffixes[((last%10)+10)%10], nil
	}
	e.define("slugify", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("slugify", args, kwargs, []string{"value", "separator"}, pyval.Required, "_")
		if err != nil {
			return nil, err
		}
		return slug.Slugify(pyval.Str(a[0]), pyval.Str(a[1])), nil
	}, true, true, false)
	e.Globals["urlencode"] = &pyval.Func{Name: "urlencode", Fn: func(args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("urlencode", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		return urlencodeQuery(a[0])
	}}
}

func lastRunes(s string, n int) string {
	r := []rune(s)
	return string(r[max(len(r)-n, 0):])
}

// pyIntStr is int(str) for the ordinal filter.
func pyIntStr(s string) (int64, error) {
	v, ok := parsePyInt(s, 10)
	if !ok {
		return 0, pyval.ValueError("invalid literal for int() with base 10: %s", pyval.Repr(s))
	}
	i, _ := v.(int64)
	return i, nil
}

// urlencodeQuery is urllib.parse.urlencode(value).
func urlencodeQuery(v any) (any, error) {
	var pairs []any
	switch x := v.(type) {
	case *pyval.Dict:
		for i := range x.Len() {
			k, val := x.At(i)
			pairs = append(pairs, pyval.Tuple{k, val})
		}
	case string, pyval.Bytes:
		return nil, pyval.TypeError("not a valid non-string sequence or mapping object")
	default:
		items, err := pyval.ToSlice(v)
		if err != nil {
			return nil, pyval.TypeError("not a valid non-string sequence or mapping object")
		}
		pairs = items
	}
	parts := make([]string, 0, len(pairs))
	for _, p := range pairs {
		kv, err := pyval.ToSlice(p)
		if err != nil || len(kv) != 2 {
			return nil, pyval.TypeError("not a valid non-string sequence or mapping object")
		}
		parts = append(parts, quotePlus(pyval.Str(kv[0]))+"="+quotePlus(pyval.Str(kv[1])))
	}
	return strings.Join(parts, "&"), nil
}

// quotePlus is urllib.parse.quote_plus.
func quotePlus(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == ' ':
			b.WriteByte('+')
		case (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || strings.IndexByte("_.-~", c) >= 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func registerBase64Crypto(e *Env) {
	e.Filters["base64_encode"] = func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
		switch x := v.(type) {
		case string:
			return base64.StdEncoding.EncodeToString([]byte(x)), nil
		case pyval.Bytes:
			return base64.StdEncoding.EncodeToString(x), nil
		}
		return nil, pyval.TypeError("a bytes-like object is required, not '%s'", pyval.QualName(v))
	}
	e.Filters["base64_decode"] = func(_ *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("base64_decode", args, kwargs, []string{"encoding"}, "utf-8")
		if err != nil {
			return nil, err
		}
		var in string
		switch x := v.(type) {
		case string:
			in = x
		case pyval.Bytes:
			in = string(x)
		default:
			return nil, pyval.TypeError("argument should be a bytes-like object or ASCII string, not '%s'", pyval.QualName(v))
		}
		decoded, err := b64decodeLenient(in)
		if err != nil {
			return nil, err
		}
		if a[0] == nil {
			return pyval.Bytes(decoded), nil
		}
		if !utf8.Valid(decoded) {
			return nil, pyval.Errorf("UnicodeDecodeError", "'utf-8' codec can't decode bytes")
		}
		return string(decoded), nil
	}
	hashes := map[string]func() hash.Hash{"md5": md5.New, "sha1": sha1.New, "sha256": sha256.New, "sha512": sha512.New}
	for name, h := range hashes {
		e.define(name, func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind(name, args, kwargs, []string{"value"}, pyval.Required)
			if err != nil {
				return nil, err
			}
			s, ok := a[0].(string)
			if !ok {
				return nil, pyval.Errorf("AttributeError", "'%s' object has no attribute 'encode'", pyval.QualName(a[0]))
			}
			d := h()
			d.Write([]byte(s))
			return hex.EncodeToString(d.Sum(nil)), nil
		}, true, true, false)
	}
}

// b64decodeLenient is base64.b64decode without validate: characters
// outside the alphabet are discarded before decoding.
func b64decodeLenient(s string) ([]byte, error) {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=' {
			b.WriteByte(c)
		}
	}
	clean := b.String()
	if i := strings.IndexByte(clean, '='); i >= 0 {
		clean = clean[:i] + strings.Repeat("=", min(len(clean)-i, 2))
	}
	data := strings.TrimRight(clean, "=")
	if len(data)%4 == 1 {
		return nil, pyval.Errorf("Error", "Invalid base64-encoded string: number of data characters (%d) cannot be 1 more than a multiple of 4", len(data))
	}
	out, err := base64.RawStdEncoding.DecodeString(data)
	if err != nil {
		return nil, pyval.Errorf("Error", "Incorrect padding")
	}
	return out, nil
}

// pyFloat is float(v); undefined values raise UndefinedError, as Jinja's
// Undefined.__float__ does.
func pyFloat(v any) (float64, error) {
	if u, ok := v.(*Undefined); ok {
		return 0, u.fail()
	}
	return pyval.PyFloat(v)
}
