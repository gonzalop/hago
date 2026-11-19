package template

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// tokenKind identifies the lexical class of a token.
type tokenKind uint8

const (
	tokEOF tokenKind = iota
	tokData
	tokVarBegin   // {{
	tokVarEnd     // }}
	tokBlockBegin // {%
	tokBlockEnd   // %}
	tokName
	tokString
	tokInteger
	tokFloat
	tokOp
)

func (k tokenKind) String() string {
	switch k {
	case tokEOF:
		return "end of template"
	case tokData:
		return "template data"
	case tokVarBegin:
		return "begin of print statement"
	case tokVarEnd:
		return "end of print statement"
	case tokBlockBegin:
		return "begin of statement block"
	case tokBlockEnd:
		return "end of statement block"
	case tokName:
		return "name"
	case tokString:
		return "string"
	case tokInteger:
		return "integer"
	case tokFloat:
		return "float"
	default:
		return "operator"
	}
}

// token is one lexical element. For tokString val holds the unescaped
// contents; for numbers it holds the literal text with underscores removed.
type token struct {
	kind tokenKind
	val  string
	line int
}

// describe renders the token the way Jinja does in syntax errors.
func (t token) describe() string {
	switch t.kind {
	case tokName, tokOp:
		return t.val
	default:
		return t.kind.String()
	}
}

// SyntaxError is a template compilation error.
type SyntaxError struct {
	Msg  string
	Line int
}

func (e *SyntaxError) Error() string {
	return fmt.Sprintf("%s (line %d)", e.Msg, e.Line)
}

// operators in longest-match-first order.
var operators = []string{
	"//", "**", "==", "!=", ">=", "<=",
	"+", "-", "/", "*", "%", "~", "[", "]", "(", ")", "{", "}",
	">", "<", "=", ".", ":", "|", ",", ";",
}

type lexer struct {
	src    string
	pos    int
	line   int
	tokens []token
}

// lex tokenizes a template using Jinja's default delimiters with
// trim_blocks, lstrip_blocks and keep_trailing_newline all disabled.
func lex(src string) ([]token, error) {
	src = strings.ReplaceAll(strings.ReplaceAll(src, "\r\n", "\n"), "\r", "\n")
	src = strings.TrimSuffix(src, "\n")
	l := &lexer{src: src, line: 1}
	if err := l.run(); err != nil {
		return nil, err
	}
	return l.tokens, nil
}

func (l *lexer) emit(kind tokenKind, val string, line int) {
	l.tokens = append(l.tokens, token{kind: kind, val: val, line: line})
}

func (l *lexer) errorf(line int, format string, args ...any) error {
	return &SyntaxError{Msg: fmt.Sprintf(format, args...), Line: line}
}

func (l *lexer) advance(n int) {
	l.line += strings.Count(l.src[l.pos:l.pos+n], "\n")
	l.pos += n
}

func isSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' || c == '\v'
}

func (l *lexer) run() error {
	// stripNext is set when the previous tag ended with "-" and the data
	// that follows must lose its leading whitespace.
	stripNext := false
	for {
		start := l.pos
		startLine := l.line
		idx := l.findTagStart()
		end := len(l.src)
		if idx >= 0 {
			end = idx
		}
		data := l.src[start:end]
		if stripNext {
			data = strings.TrimLeftFunc(data, unicode.IsSpace)
		}
		stripNext = false
		l.advance(end - start)
		if idx < 0 {
			if data != "" {
				l.emit(tokData, data, startLine)
			}
			l.emit(tokEOF, "", l.line)
			return nil
		}
		open := l.src[l.pos : l.pos+2]
		tagLine := l.line
		l.advance(2)
		if l.pos < len(l.src) && l.src[l.pos] == '-' {
			data = strings.TrimRightFunc(data, unicode.IsSpace)
			l.advance(1)
		} else if l.pos < len(l.src) && l.src[l.pos] == '+' && open != "{{" {
			// "+" only disables lstrip_blocks, which is off.
			l.advance(1)
		}
		if data != "" {
			l.emit(tokData, data, startLine)
		}
		var err error
		switch open {
		case "{#":
			stripNext, err = l.skipComment(tagLine)
		case "{{":
			l.emit(tokVarBegin, "", tagLine)
			stripNext, err = l.lexTag("}}", tokVarEnd)
		default:
			if raw, ok := l.tryRaw(); ok {
				stripNext, err = l.lexRaw(raw, tagLine)
				break
			}
			l.emit(tokBlockBegin, "", tagLine)
			stripNext, err = l.lexTag("%}", tokBlockEnd)
		}
		if err != nil {
			return err
		}
	}
}

// findTagStart returns the index of the next "{{", "{%" or "{#" or -1.
func (l *lexer) findTagStart() int {
	for i := l.pos; i < len(l.src)-1; i++ {
		if l.src[i] != '{' {
			continue
		}
		switch l.src[i+1] {
		case '{', '%', '#':
			return i
		}
	}
	return -1
}

func (l *lexer) skipComment(line int) (strip bool, err error) {
	idx := strings.Index(l.src[l.pos:], "#}")
	if idx < 0 {
		return false, l.errorf(line, "Missing end of comment tag")
	}
	strip = idx > 0 && l.src[l.pos+idx-1] == '-'
	l.advance(idx + 2)
	return strip, nil
}

// tryRaw reports whether the block tag at the current position is
// "{% raw %}" and returns the length of the remainder of the tag.
func (l *lexer) tryRaw() (n int, ok bool) {
	i := l.pos
	for i < len(l.src) && isSpace(l.src[i]) {
		i++
	}
	if !strings.HasPrefix(l.src[i:], "raw") {
		return 0, false
	}
	i += 3
	for i < len(l.src) && isSpace(l.src[i]) {
		i++
	}
	if i < len(l.src) && (l.src[i] == '-' || l.src[i] == '+') {
		i++
	}
	if !strings.HasPrefix(l.src[i:], "%}") {
		return 0, false
	}
	return i + 2 - l.pos, true
}

func (l *lexer) lexRaw(tagLen, line int) (strip bool, err error) {
	stripBody := l.src[l.pos+tagLen-3] == '-'
	l.advance(tagLen)
	bodyStart := l.pos
	bodyLine := l.line
	for i := l.pos; ; {
		idx := strings.Index(l.src[i:], "{%")
		if idx < 0 {
			return false, l.errorf(line, "Missing end of raw directive")
		}
		open := i + idx
		j := open + 2
		stripEnd := false
		if j < len(l.src) && (l.src[j] == '-' || l.src[j] == '+') {
			stripEnd = l.src[j] == '-'
			j++
		}
		for j < len(l.src) && isSpace(l.src[j]) {
			j++
		}
		if !strings.HasPrefix(l.src[j:], "endraw") {
			i = open + 2
			continue
		}
		j += len("endraw")
		for j < len(l.src) && isSpace(l.src[j]) {
			j++
		}
		if j < len(l.src) && (l.src[j] == '-' || l.src[j] == '+') {
			strip = l.src[j] == '-'
			j++
		}
		if !strings.HasPrefix(l.src[j:], "%}") {
			i = open + 2
			continue
		}
		body := l.src[bodyStart:open]
		if stripBody {
			body = strings.TrimLeftFunc(body, unicode.IsSpace)
		}
		if stripEnd {
			body = strings.TrimRightFunc(body, unicode.IsSpace)
		}
		if body != "" {
			l.emit(tokData, body, bodyLine)
		}
		l.advance(j + 2 - l.pos)
		return strip, nil
	}
}

// lexTag tokenizes the inside of a {{ }} or {% %} tag up to and including
// its end delimiter. Brackets are balanced so that "}}" inside a dict
// literal does not terminate the tag.
func (l *lexer) lexTag(end string, endKind tokenKind) (strip bool, err error) {
	var balance []byte
	for {
		for l.pos < len(l.src) && isSpace(l.src[l.pos]) {
			l.advance(1)
		}
		if l.pos >= len(l.src) {
			// Like Jinja, the parser reports what it expected instead.
			return false, nil
		}
		rest := l.src[l.pos:]
		if len(balance) == 0 {
			if strings.HasPrefix(rest, end) {
				l.emit(endKind, "", l.line)
				l.advance(2)
				return false, nil
			}
			if (rest[0] == '-' || (rest[0] == '+' && endKind == tokBlockEnd)) && strings.HasPrefix(rest[1:], end) {
				l.emit(endKind, "", l.line)
				l.advance(3)
				return rest[0] == '-', nil
			}
		}
		c := rest[0]
		switch {
		case c >= '0' && c <= '9':
			l.lexNumber()
		case c == '"' || c == '\'':
			if err := l.lexString(); err != nil {
				return false, err
			}
		case isNameStart(rest):
			n := nameLen(rest)
			l.emit(tokName, rest[:n], l.line)
			l.advance(n)
		default:
			op := ""
			for _, o := range operators {
				if strings.HasPrefix(rest, o) {
					op = o
					break
				}
			}
			if op == "" {
				r, _ := utf8.DecodeRuneInString(rest)
				return false, l.errorf(l.line, "unexpected char %q at %d", r, l.pos)
			}
			switch op {
			case "(", "[", "{":
				balance = append(balance, closer(op[0]))
			case ")", "]", "}":
				if len(balance) == 0 {
					return false, l.errorf(l.line, "unexpected '%s'", op)
				}
				if want := balance[len(balance)-1]; want != op[0] {
					return false, l.errorf(l.line, "unexpected '%s', expected '%c'", op, want)
				}
				balance = balance[:len(balance)-1]
			}
			l.emit(tokOp, op, l.line)
			l.advance(len(op))
		}
	}
}

func closer(open byte) byte {
	switch open {
	case '(':
		return ')'
	case '[':
		return ']'
	default:
		return '}'
	}
}

func isNameStart(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return r == '_' || unicode.IsLetter(r)
}

func nameLen(s string) int {
	for i, r := range s {
		if r != '_' && !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return i
		}
	}
	return len(s)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// digitsLen returns the length of a run matching (\d+_)*\d+ at s[i:], or 0.
func digitsLen(s string, i int) int {
	j := i
	for j < len(s) && isDigit(s[j]) {
		j++
		for j < len(s) && isDigit(s[j]) {
			j++
		}
		if j+1 < len(s) && s[j] == '_' && isDigit(s[j+1]) {
			j++
			continue
		}
		break
	}
	return j - i
}

func (l *lexer) lexNumber() {
	s := l.src
	i := l.pos
	afterDot := i > 0 && s[i-1] == '.'
	// float: digits ( [.digits] e [+-] digits | . digits )
	if n := digitsLen(s, i); n > 0 && !afterDot {
		j := i + n
		k := j
		if k < len(s) && s[k] == '.' {
			if m := digitsLen(s, k+1); m > 0 {
				k += 1 + m
			}
		}
		if e := k; e < len(s) && (s[e] == 'e' || s[e] == 'E') {
			e++
			if e < len(s) && (s[e] == '+' || s[e] == '-') {
				e++
			}
			if m := digitsLen(s, e); m > 0 {
				l.emitNumber(tokFloat, e+m)
				return
			}
		}
		if k > j {
			l.emitNumber(tokFloat, k)
			return
		}
	}
	// integer: 0b.. | 0o.. | 0x.. | [1-9](_?\d)* | 0(_?0)*
	j := i
	if s[i] == '0' && i+1 < len(s) {
		var ok func(byte) bool
		switch s[i+1] {
		case 'b', 'B':
			ok = func(c byte) bool { return c == '0' || c == '1' }
		case 'o', 'O':
			ok = func(c byte) bool { return c >= '0' && c <= '7' }
		case 'x', 'X':
			ok = func(c byte) bool {
				return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
			}
		}
		if ok != nil {
			if k := prefixedLen(s, i+2, ok); k > 0 {
				l.emitNumber(tokInteger, i+2+k)
				return
			}
		}
	}
	accept := isDigit
	if s[i] == '0' {
		accept = func(c byte) bool { return c == '0' }
	}
	j = i + 1
	for j < len(s) {
		if accept(s[j]) {
			j++
		} else if s[j] == '_' && j+1 < len(s) && accept(s[j+1]) {
			j += 2
		} else {
			break
		}
	}
	l.emitNumber(tokInteger, j)
}

// prefixedLen returns the length of a run matching (_?digit)+ at s[i:].
func prefixedLen(s string, i int, ok func(byte) bool) int {
	j := i
	for j < len(s) {
		if ok(s[j]) {
			j++
		} else if s[j] == '_' && j+1 < len(s) && ok(s[j+1]) {
			j += 2
		} else {
			break
		}
	}
	return j - i
}

func (l *lexer) emitNumber(kind tokenKind, end int) {
	l.emit(kind, strings.ReplaceAll(l.src[l.pos:end], "_", ""), l.line)
	l.advance(end - l.pos)
}

func (l *lexer) lexString() error {
	quote := l.src[l.pos]
	line := l.line
	i := l.pos + 1
	for i < len(l.src) && l.src[i] != quote {
		if l.src[i] == '\\' {
			i++
		}
		i++
	}
	if i >= len(l.src) {
		return l.errorf(line, "unexpected char %q at %d", rune(quote), l.pos)
	}
	raw := l.src[l.pos+1 : i]
	val, err := unescapePython(raw)
	if err != nil {
		return l.errorf(line, "%v", err)
	}
	l.emit(tokString, val, line)
	l.advance(i + 1 - l.pos)
	return nil
}

// unescapePython decodes backslash escapes with the semantics of Python's
// "unicode-escape" codec: unknown escapes keep their backslash.
func unescapePython(s string) (string, error) {
	if !strings.Contains(s, "\\") {
		return s, nil
	}
	var b strings.Builder
	b.Grow(len(s))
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
			b.WriteRune(rune(v))
			i = j - 1
		case 'x', 'u', 'U':
			n := map[byte]int{'x': 2, 'u': 4, 'U': 8}[e]
			if i+n >= len(s) {
				return "", fmt.Errorf("truncated \\%c escape", e)
			}
			v := 0
			for _, h := range []byte(s[i+1 : i+1+n]) {
				d := hexVal(h)
				if d < 0 {
					return "", fmt.Errorf("truncated \\%c escape", e)
				}
				v = v*16 + d
			}
			if v > unicode.MaxRune {
				return "", fmt.Errorf("illegal Unicode character")
			}
			b.WriteRune(rune(v))
			i += n
		default:
			b.WriteByte('\\')
			b.WriteByte(e)
		}
	}
	return b.String(), nil
}

func hexVal(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return int(c - '0')
	case c >= 'a' && c <= 'f':
		return int(c-'a') + 10
	case c >= 'A' && c <= 'F':
		return int(c-'A') + 10
	}
	return -1
}
