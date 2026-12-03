package schema

import "github.com/gonzalop/hago/internal/pyval"

// Extra is a mapping schema's policy for unknown keys.
type Extra uint8

// Extra policies.
const (
	PreventExtra Extra = iota // "not a valid option"
	AllowExtra                // kept
	RemoveExtra               // dropped
)

type keyKind uint8

const (
	optional keyKind = iota
	required
	remove
)

// Key is a mapping key marker.
type Key struct {
	Name       string
	kind       keyKind
	exclusive  string
	inclusive  string
	hasDefault bool
	def        func() any
	msg        string
}

// Required is probatio.Required(name).
func Required(name string) Key { return Key{Name: name, kind: required} }

// Optional is probatio.Optional(name).
func Optional(name string) Key { return Key{Name: name} }

// Default is probatio.Optional(name, default=v): an absent key gets v,
// validated through the value schema.
func Default(name string, v any) Key {
	return Key{Name: name, hasDefault: true, def: func() any { return v }}
}

// RequiredDefault is probatio.Required(name, default=v).
func RequiredDefault(name string, v any) Key {
	return Key{Name: name, kind: required, hasDefault: true, def: func() any { return v }}
}

// IsRequired reports a Required marker.
func (k Key) IsRequired() bool { return k.kind == required }

// IsOptional reports an Optional marker (Exclusive and Inclusive are
// Optional).
func (k Key) IsOptional() bool { return k.kind == optional }

// DefaultValue returns the marker's default.
func (k Key) DefaultValue() (any, bool) {
	if !k.hasDefault {
		return nil, false
	}
	return k.def(), true
}

// Exclusive is probatio.Exclusive(name, group): at most one key of the
// group may be present.
func Exclusive(name, group string) Key { return Key{Name: name, exclusive: group} }

// Inclusive is probatio.Inclusive(name, group): all or none of the group.
func Inclusive(name, group string) Key { return Key{Name: name, inclusive: group} }

// Remove is probatio.Remove(name): the key is dropped when its value
// validates.
func Remove(name string) Key { return Key{Name: name, kind: remove} }

// WithDefault gives the marker a default, as probatio.Inclusive(name,
// group, default=v) does.
func (k Key) WithDefault(v any) Key {
	k.hasDefault, k.def = true, func() any { return v }
	return k
}

// WithMsg sets the marker's custom message.
func (k Key) WithMsg(msg string) Key { k.msg = msg; return k }

// Field is one key of a mapping schema.
type Field struct {
	Key   Key
	Value Validator // nil accepts any value
}

// F is a field shorthand.
func F(k Key, v Validator) Field { return Field{Key: k, Value: v} }

// Dict is a mapping schema (probatio.Schema({...}, extra=...)).
type Dict struct {
	Fields []Field
	Extra  Extra

	index     map[string]int
	names     []string
	groups    []groupSpec
	hasGroups bool
}

type groupSpec struct {
	name      string
	exclusive bool
	members   []int
}

// NewDict builds a mapping schema; a later field with the same key
// replaces an earlier one in place (dict literal semantics).
func NewDict(extra Extra, fields ...Field) *Dict {
	d := &Dict{Extra: extra, index: map[string]int{}}
	for _, f := range fields {
		if i, ok := d.index[f.Key.Name]; ok {
			d.Fields[i] = f
			continue
		}
		d.index[f.Key.Name] = len(d.Fields)
		d.Fields = append(d.Fields, f)
	}
	gi := map[[2]string]int{}
	for i, f := range d.Fields {
		if f.Key.kind != remove {
			d.names = append(d.names, f.Key.Name)
		}
		for _, g := range []struct {
			name string
			excl bool
		}{{f.Key.exclusive, true}, {f.Key.inclusive, false}} {
			if g.name == "" {
				continue
			}
			k := [2]string{g.name, map[bool]string{true: "e", false: "i"}[g.excl]}
			j, ok := gi[k]
			if !ok {
				j = len(d.groups)
				gi[k] = j
				d.groups = append(d.groups, groupSpec{name: g.name, exclusive: g.excl})
			}
			d.groups[j].members = append(d.groups[j].members, i)
		}
	}
	// Exclusive groups are checked before inclusive ones.
	var ex, in []groupSpec
	for _, g := range d.groups {
		if g.exclusive {
			ex = append(ex, g)
		} else {
			in = append(in, g)
		}
	}
	d.groups = append(ex, in...)
	d.hasGroups = len(d.groups) > 0
	return d
}

// Schema returns the mapping schema as a Validator.
func (d *Dict) Schema() Validator { return d.Validate }

// Validate validates a mapping, collecting every error.
func (d *Dict) Validate(v any) (any, error) {
	data, ok := v.(*pyval.Dict)
	if !ok {
		return nil, &Invalid{Msg: "expected a mapping", Code: "not_a_dictionary", TranslationKey: "expected_mapping"}
	}
	out := pyval.NewDict()
	var errs []*Invalid
	var raised error
	seen := make([]bool, len(d.Fields))
	store := func(key string, val any, f Validator) {
		if f == nil || raised != nil {
			_ = out.Set(key, val)
			return
		}
		nv, err := f(val)
		if r, ok := err.(*Raise); ok {
			raised = r
			return
		}
		if err != nil {
			errs = append(errs, prepend(err, key).leaves()...)
			return
		}
		_ = out.Set(key, nv)
	}
	for i := range data.Len() {
		k, val := data.At(i)
		ks, isStr := k.(string)
		idx, known := d.index[ks]
		if isStr && known {
			f := d.Fields[idx]
			if f.Key.kind == remove {
				if f.Value == nil {
					seen[idx] = true
					continue
				}
				if _, err := f.Value(val); err == nil {
					seen[idx] = true
					continue
				}
			} else {
				seen[idx] = true
				store(ks, val, f.Value)
				continue
			}
		}
		switch d.Extra {
		case AllowExtra:
			_ = out.Set(k, val)
		case RemoveExtra:
		default:
			e := &Invalid{Msg: "not a valid option", Path: []any{k}, Code: CodeExtraKeys, TranslationKey: "not_a_valid_option"}
			pool := make([]string, 0, len(d.names))
			for _, n := range d.names {
				if n != ks {
					pool = append(pool, n)
				}
			}
			errs = append(errs, suggest(e, k, pool))
		}
	}
	// Defaults and missing required keys, in schema order.
	for i, f := range d.Fields {
		if seen[i] || f.Key.kind == remove {
			continue
		}
		if f.Key.hasDefault && f.Key.exclusive == "" {
			store(f.Key.Name, f.Key.def(), f.Value)
			continue
		}
		if f.Key.kind == required {
			msg := f.Key.msg
			if msg == "" {
				msg = "required key not provided"
			}
			errs = append(errs, &Invalid{Msg: msg, Path: []any{f.Key.Name}, Code: "required", TranslationKey: "required"})
		}
	}
	if d.hasGroups {
		errs = append(errs, d.checkGroups(seen, store)...)
	}
	if raised != nil {
		return nil, raised
	}
	if errs != nil {
		return nil, multiple(errs)
	}
	return out, nil
}

func (d *Dict) checkGroups(seen []bool, store func(string, any, Validator)) []*Invalid {
	var errs []*Invalid
	groupMsg := func(g groupSpec) string {
		for _, i := range g.members {
			if m := d.Fields[i].Key.msg; m != "" {
				return m
			}
		}
		return ""
	}
	for _, g := range d.groups {
		present := 0
		for _, i := range g.members {
			if seen[i] {
				present++
			}
		}
		if g.exclusive {
			switch {
			case present > 1:
				msg := groupMsg(g)
				if msg == "" {
					msg = "two or more values in the same group of exclusion " + pyval.Repr(g.name)
				}
				errs = append(errs, &Invalid{Msg: msg, Path: []any{Group(g.name)}, Code: "exclusive", TranslationKey: "exclusive_group", Placeholders: map[string]any{"group": g.name}})
			case present == 0:
				for _, i := range g.members {
					if f := d.Fields[i]; f.Key.hasDefault {
						store(f.Key.Name, f.Key.def(), f.Value)
						break
					}
				}
			}
			continue
		}
		if present > 0 && present < len(g.members) {
			msg := groupMsg(g)
			if msg == "" {
				msg = "some but not all values in the same group of inclusion " + pyval.Repr(g.name)
			}
			errs = append(errs, &Invalid{Msg: msg, Path: []any{Group(g.name)}, Code: "inclusive", TranslationKey: "inclusive_group", Placeholders: map[string]any{"group": g.name}})
		}
	}
	return errs
}

// AtLeastOneKey is cv.has_at_least_one_key: the mapping must contain one
// of the keys.
func AtLeastOneKey(keys ...string) Validator {
	ks := make([]any, len(keys))
	for i, k := range keys {
		ks[i] = k
	}
	msg := "at least one of " + pyval.Repr(pyval.NewList(ks...)) + " is required"
	return func(v any) (any, error) {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, Errorf("expected dictionary")
		}
		for _, k := range keys {
			if _, ok := d.GetStr(k); ok {
				return v, nil
			}
		}
		return nil, Errorf(msg)
	}
}
