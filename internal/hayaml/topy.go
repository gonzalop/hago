package hayaml

import (
	"math/big"

	"github.com/gonzalop/hago/internal/pyval"
)

// InputRef is a blueprint !input reference (annotatedyaml's Input).
type InputRef struct{ Name string }

// Refs are the __config_file__/__line__ annotations HA attaches to the
// dicts, lists and strings it loads. pyval strings are Go strings, so a
// string's annotation is kept by its container: the string keys of a dict,
// and the string values of a dict (by key) or list (by index).
type Refs struct {
	node map[any]Pos
	key  map[*pyval.Dict]map[string]Pos
	item map[any]map[any]Pos
}

// NewRefs returns empty Refs.
func NewRefs() *Refs {
	return &Refs{node: map[any]Pos{}, key: map[*pyval.Dict]map[string]Pos{}, item: map[any]map[any]Pos{}}
}

// Of returns the annotation of a *pyval.Dict or *pyval.List.
func (r *Refs) Of(container any) (Pos, bool) {
	p, ok := r.node[container]
	return p, ok
}

// Key returns the annotation of the string key k of d.
func (r *Refs) Key(d *pyval.Dict, k any) (Pos, bool) {
	s, ok := k.(string)
	if !ok {
		return Pos{}, false
	}
	p, ok := r.key[d][s]
	return p, ok
}

// Item returns the annotation of the string at key or index k of a dict
// or list.
func (r *Refs) Item(container, k any) (Pos, bool) {
	p, ok := r.item[container][k]
	return p, ok
}

// ToPy converts v to pyval values, recording annotations in refs when it
// is not nil. Aliases that share a Value share the result, as PyYAML's
// objects do.
//
// shortcut: !!binary becomes a str (pyval has no bytes).
func ToPy(v *Value, refs *Refs) (any, error) {
	return (&toPy{refs: refs, done: map[*Value]any{}}).conv(v)
}

type toPy struct {
	refs *Refs
	done map[*Value]any
}

func (c *toPy) conv(v *Value) (any, error) {
	if out, ok := c.done[v]; ok {
		return out, nil
	}
	var out any
	switch v.Kind {
	case Null:
	case Bool:
		out = v.B
	case Int:
		if v.Big != nil {
			out = v.Big
		} else {
			out = v.I
		}
	case Float:
		out = v.F
	case String, Bytes:
		out = v.S
	case Input:
		out = InputRef{v.S}
	case Date:
		y, m, d := v.T.Date()
		out = pyval.Date{Year: y, Month: m, Day: d}
	case DateTime:
		var tz *pyval.TZInfo
		if !v.Naive {
			_, off := v.T.Zone()
			tz = pyval.FixedTZ(off)
		}
		out = pyval.NewDateTime(v.T, tz)
	case Seq:
		l := pyval.NewList()
		c.done[v] = l
		for i, item := range v.Seq {
			x, err := c.conv(item)
			if err != nil {
				return nil, err
			}
			c.str(l, int64(i), item)
			l.Items = append(l.Items, x)
		}
		c.ref(l, v.Ref)
		out = l
	case Map:
		d := pyval.NewDict()
		c.done[v] = d
		for _, p := range v.Map {
			k, err := c.conv(p.Key)
			if err != nil {
				return nil, err
			}
			x, err := c.conv(p.Value)
			if err != nil {
				return nil, err
			}
			if err := d.Set(k, x); err != nil {
				return nil, err
			}
			if s, ok := k.(string); ok && c.refs != nil && !p.Key.Ref.IsZero() {
				c.refs.SetKey(d, s, p.Key.Ref)
			}
			c.str(d, k, p.Value)
		}
		c.ref(d, v.Ref)
		out = d
	}
	c.done[v] = out
	return out, nil
}

func (c *toPy) ref(x any, p Pos) {
	if c.refs != nil && !p.IsZero() {
		c.refs.node[x] = p
	}
}

// str records the annotation of a string value at key k of container.
func (c *toPy) str(container, k any, v *Value) {
	if c.refs != nil && v.Kind == String && !v.Ref.IsZero() {
		c.refs.SetItem(container, k, v.Ref)
	}
}

// SetKey sets the annotation of the string key k of d.
func (r *Refs) SetKey(d *pyval.Dict, k string, p Pos) {
	if r.key[d] == nil {
		r.key[d] = map[string]Pos{}
	}
	r.key[d][k] = p
}

// SetItem sets the annotation of the string at key or index k of a dict
// or list.
func (r *Refs) SetItem(container, k any, p Pos) {
	if r.item[container] == nil {
		r.item[container] = map[any]Pos{}
	}
	r.item[container][k] = p
}

// FromPy is the Value of a pyval value, for Dump; other values dump as
// their str().
func FromPy(v any) *Value {
	return fromPy(v, map[any]*Value{})
}

func fromPy(v any, done map[any]*Value) *Value {
	switch x := v.(type) {
	case nil:
		return &Value{Kind: Null}
	case bool:
		return &Value{Kind: Bool, B: x}
	case int64:
		return &Value{Kind: Int, I: x}
	case *big.Int:
		return &Value{Kind: Int, Big: x}
	case float64:
		return &Value{Kind: Float, F: x}
	case string:
		return &Value{Kind: String, S: x}
	case InputRef:
		return &Value{Kind: Input, S: x.Name}
	case *InputRef:
		if x == nil {
			return &Value{Kind: Null}
		}
		return &Value{Kind: Input, S: x.Name}
	case *pyval.List:
		if x == nil {
			return &Value{Kind: Null}
		}
		if out, ok := done[x]; ok {
			return out
		}
		out := &Value{Kind: Seq}
		done[x] = out
		for _, it := range x.Items {
			out.Seq = append(out.Seq, fromPy(it, done))
		}
		return out
	case *pyval.Dict:
		if x == nil {
			return &Value{Kind: Null}
		}
		if out, ok := done[x]; ok {
			return out
		}
		out := &Value{Kind: Map}
		done[x] = out
		for i := range x.Len() {
			k, val := x.At(i)
			out.Map = append(out.Map, Pair{Key: fromPy(k, done), Value: fromPy(val, done)})
		}
		return out
	}
	return &Value{Kind: String, S: pyval.Str(v)}
}
