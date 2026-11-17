package pyval

// NamedTuple is a tuple whose items are also reachable by name, such as the
// result items of Jinja's groupby filter. It behaves like a tuple for
// iteration, indexing, comparison and repr.
type NamedTuple struct {
	names []string
	Items Tuple
}

// NewNamedTuple returns a named tuple; names and items must have equal length.
func NewNamedTuple(names []string, items ...any) *NamedTuple {
	return &NamedTuple{names: names, Items: items}
}

// PyType implements Typer.
func (t *NamedTuple) PyType() string { return "tuple" }

// PyRepr implements Reprer.
func (t *NamedTuple) PyRepr() string { return Repr(t.Items) }

// PyLen implements Lener.
func (t *NamedTuple) PyLen() int { return len(t.Items) }

// PyIter implements Iterable.
func (t *NamedTuple) PyIter(yield func(any) bool) error { return Iterate(t.Items, yield) }

// PyGetItem implements Itemer.
func (t *NamedTuple) PyGetItem(key any) (any, error) { return GetItem(t.Items, key) }

// PyGetAttr implements Attrer.
func (t *NamedTuple) PyGetAttr(name string) (any, bool) {
	for i, n := range t.names {
		if n == name {
			return t.Items[i], true
		}
	}
	return seqMethod(t.Items, name)
}

// PyEqual implements Equaler.
func (t *NamedTuple) PyEqual(other any) (eq, ok bool) {
	if o, isNT := other.(*NamedTuple); isNT {
		other = o.Items
	}
	return Equal(t.Items, other), true
}

// PyCompare implements Orderer.
func (t *NamedTuple) PyCompare(other any) (int, bool) {
	if o, isNT := other.(*NamedTuple); isNT {
		other = o.Items
	}
	c, _, err := Compare("<", t.Items, other)
	return c, err == nil
}

// PyHash implements Hasher.
func (t *NamedTuple) PyHash() (any, error) { return Key(t.Items) }
