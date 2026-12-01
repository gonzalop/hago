package pyval

import (
	"math"
	"math/big"
	"strings"
)

// Equal reports Python equality (==) of a and b.
func Equal(a, b any) bool {
	switch x := a.(type) {
	case nil:
		return b == nil
	case bool, int64, *big.Int, float64:
		if !IsNumber(b) {
			return equalReflected(a, b)
		}
		c, ok := compareNumbers(a, b)
		return ok && c == 0
	case string:
		y, ok := b.(string)
		if !ok {
			return equalReflected(a, b)
		}
		return x == y
	case Bytes:
		y, ok := b.(Bytes)
		return ok && string(x) == string(y)
	case *List:
		y, ok := b.(*List)
		return ok && equalSlices(x.Items, y.Items)
	case Tuple:
		y, ok := b.(Tuple)
		return ok && equalSlices(x, y)
	case *Dict:
		y, ok := b.(*Dict)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for i, k := range x.keys {
			v, found := y.Get(k)
			if !found || !Equal(x.vals[i], v) {
				return false
			}
		}
		return true
	case *Set:
		y, ok := b.(*Set)
		if !ok || x.Len() != y.Len() {
			return false
		}
		for _, item := range x.Items() {
			if !y.Has(item) {
				return false
			}
		}
		return true
	case Equaler:
		if eq, ok := x.PyEqual(b); ok {
			return eq
		}
		return equalReflected(a, b)
	}
	if eq, ok := equalReflectedOK(a, b); ok {
		return eq
	}
	return Identical(a, b)
}

func equalReflected(a, b any) bool {
	eq, _ := equalReflectedOK(a, b)
	return eq
}

func equalReflectedOK(a, b any) (eq, ok bool) {
	if y, isEq := b.(Equaler); isEq {
		return y.PyEqual(a)
	}
	return false, false
}

// Identical compares two opaque values by identity without panicking on
// uncomparable dynamic types.
func Identical(a, b any) (same bool) {
	defer func() {
		if recover() != nil {
			same = false
		}
	}()
	return a == b
}

func equalSlices(a, b []any) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

// compareNumbers orders two numbers; ok is false when either is NaN.
func compareNumbers(a, b any) (cmp int, ok bool) {
	af, aIsFloat := a.(float64)
	bf, bIsFloat := b.(float64)
	if !aIsFloat && !bIsFloat {
		ai, aSmall := asInt64(a)
		bi, bSmall := asInt64(b)
		if aSmall && bSmall {
			switch {
			case ai < bi:
				return -1, true
			case ai > bi:
				return 1, true
			}
			return 0, true
		}
		x, _ := asBig(a)
		y, _ := asBig(b)
		return x.Cmp(y), true
	}
	if aIsFloat && bIsFloat {
		return cmpFloat(af, bf)
	}
	// Mixed int/float: compare exactly, as Python does.
	if aIsFloat {
		c, ok := cmpFloatInt(af, b)
		return c, ok
	}
	c, ok := cmpFloatInt(bf, a)
	return -c, ok
}

func cmpFloat(a, b float64) (int, bool) {
	switch {
	case math.IsNaN(a) || math.IsNaN(b):
		return 0, false
	case a < b:
		return -1, true
	case a > b:
		return 1, true
	}
	return 0, true
}

func cmpFloatInt(f float64, i any) (int, bool) {
	if math.IsNaN(f) {
		return 0, false
	}
	if math.IsInf(f, 1) {
		return 1, true
	}
	if math.IsInf(f, -1) {
		return -1, true
	}
	if small, ok := asInt64(i); ok && small > -(1<<53) && small < 1<<53 {
		return cmpFloat(f, float64(small))
	}
	b, _ := asBig(i)
	return new(big.Float).SetFloat64(f).Cmp(new(big.Float).SetInt(b)), true
}

// opSymbols maps comparison results to the operator named in TypeErrors.
func orderError(op string, a, b any) error {
	return TypeError("'%s' not supported between instances of '%s' and '%s'", op, QualName(a), QualName(b))
}

// Compare orders a and b for the operator op ("<", "<=", ">", ">="), which
// is only used in the error message. The result is negative, zero or
// positive. unordered is true when the values are comparable but have no
// order (NaN), in which case every ordering operator is false.
func Compare(op string, a, b any) (cmp int, unordered bool, err error) {
	if x, ok := a.(RichOrderer); ok {
		r, err := x.PyOrder(op, b)
		return orderCmp(op, r), false, err
	}
	if y, ok := b.(RichOrderer); ok {
		r, err := y.PyOrder(swapOp[op], a)
		return orderCmp(op, r), false, err
	}
	switch x := a.(type) {
	case bool, int64, *big.Int, float64:
		if IsNumber(b) {
			c, ok := compareNumbers(a, b)
			return c, !ok, nil
		}
	case string:
		if y, ok := b.(string); ok {
			return strings.Compare(x, y), false, nil
		}
	case *List:
		if y, ok := b.(*List); ok {
			return compareSlices(op, x.Items, y.Items)
		}
	case Tuple:
		if y, ok := b.(Tuple); ok {
			return compareSlices(op, x, y)
		}
		if y, ok := b.(*NamedTuple); ok {
			return compareSlices(op, x, y.Items)
		}
	case *NamedTuple:
		if y, ok := b.(*NamedTuple); ok {
			return compareSlices(op, x.Items, y.Items)
		}
		if y, ok := b.(Tuple); ok {
			return compareSlices(op, x.Items, y)
		}
	case Orderer:
		if c, ok := x.PyCompare(b); ok {
			return c, false, nil
		}
	}
	if y, ok := b.(Orderer); ok {
		if c, ok := y.PyCompare(a); ok {
			return -c, false, nil
		}
	}
	return 0, false, orderError(op, a, b)
}

var swapOp = map[string]string{"<": ">", "<=": ">=", ">": "<", ">=": "<="}

// orderCmp is a cmp result that op turns into r.
func orderCmp(op string, r bool) int {
	if (op == "<" || op == "<=") == r {
		return -1
	}
	return 1
}

func compareSlices(op string, a, b []any) (int, bool, error) {
	for i := 0; i < len(a) && i < len(b); i++ {
		if Equal(a[i], b[i]) {
			continue
		}
		return Compare(op, a[i], b[i])
	}
	return len(a) - len(b), false, nil
}

// Less reports a < b, for sorting.
func Less(a, b any) (bool, error) {
	c, unordered, err := Compare("<", a, b)
	return err == nil && !unordered && c < 0, err
}

// Contains implements the "in" operator: item in container.
func Contains(container, item any) (bool, error) {
	switch c := container.(type) {
	case string:
		s, ok := item.(string)
		if !ok {
			return false, TypeError("'in <string>' requires string as left operand, not %s", QualName(item))
		}
		return strings.Contains(c, s), nil
	case *List:
		return containsSlice(c.Items, item), nil
	case Tuple:
		return containsSlice(c, item), nil
	case *Dict:
		if _, err := Key(item); err != nil {
			return false, err
		}
		_, ok := c.Get(item)
		return ok, nil
	case *Set:
		if _, err := Key(item); err != nil {
			return false, err
		}
		return c.Has(item), nil
	case Container:
		return c.PyContains(item)
	case Iterable:
		found := false
		err := c.PyIter(func(v any) bool {
			found = Equal(v, item)
			return !found
		})
		return found, err
	}
	return false, TypeError("argument of type '%s' is not a container or iterable", QualName(container))
}

func containsSlice(items []any, item any) bool {
	for _, v := range items {
		if Equal(v, item) {
			return true
		}
	}
	return false
}
