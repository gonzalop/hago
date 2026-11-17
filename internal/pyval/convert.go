package pyval

import (
	"fmt"
	"math"
	"math/big"
	"sort"
	"strconv"
	"strings"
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
}

// JSONDumps implements json.dumps with Python's output format.
func JSONDumps(v any, o JSONOptions) (string, error) {
	if o.IndentStr == "" && o.Indent >= 0 {
		o.IndentStr = strings.Repeat(" ", o.Indent)
	}
	pretty := o.Indent >= 0 || o.IndentStr != ""
	if o.ItemSep == "" {
		o.ItemSep = ", "
		if pretty {
			o.ItemSep = ","
		}
	}
	if o.KeySep == "" {
		o.KeySep = ": "
	}
	var b strings.Builder
	if err := jsonEncode(&b, v, o, pretty, 0); err != nil {
		return "", err
	}
	return b.String(), nil
}

func jsonNewline(b *strings.Builder, o JSONOptions, depth int) {
	b.WriteByte('\n')
	for range depth {
		b.WriteString(o.IndentStr)
	}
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

func jsonEncode(b *strings.Builder, v any, o JSONOptions, pretty bool, depth int) error {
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
	case int64, *big.Int:
		b.WriteString(Repr(x))
	case float64:
		b.WriteString(jsonFloat(x))
	case string:
		jsonString(b, x, o.EnsureASCII)
	case *List:
		return jsonArray(b, x.Items, o, pretty, depth)
	case Tuple:
		return jsonArray(b, x, o, pretty, depth)
	case *Dict:
		return jsonObject(b, x, o, pretty, depth)
	default:
		if o.Default != nil {
			conv, err := o.Default(v)
			if err != nil {
				return err
			}
			return jsonEncode(b, conv, o, pretty, depth)
		}
		return TypeError("Object of type %s is not JSON serializable", TypeName(v))
	}
	return nil
}

func jsonArray(b *strings.Builder, items []any, o JSONOptions, pretty bool, depth int) error {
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
	return "", false, TypeError("keys must be str, int, float, bool or None, not %s", TypeName(k))
}

func jsonObject(b *strings.Builder, d *Dict, o JSONOptions, pretty bool, depth int) error {
	if d.Len() == 0 {
		b.WriteString("{}")
		return nil
	}
	order := make([]int, d.Len())
	for i := range order {
		order[i] = i
	}
	if o.SortKeys {
		var err error
		sort.SliceStable(order, func(i, j int) bool {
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
	for n, i := range order {
		k, err := func() (string, error) {
			s, _, err := jsonKey(d.keys[i])
			return s, err
		}()
		if err != nil {
			return err
		}
		if n > 0 {
			b.WriteString(o.ItemSep)
		}
		if pretty {
			jsonNewline(b, o, depth+1)
		}
		jsonString(b, k, o.EnsureASCII)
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

func jsonString(b *strings.Builder, s string, ensureASCII bool) {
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
