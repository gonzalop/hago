package pyval

import (
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Complex is a Python complex number. It only exists so that LiteralEval
// can report it; Home Assistant discards complex results.
type Complex struct{ Re, Im float64 }

// PyType implements Typer.
func (Complex) PyType() string { return "complex" }

// Bytes is a Python bytes value.
type Bytes []byte

// PyType implements Typer.
func (Bytes) PyType() string { return "bytes" }

// LiteralEval implements ast.literal_eval for a source string: Python
// literals (numbers, strings, bytes, tuples, lists, dicts, sets, booleans,
// None), unary +/- on numbers and complex sums. Any other input is a
// ValueError or SyntaxError, as in Python.
func LiteralEval(src string) (any, error) {
	p := &litParser{src: strings.TrimLeft(src, " \t")}
	p.skip(false)
	if p.pos >= len(p.src) {
		return nil, Errorf("SyntaxError", "invalid syntax")
	}
	v, err := p.parseExpr(false)
	if err != nil {
		return nil, err
	}
	p.skip(false)
	if p.pos != len(p.src) {
		return nil, Errorf("SyntaxError", "invalid syntax")
	}
	return v, nil
}

type litParser struct {
	src string
	pos int
}

func syntaxErr() error { return Errorf("SyntaxError", "invalid syntax") }

func malformed() error { return ValueError("malformed node or string") }

// skip moves past whitespace and comments. Newlines are only skipped inside
// brackets (or at the very end, where Python accepts them too).
func (p *litParser) skip(inBrackets bool) {
	for p.pos < len(p.src) {
		c := p.src[p.pos]
		switch {
		case c == ' ' || c == '\t' || c == '\f':
			p.pos++
		case c == '\\' && p.pos+1 < len(p.src) && p.src[p.pos+1] == '\n':
			p.pos += 2
		case c == '#':
			for p.pos < len(p.src) && p.src[p.pos] != '\n' {
				p.pos++
			}
		case c == '\n' || c == '\r':
			if !inBrackets && strings.TrimSpace(p.src[p.pos:]) != "" && !p.onlyCommentsLeft() {
				return
			}
			p.pos++
		default:
			return
		}
	}
}

func (p *litParser) onlyCommentsLeft() bool {
	for line := range strings.SplitSeq(p.src[p.pos:], "\n") {
		t := strings.TrimSpace(line)
		if t != "" && !strings.HasPrefix(t, "#") {
			return false
		}
	}
	return true
}

func (p *litParser) peek() byte {
	if p.pos < len(p.src) {
		return p.src[p.pos]
	}
	return 0
}

// parseExpr parses a top-level expression; a bare comma list is a tuple.
func (p *litParser) parseExpr(inBrackets bool) (any, error) {
	first, err := p.parseSum(inBrackets)
	if err != nil {
		return nil, err
	}
	p.skip(inBrackets)
	if p.peek() != ',' {
		return first, nil
	}
	items := Tuple{first}
	for p.peek() == ',' {
		p.pos++
		p.skip(inBrackets)
		if p.pos >= len(p.src) || strings.IndexByte(")]}", p.peek()) >= 0 {
			break
		}
		v, err := p.parseSum(inBrackets)
		if err != nil {
			return nil, err
		}
		items = append(items, v)
		p.skip(inBrackets)
	}
	return items, nil
}

// parseSum handles "a + bj" / "a - bj" complex literals.
func (p *litParser) parseSum(inBrackets bool) (any, error) {
	left, err := p.parseUnary(inBrackets)
	if err != nil {
		return nil, err
	}
	for {
		p.skip(inBrackets)
		c := p.peek()
		if c != '+' && c != '-' {
			return left, nil
		}
		p.pos++
		p.skip(inBrackets)
		right, err := p.parseUnary(inBrackets)
		if err != nil {
			return nil, err
		}
		im, ok := right.(Complex)
		if !ok || !IsNumber(left) || isBoolValue(left) {
			return nil, malformed()
		}
		re, _ := AsFloat(left)
		if c == '-' {
			im.Im = -im.Im
		}
		left = Complex{Re: re, Im: im.Im}
	}
}

func isBoolValue(v any) bool { _, ok := v.(bool); return ok }

func (p *litParser) parseUnary(inBrackets bool) (any, error) {
	c := p.peek()
	if c != '+' && c != '-' {
		return p.parseAtom()
	}
	p.pos++
	p.skip(inBrackets)
	if c2 := p.peek(); c2 == '+' || c2 == '-' {
		return nil, malformed() // literal_eval allows one sign on a number only
	}
	v, err := p.parseAtom()
	if err != nil {
		return nil, err
	}
	switch x := v.(type) {
	case int64, *big.Int, float64:
		if c == '-' {
			return Neg(x)
		}
		return x, nil
	case Complex:
		if c == '-' {
			return Complex{-x.Re, -x.Im}, nil
		}
		return x, nil
	}
	return nil, malformed()
}

func (p *litParser) parseAtom() (any, error) {
	c := p.peek()
	switch {
	case c == 0:
		return nil, syntaxErr()
	case c == '(':
		p.pos++
		p.skip(true)
		if p.peek() == ')' {
			p.pos++
			return Tuple{}, nil
		}
		v, err := p.parseExpr(true)
		if err != nil {
			return nil, err
		}
		p.skip(true)
		if p.peek() != ')' {
			return nil, syntaxErr()
		}
		p.pos++
		return v, nil
	case c == '[':
		p.pos++
		items, err := p.parseItems(']')
		if err != nil {
			return nil, err
		}
		return &List{Items: items}, nil
	case c == '{':
		return p.parseBrace()
	case c == '"' || c == '\'':
		return p.parseStrings()
	case c == '.' || (c >= '0' && c <= '9'):
		return p.parseNumber()
	case isIdentStart(c):
		start := p.pos
		for p.pos < len(p.src) && (isIdentStart(p.src[p.pos]) || isDigitByte(p.src[p.pos])) {
			p.pos++
		}
		word := p.src[start:p.pos]
		if (p.peek() == '"' || p.peek() == '\'') && isStringPrefix(word) {
			p.pos = start
			return p.parseStrings()
		}
		switch word {
		case "None":
			return nil, nil
		case "True":
			return true, nil
		case "False":
			return false, nil
		case "set": // the empty set: set()
			p.skip(false)
			if p.peek() == '(' {
				p.pos++
				p.skip(true)
				if p.peek() == ')' {
					p.pos++
					return NewSet()
				}
			}
			return nil, malformed()
		}
		if p.peek() == '(' || p.peek() == '.' || p.peek() == '[' {
			return nil, malformed()
		}
		return nil, malformed()
	}
	r, _ := utf8.DecodeRuneInString(p.src[p.pos:])
	if r >= 0x80 {
		return nil, malformed()
	}
	return nil, syntaxErr()
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c >= 0x80
}

func isStringPrefix(w string) bool {
	switch strings.ToLower(w) {
	case "r", "u", "b", "br", "rb", "f", "fr", "rf", "t", "tr", "rt":
		return true
	}
	return false
}

func (p *litParser) parseItems(end byte) ([]any, error) {
	var items []any
	for {
		p.skip(true)
		if p.peek() == end {
			p.pos++
			return items, nil
		}
		v, err := p.parseSum(true)
		if err != nil {
			return nil, err
		}
		items = append(items, v)
		p.skip(true)
		switch p.peek() {
		case ',':
			p.pos++
		case end:
		default:
			return nil, syntaxErr()
		}
	}
}

func (p *litParser) parseBrace() (any, error) {
	p.pos++
	p.skip(true)
	if p.peek() == '}' {
		p.pos++
		return NewDict(), nil
	}
	first, err := p.parseSum(true)
	if err != nil {
		return nil, err
	}
	p.skip(true)
	if p.peek() != ':' {
		items := []any{first}
		if p.peek() == ',' {
			p.pos++
			rest, err := p.parseItems('}')
			if err != nil {
				return nil, err
			}
			items = append(items, rest...)
		} else if p.peek() == '}' {
			p.pos++
		} else {
			return nil, syntaxErr()
		}
		s, err := NewSet(items...)
		if err != nil {
			return nil, err
		}
		return s, nil
	}
	d := NewDict()
	key := first
	for {
		p.pos++ // ':'
		p.skip(true)
		v, err := p.parseSum(true)
		if err != nil {
			return nil, err
		}
		if err := d.Set(key, v); err != nil {
			return nil, err
		}
		p.skip(true)
		if p.peek() == ',' {
			p.pos++
			p.skip(true)
		}
		if p.peek() == '}' {
			p.pos++
			return d, nil
		}
		if key, err = p.parseSum(true); err != nil {
			return nil, err
		}
		p.skip(true)
		if p.peek() != ':' {
			return nil, syntaxErr()
		}
	}
}

func (p *litParser) parseNumber() (any, error) {
	start := p.pos
	s := p.src
	i := p.pos
	if i+1 < len(s) && s[i] == '0' && strings.IndexByte("xXoObB", s[i+1]) >= 0 {
		i += 2
		for i < len(s) && (isHexDigit(s[i]) || s[i] == '_') {
			i++
		}
		p.pos = i
		lit := strings.ReplaceAll(s[start:i], "_", "")
		b, ok := new(big.Int).SetString(lit, 0)
		if !ok || !validUnderscores(s[start+2:i]) {
			return nil, syntaxErr()
		}
		return normInt(b), nil
	}
	isFloat := false
	for i < len(s) && (isDigitByte(s[i]) || s[i] == '_') {
		i++
	}
	if i < len(s) && s[i] == '.' {
		isFloat = true
		i++
		for i < len(s) && (isDigitByte(s[i]) || s[i] == '_') {
			i++
		}
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '+' || s[j] == '-') {
			j++
		}
		if j < len(s) && isDigitByte(s[j]) {
			isFloat = true
			i = j
			for i < len(s) && (isDigitByte(s[i]) || s[i] == '_') {
				i++
			}
		}
	}
	lit := s[start:i]
	if lit == "." || !validUnderscores(lit) {
		return nil, syntaxErr()
	}
	clean := strings.ReplaceAll(lit, "_", "")
	isImag := false
	if i < len(s) && (s[i] == 'j' || s[i] == 'J') {
		isImag = true
		i++
	}
	p.pos = i
	if i < len(s) && (isIdentStart(s[i]) || isDigitByte(s[i])) {
		return nil, syntaxErr()
	}
	if isImag {
		f, err := strconv.ParseFloat(clean, 64)
		if err != nil && f == 0 {
			return nil, syntaxErr()
		}
		return Complex{Im: f}, nil
	}
	if isFloat {
		f, err := strconv.ParseFloat(clean, 64)
		if err != nil && f == 0 {
			return nil, syntaxErr()
		}
		return f, nil
	}
	if len(clean) > 1 && clean[0] == '0' && strings.Trim(clean, "0") != "" {
		return nil, Errorf("SyntaxError", "leading zeros in decimal integer literals are not permitted")
	}
	if len(clean) > MaxStrDigits {
		// CPython's int_max_str_digits limit.
		return nil, Errorf("ValueError", "Exceeds the limit (%d digits) for integer string conversion: value has %d digits; use sys.set_int_max_str_digits() to increase the limit", MaxStrDigits, len(clean))
	}
	b, ok := new(big.Int).SetString(clean, 10)
	if !ok {
		return nil, syntaxErr()
	}
	return normInt(b), nil
}

// MaxStrDigits is CPython's default sys.get_int_max_str_digits().
const MaxStrDigits = 4300

func validUnderscores(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '_' && (i == 0 || i == len(s)-1 || s[i-1] == '_' || !isHexDigit(s[i-1]) || !isHexDigit(s[i+1])) {
			return false
		}
	}
	return true
}

func isHexDigit(c byte) bool {
	return isDigitByte(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

// parseStrings parses one or more adjacent string literals.
func (p *litParser) parseStrings() (any, error) {
	var sb strings.Builder
	isBytes, first := false, true
	for {
		p.skip(false)
		start := p.pos
		for p.pos < len(p.src) && isIdentStart(p.src[p.pos]) {
			p.pos++
		}
		prefix := strings.ToLower(p.src[start:p.pos])
		if p.peek() != '"' && p.peek() != '\'' {
			p.pos = start
			break
		}
		if !isStringPrefix(prefix) && prefix != "" {
			return nil, syntaxErr()
		}
		if strings.ContainsAny(prefix, "ft") {
			return nil, malformed()
		}
		b := strings.Contains(prefix, "b")
		if !first && b != isBytes {
			return nil, Errorf("SyntaxError", "cannot mix bytes and nonbytes literals")
		}
		isBytes, first = b, false
		s, err := p.parseStringBody(strings.Contains(prefix, "r"), b)
		if err != nil {
			return nil, err
		}
		sb.WriteString(s)
	}
	if isBytes {
		return Bytes(sb.String()), nil
	}
	return sb.String(), nil
}

func (p *litParser) parseStringBody(raw, isBytes bool) (string, error) {
	q := p.src[p.pos]
	delim := string(q)
	if strings.HasPrefix(p.src[p.pos:], strings.Repeat(delim, 3)) {
		delim = strings.Repeat(delim, 3)
	}
	p.pos += len(delim)
	start := p.pos
	for {
		if p.pos >= len(p.src) {
			return "", Errorf("SyntaxError", "unterminated string literal")
		}
		c := p.src[p.pos]
		if c == '\\' {
			p.pos += 2
			continue
		}
		if c == '\n' && len(delim) == 1 {
			return "", Errorf("SyntaxError", "unterminated string literal")
		}
		if strings.HasPrefix(p.src[p.pos:], delim) {
			body := p.src[start:p.pos]
			p.pos += len(delim)
			if raw {
				return body, nil
			}
			return unescape(body, isBytes)
		}
		p.pos++
	}
}

// unescape decodes Python string escapes; in bytes literals octal and \x
// escapes are raw bytes and \u and \U are not escapes.
func unescape(s string, isBytes bool) (string, error) {
	if !strings.Contains(s, "\\") {
		return s, nil
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c != '\\' || i+1 >= len(s) {
			b.WriteByte(c)
			continue
		}
		i++
		switch e := s[i]; e {
		case '\n':
		case '\\', '\'', '"':
			b.WriteByte(e)
		case 'a':
			b.WriteByte('\a')
		case 'b':
			b.WriteByte('\b')
		case 'f':
			b.WriteByte('\f')
		case 'n':
			b.WriteByte('\n')
		case 'r':
			b.WriteByte('\r')
		case 't':
			b.WriteByte('\t')
		case 'v':
			b.WriteByte('\v')
		case '0', '1', '2', '3', '4', '5', '6', '7':
			v, j := 0, i
			for j < len(s) && j < i+3 && s[j] >= '0' && s[j] <= '7' {
				v = v*8 + int(s[j]-'0')
				j++
			}
			if isBytes {
				b.WriteByte(byte(v))
			} else {
				b.WriteRune(rune(v))
			}
			i = j - 1
		case 'x', 'u', 'U':
			if isBytes && e != 'x' {
				b.WriteByte('\\')
				b.WriteByte(e)
				continue
			}
			n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[e]
			if i+n >= len(s) {
				return "", Errorf("SyntaxError", "truncated \\%c escape", e)
			}
			v, err := strconv.ParseUint(s[i+1:i+1+n], 16, 32)
			if err != nil {
				return "", Errorf("SyntaxError", "truncated \\%c escape", e)
			}
			if isBytes {
				b.WriteByte(byte(v))
			} else {
				b.WriteRune(rune(v))
			}
			i += n
		default:
			b.WriteByte('\\')
			b.WriteByte(e)
		}
	}
	return b.String(), nil
}
