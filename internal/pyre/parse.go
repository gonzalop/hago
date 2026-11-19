package pyre

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/text/unicode/runenames"

	"github.com/gonzalop/hago/internal/pyval"
)

// The parser is a port of CPython's re/_parser.py: it accepts and rejects
// the same patterns with the same messages, and translates the accepted
// ones to regexp2 (.NET) syntax with Python's meaning.
//
// shortcut: backreferences under the ASCII flag with IGNORECASE, repeat
// counts above 2**31-1 and \N{...} aliases (runenames has only the
// formal names) are rejected with an UnsupportedError.

const (
	maxWidth  = int64(1) << 62
	maxRepeat = int64(1)<<32 - 1
)

// Python sre flags, with re's values.
const (
	flagI = 2
	flagL = 4
	flagM = 8
	flagS = 16
	flagU = 32
	flagX = 64
	flagA = 256
)

var flagLetters = map[rune]int{'i': flagI, 'L': flagL, 'm': flagM, 's': flagS, 'x': flagX, 'a': flagA, 'u': flagU}

const typeFlags = flagA | flagL | flagU

type kind int

const (
	kUnit   kind = iota // one character: literal, set, any
	kAt                 // zero-width position: ^ $ \A \Z \b \B
	kRepeat             // quantified item
	kGroup              // capturing or flagged group
	kPlain              // non-capturing group without flags, unpacked by Python
	kOther              // lookaround, atomic group, backreference, conditional
)

// node is a parsed item: its regexp2 text and Python's width (min, max).
type node struct {
	kind   kind
	out    string
	lo, hi int64
}

// seq is a parsed sequence (a Python SubPattern).
type seq []node

func (s seq) out() string {
	var b strings.Builder
	for _, n := range s {
		b.WriteString(n.out)
	}
	return b.String()
}

func (s seq) width() (int64, int64) {
	var lo, hi int64
	for _, n := range s {
		lo, hi = min(lo+n.lo, maxWidth), min(hi+n.hi, maxWidth)
	}
	return lo, hi
}

// Error is re.PatternError.
type Error struct {
	Msg     string
	Pattern string
	Pos     int // -1 when the error has no position
}

func (e *Error) Error() string {
	if e.Pos < 0 {
		return e.Msg
	}
	msg := fmt.Sprintf("%s at position %d", e.Msg, e.Pos)
	if strings.Contains(e.Pattern, "\n") {
		r := []rune(e.Pattern)
		line, last := 1, -1
		for i, c := range r[:min(e.Pos, len(r))] {
			if c == '\n' {
				line, last = line+1, i
			}
		}
		msg += fmt.Sprintf(" (line %d, column %d)", line, e.Pos-last)
	}
	return msg
}

// UnsupportedError is a valid Python pattern that hago cannot translate.
type UnsupportedError struct{ What string }

func (e *UnsupportedError) Error() string {
	return "unsupported regular expression: " + e.What
}

// tokenizer is _parser.Tokenizer over code points: a token is one
// character or a backslash and the character after it.
type tokenizer struct {
	src   []rune
	str   string
	index int
	next  string
	eof   bool
}

func newTokenizer(s string) *tokenizer {
	t := &tokenizer{src: []rune(s), str: s}
	t.advance()
	return t
}

func (t *tokenizer) advance() {
	i := t.index
	if i >= len(t.src) {
		t.next, t.eof = "", true
		return
	}
	c := string(t.src[i])
	if c == `\` {
		i++
		if i >= len(t.src) {
			panic(&Error{"bad escape (end of pattern)", t.str, len(t.src) - 1})
		}
		c += string(t.src[i])
	}
	t.index = i + 1
	t.next, t.eof = c, false
}

func (t *tokenizer) match(c string) bool {
	if !t.eof && t.next == c {
		t.advance()
		return true
	}
	return false
}

// get returns the next token and whether there was one.
func (t *tokenizer) get() (string, bool) {
	if t.eof {
		return "", false
	}
	c := t.next
	t.advance()
	return c, true
}

func (t *tokenizer) nextIn(set string) bool {
	return !t.eof && len([]rune(t.next)) == 1 && strings.Contains(set, t.next)
}

func (t *tokenizer) getwhile(n int, set string) string {
	var b strings.Builder
	for range n {
		if !t.nextIn(set) {
			break
		}
		c, _ := t.get()
		b.WriteString(c)
	}
	return b.String()
}

func (t *tokenizer) getuntil(term, name string) string {
	var b strings.Builder
	for {
		c, ok := t.get()
		if !ok {
			if b.Len() == 0 {
				panic(t.error("missing "+name, 0))
			}
			panic(t.error(fmt.Sprintf("missing %s, unterminated name", term), len([]rune(b.String()))))
		}
		if c == term {
			if b.Len() == 0 {
				panic(t.error("missing "+name, 1))
			}
			return b.String()
		}
		b.WriteString(c)
	}
}

func (t *tokenizer) tell() int {
	return t.index - len([]rune(t.next))
}

func (t *tokenizer) seek(i int) {
	t.index = i
	t.advance()
}

func (t *tokenizer) error(msg string, offset int) *Error {
	return &Error{msg, t.str, t.tell() - offset}
}

func (t *tokenizer) checkgroupname(name string, offset int) {
	if !isIdentifier(name) {
		panic(t.error("bad character in group name "+pyval.Repr(name), len([]rune(name))+offset))
	}
}

func isIdentifier(s string) bool {
	for i, r := range s {
		start := r == '_' || unicode.IsLetter(r) || unicode.Is(unicode.Nl, r)
		if !start && (i == 0 || !unicode.In(r, unicode.Mn, unicode.Mc, unicode.Nd, unicode.Pc)) {
			return false
		}
	}
	return s != ""
}

// state is _parser.State.
type state struct {
	flags            int
	groupdict        map[string]int
	groupwidths      [][]int64 // nil while the group is open
	lookbehindgroups int       // -1 is None
	grouprefpos      map[int]int
	grouprefs        []int
	lookbehindErr    *Error
}

func (s *state) groups() int { return len(s.groupwidths) }

func (s *state) opengroup(name string, named bool) (int, error) {
	gid := s.groups()
	s.groupwidths = append(s.groupwidths, nil)
	if named {
		if ogid, ok := s.groupdict[name]; ok {
			return 0, fmt.Errorf("redefinition of group name %s as group %d; was group %d", pyval.Repr(name), gid, ogid)
		}
		s.groupdict[name] = gid
	}
	return gid, nil
}

func (s *state) checkgroup(gid int) bool {
	return gid < s.groups() && s.groupwidths[gid] != nil
}

func (s *state) checklookbehindgroup(gid int, t *tokenizer) {
	if s.lookbehindgroups >= 0 {
		if !s.checkgroup(gid) {
			panic(t.error("cannot refer to an open group", 0))
		}
		if gid >= s.lookbehindgroups {
			panic(t.error("cannot refer to group defined in the same lookbehind subpattern", 0))
		}
	}
}

// parsed is a translated pattern.
type parsed struct {
	expr       string // regexp2 syntax, without the global flags
	flags      int    // global Python flags
	groups     int    // capturing groups, without group 0
	groupindex map[string]int
}

// parse is _parser.parse plus the lookbehind checks of _compiler.
func parse(pattern string, flags int) (p *parsed, err error) {
	defer func() {
		if r := recover(); r != nil {
			e, ok := r.(error)
			if !ok {
				panic(r)
			}
			p, err = nil, e
		}
	}()
	t := newTokenizer(pattern)
	st := &state{flags: flags, groupdict: map[string]int{}, groupwidths: [][]int64{nil}, lookbehindgroups: -1, grouprefpos: map[int]int{}}
	s := parseSub(t, st, st.flags&flagX != 0, 0)
	if !t.eof {
		panic(t.error("unbalanced parenthesis", 0))
	}
	for _, g := range st.grouprefs {
		if g >= st.groups() {
			return nil, &Error{fmt.Sprintf("invalid group reference %d", g), pattern, st.grouprefpos[g]}
		}
	}
	if st.lookbehindErr != nil {
		return nil, st.lookbehindErr
	}
	return &parsed{expr: s.out(), flags: st.flags, groups: st.groups() - 1, groupindex: st.groupdict}, nil
}

// parseSub is _parse_sub: an alternation.
func parseSub(t *tokenizer, st *state, verbose bool, nested int) seq {
	var items []seq
	for {
		items = append(items, parseSeq(t, st, verbose, nested+1, nested == 0 && len(items) == 0))
		if !t.match("|") {
			break
		}
		if nested == 0 {
			verbose = st.flags&flagX != 0
		}
	}
	if len(items) == 1 {
		return items[0]
	}
	lo, hi := maxWidth, int64(0)
	outs := make([]string, len(items))
	for i, it := range items {
		l, h := it.width()
		lo, hi = min(lo, l), max(hi, h)
		outs[i] = it.out()
	}
	return seq{{kind: kOther, out: strings.Join(outs, "|"), lo: lo, hi: hi}}
}

// parseSeq is _parse: a sequence of items.
func parseSeq(t *tokenizer, st *state, verbose bool, nested int, first bool) seq {
	var s seq
	for !t.eof && t.next != "|" && t.next != ")" {
		this, _ := t.get()
		if verbose {
			if strings.Contains(" \t\n\r\v\f", this) && len(this) == 1 {
				continue
			}
			if this == "#" {
				for {
					c, ok := t.get()
					if !ok || c == "\n" {
						break
					}
				}
				continue
			}
		}
		switch {
		case this[0] == '\\':
			s = append(s, escape(t, this, st))
		case !strings.Contains(`.\[{()*+?^$|`, this):
			s = append(s, literal(st, []rune(this)[0]))
		case this == "[":
			s = append(s, parseSet(t, st))
		case strings.Contains("*+?{", this):
			here := t.tell()
			var lo, hi int64
			switch this {
			case "?":
				lo, hi = 0, 1
			case "*":
				lo, hi = 0, maxRepeat
			case "+":
				lo, hi = 1, maxRepeat
			case "{":
				if t.next == "}" && !t.eof {
					s = append(s, literal(st, '{'))
					continue
				}
				lo, hi = 0, maxRepeat
				los := t.getwhile(1<<30, "0123456789")
				his := ""
				if t.match(",") {
					his = t.getwhile(1<<30, "0123456789")
				} else {
					his = los
				}
				if !t.match("}") {
					s = append(s, literal(st, '{'))
					t.seek(here)
					continue
				}
				if los != "" {
					lo = repeatCount(los)
				}
				if his != "" {
					hi = repeatCount(his)
					if hi < lo {
						panic(t.error("min repeat greater than max repeat", t.tell()-here))
					}
				}
			}
			if len(s) == 0 || s[len(s)-1].kind == kAt {
				panic(t.error("nothing to repeat", t.tell()-here+len([]rune(this))))
			}
			if s[len(s)-1].kind == kRepeat {
				panic(t.error("multiple repeat", t.tell()-here+len([]rune(this))))
			}
			item := s[len(s)-1]
			q := quantifier(lo, hi)
			switch {
			case t.match("?"):
				q += "?"
			case t.match("+"):
				q += "+"
			}
			hiW := mulWidth(item.hi, hi)
			if hi == maxRepeat && item.hi != 0 {
				hiW = maxWidth
			}
			s[len(s)-1] = node{kind: kRepeat, out: "(?:" + item.out + ")" + q, lo: mulWidth(item.lo, lo), hi: hiW}
		case this == ".":
			s = append(s, node{kind: kUnit, out: ".", lo: 1, hi: 1})
		case this == "(":
			switch n, what := parseGroup(t, st, verbose, nested, first && len(s) == 0); what {
			case groupItem:
				s = append(s, n)
			case groupGlobalFlags:
				verbose = st.flags&flagX != 0
			}
		case this == "^":
			s = append(s, node{kind: kAt, out: "^"})
		case this == "$":
			s = append(s, node{kind: kAt, out: "$"})
		}
	}
	return s
}

func mulWidth(a, b int64) int64 {
	if a == 0 || b == 0 {
		return 0
	}
	if a > maxWidth/b {
		return maxWidth
	}
	return a * b
}

func repeatCount(s string) int64 {
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n >= maxRepeat {
		panic(pyval.Errorf("OverflowError", "the repetition number is too large"))
	}
	if n > 1<<31-1 {
		panic(&UnsupportedError{"repeat count " + s})
	}
	return n
}

func quantifier(lo, hi int64) string {
	switch {
	case lo == 0 && hi == maxRepeat:
		return "*"
	case lo == 1 && hi == maxRepeat:
		return "+"
	case lo == 0 && hi == 1:
		return "?"
	case hi == maxRepeat:
		return fmt.Sprintf("{%d,}", lo)
	case lo == hi:
		return fmt.Sprintf("{%d}", lo)
	}
	return fmt.Sprintf("{%d,%d}", lo, hi)
}

// What parseGroup parsed.
const (
	groupItem = iota
	groupComment
	groupGlobalFlags
)

// parseGroup parses what follows "(". Comments and global flags add no
// item.
func parseGroup(t *tokenizer, st *state, verbose bool, nested int, first bool) (node, int) {
	start := t.tell() - 1
	capture, atomic, named := true, false, false
	name := ""
	addFlags, delFlags := 0, 0
	if t.match("?") {
		char, ok := t.get()
		if !ok {
			panic(t.error("unexpected end of pattern", 0))
		}
		switch {
		case char == "P":
			switch {
			case t.match("<"):
				name = t.getuntil(">", "group name")
				t.checkgroupname(name, 1)
				named = true
			case t.match("="):
				name = t.getuntil(")", "group name")
				t.checkgroupname(name, 1)
				gid, ok := st.groupdict[name]
				if !ok {
					panic(t.error("unknown group name "+pyval.Repr(name), len([]rune(name))+1))
				}
				if !st.checkgroup(gid) {
					panic(t.error("cannot refer to an open group", len([]rune(name))+1))
				}
				st.checklookbehindgroup(gid, t)
				return groupref(st, gid), groupItem
			default:
				c, ok := t.get()
				if !ok {
					panic(t.error("unexpected end of pattern", 0))
				}
				panic(t.error("unknown extension ?P"+c, len([]rune(c))+2))
			}
		case char == ":":
			capture = false
		case char == "#":
			for {
				if t.eof {
					panic(t.error("missing ), unterminated comment", t.tell()-start))
				}
				if c, _ := t.get(); c == ")" {
					break
				}
			}
			return node{}, groupComment
		case char == "=" || char == "!" || char == "<":
			behind := false
			saved := st.lookbehindgroups
			if char == "<" {
				c, ok := t.get()
				if !ok {
					panic(t.error("unexpected end of pattern", 0))
				}
				if c != "=" && c != "!" {
					panic(t.error("unknown extension ?<"+c, len([]rune(c))+2))
				}
				char, behind = c, true
				if saved < 0 {
					st.lookbehindgroups = st.groups()
				}
			}
			p := parseSub(t, st, verbose, nested+1)
			if behind {
				st.lookbehindgroups = saved
				if lo, hi := p.width(); lo != hi && st.lookbehindErr == nil {
					st.lookbehindErr = &Error{"look-behind requires fixed-width pattern", t.str, -1}
				}
			}
			if !t.match(")") {
				panic(t.error("missing ), unterminated subpattern", t.tell()-start))
			}
			op := "(?" + char
			if behind {
				op = "(?<" + char
			}
			if char == "!" && len(p) == 0 {
				return node{kind: kOther, out: "(?!)"}, groupItem
			}
			return node{kind: kOther, out: op + p.out() + ")"}, groupItem
		case char == "(":
			condname := t.getuntil(")", "group name")
			var cond int
			if isASCIIDecimal(condname) {
				n, err := strconv.Atoi(condname)
				if err != nil || n >= 1<<30 {
					panic(t.error(fmt.Sprintf("invalid group reference %s", condname), len([]rune(condname))+1))
				}
				if n == 0 {
					panic(t.error("bad group number", len([]rune(condname))+1))
				}
				cond = n
				if _, ok := st.grouprefpos[cond]; !ok {
					st.grouprefpos[cond] = t.tell() - len([]rune(condname)) - 1
					st.grouprefs = append(st.grouprefs, cond)
				}
			} else {
				t.checkgroupname(condname, 1)
				g, ok := st.groupdict[condname]
				if !ok {
					panic(t.error("unknown group name "+pyval.Repr(condname), len([]rune(condname))+1))
				}
				cond = g
			}
			st.checklookbehindgroup(cond, t)
			yes := parseSeq(t, st, verbose, nested+1, false)
			var no seq
			hasNo := false
			if t.match("|") {
				no, hasNo = parseSeq(t, st, verbose, nested+1, false), true
				if t.next == "|" && !t.eof {
					panic(t.error("conditional backref with more than two branches", 0))
				}
			}
			if !t.match(")") {
				panic(t.error("missing ), unterminated subpattern", t.tell()-start))
			}
			lo, hi := yes.width()
			out := fmt.Sprintf("(?(%d)%s", cond, yes.out())
			if hasNo {
				l, h := no.width()
				lo, hi = min(lo, l), max(hi, h)
				out += "|" + no.out()
			} else {
				lo = 0
			}
			return node{kind: kOther, out: out + ")", lo: lo, hi: hi}, groupItem
		case char == ">":
			capture, atomic = false, true
		case char == "-" || flagLetters[[]rune(char)[0]] != 0 && len([]rune(char)) == 1:
			add, del, global := parseFlags(t, st, char)
			if global {
				if !first {
					panic(t.error("global flags not at the start of the expression", t.tell()-start))
				}
				return node{}, groupGlobalFlags
			}
			addFlags, delFlags = add, del
			capture = false
		default:
			panic(t.error("unknown extension ?"+char, len([]rune(char))+1))
		}
	}
	gid := 0
	if capture {
		var err error
		if gid, err = st.opengroup(name, named); err != nil {
			panic(t.error(err.Error(), len([]rune(name))+1))
		}
	}
	saved := st.flags
	if addFlags&typeFlags != 0 {
		st.flags &^= typeFlags
	}
	st.flags = (st.flags | addFlags) &^ delFlags
	subVerbose := (verbose || addFlags&flagX != 0) && delFlags&flagX == 0
	p := parseSub(t, st, subVerbose, nested+1)
	st.flags = saved
	if !t.match(")") {
		panic(t.error("missing ), unterminated subpattern", t.tell()-start))
	}
	lo, hi := p.width()
	switch {
	case capture:
		st.groupwidths[gid] = []int64{lo, hi}
		return node{kind: kGroup, out: "(" + p.out() + ")", lo: lo, hi: hi}, groupItem
	case atomic:
		return node{kind: kOther, out: "(?>" + p.out() + ")", lo: lo, hi: hi}, groupItem
	}
	on, off := netFlags(addFlags), netFlags(delFlags)
	if on == "" && off == "" {
		k := kPlain
		if addFlags != 0 || delFlags != 0 {
			k = kGroup
		}
		return node{kind: k, out: "(?:" + p.out() + ")", lo: lo, hi: hi}, groupItem
	}
	if off != "" {
		off = "-" + off
	}
	return node{kind: kGroup, out: "(?" + on + off + ":" + p.out() + ")", lo: lo, hi: hi}, groupItem
}

// netFlags are the regexp2 inline letters for Python flags.
func netFlags(f int) string {
	var b strings.Builder
	for _, x := range []struct {
		f int
		c string
	}{{flagI, "i"}, {flagM, "m"}, {flagS, "s"}} {
		if f&x.f != 0 {
			b.WriteString(x.c)
		}
	}
	return b.String()
}

func isASCIIDecimal(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

// parseFlags is _parse_flags; global is true for (?flags).
func parseFlags(t *tokenizer, st *state, char string) (add, del int, global bool) {
	isFlag := func(c string) bool { return len([]rune(c)) == 1 && flagLetters[[]rune(c)[0]] != 0 }
	isAlpha := func(c string) bool { r := []rune(c); return len(r) == 1 && unicode.IsLetter(r[0]) }
	if char != "-" {
		for {
			flag := flagLetters[[]rune(char)[0]]
			if char == "L" {
				panic(t.error("bad inline flags: cannot use 'L' flag with a str pattern", 0))
			}
			add |= flag
			if flag&typeFlags != 0 && add&typeFlags != flag {
				panic(t.error("bad inline flags: flags 'a', 'u' and 'L' are incompatible", 0))
			}
			c, ok := t.get()
			if !ok {
				panic(t.error("missing -, : or )", 0))
			}
			char = c
			if c == ")" || c == "-" || c == ":" {
				break
			}
			if !isFlag(c) {
				msg := "missing -, : or )"
				if isAlpha(c) {
					msg = "unknown flag"
				}
				panic(t.error(msg, len([]rune(c))))
			}
		}
	}
	if char == ")" {
		st.flags |= add
		return 0, 0, true
	}
	if char == "-" {
		c, ok := t.get()
		if !ok {
			panic(t.error("missing flag", 0))
		}
		if !isFlag(c) {
			msg := "missing flag"
			if isAlpha(c) {
				msg = "unknown flag"
			}
			panic(t.error(msg, len([]rune(c))))
		}
		char = c
		for {
			flag := flagLetters[[]rune(char)[0]]
			if flag&typeFlags != 0 {
				panic(t.error("bad inline flags: cannot turn off flags 'a', 'u' and 'L'", 0))
			}
			del |= flag
			c, ok := t.get()
			if !ok {
				panic(t.error("missing :", 0))
			}
			if c == ":" {
				break
			}
			if !isFlag(c) {
				msg := "missing :"
				if isAlpha(c) {
					msg = "unknown flag"
				}
				panic(t.error(msg, len([]rune(c))))
			}
			char = c
		}
	}
	if add&del != 0 {
		panic(t.error("bad inline flags: flag turned on and off", 1))
	}
	return add, del, false
}

func groupref(st *state, gid int) node {
	if asciiFold(st.flags) {
		panic(&UnsupportedError{"a backreference under the ASCII flag with IGNORECASE"})
	}
	w := st.groupwidths[gid]
	return node{kind: kOther, out: fmt.Sprintf(`(?:\%d)`, gid), lo: w[0], hi: w[1]}
}

// category is a \d \w \s class: its regexp2 set body and whether the
// escape is the complement of that body.
func category(c byte, flags int) (body string, negated bool) {
	ascii := flags&flagA != 0
	switch c {
	case 'd', 'D':
		if ascii {
			return "0-9", c == 'D'
		}
		if c == 'D' {
			return `\P{Nd}`, false
		}
		return `\p{Nd}`, false
	case 'w', 'W':
		if ascii {
			return "a-zA-Z0-9_", c == 'W'
		}
		return `\p{L}\p{N}_`, c == 'W'
	default: // s, S
		if ascii {
			return `\t-\r `, c == 'S'
		}
		return `\t-\r\u001c-\u001f\u0085\p{Z}`, c == 'S'
	}
}

func categoryNode(c byte, flags int) node {
	body, neg := category(c, flags)
	if neg {
		body = "^" + body
	}
	return node{kind: kUnit, out: caseless(flags, "["+body+"]"), lo: 1, hi: 1}
}

// asciiFold is IGNORECASE under the ASCII flag: only ASCII letters fold,
// so the item is matched case-sensitively with explicit variants.
func asciiFold(flags int) bool {
	return flags&flagA != 0 && flags&flagI != 0
}

// caseless turns regexp2's (Unicode) case folding off for out under
// asciiFold.
func caseless(flags int, out string) string {
	if asciiFold(flags) {
		return "(?-i:" + out + ")"
	}
	return out
}

func isASCIILetter(r rune) bool {
	return r < 0x80 && unicode.IsLetter(r)
}

// literal is a one-character item.
func literal(st *state, r rune) node {
	out := litOut(r, `\.^$|?*+()[]{}#`)
	if asciiFold(st.flags) && isASCIILetter(r) {
		out = "[" + string(unicode.ToLower(r)) + string(unicode.ToUpper(r)) + "]"
	}
	return node{kind: kUnit, out: caseless(st.flags, out), lo: 1, hi: 1}
}

// litOut writes r for regexp2, escaping the characters in special.
func litOut(r rune, special string) string {
	switch {
	case strings.ContainsRune(special, r):
		return `\` + string(r)
	case r < 0x20 || r >= 0x7f && r <= 0xa0 || r >= 0xd800 && r <= 0xdfff || r == 0x2028 || r == 0x2029 || r == 0xfeff:
		return fmt.Sprintf(`\u%04X`, r)
	}
	return string(r)
}

const setSpecial = `\]^-[`

// escape is _escape.
func escape(t *tokenizer, esc string, st *state) node {
	c := esc[1]
	switch c {
	case 'A':
		return node{kind: kAt, out: `\A`}
	case 'z', 'Z':
		return node{kind: kAt, out: `\z`}
	case 'b', 'B':
		w, _ := category('w', st.flags)
		w = "[" + w + "]"
		if c == 'b' {
			return node{kind: kAt, out: caseless(st.flags, "(?:(?<="+w+")(?!"+w+")|(?<!"+w+")(?="+w+"))")}
		}
		return node{kind: kAt, out: caseless(st.flags, "(?:(?<="+w+")(?="+w+")|(?<!"+w+")(?!"+w+"))")}
	case 'd', 'D', 's', 'S', 'w', 'W':
		return categoryNode(c, st.flags)
	}
	if r, ok := simpleEscape(esc); ok {
		return literal(st, r)
	}
	switch {
	case c == 'x' || c == 'u' || c == 'U' || c == 'N':
		return literal(st, codeEscape(t, esc))
	case c == '0':
		esc += t.getwhile(2, "01234567")
		v, _ := strconv.ParseInt(esc[1:], 8, 32)
		return literal(st, rune(v))
	case c >= '1' && c <= '9':
		if t.nextIn("0123456789") {
			d, _ := t.get()
			esc += d
			if strings.ContainsRune("01234567", rune(esc[1])) && strings.ContainsRune("01234567", rune(esc[2])) && t.nextIn("01234567") {
				d, _ := t.get()
				esc += d
				v, _ := strconv.ParseInt(esc[1:], 8, 32)
				if v > 0o377 {
					panic(t.error(fmt.Sprintf("octal escape value %s outside of range 0-0o377", esc), len(esc)))
				}
				return literal(st, rune(v))
			}
		}
		g, _ := strconv.Atoi(esc[1:])
		if g < st.groups() {
			if !st.checkgroup(g) {
				panic(t.error("cannot refer to an open group", len(esc)))
			}
			st.checklookbehindgroup(g, t)
			return groupref(st, g)
		}
		panic(t.error(fmt.Sprintf("invalid group reference %d", g), len(esc)-1))
	}
	r := []rune(esc)
	if c < 0x80 && unicode.IsLetter(rune(c)) {
		panic(t.error("bad escape "+esc, len(r)))
	}
	return literal(st, r[1])
}

// simpleEscape is _parser.ESCAPES.
func simpleEscape(esc string) (rune, bool) {
	switch esc {
	case `\a`:
		return '\a', true
	case `\b`:
		return '\b', true
	case `\f`:
		return '\f', true
	case `\n`:
		return '\n', true
	case `\r`:
		return '\r', true
	case `\t`:
		return '\t', true
	case `\v`:
		return '\v', true
	case `\\`:
		return '\\', true
	}
	return 0, false
}

// codeEscape reads \xhh, \uhhhh, \Uhhhhhhhh and \N{name}.
func codeEscape(t *tokenizer, esc string) rune {
	const hex = "0123456789abcdefABCDEF"
	n := map[byte]int{'x': 2, 'u': 4, 'U': 8}
	c := esc[1]
	if c == 'N' {
		if !t.match("{") {
			panic(t.error("missing {", 0))
		}
		name := t.getuntil("}", "character name")
		r, ok := lookupName(name)
		if !ok {
			panic(t.error("undefined character name "+pyval.Repr(name), len([]rune(name))+len(`\N{}`)))
		}
		return r
	}
	esc += t.getwhile(n[c], hex)
	if len(esc) != 2+n[c] {
		panic(t.error("incomplete escape "+esc, len(esc)))
	}
	v, _ := strconv.ParseUint(esc[2:], 16, 32)
	if v > unicode.MaxRune {
		panic(t.error("bad escape "+esc, len(esc)))
	}
	return rune(v)
}

var (
	namesOnce sync.Once
	names     map[string]rune
)

// lookupName is unicodedata.lookup without aliases and named sequences.
func lookupName(name string) (rune, bool) {
	namesOnce.Do(func() {
		names = map[string]rune{}
		for r := rune(0); r <= unicode.MaxRune; r++ {
			if n := runenames.Name(r); n != "" && !strings.HasPrefix(n, "<") {
				names[n] = r
			}
		}
	})
	r, ok := names[strings.ToUpper(name)]
	return r, ok
}

// setItem is one member of a [...] set.
type setItem struct {
	lit    bool // a single character (lo)
	lo, hi rune
	body   string // a category body
	neg    bool   // complement of body
}

// classEscape is _class_escape.
func classEscape(t *tokenizer, esc string, st *state) setItem {
	if r, ok := simpleEscape(esc); ok {
		return setItem{lit: true, lo: r}
	}
	c := esc[1]
	switch c {
	case 'd', 'D', 's', 'S', 'w', 'W':
		body, neg := category(c, st.flags)
		return setItem{body: body, neg: neg}
	case 'x', 'u', 'U', 'N':
		return setItem{lit: true, lo: codeEscape(t, esc)}
	}
	if c >= '0' && c <= '7' {
		esc += t.getwhile(2, "01234567")
		v, _ := strconv.ParseInt(esc[1:], 8, 32)
		if v > 0o377 {
			panic(t.error(fmt.Sprintf("octal escape value %s outside of range 0-0o377", esc), len(esc)))
		}
		return setItem{lit: true, lo: rune(v)}
	}
	r := []rune(esc)
	if c == '8' || c == '9' || c < 0x80 && unicode.IsLetter(rune(c)) {
		panic(t.error("bad escape "+esc, len(r)))
	}
	return setItem{lit: true, lo: r[1]}
}

// parseSet parses what follows "[".
func parseSet(t *tokenizer, st *state) node {
	here := t.tell() - 1
	var items []setItem
	negate := t.match("^")
	for {
		this, ok := t.get()
		if !ok {
			panic(t.error("unterminated character set", t.tell()-here))
		}
		if this == "]" && len(items) > 0 {
			break
		}
		var code1 setItem
		if this[0] == '\\' {
			code1 = classEscape(t, this, st)
		} else {
			code1 = setItem{lit: true, lo: []rune(this)[0]}
		}
		if t.match("-") {
			that, ok := t.get()
			if !ok {
				panic(t.error("unterminated character set", t.tell()-here))
			}
			if that == "]" {
				items = append(items, code1, setItem{lit: true, lo: '-'})
				break
			}
			var code2 setItem
			if that[0] == '\\' {
				code2 = classEscape(t, that, st)
			} else {
				code2 = setItem{lit: true, lo: []rune(that)[0]}
			}
			if !code1.lit || !code2.lit || code2.lo < code1.lo {
				msg := fmt.Sprintf("bad character range %s-%s", this, that)
				panic(t.error(msg, len([]rune(this))+1+len([]rune(that))))
			}
			items = append(items, setItem{lo: code1.lo, hi: code2.lo})
			continue
		}
		items = append(items, code1)
	}
	if asciiFold(st.flags) {
		items = foldItems(items)
	}
	var body strings.Builder
	var negs []string
	for _, it := range items {
		switch {
		case it.lit:
			body.WriteString(litOut(it.lo, setSpecial))
		case it.body == "":
			body.WriteString(litOut(it.lo, setSpecial) + "-" + litOut(it.hi, setSpecial))
		case it.neg:
			negs = append(negs, it.body)
		default:
			body.WriteString(it.body)
		}
	}
	b := body.String()
	out := ""
	switch {
	case len(negs) == 0 && negate:
		out = "[^" + b + "]"
	case len(negs) == 0:
		out = "[" + b + "]"
	case negate:
		// Neither in the set nor in any complemented category.
		var o strings.Builder
		o.WriteString("(?:")
		for _, n := range negs {
			o.WriteString("(?=[" + n + "])")
		}
		if b == "" {
			o.WriteString(`[\s\S]`)
		} else {
			o.WriteString("[^" + b + "]")
		}
		out = o.String() + ")"
	default:
		alts := []string{}
		if b != "" {
			alts = append(alts, "["+b+"]")
		}
		for _, n := range negs {
			alts = append(alts, "[^"+n+"]")
		}
		out = "(?:" + strings.Join(alts, "|") + ")"
	}
	return node{kind: kUnit, out: caseless(st.flags, out), lo: 1, hi: 1}
}

// foldItems adds the other ASCII case of the letters in a set.
func foldItems(items []setItem) []setItem {
	out := items
	for _, it := range items {
		switch {
		case it.lit && isASCIILetter(it.lo):
			out = append(out, setItem{lit: true, lo: it.lo ^ 0x20})
		case !it.lit && it.body == "":
			for _, r := range [][2]rune{{'a', 'z'}, {'A', 'Z'}} {
				if lo, hi := max(it.lo, r[0]), min(it.hi, r[1]); lo <= hi {
					out = append(out, setItem{lo: lo ^ 0x20, hi: hi ^ 0x20})
				}
			}
		}
	}
	return out
}
