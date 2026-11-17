package template

import (
	"bufio"
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

// errKind maps a render error to the Python exception class name.
func errKind(err error) (kind, msg string) {
	if se, ok := errors.AsType[*SyntaxError](err); ok {
		return "TemplateSyntaxError", se.Msg
	}
	if pe, ok := errors.AsType[*pyval.Error](err); ok {
		return pe.Kind, pe.Msg
	}
	return "?", err.Error()
}

// TestJinjaCorpus replays testdata/jinja, produced by real Jinja2 configured
// like Home Assistant (see tools/golden/jinja_corpus.py).
func TestJinjaCorpus(t *testing.T) {
	vars := map[int]map[string]any{}
	readLines(t, "../../testdata/jinja/corpus.jsonl", func(lineno int, line string) {
		if strings.HasPrefix(line, "//") {
			return
		}
		v, err := pyval.FromJSON([]byte(line))
		if err != nil {
			t.Fatalf("corpus line %d: %v", lineno, err)
		}
		m := map[string]any{}
		if vd, ok := v.(*pyval.Dict).GetStr("v"); ok {
			d := vd.(*pyval.Dict)
			for i := range d.Len() {
				k, val := d.At(i)
				m[k.(string)] = val
			}
		}
		vars[lineno] = m
	})
	env := NewEnv()
	sources := map[string]string{
		"macros.jinja": "{% macro hi(n) %}hi {{ n }}{% endmacro %}{% set answer = 42 %}{% set _private = 1 %}",
		"part.jinja":   "[{{ x | default('nox') }}]",
	}
	env.Loader = func(name string) (string, bool) { s, ok := sources[name]; return s, ok }
	pass, total := 0, 0
	readLines(t, "../../testdata/jinja/expected.jsonl", func(_ int, line string) {
		var c struct {
			Line int
			T    string
			Out  *string
			Err  string
			Msg  string
		}
		if err := json.Unmarshal([]byte(line), &c); err != nil {
			t.Fatal(err)
		}
		total++
		got, err := render(env, c.T, vars[c.Line])
		if c.Out != nil {
			// Object addresses in reprs are not reproducible.
			stripped := addrRe.ReplaceAllString(*c.Out, ">")
			c.Out = &stripped
		}
		switch {
		case c.Out != nil && err != nil:
			t.Errorf("line %d: %s\n  want %q\n  got error %v", c.Line, c.T, *c.Out, err)
		case c.Out != nil && got != *c.Out:
			t.Errorf("line %d: %s\n  want %q\n   got %q", c.Line, c.T, *c.Out, got)
		case c.Out == nil && err == nil:
			t.Errorf("line %d: %s\n  want %s: %s\n   got %q", c.Line, c.T, c.Err, c.Msg, got)
		case c.Out == nil:
			if kind, msg := errKind(err); kind != c.Err || (kind != "TemplateSyntaxError" && msg != c.Msg) {
				t.Errorf("line %d: %s\n  want %s: %s\n   got %s: %s", c.Line, c.T, c.Err, c.Msg, kind, msg)
			} else {
				pass++
			}
		default:
			pass++
		}
	})
	t.Logf("%d/%d cases match Jinja2", pass, total)
}

var addrRe = regexp.MustCompile(` at 0x[0-9a-f]+>`)

func render(env *Env, src string, vars map[string]any) (string, error) {
	tpl, err := env.Compile(src)
	if err != nil {
		return "", err
	}
	return tpl.Render(vars, nil)
}

func readLines(t *testing.T, path string, fn func(lineno int, line string)) {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for n := 1; sc.Scan(); n++ {
		if strings.TrimSpace(sc.Text()) != "" {
			fn(n, sc.Text())
		}
	}
}
