package pyval

import (
	"unicode/utf8"
)

// Len returns len(v).
func Len(v any) (int, error) {
	switch v := v.(type) {
	case string:
		return utf8.RuneCountInString(v), nil
	case *List:
		return len(v.Items), nil
	case Tuple:
		return len(v), nil
	case *Dict:
		return v.Len(), nil
	case *Set:
		return v.Len(), nil
	case Lener:
		return v.PyLen(), nil
	}
	return 0, TypeError("object of type '%s' has no len()", QualName(v))
}

// Iterate calls yield for each element of v until it returns false.
func Iterate(v any, yield func(any) bool) error {
	switch v := v.(type) {
	case string:
		for _, r := range v {
			if !yield(string(r)) {
				return nil
			}
		}
	case *List:
		for _, item := range v.Items {
			if !yield(item) {
				return nil
			}
		}
	case Tuple:
		for _, item := range v {
			if !yield(item) {
				return nil
			}
		}
	case *Dict:
		for _, k := range v.keys {
			if !yield(k) {
				return nil
			}
		}
	case *Set:
		for _, item := range v.Items() {
			if !yield(item) {
				return nil
			}
		}
	case Iterable:
		return v.PyIter(yield)
	default:
		return TypeError("'%s' object is not iterable", QualName(v))
	}
	return nil
}

// ToSlice collects the elements of an iterable. Lists and tuples are
// returned without copying and must not be modified.
func ToSlice(v any) ([]any, error) {
	switch v := v.(type) {
	case *List:
		return v.Items, nil
	case Tuple:
		return v, nil
	}
	var out []any
	err := Iterate(v, func(item any) bool {
		out = append(out, item)
		return true
	})
	return out, err
}

// SliceSpec is a Python slice object; nil fields mean "omitted".
type SliceSpec struct {
	Start, Stop, Step any
}

// PyType implements Typer.
func (SliceSpec) PyType() string { return "slice" }

// Indices resolves the slice against a sequence of length n.
func (s SliceSpec) Indices(n int) (start, stop, step int, err error) {
	step = 1
	if s.Step != nil {
		v, ok := AsIndex(s.Step)
		if !ok {
			return 0, 0, 0, TypeError("slice indices must be integers or None or have an __index__ method")
		}
		if v == 0 {
			return 0, 0, 0, ValueError("slice step cannot be zero")
		}
		step = v
	}
	clamp := func(v any, def int) (int, error) {
		if v == nil {
			return def, nil
		}
		i, ok := AsIndex(v)
		if !ok {
			return 0, TypeError("slice indices must be integers or None or have an __index__ method")
		}
		if i < 0 {
			i += n
			if i < 0 {
				if step < 0 {
					return -1, nil
				}
				return 0, nil
			}
		} else if i >= n {
			if step < 0 {
				return n - 1, nil
			}
			return n, nil
		}
		return i, nil
	}
	defStart, defStop := 0, n
	if step < 0 {
		defStart, defStop = n-1, -1
	}
	if start, err = clamp(s.Start, defStart); err != nil {
		return
	}
	stop, err = clamp(s.Stop, defStop)
	return
}

func sliceOf[T any](items []T, s SliceSpec) ([]T, error) {
	start, stop, step, err := s.Indices(len(items))
	if err != nil {
		return nil, err
	}
	if step == 1 {
		if start >= stop {
			return nil, nil
		}
		return append([]T(nil), items[start:stop]...), nil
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
		return nil, nil
	}
	out := make([]T, count)
	for k, i := 0, start; k < count; k++ {
		out[k] = items[i]
		if k+1 < count {
			i += step
		}
	}
	return out, nil
}

func index(n int, key any, what string) (int, error) {
	i, ok := AsIndex(key)
	if !ok {
		return 0, TypeError("%s indices must be integers or slices, not %s", what, QualName(key))
	}
	if i < 0 {
		i += n
	}
	if i < 0 || i >= n {
		return 0, Errorf("IndexError", "%s index out of range", what)
	}
	return i, nil
}

// GetItem implements v[key] for the built-in types and Itemer.
func GetItem(v, key any) (any, error) {
	slice, isSlice := key.(SliceSpec)
	switch v := v.(type) {
	case string:
		if IsASCII(v) {
			if isSlice {
				b, err := sliceOf([]byte(v), slice)
				return string(b), err
			}
			i, err := index(len(v), key, "string")
			if err != nil {
				return nil, err
			}
			return v[i : i+1], nil
		}
		runes := []rune(v)
		if isSlice {
			r, err := sliceOf(runes, slice)
			return string(r), err
		}
		i, err := index(len(runes), key, "string")
		if err != nil {
			return nil, err
		}
		return string(runes[i]), nil
	case *List:
		if isSlice {
			items, err := sliceOf(v.Items, slice)
			return &List{Items: items}, err
		}
		i, err := index(len(v.Items), key, "list")
		if err != nil {
			return nil, err
		}
		return v.Items[i], nil
	case Tuple:
		if isSlice {
			items, err := sliceOf([]any(v), slice)
			return Tuple(items), err
		}
		i, err := index(len(v), key, "tuple")
		if err != nil {
			return nil, err
		}
		return v[i], nil
	case *Dict:
		if _, err := Key(key); err != nil {
			return nil, err
		}
		if item, ok := v.Get(key); ok {
			return item, nil
		}
		return nil, Errorf("KeyError", "%s", Repr(key))
	case Itemer:
		return v.PyGetItem(key)
	}
	return nil, TypeError("'%s' object is not subscriptable", QualName(v))
}

// IsASCII reports whether every byte in s is < 0x80.
func IsASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
