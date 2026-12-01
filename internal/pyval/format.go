package pyval

import (
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

const maxFormatWidth = 1_000_000

// formatSpec is a parsed Python format specification:
// [[fill]align][sign][#][0][width][grouping][.precision][type]
type formatSpec struct {
	fill      rune
	align     byte // '<' '>' '=' '^' or 0
	sign      byte // '+' '-' ' ' or 0
	alt       bool
	width     int
	grouping  byte // ',' '_' or 0
	precision int  // -1 when absent
	typ       byte // 0 when absent
}

func parseFormatSpec(spec string) (formatSpec, error) {
	f := formatSpec{fill: ' ', precision: -1}
	s := spec
	isAlign := func(c byte) bool { return c == '<' || c == '>' || c == '=' || c == '^' }
	if r, size := utf8.DecodeRuneInString(s); size > 0 && len(s) > size && isAlign(s[size]) {
		f.fill, f.align = r, s[size]
		s = s[size+1:]
	} else if len(s) > 0 && isAlign(s[0]) {
		f.align = s[0]
		s = s[1:]
	}
	if len(s) > 0 && (s[0] == '+' || s[0] == '-' || s[0] == ' ') {
		f.sign = s[0]
		s = s[1:]
	}
	if len(s) > 0 && s[0] == 'z' {
		s = s[1:]
	}
	if len(s) > 0 && s[0] == '#' {
		f.alt = true
		s = s[1:]
	}
	if len(s) > 0 && s[0] == '0' {
		if f.align == 0 {
			f.fill, f.align = '0', '='
		}
		s = s[1:]
	}
	n := 0
	for n < len(s) && isDigitByte(s[n]) {
		n++
	}
	if n > 0 {
		w, err := strconv.Atoi(s[:n])
		if err != nil || w > maxFormatWidth {
			return f, Errorf("MemoryError", "format width too large")
		}
		f.width = w
		s = s[n:]
	}
	if len(s) > 0 && (s[0] == ',' || s[0] == '_') {
		f.grouping = s[0]
		s = s[1:]
	}
	if len(s) > 0 && s[0] == '.' {
		n = 1
		for n < len(s) && isDigitByte(s[n]) {
			n++
		}
		if n == 1 {
			return f, ValueError("Format specifier missing precision")
		}
		p, err := strconv.Atoi(s[1:n])
		if err != nil || p > maxFormatWidth {
			return f, Errorf("MemoryError", "format precision too large")
		}
		f.precision = p
		s = s[n:]
	}
	if len(s) == 1 {
		f.typ = s[0]
		s = ""
	}
	if s != "" {
		return f, ValueError("Invalid format specifier '%s'", spec)
	}
	return f, nil
}

func isDigitByte(c byte) bool { return c >= '0' && c <= '9' }

// Format implements format(v, spec).
func Format(v any, spec string) (string, error) {
	if spec == "" {
		return Str(v), nil
	}
	f, err := parseFormatSpec(spec)
	if err != nil {
		return "", err
	}
	return f.format(v, spec)
}

func (f formatSpec) format(v any, spec string) (string, error) {
	unknown := func() error {
		return ValueError("Unknown format code '%c' for object of type '%s'", f.typ, QualName(v))
	}
	switch x := v.(type) {
	case string:
		if f.typ != 0 && f.typ != 's' {
			return "", unknown()
		}
		if f.precision >= 0 {
			if r := []rune(x); len(r) > f.precision {
				x = string(r[:f.precision])
			}
		}
		return f.pad("", x, '<'), nil
	case bool:
		if f.typ == 0 {
			return f.pad("", Str(x), '<'), nil
		}
		i, _ := asInt64(x)
		return f.format(i, spec)
	case int64, *big.Int:
		switch f.typ {
		case 0, 'd', 'n', 'b', 'o', 'x', 'X', 'c':
			b, _ := asBig(x)
			return f.formatInt(b)
		case 'e', 'E', 'f', 'F', 'g', 'G', '%':
			fl, _ := AsFloat(x)
			return f.formatFloat(fl), nil
		}
		return "", unknown()
	case float64:
		switch f.typ {
		case 0, 'e', 'E', 'f', 'F', 'g', 'G', 'n', '%':
			return f.formatFloat(x), nil
		}
		return "", unknown()
	case nil:
		return "", TypeError("unsupported format string passed to NoneType.__format__")
	}
	if fm, ok := v.(interface {
		PyFormat(spec string) (string, error)
	}); ok {
		return fm.PyFormat(spec)
	}
	return "", TypeError("unsupported format string passed to %s.__format__", TypeName(v))
}

func (f formatSpec) signFor(negative bool) string {
	switch {
	case negative:
		return "-"
	case f.sign == '+':
		return "+"
	case f.sign == ' ':
		return " "
	}
	return ""
}

func (f formatSpec) formatInt(b *big.Int) (string, error) {
	if f.precision >= 0 {
		return "", ValueError("Precision not allowed in integer format specifier")
	}
	abs := new(big.Int).Abs(b)
	sign := f.signFor(b.Sign() < 0)
	var digits, prefix string
	switch f.typ {
	case 'b':
		digits, prefix = abs.Text(2), "0b"
	case 'o':
		digits, prefix = abs.Text(8), "0o"
	case 'x':
		digits, prefix = abs.Text(16), "0x"
	case 'X':
		digits, prefix = strings.ToUpper(abs.Text(16)), "0X"
	case 'c':
		return f.pad("", string(rune(abs.Int64())), '<'), nil
	default:
		digits = abs.String()
	}
	if !f.alt {
		prefix = ""
	}
	if f.grouping != 0 {
		size := 3
		if f.typ == 'b' || f.typ == 'o' || f.typ == 'x' || f.typ == 'X' {
			size = 4
		}
		digits = group(digits, f.grouping, size)
	}
	return f.pad(sign+prefix, digits, '>'), nil
}

func group(digits string, sep byte, size int) string {
	if len(digits) <= size {
		return digits
	}
	var b strings.Builder
	head := len(digits) % size
	if head > 0 {
		b.WriteString(digits[:head])
	}
	for i := head; i < len(digits); i += size {
		if b.Len() > 0 {
			b.WriteByte(sep)
		}
		b.WriteString(digits[i : i+size])
	}
	return b.String()
}

func (f formatSpec) formatFloat(x float64) string {
	sign := f.signFor(math.Signbit(x) && !math.IsNaN(x))
	x = math.Abs(x)
	typ := f.typ
	upper := typ == 'E' || typ == 'F' || typ == 'G'
	var body string
	switch {
	case math.IsNaN(x):
		body = "nan"
	case math.IsInf(x, 0):
		body = "inf"
	default:
		prec := f.precision
		switch typ {
		case 0:
			if prec < 0 {
				body = reprFloat(x)
			} else {
				body = formatNoType(x, max(prec, 1))
			}
		case 'e', 'E':
			if prec < 0 {
				prec = 6
			}
			body = strconv.FormatFloat(x, 'e', prec, 64)
		case 'f', 'F':
			if prec < 0 {
				prec = 6
			}
			body = strconv.FormatFloat(x, 'f', prec, 64)
		case '%':
			if prec < 0 {
				prec = 6
			}
			body = strconv.FormatFloat(x*100, 'f', prec, 64) + "%"
		default: // g, G, n
			if prec < 0 {
				prec = 6
			}
			body = fixExponent(strconv.FormatFloat(x, 'g', max(prec, 1), 64))
		}
	}
	if upper {
		body = strings.ToUpper(body)
	}
	if f.grouping != 0 {
		intPart, rest := body, ""
		if i := strings.IndexAny(body, ".eE%"); i >= 0 {
			intPart, rest = body[:i], body[i:]
		}
		body = group(intPart, f.grouping, 3) + rest
	}
	return f.pad(sign, body, '>')
}

// fixExponent pads Go's exponent to Python's minimum of two digits.
func fixExponent(s string) string {
	i := strings.IndexAny(s, "eE")
	if i < 0 || len(s)-i-2 >= 2 {
		return s
	}
	return s[:i+2] + "0" + s[i+2:]
}

// pad applies width, fill and alignment. sign is the part that "=" keeps
// to the left of the padding.
func (f formatSpec) pad(sign, body string, defAlign byte) string {
	n := utf8.RuneCountInString(sign) + utf8.RuneCountInString(body)
	if n >= f.width {
		return sign + body
	}
	fill := strings.Repeat(string(f.fill), f.width-n)
	align := f.align
	if align == 0 {
		align = defAlign
	}
	switch align {
	case '<':
		return sign + body + fill
	case '=':
		return sign + fill + body
	case '^':
		left := (f.width - n) / 2
		return fill[:len(string(f.fill))*left] + sign + body + fill[len(string(f.fill))*left:]
	}
	return fill + sign + body
}

// FormatPercent implements the printf-style "format % args" operator.
func FormatPercent(format string, args any) (string, error) {
	var seq []any
	var mapping *Dict
	switch a := args.(type) {
	case Tuple:
		seq = a
	case *Dict:
		mapping = a
		seq = []any{a}
	default:
		seq = []any{args}
	}
	var b strings.Builder
	argi := 0
	nextArg := func() (any, error) {
		if argi >= len(seq) {
			return nil, TypeError("not enough arguments for format string")
		}
		argi++
		return seq[argi-1], nil
	}
	usedMapping := false
	for i := 0; i < len(format); i++ {
		c := format[i]
		if c != '%' {
			b.WriteByte(c)
			continue
		}
		i++
		if i >= len(format) {
			return "", ValueError("incomplete format")
		}
		if format[i] == '%' {
			b.WriteByte('%')
			continue
		}
		var arg any
		haveArg := false
		if format[i] == '(' {
			end := strings.IndexByte(format[i:], ')')
			if end < 0 {
				return "", ValueError("incomplete format key")
			}
			if mapping == nil {
				return "", TypeError("format requires a mapping")
			}
			key := format[i+1 : i+end]
			v, ok := mapping.GetStr(key)
			if !ok {
				return "", Errorf("KeyError", "%s", Repr(key))
			}
			arg, haveArg, usedMapping = v, true, true
			i += end + 1
		}
		f := formatSpec{fill: ' ', precision: -1}
		left := false
	flags:
		for ; i < len(format); i++ {
			switch format[i] {
			case '-':
				left = true
			case '+':
				f.sign = '+'
			case ' ':
				if f.sign == 0 {
					f.sign = ' '
				}
			case '#':
				f.alt = true
			case '0':
				f.fill, f.align = '0', '='
			default:
				break flags
			}
		}
		readNum := func() (int, bool, error) {
			if i < len(format) && format[i] == '*' {
				i++
				v, err := nextArg()
				if err != nil {
					return 0, false, err
				}
				n, ok := AsIndex(v)
				if !ok {
					return 0, false, TypeError("* wants int")
				}
				return n, true, nil
			}
			start := i
			for i < len(format) && isDigitByte(format[i]) {
				i++
			}
			if start == i {
				return 0, false, nil
			}
			n, err := strconv.Atoi(format[start:i])
			if err != nil || n > maxFormatWidth {
				return 0, false, Errorf("MemoryError", "format width or precision too large")
			}
			return n, true, nil
		}
		w, ok, err := readNum()
		if err != nil {
			return "", err
		}
		if ok {
			if w < 0 {
				left = true
				if w == math.MinInt || -w > maxFormatWidth {
					return "", Errorf("MemoryError", "format width too large")
				}
				w = -w
			} else if w > maxFormatWidth {
				return "", Errorf("MemoryError", "format width too large")
			}
			f.width = w
		}
		if i < len(format) && format[i] == '.' {
			i++
			p, _, err := readNum()
			if err != nil {
				return "", err
			}
			if p > maxFormatWidth {
				return "", Errorf("MemoryError", "format precision too large")
			}
			f.precision = p
		}
		for i < len(format) && (format[i] == 'l' || format[i] == 'h' || format[i] == 'L') {
			i++
		}
		if i >= len(format) {
			return "", ValueError("incomplete format")
		}
		conv := format[i]
		if !haveArg {
			if arg, err = nextArg(); err != nil {
				return "", err
			}
		}
		if left {
			f.fill, f.align = ' ', '<'
		}
		var out string
		switch conv {
		case 's', 'r', 'a':
			s := Str(arg)
			if conv != 's' {
				s = Repr(arg)
			}
			if f.precision >= 0 {
				if r := []rune(s); len(r) > f.precision {
					s = string(r[:f.precision])
				}
			}
			if f.align == '=' {
				f.fill, f.align = ' ', '>'
			}
			out = f.pad("", s, '>')
		case 'd', 'i', 'u':
			var bi *big.Int
			switch x := arg.(type) {
			case float64:
				if math.IsNaN(x) || math.IsInf(x, 0) {
					return "", ValueError("cannot convert float NaN or infinity to integer")
				}
				bi, _ = new(big.Float).SetFloat64(math.Trunc(x)).Int(nil)
			default:
				b, ok := asBig(arg)
				if !ok {
					return "", TypeError("%%%c format: a real number is required, not %s", conv, QualName(arg))
				}
				bi = b
			}
			prec := f.precision
			f.precision, f.typ = -1, 'd'
			if prec >= 0 {
				digits := new(big.Int).Abs(bi).String()
				if len(digits) < prec {
					digits = strings.Repeat("0", prec-len(digits)) + digits
				}
				out = f.pad(f.signFor(bi.Sign() < 0), digits, '>')
			} else if out, err = f.formatInt(bi); err != nil {
				return "", err
			}
		case 'x', 'X', 'o':
			bi, ok := asBig(arg)
			if !ok {
				return "", TypeError("%%%c format: an integer is required, not %s", conv, QualName(arg))
			}
			f.precision, f.typ = -1, conv
			if out, err = f.formatInt(bi); err != nil {
				return "", err
			}
		case 'e', 'E', 'f', 'F', 'g', 'G':
			x, ok := AsFloat(arg)
			if !ok {
				return "", TypeError("must be real number, not %s", QualName(arg))
			}
			f.typ = conv
			out = f.formatFloat(x)
		case 'c':
			switch x := arg.(type) {
			case string:
				if utf8.RuneCountInString(x) != 1 {
					return "", TypeError("%%c requires an int or a unicode character, not a string of length %d", utf8.RuneCountInString(x))
				}
				out = f.pad("", x, '>')
			default:
				n, ok := AsIndex(arg)
				if !ok {
					return "", TypeError("%%c requires an int or a unicode character, not %s", QualName(arg))
				}
				out = f.pad("", string(rune(n)), '>')
			}
		default:
			return "", ValueError("unsupported format character '%c' (0x%x) at index %d", conv, conv, i)
		}
		b.WriteString(out)
	}
	if argi < len(seq) && !usedMapping && mapping == nil {
		return "", TypeError("not all arguments converted during string formatting")
	}
	return b.String(), nil
}

// StrFormat implements str.format(*args, **kwargs).
func StrFormat(format string, args []any, kwargs []Kwarg) (string, error) {
	var b strings.Builder
	auto := 0
	for i := 0; i < len(format); i++ {
		c := format[i]
		switch c {
		case '}':
			if i+1 < len(format) && format[i+1] == '}' {
				b.WriteByte('}')
				i++
				continue
			}
			return "", ValueError("Single '}' encountered in format string")
		case '{':
			if i+1 < len(format) && format[i+1] == '{' {
				b.WriteByte('{')
				i++
				continue
			}
			end := strings.IndexByte(format[i:], '}')
			if end < 0 {
				return "", ValueError("Single '{' encountered in format string")
			}
			field := format[i+1 : i+end]
			i += end
			field, spec, _ := strings.Cut(field, ":")
			field, conv, _ := strings.Cut(field, "!")
			v, err := formatField(field, args, kwargs, &auto)
			if err != nil {
				return "", err
			}
			switch conv {
			case "":
			case "r", "a":
				v = Repr(v)
			case "s":
				v = Str(v)
			default:
				return "", ValueError("Unknown conversion specifier %s", conv)
			}
			s, err := Format(v, spec)
			if err != nil {
				return "", err
			}
			b.WriteString(s)
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), nil
}

func formatField(field string, args []any, kwargs []Kwarg, auto *int) (any, error) {
	head := field
	rest := ""
	if i := strings.IndexAny(field, ".["); i >= 0 {
		head, rest = field[:i], field[i:]
	}
	var v any
	switch {
	case head == "":
		if *auto >= len(args) {
			return nil, Errorf("IndexError", "Replacement index %d out of range for positional args tuple", *auto)
		}
		v = args[*auto]
		*auto++
	default:
		if isDigitByte(head[0]) {
			if n, err := strconv.Atoi(head); err == nil {
				if n >= len(args) {
					return nil, Errorf("IndexError", "Replacement index %d out of range for positional args tuple", n)
				}
				v = args[n]
				break
			}
		}
		found := false
		for _, kw := range kwargs {
			if kw.Name == head {
				v, found = kw.Value, true
			}
		}
		if !found {
			return nil, Errorf("KeyError", "%s", Repr(head))
		}
	}
	for rest != "" {
		if rest[0] == '.' {
			end := strings.IndexAny(rest[1:], ".[")
			name := rest[1:]
			if end >= 0 {
				name = rest[1 : end+1]
			}
			rest = rest[1+len(name):]
			attr, ok := GetAttr(v, name)
			if !ok {
				return nil, Errorf("AttributeError", "'%s' object has no attribute '%s'", QualName(v), name)
			}
			v = attr
			continue
		}
		end := strings.IndexByte(rest, ']')
		if end < 0 {
			return nil, ValueError("Missing ']' in format string")
		}
		key := rest[1:end]
		rest = rest[end+1:]
		var k any = key
		if n, err := strconv.ParseInt(key, 10, 64); err == nil {
			k = n
		}
		item, err := GetItem(v, k)
		if err != nil {
			return nil, err
		}
		v = item
	}
	return v, nil
}

// formatNoType is format(x, ".<p>") with no presentation type: like 'g',
// except that it switches to scientific notation at exp >= p-1 (not p) and
// fixed-point output keeps at least one digit after the point.
func formatNoType(x float64, p int) string {
	e := strconv.FormatFloat(x, 'e', p-1, 64)
	exp, _ := strconv.Atoi(e[strings.IndexByte(e, 'e')+1:])
	if exp < -4 || exp >= p-1 {
		mant, ex, _ := strings.Cut(e, "e")
		if strings.Contains(mant, ".") {
			mant = strings.TrimRight(strings.TrimRight(mant, "0"), ".")
		}
		return fixExponent(mant + "e" + ex)
	}
	s := strconv.FormatFloat(x, 'f', p-1-exp, 64)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		if strings.HasSuffix(s, ".") {
			s += "0"
		}
	} else {
		s += ".0"
	}
	return s
}
