// Package pyre is Python's re module on top of regexp2: patterns are
// parsed with CPython's rules (same accepted syntax, same errors) and
// translated to regexp2 syntax with Python's meaning; matching follows
// re.match, re.search, re.finditer and re.sub.
//
// Unlike Python, a match that runs longer than a second fails with an
// error instead of blocking.
package pyre

import (
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/dlclark/regexp2/v2"

	"github.com/gonzalop/hago/internal/pyval"
)

// Flag is a re flag accepted by Compile.
type Flag int

// IgnoreCase is re.IGNORECASE.
const IgnoreCase Flag = flagI

// matchTimeout bounds a single match.
var matchTimeout = time.Second

// Regexp is a compiled pattern (re.Pattern). It is safe for concurrent
// use.
type Regexp struct {
	Pattern string
	// Groups is the number of capturing groups.
	Groups int
	// GroupIndex maps group names to numbers.
	GroupIndex map[string]int

	expr     string
	opts     regexp2.RegexOptions
	search   *regexp2.Regexp
	anchored lazyRegexp // \G(?:p): a match at the start position
	advance  lazyRegexp // \G(?:p)(?!\G): a non-empty match there
}

type lazyRegexp struct {
	once sync.Once
	re   *regexp2.Regexp
	err  error
}

func (l *lazyRegexp) get(prefix, expr, suffix string, opts regexp2.RegexOptions) (*regexp2.Regexp, error) {
	l.once.Do(func() { l.re, l.err = compile(prefix+expr+suffix, opts) })
	return l.re, l.err
}

func compile(expr string, opts regexp2.RegexOptions) (*regexp2.Regexp, error) {
	re, err := regexp2.Compile(expr, opts)
	if err != nil {
		// The translation is valid regexp2 syntax for every pattern
		// Python accepts; reaching this is a hago bug.
		return nil, &UnsupportedError{err.Error()}
	}
	re.MatchTimeout = matchTimeout
	return re, nil
}

type cacheKey struct {
	pattern string
	flags   Flag
}

type cached struct {
	re  *Regexp
	err error
}

// The compile cache, like re's: cleared when it fills up.
var (
	cacheMu sync.Mutex
	cache   = map[cacheKey]cached{}
)

const cacheSize = 512

// Compile is re.compile. Errors are *Error (re.PatternError),
// *UnsupportedError, or a pyval OverflowError.
func Compile(pattern string, flags Flag) (*Regexp, error) {
	k := cacheKey{pattern, flags}
	cacheMu.Lock()
	c, ok := cache[k]
	cacheMu.Unlock()
	if ok {
		return c.re, c.err
	}
	c.re, c.err = compilePattern(pattern, flags)
	cacheMu.Lock()
	if len(cache) >= cacheSize {
		clear(cache)
	}
	cache[k] = c
	cacheMu.Unlock()
	return c.re, c.err
}

func compilePattern(pattern string, flags Flag) (*Regexp, error) {
	p, err := parse(pattern, int(flags))
	if err != nil {
		return nil, err
	}
	var opts regexp2.RegexOptions
	if p.flags&flagI != 0 {
		opts |= regexp2.IgnoreCase
	}
	if p.flags&flagM != 0 {
		opts |= regexp2.Multiline
	}
	if p.flags&flagS != 0 {
		opts |= regexp2.Singleline
	}
	re := &Regexp{Pattern: pattern, Groups: p.groups, GroupIndex: p.groupindex, expr: p.expr, opts: opts}
	if re.search, err = compile(p.expr, opts); err != nil {
		return nil, err
	}
	return re, nil
}

// Match is a match (re.Match). Positions are code point offsets.
type Match struct {
	text  []rune
	spans []int // start, end per group; -1 when it did not participate
}

// Span is the start and end of group g, or -1, -1.
func (m *Match) Span(g int) (int, int) {
	return m.spans[2*g], m.spans[2*g+1]
}

// Group is the text of group g and whether it participated.
func (m *Match) Group(g int) (string, bool) {
	s, e := m.Span(g)
	if s < 0 {
		return "", false
	}
	return string(m.text[s:e]), true
}

func (re *Regexp) newMatch(text []rune, rm *regexp2.Match) *Match {
	if rm == nil {
		return nil
	}
	m := &Match{text: text, spans: make([]int, 2*(re.Groups+1))}
	for g := 0; g <= re.Groups; g++ {
		m.spans[2*g], m.spans[2*g+1] = -1, -1
		if gr := rm.GroupByNumber(g); gr != nil && len(gr.Captures) > 0 {
			m.spans[2*g] = gr.RuneIndex
			m.spans[2*g+1] = gr.RuneIndex + gr.RuneLength
		}
	}
	return m
}

// at returns the match starting exactly at pos; nonEmpty rejects an
// empty one (sre's must_advance).
func (re *Regexp) at(text []rune, pos int, nonEmpty bool) (*Match, error) {
	l, suffix := &re.anchored, `)`
	if nonEmpty {
		l, suffix = &re.advance, `)(?!\G)`
	}
	r, err := l.get(`\G(?:`, re.expr, suffix, re.opts)
	if err != nil {
		return nil, err
	}
	rm, err := r.FindRunesMatchStartingAt(text, pos)
	if err != nil {
		return nil, err
	}
	return re.newMatch(text, rm), nil
}

func (re *Regexp) searchAt(text []rune, pos int) (*Match, error) {
	rm, err := re.search.FindRunesMatchStartingAt(text, pos)
	if err != nil {
		return nil, err
	}
	return re.newMatch(text, rm), nil
}

// Match is re.match: a match at the start of s, or nil.
func (re *Regexp) Match(s string) (*Match, error) {
	return re.at([]rune(s), 0, false)
}

// MatchString reports whether re.match finds a match; a match error
// (timeout) counts as no match.
func (re *Regexp) MatchString(s string) bool {
	m, err := re.Match(s)
	return err == nil && m != nil
}

// Search is re.search: the first match in s, or nil.
func (re *Regexp) Search(s string) (*Match, error) {
	return re.searchAt([]rune(s), 0)
}

// FindAll is re.finditer: the successive non-overlapping matches, up to
// n of them when n > 0. As in Python 3.7+, an empty match may directly
// follow a non-empty one, and a match after an empty one is non-empty
// when it starts at the same position.
func (re *Regexp) FindAll(s string, n int) ([]*Match, error) {
	return re.findAllRunes([]rune(s), n)
}

func (re *Regexp) findAllRunes(text []rune, n int) ([]*Match, error) {
	var out []*Match
	pos, mustAdvance := 0, false
	for pos <= len(text) && (n <= 0 || len(out) < n) {
		var m *Match
		var err error
		if mustAdvance {
			if m, err = re.at(text, pos, true); err == nil && m == nil && pos < len(text) {
				m, err = re.searchAt(text, pos+1)
			}
		} else {
			m, err = re.searchAt(text, pos)
		}
		if err != nil {
			return nil, err
		}
		if m == nil {
			break
		}
		out = append(out, m)
		start, end := m.Span(0)
		pos, mustAdvance = end, start == end
	}
	return out, nil
}

// Sub is re.sub(repl, s, count) with a template replacement.
func (re *Regexp) Sub(repl, s string, count int) (string, error) {
	tmpl, err := re.parseTemplate(repl)
	if err != nil {
		return "", err
	}
	text := []rune(s)
	ms, err := re.findAllRunes(text, count)
	if err != nil {
		return "", err
	}
	if len(ms) == 0 {
		return s, nil
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, m := range ms {
		start, end := m.Span(0)
		for _, r := range text[last:start] {
			b.WriteRune(r)
		}
		for _, part := range tmpl {
			if part.group < 0 {
				b.WriteString(part.lit)
			} else if gs, ge := m.Span(part.group); gs >= 0 {
				for _, r := range text[gs:ge] {
					b.WriteRune(r)
				}
			}
		}
		last = end
	}
	for _, r := range text[last:] {
		b.WriteRune(r)
	}
	return b.String(), nil
}

type templatePart struct {
	lit   string
	group int // -1 for a literal
}

// parseTemplate is _parser.parse_template.
func (re *Regexp) parseTemplate(repl string) (parts []templatePart, err error) {
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(error)
			if !ok {
				panic(r)
			}
			parts, err = nil, e
		}
	}()
	t := newTokenizer(repl)
	var lit strings.Builder
	flush := func() {
		if lit.Len() > 0 {
			parts = append(parts, templatePart{lit: lit.String(), group: -1})
			lit.Reset()
		}
	}
	addGroup := func(index, offset int) {
		if index > re.Groups {
			panic(t.error("invalid group reference "+strconv.Itoa(index), offset))
		}
		flush()
		parts = append(parts, templatePart{group: index})
	}
	for {
		this, ok := t.get()
		if !ok {
			break
		}
		if this[0] != '\\' {
			lit.WriteString(this)
			continue
		}
		c := this[1]
		switch {
		case c == 'g':
			if !t.match("<") {
				panic(t.error("missing <", 0))
			}
			name := t.getuntil(">", "group name")
			nlen := len([]rune(name))
			if !isASCIIDecimal(name) {
				t.checkgroupname(name, 1)
				index, ok := re.GroupIndex[name]
				if !ok {
					panic(pyval.Errorf("IndexError", "unknown group name %s", pyval.Repr(name)))
				}
				addGroup(index, nlen+1)
				continue
			}
			index := 0
			for _, d := range name {
				index = min(index*10+int(d-'0'), 1<<30)
			}
			if index >= 1<<30 {
				panic(t.error("invalid group reference "+name, nlen+1))
			}
			addGroup(index, nlen+1)
		case c == '0':
			v := 0
			for i := 0; i < 2 && t.nextIn("01234567"); i++ {
				d, _ := t.get()
				v = v*8 + int(d[0]-'0')
			}
			lit.WriteRune(rune(v & 0xff))
		case c >= '1' && c <= '9':
			if t.nextIn("0123456789") {
				d, _ := t.get()
				this += d
				if c <= '7' && this[2] <= '7' && t.nextIn("01234567") {
					d, _ := t.get()
					this += d
					v := int(this[1]-'0')*64 + int(this[2]-'0')*8 + int(this[3]-'0')
					if v > 0o377 {
						panic(t.error("octal escape value "+this+" outside of range 0-0o377", len(this)))
					}
					lit.WriteRune(rune(v))
					continue
				}
			}
			index := int(this[1] - '0')
			if len(this) == 3 {
				index = index*10 + int(this[2]-'0')
			}
			addGroup(index, len(this)-1)
		default:
			if r, ok := simpleEscape(this); ok {
				lit.WriteRune(r)
			} else if c < 0x80 && (c|0x20 >= 'a' && c|0x20 <= 'z') {
				panic(t.error("bad escape "+this, len([]rune(this))))
			} else {
				lit.WriteString(this)
			}
		}
	}
	flush()
	return parts, nil
}
