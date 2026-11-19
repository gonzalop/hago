// Package hayaml is the Home Assistant compatible YAML loader (util/yaml,
// i.e. annotatedyaml on PyYAML) and dumper.
//
// The YAML library (go.yaml.in/yaml/v4) is used only as a parser/composer
// (text -> yaml.Node) and as an emitter (yaml.Node -> text). Scalar typing,
// merge keys, duplicate keys, tags and includes are implemented here so that
// they follow PyYAML's SafeLoader and annotatedyaml, not the Go library.
package hayaml

import (
	"math"
	"math/big"
	"strconv"
	"time"
)

// Kind is the type of a Value.
type Kind uint8

// Value kinds. They mirror what PyYAML's SafeLoader can produce for HA.
const (
	Null     Kind = iota
	Bool          // B
	Int           // I, or Big when it does not fit an int64
	Float         // F
	String        // S
	Date          // T (midnight UTC); Python datetime.date
	DateTime      // T; Naive reports a Python naive datetime
	Bytes         // S holds the raw bytes (!!binary)
	Input         // S holds the blueprint input name (!input)
	Seq           // Seq
	Map           // Map
)

var kindNames = [...]string{"null", "bool", "int", "float", "str", "date", "datetime", "bytes", "input", "seq", "map"}

func (k Kind) String() string { return kindNames[k] }

// Pos is a position in a YAML source file. Line and Col are 1-based.
type Pos struct {
	File string
	Line int
	Col  int
}

// IsZero reports whether p carries no position.
func (p Pos) IsZero() bool { return p.File == "" && p.Line == 0 }

func (p Pos) String() string {
	if p.IsZero() {
		return "?"
	}
	if p.Line == 0 {
		return p.File
	}
	s := p.File + ":" + strconv.Itoa(p.Line)
	if p.Col > 0 {
		s += ":" + strconv.Itoa(p.Col)
	}
	return s
}

// Value is a node of the resolved configuration tree.
type Value struct {
	Kind Kind
	// Pos is where the value was physically written. Always set for values
	// that come from a file (zero for synthesized ones such as !env_var
	// results and !include_dir_named keys).
	Pos Pos
	// Ref is what Home Assistant reports as __config_file__/__line__ for the
	// equivalent Python object (Col is always 0). HA only annotates dicts,
	// lists and strings, and an !include result is attributed to the line of
	// the !include tag in the including file. Zero when HA has no annotation.
	Ref Pos

	B     bool
	I     int64
	Big   *big.Int
	F     float64
	S     string
	T     time.Time
	Naive bool
	Seq   []*Value
	Map   []Pair
}

// Pair is one entry of a mapping. Keys are Values because YAML 1.1 resolves
// keys too: `on:` is the boolean true and `12:` is an int.
type Pair struct {
	Key   *Value
	Value *Value
}

// Get returns the value of a string key of a mapping, or nil.
func (v *Value) Get(key string) *Value {
	if v == nil || v.Kind != Map {
		return nil
	}
	for _, p := range v.Map {
		if p.Key.Kind == String && p.Key.S == key {
			return p.Value
		}
	}
	return nil
}

// Path follows string keys through nested mappings.
func (v *Value) Path(keys ...string) *Value {
	for _, k := range keys {
		v = v.Get(k)
	}
	return v
}

// keyID returns a string that is equal for two keys exactly when the Python
// objects would be equal as dict keys (so 1, 1.0 and True collide).
func (v *Value) keyID() (string, bool) {
	switch v.Kind {
	case Null:
		return "n", true
	case Bool:
		if v.B {
			return "i1", true
		}
		return "i0", true
	case Int:
		if v.Big != nil {
			return "i" + v.Big.String(), true
		}
		return "i" + strconv.FormatInt(v.I, 10), true
	case Float:
		if v.F == math.Trunc(v.F) && !math.IsInf(v.F, 0) {
			bf := new(big.Float).SetFloat64(v.F)
			bi, _ := bf.Int(nil)
			return "i" + bi.String(), true
		}
		return "f" + strconv.FormatUint(math.Float64bits(v.F), 16), true
	case String:
		return "s" + v.S, true
	case Bytes:
		return "b" + v.S, true
	case Input:
		return "p" + v.S, true
	case Date:
		return "d" + v.T.Format("2006-01-02"), true
	case DateTime:
		if v.Naive {
			return "t" + v.T.Format("2006-01-02T15:04:05.000000"), true
		}
		return "z" + strconv.FormatInt(v.T.UnixMicro(), 10), true
	}
	return "", false // lists and dicts are unhashable in Python
}

// setPair gives m Python dict semantics: assigning to an existing key keeps
// the original key object and position in the order, and replaces the value.
func setPair(m []Pair, index map[string]int, k, val *Value) ([]Pair, bool) {
	id, _ := k.keyID()
	if i, ok := index[id]; ok {
		m[i].Value = val
		return m, true
	}
	index[id] = len(m)
	return append(m, Pair{k, val}), false
}

// Text formats a scalar the way Python's str() does.
func (v *Value) Text() string { return v.pyStr() }

func (v *Value) pyStr() string {
	switch v.Kind {
	case Null:
		return "None"
	case Bool:
		if v.B {
			return "True"
		}
		return "False"
	case Int:
		if v.Big != nil {
			return v.Big.String()
		}
		return strconv.FormatInt(v.I, 10)
	case Float:
		return pyFloatRepr(v.F)
	case Date, DateTime:
		return v.isoformat()
	}
	return v.S
}

// isoformat mirrors datetime.date.isoformat / datetime.datetime.isoformat.
func (v *Value) isoformat() string {
	if v.Kind == Date {
		return v.T.Format("2006-01-02")
	}
	layout := "2006-01-02T15:04:05"
	if v.T.Nanosecond() != 0 {
		layout += ".000000"
	}
	if !v.Naive {
		layout += "-07:00"
	}
	return v.T.Format(layout)
}

// pyFloatRepr mirrors Python's repr(float).
func pyFloatRepr(f float64) string {
	switch {
	case math.IsNaN(f):
		return "nan"
	case math.IsInf(f, 1):
		return "inf"
	case math.IsInf(f, -1):
		return "-inf"
	}
	if a := math.Abs(f); a != 0 && (a < 1e-4 || a >= 1e16) {
		return strconv.FormatFloat(f, 'e', -1, 64)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	for i := 0; i < len(s); i++ {
		if s[i] == '.' {
			return s
		}
	}
	return s + ".0"
}
