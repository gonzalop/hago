package pyval

import (
	"bytes"
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

// ParseFloat parses s like Python's float(str).
func ParseFloat(s string) (float64, error) {
	t := strings.TrimSpace(s)
	bad := func() (float64, error) {
		return 0, ValueError("could not convert string to float: %s", Repr(s))
	}
	if t == "" || strings.ContainsAny(t, "xXpP") {
		return bad()
	}
	if strings.Contains(t, "_") {
		for i := 0; i < len(t); i++ {
			if t[i] == '_' && (i == 0 || i == len(t)-1 || !isDigitByte(t[i-1]) || !isDigitByte(t[i+1])) {
				return bad()
			}
		}
		t = strings.ReplaceAll(t, "_", "")
	}
	f, err := strconv.ParseFloat(t, 64)
	if err != nil {
		if ne, ok := err.(*strconv.NumError); ok && ne.Err == strconv.ErrRange {
			return f, nil
		}
		return bad()
	}
	return f, nil
}

// Round implements Python's round(x, ndigits) for floats: the result is the
// float nearest to the correctly rounded (half-to-even) decimal value.
func Round(x float64, ndigits int) float64 {
	if math.IsNaN(x) || math.IsInf(x, 0) || x == 0 {
		return x
	}
	if ndigits >= 0 {
		if ndigits > 22 {
			return x
		}
		f, _ := strconv.ParseFloat(strconv.FormatFloat(x, 'f', ndigits, 64), 64)
		if f == 0 {
			return math.Copysign(0, x)
		}
		return f
	}
	if ndigits < -308 {
		return math.Copysign(0, x)
	}
	pow := new(big.Float).SetPrec(2000).SetFloat64(math.Pow10(-ndigits))
	bx := new(big.Float).SetPrec(2000).SetFloat64(x)
	q := new(big.Float).SetPrec(2000).Quo(bx, pow)
	qi, _ := q.Int(nil)
	rem := new(big.Float).SetPrec(2000).Sub(q, new(big.Float).SetInt(qi))
	half := big.NewFloat(0.5)
	absRem := new(big.Float).Abs(rem)
	switch c := absRem.Cmp(half); {
	case c > 0, c == 0 && qi.Bit(0) == 1:
		if rem.Sign() > 0 {
			qi.Add(qi, big.NewInt(1))
		} else {
			qi.Sub(qi, big.NewInt(1))
		}
	}
	res, _ := new(big.Float).Mul(new(big.Float).SetInt(qi), pow).Float64()
	if res == 0 {
		return math.Copysign(0, x)
	}
	return res
}

// JSONOptions configures JSONDumps.
type JSONOptions struct {
	SortKeys bool
	// Indent < 0 means compact single-line output with ", " and ": ".
	Indent int
	// IndentStr overrides Indent with a literal indent string.
	IndentStr string
	// EnsureASCII escapes non-ASCII characters (Python's default).
	EnsureASCII bool
	// ItemSep and KeySep override the separators when non-empty.
	ItemSep, KeySep string
	// Default converts otherwise unsupported values.
	Default func(v any) (any, error)
	// Orjson selects orjson's output, which Home Assistant uses for its
	// APIs and storage: compact separators, raw UTF-8, NaN/Infinity as
	// null, non-string keys stringified and orjson's float format.
	// With SortKeys it sorts by the stringified keys.
	Orjson bool
	// PassthroughDatetime is orjson's OPT_PASSTHROUGH_DATETIME: datetime,
	// date and time go to Default instead of being serialized.
	PassthroughDatetime bool
	// StrKeys sorts by the stringified keys and writes NaN and Infinity
	// as null: json.dumps after a json round trip that maps non-finite
	// floats to None, as to_json(ensure_ascii=True) does.
	StrKeys bool
}

// JSONMarshaler lets host values (states, events) encode themselves; the
// returned value is encoded in their place.
type JSONMarshaler interface {
	PyJSON() any
}

// RawJSON is pre-encoded JSON written verbatim, like orjson.Fragment (Home
// Assistant stores registry entries as cached compact fragments inside its
// indented storage files).
type RawJSON string

// Orjson encodes v the way Home Assistant's json_bytes (orjson) does.
func Orjson(v any) ([]byte, error) {
	return jsonDumpsBytes(v, JSONOptions{Indent: -1, Orjson: true})
}

// JSONDumps implements json.dumps with Python's output format.
func JSONDumps(v any, o JSONOptions) (string, error) {
	b, err := jsonDumpsBytes(v, o)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func jsonDumpsBytes(v any, o JSONOptions) ([]byte, error) {
	if o.IndentStr == "" && o.Indent >= 0 {
		o.IndentStr = strings.Repeat(" ", o.Indent)
	}
	pretty := o.Indent >= 0 || o.IndentStr != ""
	if o.Orjson && o.ItemSep == "" {
		o.ItemSep, o.KeySep = ",", ":"
		if pretty {
			o.KeySep = ": "
		}
	}
	if o.ItemSep == "" {
		o.ItemSep = ", "
		if pretty {
			o.ItemSep = ","
		}
	}
	if o.KeySep == "" {
		o.KeySep = ": "
	}
	var b bytes.Buffer
	if err := jsonEncode(&b, v, o, pretty, 0); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func jsonNewline(b *bytes.Buffer, o JSONOptions, depth int) {
	b.WriteByte('\n')
	for range depth {
		b.WriteString(o.IndentStr)
	}
}

// orjsonFloat formats like orjson: Python's repr, except that decimal
// notation extends down to 1e-5 and negative exponents are not zero padded.
func orjsonFloat(f float64) string {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return "null"
	}
	if f == 0 || math.IsInf(f, 0) {
		return reprFloat(f)
	}
	e := strconv.FormatFloat(f, 'e', -1, 64)
	_, expStr, _ := strings.Cut(e, "e")
	exp, _ := strconv.Atoi(expStr)
	switch {
	case exp >= 16:
		return reprFloat(f)
	case exp < -5:
		mant, _, _ := strings.Cut(e, "e")
		return mant + "e" + strconv.Itoa(exp)
	}
	s := strconv.FormatFloat(f, 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}
	return s
}

func jsonFloat(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}
	return reprFloat(f)
}

func jsonEncode(b *bytes.Buffer, v any, o JSONOptions, pretty bool, depth int) error {
	if depth > 500 {
		return Errorf("RecursionError", "maximum recursion depth exceeded while encoding a JSON object")
	}
	switch x := v.(type) {
	case nil:
		b.WriteString("null")
	case bool:
		if x {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case int64:
		b.WriteString(Repr(x))
	case *big.Int:
		if o.Orjson && (x.Sign() < 0 && !x.IsInt64() || x.Sign() > 0 && !x.IsUint64()) {
			return TypeError("Integer exceeds 64-bit range")
		}
		b.WriteString(Repr(x))
	case float64:
		switch {
		case o.Orjson:
			b.WriteString(orjsonFloat(x))
		case o.StrKeys && (math.IsNaN(x) || math.IsInf(x, 0)):
			b.WriteString("null")
		default:
			b.WriteString(jsonFloat(x))
		}
	case string:
		if o.Orjson {
			orjsonString(b, x)
		} else {
			jsonString(b, x, o.EnsureASCII)
		}
	case RawJSON:
		b.WriteString(string(x))
	case JSONMarshaler:
		return jsonEncode(b, x.PyJSON(), o, pretty, depth+1)
	case time.Time:
		jsonString(b, IsoFormat(x), false)
	// orjson serializes these natively, as isoformat().
	case DateTime:
		if !o.Orjson || o.PassthroughDatetime {
			return jsonDefault(b, v, o, pretty, depth)
		}
		orjsonString(b, x.IsoFormat("T"))
	case Date:
		if !o.Orjson || o.PassthroughDatetime {
			return jsonDefault(b, v, o, pretty, depth)
		}
		orjsonString(b, x.PyStr())
	case Time:
		if !o.Orjson || o.PassthroughDatetime {
			return jsonDefault(b, v, o, pretty, depth)
		}
		orjsonString(b, x.iso())
	case *List:
		return jsonArray(b, x.Items, o, pretty, depth)
	case Tuple:
		return jsonArray(b, x, o, pretty, depth)
	case *Dict:
		return jsonObject(b, x, o, pretty, depth)
	default:
		return jsonDefault(b, v, o, pretty, depth)
	}
	return nil
}

// jsonDefault encodes what the encoder does not know with o.Default.
func jsonDefault(b *bytes.Buffer, v any, o JSONOptions, pretty bool, depth int) error {
	if o.Default != nil {
		conv, err := o.Default(v)
		if err != nil {
			return err
		}
		return jsonEncode(b, conv, o, pretty, depth)
	}
	return TypeError("Object of type %s is not JSON serializable", TypeName(v))
}

func jsonArray(b *bytes.Buffer, items []any, o JSONOptions, pretty bool, depth int) error {
	if len(items) == 0 {
		b.WriteString("[]")
		return nil
	}
	b.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			b.WriteString(o.ItemSep)
		}
		if pretty {
			jsonNewline(b, o, depth+1)
		}
		if err := jsonEncode(b, item, o, pretty, depth+1); err != nil {
			return err
		}
	}
	if pretty {
		jsonNewline(b, o, depth)
	}
	b.WriteByte(']')
	return nil
}

func jsonKey(k any) (string, bool, error) {
	switch x := k.(type) {
	case string:
		return x, true, nil
	case nil:
		return "null", true, nil
	case bool:
		if x {
			return "true", true, nil
		}
		return "false", true, nil
	case int64, *big.Int:
		return Repr(x), true, nil
	case float64:
		return jsonFloat(x), true, nil
	}
	return "", false, TypeError("keys must be str, int, float, bool or None, not %s", QualName(k))
}

func jsonObject(b *bytes.Buffer, d *Dict, o JSONOptions, pretty bool, depth int) error {
	if d.Len() == 0 {
		b.WriteString("{}")
		return nil
	}
	var order []int
	if o.SortKeys {
		order = make([]int, d.Len())
		for i := range order {
			order[i] = i
		}
		var err error
		sort.SliceStable(order, func(i, j int) bool {
			if o.Orjson || o.StrKeys {
				ki, _, _ := jsonKey(d.keys[order[i]])
				kj, _, _ := jsonKey(d.keys[order[j]])
				return ki < kj
			}
			less, e := Less(d.keys[order[i]], d.keys[order[j]])
			if e != nil && err == nil {
				err = e
			}
			return less
		})
		if err != nil {
			return err
		}
	}
	b.WriteByte('{')
	for n := range d.Len() {
		i := n
		if order != nil {
			i = order[n]
		}
		k, _, err := jsonKey(d.keys[i])
		if err != nil {
			return err
		}
		if n > 0 {
			b.WriteString(o.ItemSep)
		}
		if pretty {
			jsonNewline(b, o, depth+1)
		}
		if o.Orjson {
			if f, ok := d.keys[i].(float64); ok {
				k = orjsonFloat(f)
			}
			orjsonString(b, k)
		} else {
			jsonString(b, k, o.EnsureASCII)
		}
		b.WriteString(o.KeySep)
		if err := jsonEncode(b, d.vals[i], o, pretty, depth+1); err != nil {
			return err
		}
	}
	if pretty {
		jsonNewline(b, o, depth)
	}
	b.WriteByte('}')
	return nil
}

func jsonString(b *bytes.Buffer, s string, ensureASCII bool) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			switch {
			case r < 0x20:
				fmt.Fprintf(b, `\u%04x`, r)
			case r < 0x7f || !ensureASCII:
				b.WriteRune(r)
			case r < 0x10000:
				fmt.Fprintf(b, `\u%04x`, r)
			default:
				r1, r2 := utf16.EncodeRune(r)
				fmt.Fprintf(b, `\u%04x\u%04x`, r1, r2)
			}
		}
	}
	b.WriteByte('"')
}

// orjsonString escapes like orjson: only quote, backslash and control
// characters; everything else is written as UTF-8.
func orjsonString(b *bytes.Buffer, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		case '\b':
			b.WriteString(`\b`)
		case '\f':
			b.WriteString(`\f`)
		default:
			if r < 0x20 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

// IsoFormat formats t like Python's datetime.isoformat() for an aware
// datetime: microseconds only when non-zero, offset as +HH:MM.
func IsoFormat(t time.Time) string {
	if t.Nanosecond()/1000 == 0 {
		return t.Format("2006-01-02T15:04:05-07:00")
	}
	return t.Format("2006-01-02T15:04:05.000000-07:00")
}
