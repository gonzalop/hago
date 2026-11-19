package template

import (
	"errors"
	"fmt"
	"math/big"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/awesomeversion"
	"github.com/gonzalop/hago/internal/pyval"
)

// registerVersion is VersionExtension: version() as a global and filter.
func registerVersion(e *Env) {
	e.define("version", func(_ *Renderer, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("version", args, kwargs, []string{"value"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		if v, ok := a[0].(*versionValue); ok {
			return &versionValue{v.v.Copy()}, nil
		}
		return &versionValue{awesomeversion.New(pyval.Str(a[0]))}, nil
	}, true, true, false)
}

// versionValue is an AwesomeVersion in templates. AwesomeVersion is a str
// subclass: str methods, len, iteration, indexing, "in" and + work on its
// str value.
//
// shortcut: only the string test and the case_sensitive filters (sort,
// min, max, unique, ...) treat it as a str (pyval.AsStr); other filters
// that want a str do not. == with a value that is not a str, number or
// AwesomeVersion is False where AwesomeVersion raises.
type versionValue struct{ v *awesomeversion.Version }

func compareError(msg string) error {
	return pyval.Errorf("AwesomeVersionCompareException", "%s", msg)
}

// asVersion is _ensure_awesome_version.
func asVersion(x any, msg string) (*awesomeversion.Version, error) {
	switch x := x.(type) {
	case *versionValue:
		return x.v, nil
	case string, int64, *big.Int, float64, bool:
		return awesomeversion.New(pyval.Str(x)), nil
	}
	return nil, compareError(msg)
}

const notAVersion = "Not a valid AwesomeVersion object"

func versionOrNone(v *awesomeversion.Version) any {
	if v == nil {
		return nil
	}
	return &versionValue{v}
}

func strOrNone(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

func (x *versionValue) PyType() string       { return "AwesomeVersion" }
func (x *versionValue) PyStr() string        { return x.v.String() }
func (x *versionValue) PyRepr() string       { return x.v.Repr() }
func (x *versionValue) PyTruthy() bool       { return x.v.Raw() != "" }
func (x *versionValue) PyLen() int           { return utf8.RuneCountInString(x.v.Raw()) }
func (x *versionValue) PyStrValue() string   { return x.v.Raw() }
func (x *versionValue) PyJSON() any          { return x.v.Raw() }
func (x *versionValue) PyHash() (any, error) { return x.v.Str(), nil }

func (x *versionValue) PyIter(yield func(any) bool) error {
	return pyval.Iterate(x.v.Raw(), yield)
}

func (x *versionValue) PyContains(item any) (bool, error) {
	return pyval.Contains(x.v.Raw(), item)
}

func (x *versionValue) PyGetItem(key any) (any, error) { return pyval.GetItem(x.v.Raw(), key) }

func (x *versionValue) PyEqual(other any) (bool, bool) {
	o, err := asVersion(other, notAVersion)
	if err != nil {
		return false, false
	}
	return x.v.Equal(o), true
}

func (x *versionValue) PyOrder(op string, other any) (bool, error) {
	o, err := asVersion(other, notAVersion)
	if err != nil {
		return false, err
	}
	var r bool
	switch op {
	case "<":
		r, err = x.v.Less(o)
	case "<=":
		r, err = x.v.LessEqual(o)
	case ">":
		r, err = x.v.Greater(o)
	default:
		r, err = x.v.GreaterEqual(o)
	}
	if ce, ok := errors.AsType[*awesomeversion.CompareError](err); ok {
		return false, compareError(ce.Msg)
	}
	return r, err
}

func (x *versionValue) PyBinary(op string, other any, reflected bool) (any, bool, error) {
	if op == "-" {
		if reflected {
			return nil, false, nil
		}
		o, err := asVersion(other, notAVersion)
		if err != nil {
			return nil, true, err
		}
		return versionDiff(x.v.Diff(o)), true, nil
	}
	a, b := any(x.v.Raw()), other
	if reflected {
		a, b = b, a
	}
	v, err := pyval.Binary(op, a, b)
	return v, true, err
}

func (x *versionValue) PyGetAttr(name string) (any, bool) {
	v := x.v
	switch name {
	case "string":
		return v.Str(), true
	case "prefix":
		return strOrNone(v.Prefix()), true
	case "strategy":
		return versionStrategy(v.Strategy()), true
	case "modifier":
		return strOrNone(v.Modifier()), true
	case "modifier_type":
		return strOrNone(v.ModifierType()), true
	case "sections":
		return int64(v.Sections()), true
	case "major", "year":
		return versionOrNone(v.Major()), true
	case "minor":
		return versionOrNone(v.Minor()), true
	case "patch", "micro":
		return versionOrNone(v.Patch()), true
	case "alpha":
		return v.Alpha(), true
	case "beta":
		return v.Beta(), true
	case "dev":
		return v.Dev(), true
	case "release_candidate":
		return v.ReleaseCandidate(), true
	case "valid":
		return v.Valid(), true
	case "simple":
		return v.Simple(), true
	case "section":
		return &pyval.Func{Name: "section", Fn: func(args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind("section", args, kwargs, []string{"idx"}, pyval.Required)
			if err != nil {
				return nil, err
			}
			idx, ok := pyval.AsIndex(a[0])
			if !ok {
				// section() does idx + 1 or indexes a list with it.
				if _, err := pyval.Binary("+", a[0], int64(1)); err != nil {
					return nil, err
				}
				return nil, pyval.TypeError("list indices must be integers or slices, not %s", pyval.QualName(a[0]))
			}
			n, err := v.Section(idx)
			if err != nil {
				return nil, pyval.Errorf("IndexError", "%s", err)
			}
			return normBig(n), nil
		}}, true
	case "diff":
		return &pyval.Func{Name: "diff", Fn: func(args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind("diff", args, kwargs, []string{"compareto"}, pyval.Required)
			if err != nil {
				return nil, err
			}
			o, err := asVersion(a[0], notAVersion)
			if err != nil {
				return nil, err
			}
			return versionDiff(v.Diff(o)), nil
		}}, true
	case "in_range":
		return &pyval.Func{Name: "in_range", Fn: func(args []any, kwargs []pyval.Kwarg) (any, error) {
			a, err := bind("in_range", args, kwargs, []string{"lowest", "highest"}, pyval.Required, pyval.Required)
			if err != nil {
				return nil, err
			}
			lo, err := asVersion(a[0], "Lowest version is not valid")
			if err != nil {
				return nil, err
			}
			hi, err := asVersion(a[1], "Highest version is not valid")
			if err != nil {
				return nil, err
			}
			ok, err := v.InRange(lo, hi)
			if ce, isCE := errors.AsType[*awesomeversion.CompareError](err); isCE {
				return nil, compareError(ce.Msg)
			}
			return ok, err
		}}, true
	}
	return pyval.GetAttr(v.Raw(), name)
}

// versionStrategy is an AwesomeVersionStrategy member (a str Enum).
type versionStrategy awesomeversion.Strategy

func (s versionStrategy) PyType() string { return "AwesomeVersionStrategy" }
func (s versionStrategy) PyStr() string {
	return "AwesomeVersionStrategy." + awesomeversion.Strategy(s).Name()
}
func (s versionStrategy) PyRepr() string {
	return fmt.Sprintf("<AwesomeVersionStrategy.%s: '%s'>", awesomeversion.Strategy(s).Name(), string(s))
}
func (s versionStrategy) PyHash() (any, error) { return string(s), nil }
func (s versionStrategy) PyJSON() any          { return string(s) }

func (s versionStrategy) PyEqual(other any) (bool, bool) {
	switch o := other.(type) {
	case versionStrategy:
		return s == o, true
	case string:
		return string(s) == o, true
	}
	return false, false
}

func (s versionStrategy) PyGetAttr(name string) (any, bool) {
	switch name {
	case "value":
		return string(s), true
	case "name":
		return awesomeversion.Strategy(s).Name(), true
	}
	return pyval.GetAttr(string(s), name)
}

// versionDiff is AwesomeVersionDiff.
type versionDiff awesomeversion.Diff

func (d versionDiff) PyType() string { return "AwesomeVersionDiff" }
func (d versionDiff) PyRepr() string {
	return fmt.Sprintf("AwesomeVersionDiff(major=%s, minor=%s, patch=%s, modifier=%s, strategy=%s)",
		pyval.Repr(d.Major), pyval.Repr(d.Minor), pyval.Repr(d.Patch), pyval.Repr(d.Modifier), pyval.Repr(d.Strategy))
}
func (d versionDiff) PyStr() string { return d.PyRepr() }

func (d versionDiff) PyGetAttr(name string) (any, bool) {
	switch name {
	case "major":
		return d.Major, true
	case "minor":
		return d.Minor, true
	case "patch":
		return d.Patch, true
	case "modifier":
		return d.Modifier, true
	case "strategy":
		return d.Strategy, true
	}
	return nil, false
}
