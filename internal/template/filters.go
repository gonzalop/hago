package template

import (
	"fmt"
	"html"
	"math"
	"math/big"
	"math/bits"
	"math/rand/v2"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/pyval"
)

// bind is pyval.BindArgs with the input value excluded.
func bind(name string, args []any, kwargs []pyval.Kwarg, names []string, defaults ...any) ([]any, error) {
	return pyval.BindArgs(name, args, kwargs, names, defaults)
}

func registerBuiltinFilters(e *Env) {
	f := e.Filters
	strFilter := func(fn func(string) any) FilterFunc {
		return func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
			if len(args)+len(kwargs) > 0 {
				return nil, pyval.TypeError("filter takes no arguments")
			}
			s, err := r.Str(v)
			if err != nil {
				return nil, err
			}
			return fn(s), nil
		}
	}
	f["lower"] = strFilter(func(s string) any { return strings.ToLower(s) })
	f["upper"] = strFilter(func(s string) any { return strings.ToUpper(s) })
	f["capitalize"] = strFilter(func(s string) any { return pyval.Capitalize(s) })
	f["title"] = strFilter(func(s string) any { return jinjaTitle(s) })
	f["string"] = strFilter(func(s string) any { return s })
	f["safe"] = strFilter(func(s string) any { return s })
	f["escape"] = strFilter(func(s string) any { return escapeHTML(s) })
	f["e"] = f["escape"]
	f["forceescape"] = f["escape"]
	f["striptags"] = strFilter(func(s string) any { return stripTags(s) })
	f["wordcount"] = strFilter(func(s string) any { return int64(len(wordRe.FindAllString(s, -1))) })
	f["urlize"] = strFilter(func(s string) any { return s })

	f["trim"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("trim", args, kwargs, []string{"chars"}, nil)
		if err != nil {
			return nil, err
		}
		s, err := r.Str(v)
		if err != nil {
			return nil, err
		}
		m, _ := pyval.GetAttr(s, "strip")
		return m.(pyval.Callable).PyCall(a, nil)
	}
	f["center"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("center", args, kwargs, []string{"width"}, int64(80))
		if err != nil {
			return nil, err
		}
		s, err := r.Str(v)
		if err != nil {
			return nil, err
		}
		w, ok := pyval.AsIndex(a[0])
		if !ok {
			return nil, pyval.TypeError("'%s' object cannot be interpreted as an integer", pyval.QualName(a[0]))
		}
		if w > 1_000_000 {
			return nil, pyval.Errorf("MemoryError", "center width too large")
		}
		return pyval.Justify(s, "center", w, " "), nil
	}
	f["replace"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("replace", args, kwargs, []string{"old", "new", "count"}, pyval.Required, pyval.Required, nil)
		if err != nil {
			return nil, err
		}
		s, err := r.Str(v)
		if err != nil {
			return nil, err
		}
		old, err := r.Str(a[0])
		if err != nil {
			return nil, err
		}
		repl, err := r.Str(a[1])
		if err != nil {
			return nil, err
		}
		n := -1
		if a[2] != nil {
			if n, _ = pyval.AsIndex(a[2]); n < 0 {
				n = -1
			}
		}
		if len(repl) > len(old) {
			var count int
			if old == "" {
				count = utf8.RuneCountInString(s) + 1
			} else {
				count = strings.Count(s, old)
			}
			if n >= 0 && count > n {
				count = n
			}
			if int64(len(s))+int64(count)*int64(len(repl)-len(old)) > maxFilterOutputBytes {
				return nil, pyval.Errorf("MemoryError", "replace result too large")
			}
		}
		return strings.Replace(s, old, repl, n), nil
	}
	f["indent"] = filterIndent
	f["truncate"] = filterTruncate
	f["wordwrap"] = filterWordwrap
	f["format"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		s, err := r.Str(v)
		if err != nil {
			return nil, err
		}
		if len(args) > 0 && len(kwargs) > 0 {
			return nil, pyval.Errorf("FilterArgumentError", "can't handle positional and keyword arguments at the same time")
		}
		if len(kwargs) > 0 {
			d := pyval.NewDict()
			for _, k := range kwargs {
				_ = d.Set(k.Name, k.Value)
			}
			return pyval.FormatPercent(s, d)
		}
		return pyval.FormatPercent(s, pyval.Tuple(args))
	}
	f["filesizeformat"] = filterFilesize
	f["urlencode"] = filterURLEncode
	f["tojson"] = filterToJSON
	f["pprint"] = func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) { return pyval.Repr(v), nil }
	f["xmlattr"] = filterXMLAttr

	f["default"] = func(_ *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("default", args, kwargs, []string{"default_value", "boolean"}, "", false)
		if err != nil {
			return nil, err
		}
		if _, undef := v.(*Undefined); undef || (pyval.Truthy(a[1]) && !pyval.Truthy(v)) {
			return a[0], nil
		}
		return v, nil
	}
	f["d"] = f["default"]

	f["abs"] = func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
		switch x := v.(type) {
		case float64:
			return math.Abs(x), nil
		case bool, int64, *big.Int:
			c, _, _ := pyval.Compare("<", x, int64(0))
			if c < 0 {
				return pyval.Neg(x)
			}
			return pyval.Pos(x)
		}
		return nil, pyval.TypeError("bad operand type for abs(): '%s'", pyval.QualName(v))
	}
	f["int"] = filterInt
	f["float"] = filterFloat
	f["round"] = func(_ *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("round", args, kwargs, []string{"precision", "method"}, int64(0), "common")
		if err != nil {
			return nil, err
		}
		return jinjaRound(v, a[0], a[1])
	}

	f["length"] = func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
		if err := checkUndefined(v); err != nil {
			return int64(0), nil
		}
		n, err := pyval.Len(v)
		return int64(n), err
	}
	f["count"] = f["length"]
	f["list"] = func(r *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
		items, err := r.ToSlice(v)
		return &pyval.List{Items: append([]any(nil), items...)}, err
	}
	f["first"] = func(r *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
		var first any
		found := false
		err := r.Iterate(v, func(item any) bool { first, found = item, true; return false })
		if err != nil {
			return nil, err
		}
		if !found {
			return &Undefined{Hint: "No first item, sequence was empty.", logHook: r.Log, strict: r.isStrict(), cls: r.env.UndefinedClass}, nil
		}
		return first, nil
	}
	f["last"] = func(r *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
		items, err := r.ToSlice(v)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return &Undefined{Hint: "No last item, sequence was empty.", logHook: r.Log, strict: r.isStrict(), cls: r.env.UndefinedClass}, nil
		}
		return items[len(items)-1], nil
	}
	f["random"] = func(r *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
		// random.choice takes len() first.
		if _, ok := v.(*Undefined); !ok {
			if _, err := pyval.Len(v); err != nil {
				return nil, err
			}
		}
		items, err := r.ToSlice(v)
		if err != nil {
			return nil, err
		}
		if len(items) == 0 {
			return &Undefined{Hint: "No random item, sequence was empty.", logHook: r.Log, strict: r.isStrict(), cls: r.env.UndefinedClass}, nil
		}
		return items[rand.IntN(len(items))], nil
	}
	f["reverse"] = func(r *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
		if s, ok := v.(string); ok {
			runes := []rune(s)
			for i, j := 0, len(runes)-1; i < j; i, j = i+1, j-1 {
				runes[i], runes[j] = runes[j], runes[i]
			}
			return string(runes), nil
		}
		items, err := r.ToSlice(v)
		if err != nil {
			return nil, err
		}
		out := make([]any, len(items))
		for i, item := range items {
			out[len(items)-1-i] = item
		}
		return newGenerator("list_reverseiterator object", out), nil
	}
	f["join"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("join", args, kwargs, []string{"d", "attribute"}, "", nil)
		if err != nil {
			return nil, err
		}
		items, err := r.ToSlice(v)
		if err != nil {
			return nil, err
		}
		if a[1] != nil {
			if items, err = r.mapAttribute(items, a[1], nil); err != nil {
				return nil, err
			}
		}
		sep, err := r.Str(a[0])
		if err != nil {
			return nil, err
		}
		parts := make([]string, len(items))
		var total int64
		for i, item := range items {
			if parts[i], err = r.Str(item); err != nil {
				return nil, err
			}
			total += int64(len(parts[i]))
			if i > 0 {
				total += int64(len(sep))
			}
			if total > maxFilterOutputBytes {
				return nil, pyval.Errorf("MemoryError", "join result too large")
			}
		}
		return strings.Join(parts, sep), nil
	}
	f["sum"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("sum", args, kwargs, []string{"attribute", "start"}, nil, int64(0))
		if err != nil {
			return nil, err
		}
		items, err := r.ToSlice(v)
		if err != nil {
			return nil, err
		}
		if a[0] != nil {
			if items, err = r.mapAttribute(items, a[0], nil); err != nil {
				return nil, err
			}
		}
		if _, ok := a[1].(string); ok {
			return nil, pyval.TypeError("sum() can't sum strings [use ''.join(seq) instead]")
		}
		total := a[1]
		for _, item := range items {
			if err := checkUndefined(item); err != nil {
				return nil, err
			}
			if total, err = pyval.Binary("+", total, item); err != nil {
				return nil, err
			}
		}
		return total, nil
	}
	f["batch"] = filterBatch
	f["slice"] = filterSlice
	f["items"] = func(_ *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
		if _, undef := v.(*Undefined); undef {
			return newGenerator("items", nil), nil
		}
		d, ok := v.(*pyval.Dict)
		if !ok {
			return nil, pyval.TypeError("Can only get item pairs from a mapping.")
		}
		out := make([]any, d.Len())
		for i := range out {
			k, val := d.At(i)
			out[i] = pyval.Tuple{k, val}
		}
		return newGenerator("items", out), nil
	}
	f["dictsort"] = filterDictsort
	f["sort"] = filterSort
	f["unique"] = filterUnique
	f["min"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		return r.minMax("min", v, args, kwargs)
	}
	f["max"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		return r.minMax("max", v, args, kwargs)
	}
	f["groupby"] = filterGroupby
	f["attr"] = func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		a, err := bind("attr", args, kwargs, []string{"name"}, pyval.Required)
		if err != nil {
			return nil, err
		}
		name, ok := a[0].(string)
		if !ok {
			return nil, pyval.TypeError("attribute name must be string")
		}
		if u, ok := v.(*Undefined); ok {
			return nil, u.fail()
		}
		if isMutatingMethod(v, name) {
			return r.unsafeUndefined(v, name), nil
		}
		if !strings.HasPrefix(name, "_") {
			if val, ok := pyval.GetAttr(v, name); ok {
				return val, nil
			}
		}
		return r.undefinedAttr(v, name), nil
	}
	f["map"] = filterMap
	f["select"] = selectFilter(false, false)
	f["reject"] = selectFilter(true, false)
	f["selectattr"] = selectFilter(false, true)
	f["rejectattr"] = selectFilter(true, true)
}

const (
	maxFilterOutputBytes = 10 << 20
	maxFilterSeqLen      = 1_000_000
	maxToJSONIndent      = 1000
)

var (
	titleSplitRe = regexp.MustCompile(`[-\s({\[<]+`)
	wordRe       = regexp.MustCompile(`\w+`)
	tagRe        = regexp.MustCompile(`(?s)<!--.*?-->|<[^>]*>`)
	spaceRe      = regexp.MustCompile(`\s+`)
)

// jinjaTitle is jinja2.filters.do_title, which differs from str.title in
// treating apostrophes as part of the word.
func jinjaTitle(s string) string {
	var b strings.Builder
	last := 0
	emit := func(item string) {
		if item == "" {
			return
		}
		r, size := utf8.DecodeRuneInString(item)
		b.WriteString(strings.ToUpper(string(r)))
		b.WriteString(strings.ToLower(item[size:]))
	}
	for _, m := range titleSplitRe.FindAllStringIndex(s, -1) {
		emit(s[last:m[0]])
		emit(s[m[0]:m[1]])
		last = m[1]
	}
	emit(s[last:])
	return b.String()
}

var (
	htmlEscaper     = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&#34;", "'", "&#39;")
	jsonHTMLEscaper = strings.NewReplacer("<", "\\u003c", ">", "\\u003e", "&", "\\u0026", "'", "\\u0027")
)

func escapeHTML(s string) string {
	return htmlEscaper.Replace(s)
}

func stripTags(s string) string {
	s = tagRe.ReplaceAllString(s, "")
	s = strings.Join(strings.Fields(spaceRe.ReplaceAllString(s, " ")), " ")
	return html.UnescapeString(s)
}

func filterIndent(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("indent", args, kwargs, []string{"width", "first", "blank"}, int64(4), false, false)
	if err != nil {
		return nil, err
	}
	if u, ok := v.(*Undefined); ok {
		return nil, u.fail()
	}
	s, err := r.Str(v)
	if err != nil {
		return nil, err
	}
	var ind string
	if w, ok := a[0].(string); ok {
		ind = w
	} else {
		n, _ := pyval.AsIndex(a[0])
		if n > 1_000_000 {
			return nil, pyval.Errorf("MemoryError", "indent width too large")
		}
		ind = strings.Repeat(" ", max(n, 0))
	}
	s += "\n" // jinja: "this quirk is necessary for splitlines method"
	lines := splitLines(s)
	var indLines int64
	if pyval.Truthy(a[2]) {
		indLines = int64(max(len(lines)-1, 0))
	} else {
		for _, line := range lines[min(1, len(lines)):] {
			if line != "" {
				indLines++
			}
		}
	}
	if pyval.Truthy(a[1]) {
		indLines++
	}
	if int64(len(s))+indLines*int64(len(ind)) > maxFilterOutputBytes {
		return nil, pyval.Errorf("MemoryError", "indent result too large")
	}
	var rv string
	if pyval.Truthy(a[2]) {
		rv = strings.Join(lines, "\n"+ind)
	} else if len(lines) > 0 {
		rv = lines[0]
		if len(lines) > 1 {
			rest := make([]string, len(lines)-1)
			for i, line := range lines[1:] {
				if line != "" {
					line = ind + line
				}
				rest[i] = line
			}
			rv += "\n" + strings.Join(rest, "\n")
		}
	}
	if pyval.Truthy(a[1]) {
		rv = ind + rv
	}
	return rv, nil
}

func splitLinesKeep(s string) []string { return pySplitLines(s, true) }

func splitLines(s string) []string { return pySplitLines(s, false) }

func pySplitLines(s string, keep bool) []string {
	m, _ := pyval.GetAttr(s, "splitlines")
	v, _ := m.(pyval.Callable).PyCall([]any{keep}, nil)
	items := v.(*pyval.List).Items
	out := make([]string, len(items))
	for i, item := range items {
		out[i] = item.(string)
	}
	return out
}

func filterTruncate(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("truncate", args, kwargs, []string{"length", "killwords", "end", "leeway"}, int64(255), false, "...", nil)
	if err != nil {
		return nil, err
	}
	s, err := r.Str(v)
	if err != nil {
		return nil, err
	}
	length, _ := pyval.AsIndex(a[0])
	end := pyval.Str(a[2])
	leeway := 5
	if a[3] != nil {
		leeway, _ = pyval.AsIndex(a[3])
	}
	if length < utf8.RuneCountInString(end) {
		return nil, pyval.Errorf("AssertionError", "expected length >= %d, got %d", utf8.RuneCountInString(end), length)
	}
	if leeway < 0 {
		return nil, pyval.Errorf("AssertionError", "expected leeway >= 0, got %d", leeway)
	}
	runes := []rune(s)
	if length >= len(runes) || len(runes)-length <= leeway {
		return s, nil
	}
	cut := string(runes[:length-utf8.RuneCountInString(end)])
	if pyval.Truthy(a[1]) {
		return cut + end, nil
	}
	if i := strings.LastIndex(cut, " "); i >= 0 {
		cut = cut[:i]
	} else {
		cut = ""
	}
	return cut + end, nil
}

func filterWordwrap(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("wordwrap", args, kwargs, []string{"width", "break_long_words", "wrapstring", "break_on_hyphens"}, int64(79), true, nil, true)
	if err != nil {
		return nil, err
	}
	s, err := r.Str(v)
	if err != nil {
		return nil, err
	}
	width, ok := pyval.AsIndex(a[0])
	if !ok || width <= 0 {
		return nil, pyval.ValueError("invalid width %d (must be > 0)", width)
	}
	sep := "\n"
	if a[2] != nil {
		sep = pyval.Str(a[2])
	}
	var out []string
	for _, para := range splitLinesKeep(s) {
		para = strings.TrimRight(para, "\r\n")
		var lines []string
		line := ""
		for word := range strings.FieldsSeq(para) {
			if pyval.Truthy(a[1]) && utf8.RuneCountInString(word) > width {
				if line != "" {
					lines = append(lines, line)
					line = ""
				}
				rw := []rune(word)
				for len(rw) > width {
					lines = append(lines, string(rw[:width]))
					rw = rw[width:]
				}
				word = string(rw)
			}
			switch {
			case word == "":
			case line == "":
				line = word
			case utf8.RuneCountInString(line)+1+utf8.RuneCountInString(word) <= width:
				line += " " + word
			default:
				lines = append(lines, line)
				line = word
			}
		}
		if line != "" {
			lines = append(lines, line)
		}
		out = append(out, strings.Join(lines, sep))
	}
	return strings.Join(out, sep), nil
}

func filterFilesize(_ *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("filesizeformat", args, kwargs, []string{"binary"}, false)
	if err != nil {
		return nil, err
	}
	var bytes float64
	switch x := v.(type) {
	case string:
		if bytes, err = strconv.ParseFloat(strings.TrimSpace(x), 64); err != nil {
			return nil, pyval.ValueError("could not convert string to float: %s", pyval.Repr(x))
		}
	default:
		var ok bool
		if bytes, ok = pyval.AsFloat(x); !ok {
			return nil, pyval.TypeError("float() argument must be a string or a real number, not '%s'", pyval.QualName(v))
		}
	}
	base := 1000.0
	prefixes := []string{"kB", "MB", "GB", "TB", "PB", "EB", "ZB", "YB"}
	if pyval.Truthy(a[0]) {
		base = 1024
		prefixes = []string{"KiB", "MiB", "GiB", "TiB", "PiB", "EiB", "ZiB", "YiB"}
	}
	if bytes == 1 {
		return "1 Byte", nil
	}
	if bytes < base {
		return fmt.Sprintf("%d Bytes", int64(bytes)), nil
	}
	unit := base
	for i, p := range prefixes {
		unit = math.Pow(base, float64(i+2))
		if bytes < unit || i == len(prefixes)-1 {
			return pyval.FormatPercent("%.1f "+p, base*bytes/unit)
		}
	}
	return nil, nil
}

func filterURLEncode(r *Renderer, v any, _ []any, _ []pyval.Kwarg) (any, error) {
	quote := func(x any, safe string) string {
		forQS := safe == ""
		s := pyval.Str(x)
		var b strings.Builder
		for _, c := range []byte(s) {
			if c < 0x80 && (unicode.IsLetter(rune(c)) || unicode.IsDigit(rune(c)) || strings.IndexByte("_.-~"+safe, c) >= 0) {
				b.WriteByte(c)
			} else {
				fmt.Fprintf(&b, "%%%02X", c)
			}
		}
		if forQS {
			return strings.ReplaceAll(b.String(), "%20", "+")
		}
		return b.String()
	}
	switch x := v.(type) {
	case string:
		return quote(x, "/"), nil
	case *pyval.Dict:
		parts := make([]string, x.Len())
		for i := range parts {
			k, val := x.At(i)
			parts[i] = quote(k, "") + "=" + quote(val, "")
		}
		return strings.Join(parts, "&"), nil
	}
	items, err := r.ToSlice(v)
	if err != nil {
		return quote(v, "/"), nil
	}
	parts := make([]string, 0, len(items))
	for _, item := range items {
		pair, err := pyval.ToSlice(item)
		if err != nil || len(pair) != 2 {
			return nil, pyval.ValueError("too many values to unpack (expected 2)")
		}
		parts = append(parts, quote(pair[0], "")+"="+quote(pair[1], ""))
	}
	return strings.Join(parts, "&"), nil
}

func filterXMLAttr(_ *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("xmlattr", args, kwargs, []string{"autospace"}, true)
	if err != nil {
		return nil, err
	}
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, pyval.TypeError("xmlattr requires a mapping")
	}
	var parts []string
	for i := range d.Len() {
		k, val := d.At(i)
		if val == nil {
			continue
		}
		if _, undef := val.(*Undefined); undef {
			continue
		}
		ks := pyval.Str(k)
		if strings.ContainsAny(ks, " />=\t\n\f") {
			return nil, pyval.ValueError("Invalid character in attribute name: %s", pyval.Repr(ks))
		}
		parts = append(parts, escapeHTML(ks)+`="`+escapeHTML(pyval.Str(val))+`"`)
	}
	rv := strings.Join(parts, " ")
	if rv != "" && pyval.Truthy(a[0]) {
		rv = " " + rv
	}
	return rv, nil
}

func filterInt(_ *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("int", args, kwargs, []string{"default", "base"}, int64(0), int64(10))
	if err != nil {
		return nil, err
	}
	base, _ := pyval.AsIndex(a[1])
	if u, ok := v.(*Undefined); ok {
		return nil, u.fail()
	}
	if s, ok := v.(string); ok {
		if n, ok := parsePyInt(s, base); ok {
			return n, nil
		}
		// Jinja falls back to int(float(value)).
		if f, err := pyval.ParseFloat(s); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
			return truncFloat(f), nil
		}
		return a[0], nil
	}
	switch x := v.(type) {
	case bool, int64, *big.Int:
		return pyval.Pos(x)
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return a[0], nil
		}
		return truncFloat(x), nil
	}
	return a[0], nil
}

func truncFloat(f float64) any {
	t := math.Trunc(f)
	if t >= -9.2e18 && t <= 9.2e18 {
		return int64(t)
	}
	b, _ := new(big.Float).SetFloat64(t).Int(nil)
	return b
}

// parsePyInt parses like Python's int(s, base).
func parsePyInt(s string, base int) (any, bool) {
	s = strings.TrimSpace(s)
	neg := false
	if s != "" && (s[0] == '+' || s[0] == '-') {
		neg = s[0] == '-'
		s = s[1:]
	}
	if base == 0 || base == 16 || base == 8 || base == 2 {
		ls := strings.ToLower(s)
		for prefix, b := range map[string]int{"0x": 16, "0o": 8, "0b": 2} {
			if strings.HasPrefix(ls, prefix) && (base == 0 || base == b) {
				s, base = s[2:], b
				s = strings.TrimPrefix(s, "_")
				break
			}
		}
		if base == 0 {
			base = 10
			if len(s) > 1 && s[0] == '0' && strings.Trim(s, "0_") != "" {
				return nil, false
			}
		}
	}
	if s == "" || strings.HasPrefix(s, "_") || strings.HasSuffix(s, "_") || strings.Contains(s, "__") {
		return nil, false
	}
	b, ok := new(big.Int).SetString(strings.ReplaceAll(s, "_", ""), base)
	if !ok {
		return nil, false
	}
	if neg {
		b.Neg(b)
	}
	if b.IsInt64() {
		return b.Int64(), true
	}
	return b, true
}

func filterFloat(_ *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("float", args, kwargs, []string{"default"}, 0.0)
	if err != nil {
		return nil, err
	}
	if u, ok := v.(*Undefined); ok {
		return nil, u.fail()
	}
	if s, ok := v.(string); ok {
		if f, err := pyval.ParseFloat(s); err == nil {
			return f, nil
		}
		return a[0], nil
	}
	if f, ok := pyval.AsFloat(v); ok {
		return f, nil
	}
	return a[0], nil
}

func jinjaRound(v, precision, method any) (any, error) {
	m := pyval.Str(method)
	if m != "common" && m != "ceil" && m != "floor" {
		return nil, pyval.Errorf("FilterArgumentError", "method must be common, ceil or floor")
	}
	f, ok := pyval.AsFloat(v)
	if !ok {
		return nil, pyval.TypeError("type %s doesn't define __round__ method", pyval.QualName(v))
	}
	p, ok := pyval.AsIndex(precision)
	if !ok {
		return nil, pyval.TypeError("'%s' object cannot be interpreted as an integer", pyval.QualName(precision))
	}
	if m == "common" {
		if pyval.IsInt(v) || isBool(v) {
			return roundInt(v, p)
		}
		return pyval.Round(f, p), nil
	}
	scale := math.Pow(10, float64(p))
	if m == "ceil" {
		return math.Ceil(f*scale) / scale, nil
	}
	return math.Floor(f*scale) / scale, nil
}

func filterBatch(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("batch", args, kwargs, []string{"linecount", "fill_with"}, pyval.Required, nil)
	if err != nil {
		return nil, err
	}
	n, ok := pyval.AsIndex(a[0])
	if !ok || n <= 0 {
		return nil, pyval.ValueError("batch size must be a positive integer")
	}
	items, err := r.ToSlice(v)
	if err != nil {
		return nil, err
	}
	var out []any
	for i := 0; i < len(items); i += n {
		chunk := append([]any(nil), items[i:min(i+n, len(items))]...)
		if len(chunk) < n && a[1] != nil {
			if n > maxFilterSeqLen {
				return nil, pyval.Errorf("MemoryError", "batch size too large")
			}
			for len(chunk) < n {
				chunk = append(chunk, a[1])
			}
		}
		out = append(out, &pyval.List{Items: chunk})
	}
	return newGenerator("do_batch", out), nil
}

func filterSlice(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("slice", args, kwargs, []string{"slices", "fill_with"}, pyval.Required, nil)
	if err != nil {
		return nil, err
	}
	slices, ok := pyval.AsIndex(a[0])
	if !ok || slices <= 0 {
		return nil, pyval.ValueError("slices must be a positive integer")
	}
	if slices > maxFilterSeqLen {
		return nil, pyval.Errorf("MemoryError", "slice count too large")
	}
	items, err := r.ToSlice(v)
	if err != nil {
		return nil, err
	}
	perSlice, extra := len(items)/slices, len(items)%slices
	offset := 0
	var out []any
	for i := range slices {
		start := offset + i*perSlice
		if i < extra {
			offset++
		}
		end := offset + (i+1)*perSlice
		chunk := append([]any(nil), items[start:end]...)
		if a[1] != nil && extra > 0 && i >= extra {
			chunk = append(chunk, a[1])
		}
		out = append(out, &pyval.List{Items: chunk})
	}
	return newGenerator("do_slice", out), nil
}

// attrPath splits a Jinja attribute path ("a.b.0") into lookup keys.
func attrPath(attribute any) []any {
	s, ok := attribute.(string)
	if !ok {
		return []any{attribute}
	}
	var parts []any
	for p := range strings.SplitSeq(s, ".") {
		if n, err := strconv.ParseInt(p, 10, 64); err == nil {
			parts = append(parts, n)
		} else {
			parts = append(parts, p)
		}
	}
	return parts
}

// getPath resolves an attribute path with environment.getitem semantics.
func (r *Renderer) getPath(item any, path []any) (any, error) {
	for _, p := range path {
		var err error
		if item, err = r.GetItem(item, p); err != nil {
			return nil, err
		}
	}
	return item, nil
}

// mapAttribute replaces each item by its attribute, with an optional
// default for undefined results.
func (r *Renderer) mapAttribute(items []any, attribute, def any) ([]any, error) {
	path := attrPath(attribute)
	out := make([]any, len(items))
	for i, item := range items {
		for _, p := range path {
			var err error
			if item, err = r.GetItem(item, p); err != nil {
				return nil, err
			}
			if _, undef := item.(*Undefined); undef && def != nil {
				item = def
			}
		}
		out[i] = item
	}
	return out, nil
}

func ignoreCase(v any, caseSensitive bool) any {
	if s, ok := pyval.AsStr(v); ok && !caseSensitive {
		return strings.ToLower(s)
	}
	return v
}

// sortItems sorts items stably by key, propagating comparison errors.
func sortItems(items, keys []any, reverse bool) error {
	idx := make([]int, len(items))
	for i := range idx {
		idx[i] = i
	}
	var cmpErr error
	sort.SliceStable(idx, func(a, b int) bool {
		x, y := keys[idx[a]], keys[idx[b]]
		if reverse {
			x, y = y, x
		}
		less, err := pyval.Less(x, y)
		if err != nil && cmpErr == nil {
			cmpErr = err
		}
		return less
	})
	if cmpErr != nil {
		return cmpErr
	}
	sorted := make([]any, len(items))
	for i, j := range idx {
		sorted[i] = items[j]
	}
	copy(items, sorted)
	return nil
}

func filterSort(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("sort", args, kwargs, []string{"reverse", "case_sensitive", "attribute"}, false, false, nil)
	if err != nil {
		return nil, err
	}
	src, err := r.ToSlice(v)
	if err != nil {
		return nil, err
	}
	items := append([]any(nil), src...)
	cs := pyval.Truthy(a[1])
	keys := make([]any, len(items))
	var paths [][]any
	if a[2] != nil {
		if s, ok := a[2].(string); ok {
			for p := range strings.SplitSeq(s, ",") {
				paths = append(paths, attrPath(strings.TrimSpace(p)))
			}
		} else {
			paths = [][]any{attrPath(a[2])}
		}
	}
	for i, item := range items {
		if paths == nil {
			keys[i] = ignoreCase(item, cs)
			continue
		}
		var key pyval.Tuple
		for _, p := range paths {
			kv, err := r.getPath(item, p)
			if err != nil {
				return nil, err
			}
			key = append(key, ignoreCase(kv, cs))
		}
		if len(key) == 1 {
			keys[i] = key[0]
		} else {
			keys[i] = key
		}
	}
	if err := sortItems(items, keys, pyval.Truthy(a[0])); err != nil {
		return nil, err
	}
	return &pyval.List{Items: items}, nil
}

func filterDictsort(_ *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("dictsort", args, kwargs, []string{"case_sensitive", "by", "reverse"}, false, "key", false)
	if err != nil {
		return nil, err
	}
	if u, ok := v.(*Undefined); ok {
		return nil, u.fail()
	}
	d, ok := v.(*pyval.Dict)
	if !ok {
		return nil, pyval.Errorf("AttributeError", "'%s' object has no attribute 'items'", pyval.QualName(v))
	}
	pos := 0
	switch pyval.Str(a[1]) {
	case "key":
	case "value":
		pos = 1
	default:
		return nil, pyval.Errorf("FilterArgumentError", "You can only sort by either \"key\" or \"value\"")
	}
	items := make([]any, d.Len())
	keys := make([]any, d.Len())
	for i := range items {
		k, val := d.At(i)
		items[i] = pyval.Tuple{k, val}
		keys[i] = ignoreCase(items[i].(pyval.Tuple)[pos], pyval.Truthy(a[0]))
	}
	if err := sortItems(items, keys, pyval.Truthy(a[2])); err != nil {
		return nil, err
	}
	return &pyval.List{Items: items}, nil
}

func filterUnique(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("unique", args, kwargs, []string{"case_sensitive", "attribute"}, false, nil)
	if err != nil {
		return nil, err
	}
	items, err := r.ToSlice(v)
	if err != nil {
		return nil, err
	}
	var path []any
	if a[1] != nil {
		path = attrPath(a[1])
	}
	seen, _ := pyval.NewSet()
	var out []any
	for _, item := range items {
		key := item
		if path != nil {
			if key, err = r.getPath(item, path); err != nil {
				return nil, err
			}
		}
		key = ignoreCase(key, pyval.Truthy(a[0]))
		if _, err := pyval.Key(key); err != nil {
			return nil, err
		}
		if !seen.Has(key) {
			_ = seen.Add(key)
			out = append(out, item)
		}
	}
	return newGenerator("do_unique", out), nil
}

func (r *Renderer) minMax(name string, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind(name, args, kwargs, []string{"case_sensitive", "attribute"}, false, nil)
	if err != nil {
		return nil, err
	}
	items, err := r.ToSlice(v)
	if err != nil {
		return nil, err
	}
	if len(items) == 0 {
		return &Undefined{Hint: "No aggregated item, sequence was empty.", logHook: r.Log, strict: r.isStrict(), cls: r.env.UndefinedClass}, nil
	}
	var path []any
	if a[1] != nil {
		path = attrPath(a[1])
	}
	best, bestKey := items[0], any(nil)
	for i, item := range items {
		key := item
		if path != nil {
			if key, err = r.getPath(item, path); err != nil {
				return nil, err
			}
		}
		key = ignoreCase(key, pyval.Truthy(a[0]))
		if i == 0 {
			bestKey = key
			continue
		}
		x, y := key, bestKey
		if name == "max" {
			x, y = y, x
		}
		less, err := pyval.Less(x, y)
		if err != nil {
			return nil, err
		}
		if less {
			best, bestKey = item, key
		}
	}
	return best, nil
}

func filterGroupby(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("groupby", args, kwargs, []string{"attribute", "default", "case_sensitive"}, pyval.Required, nil, false)
	if err != nil {
		return nil, err
	}
	src, err := r.ToSlice(v)
	if err != nil {
		return nil, err
	}
	items := append([]any(nil), src...)
	cs := pyval.Truthy(a[2])
	path := attrPath(a[0])
	raw := make([]any, len(items))
	keys := make([]any, len(items))
	for i, item := range items {
		k, err := r.getPath(item, path)
		if err != nil {
			return nil, err
		}
		if _, undef := k.(*Undefined); undef && a[1] != nil {
			k = a[1]
		}
		raw[i] = k
		keys[i] = ignoreCase(k, cs)
	}
	type pair struct{ item, raw, key any }
	pairs := make([]any, len(items))
	for i := range items {
		pairs[i] = pair{items[i], raw[i], keys[i]}
	}
	if err := sortItems(pairs, keys, false); err != nil {
		return nil, err
	}
	var out []any
	for i := 0; i < len(pairs); {
		p := pairs[i].(pair)
		group := []any{p.item}
		j := i + 1
		for ; j < len(pairs) && pyval.Equal(pairs[j].(pair).key, p.key); j++ {
			group = append(group, pairs[j].(pair).item)
		}
		grouper := p.key
		if !cs {
			grouper = p.raw
		}
		out = append(out, pyval.NewNamedTuple([]string{"grouper", "list"}, grouper, &pyval.List{Items: group}))
		i = j
	}
	return &pyval.List{Items: out}, nil
}

func filterMap(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	items, err := r.ToSlice(v)
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		var attribute, def any
		for _, k := range kwargs {
			switch k.Name {
			case "attribute":
				attribute = k.Value
			case "default":
				def = k.Value
			default:
				return nil, pyval.Errorf("FilterArgumentError", "Unexpected keyword argument %s", pyval.Repr(k.Name))
			}
		}
		if attribute == nil {
			return nil, pyval.Errorf("FilterArgumentError", "map requires a filter argument")
		}
		out, err := r.mapAttribute(items, attribute, def)
		return newGenerator("do_map", out), err
	}
	name, ok := args[0].(string)
	if !ok {
		return nil, pyval.Errorf("FilterArgumentError", "map requires a filter argument")
	}
	out := make([]any, len(items))
	for i, item := range items {
		if out[i], err = r.Filter(name, item, args[1:], kwargs); err != nil {
			return nil, err
		}
	}
	return newGenerator("do_map", out), nil
}

func selectFilter(reject, byAttr bool) FilterFunc {
	return func(r *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
		// "if value: for item in value"
		var items []any
		ok, err := r.Truthy(v)
		if ok {
			items, err = r.iterSlice(v)
		}
		if err != nil {
			return nil, err
		}
		var path []any
		if byAttr {
			if len(args) == 0 {
				return nil, pyval.TypeError("Missing parameter for attribute name")
			}
			path = attrPath(args[0])
			args = args[1:]
		}
		test := func(x any) (bool, error) { return r.Truthy(x) }
		if len(args) > 0 {
			name, ok := args[0].(string)
			if !ok {
				return nil, pyval.TypeError("test name must be a string")
			}
			rest := args[1:]
			test = func(x any) (bool, error) { return r.Test(name, x, rest, kwargs) }
		}
		var out []any
		for _, item := range items {
			x := item
			if path != nil {
				if x, err = r.getPath(item, path); err != nil {
					return nil, err
				}
			}
			ok, err := test(x)
			if err != nil {
				return nil, err
			}
			if ok != reject {
				out = append(out, item)
			}
		}
		return newGenerator("select_or_reject", out), nil
	}
}

func filterToJSON(_ *Renderer, v any, args []any, kwargs []pyval.Kwarg) (any, error) {
	a, err := bind("tojson", args, kwargs, []string{"indent"}, nil)
	if err != nil {
		return nil, err
	}
	indent := -1
	if a[0] != nil {
		indent, _ = pyval.AsIndex(a[0])
		if indent > maxToJSONIndent {
			return nil, pyval.Errorf("MemoryError", "indent too large")
		}
	}
	s, err := pyval.JSONDumps(v, pyval.JSONOptions{SortKeys: true, Indent: indent, EnsureASCII: true})
	if err != nil {
		return nil, err
	}
	return jsonHTMLEscaper.Replace(s), nil
}

func isBool(v any) bool { _, ok := v.(bool); return ok }

// roundInt implements round(int, ndigits): ints stay ints, rounding half to
// even for negative ndigits.
func roundInt(v any, ndigits int) (any, error) {
	i, _ := pyval.Pos(v)
	if ndigits >= 0 {
		return i, nil
	}
	mag := uint64(0) - uint64(ndigits)
	var bitLen int
	switch x := i.(type) {
	case int64:
		if x == 0 {
			return int64(0), nil
		}
		u := uint64(x)
		if x < 0 {
			u = uint64(0) - u
		}
		bitLen = bits.Len64(u)
	case *big.Int:
		if x.Sign() == 0 {
			return int64(0), nil
		}
		bitLen = x.BitLen()
	}
	if mag > uint64(bitLen/3+2) {
		return int64(0), nil
	}
	pow := new(big.Int).Exp(big.NewInt(10), new(big.Int).SetUint64(mag), nil)
	q, err := pyval.Binary("//", i, pyval.NormInt(pow))
	if err != nil {
		return nil, err
	}
	rem, _ := pyval.Binary("-", i, mustMul(q, pow))
	twice, _ := pyval.Binary("*", rem, int64(2))
	c, _, _ := pyval.Compare(">", twice, pyval.NormInt(pow))
	odd, _ := pyval.Binary("%", q, int64(2))
	if c > 0 || (c == 0 && pyval.Equal(odd, int64(1))) {
		q, _ = pyval.Binary("+", q, int64(1))
	}
	return mustMul(q, pow), nil
}

func mustMul(q any, pow *big.Int) any {
	v, _ := pyval.Binary("*", q, pyval.NormInt(pow))
	return v
}
