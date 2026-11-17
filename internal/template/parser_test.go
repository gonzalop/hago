package template

import (
	"fmt"
	"strings"
	"testing"
)

// dump renders an AST in a compact s-expression form for tests.
func dump(n any) string {
	switch n := n.(type) {
	case nil:
		return "_"
	case []Stmt:
		parts := make([]string, len(n))
		for i, s := range n {
			parts[i] = dump(s)
		}
		return strings.Join(parts, " ")
	case []Expr:
		parts := make([]string, len(n))
		for i, e := range n {
			parts[i] = dump(e)
		}
		return strings.Join(parts, " ")
	case *Data:
		return fmt.Sprintf("%q", n.Text)
	case *Output:
		return "(out " + dump(n.X) + ")"
	case *If:
		s := "(if " + dump(n.Test) + " [" + dump(n.Body) + "]"
		for _, e := range n.Elif {
			s += " elif " + dump(e.Test) + " [" + dump(e.Body) + "]"
		}
		if n.Else != nil {
			s += " else [" + dump(n.Else) + "]"
		}
		return s + ")"
	case *For:
		s := "(for " + dump(n.Target) + " in " + dump(n.Iter)
		if n.Test != nil {
			s += " if " + dump(n.Test)
		}
		if n.Recursive {
			s += " recursive"
		}
		s += " [" + dump(n.Body) + "]"
		if n.Else != nil {
			s += " else [" + dump(n.Else) + "]"
		}
		return s + ")"
	case *Set:
		return "(set " + dump(n.Target) + " " + dump(n.Value) + ")"
	case *SetBlock:
		return "(setblock " + dump(n.Target) + " " + dump(n.Filter) + " [" + dump(n.Body) + "])"
	case *Macro:
		return fmt.Sprintf("(macro %s %v [%s] [%s])", n.Name, n.Params, dump(n.Defaults), dump(n.Body))
	case *Const:
		return fmt.Sprintf("%#v", n.Value)
	case *Name:
		return n.Ident
	case *NSRef:
		return n.Name + "." + n.Attr
	case *Tuple:
		return "(tuple " + dump(n.Items) + ")"
	case *List:
		return "(list " + dump(n.Items) + ")"
	case *Dict:
		return "(dict " + dump(n.Keys) + " : " + dump(n.Values) + ")"
	case *Getattr:
		return "(. " + dump(n.X) + " " + n.Attr + ")"
	case *Getitem:
		return "([] " + dump(n.X) + " " + dump(n.Index) + ")"
	case *Slice:
		return "(slice " + dump(n.Start) + " " + dump(n.Stop) + " " + dump(n.Step) + ")"
	case *Call:
		s := "(call " + dump(n.Fn)
		if len(n.Args) > 0 {
			s += " " + dump(n.Args)
		}
		for _, k := range n.Kwargs {
			s += " " + k.Name + "=" + dump(k.Value)
		}
		return s + ")"
	case *Filter:
		s := "(| " + dump(n.X) + " " + n.Name
		if len(n.Args) > 0 {
			s += " " + dump(n.Args)
		}
		for _, k := range n.Kwargs {
			s += " " + k.Name + "=" + dump(k.Value)
		}
		return s + ")"
	case *Test:
		op := "is"
		if n.Negated {
			op = "isnot"
		}
		s := "(" + op + " " + dump(n.X) + " " + n.Name
		if len(n.Args) > 0 {
			s += " " + dump(n.Args)
		}
		return s + ")"
	case *Unary:
		return "(" + n.Op + " " + dump(n.X) + ")"
	case *Binary:
		return "(" + n.Op + " " + dump(n.L) + " " + dump(n.R) + ")"
	case *BoolOp:
		return "(" + n.Op + " " + dump(n.L) + " " + dump(n.R) + ")"
	case *Compare:
		s := "(cmp " + dump(n.X)
		for i, op := range n.Ops {
			s += " " + op + " " + dump(n.Exprs[i])
		}
		return s + ")"
	case *Concat:
		return "(~ " + dump(n.Items) + ")"
	case *CondExpr:
		return "(? " + dump(n.Test) + " " + dump(n.Then) + " " + dump(n.Else) + ")"
	case Expr, Stmt:
		return fmt.Sprintf("<%T>", n)
	}
	return fmt.Sprintf("<?%T>", n)
}

func TestParse(t *testing.T) {
	tests := []struct{ src, want string }{
		{"hello", `"hello"`},
		{"a {{ 1 }} b\n", `"a " (out 1) " b"`},
		{"a  {{- 1 -}}  b", `"a" (out 1) "b"`},
		{"{# c -#}  x", `"x"`},
		{"{% raw %}{{ x }}{% endraw %}", `"{{ x }}"`},
		{"{%- raw -%} {{ x }} {%- endraw -%} y", `"{{ x }}" "y"`},
		{"{{ 1 + 2 * 3 }}", `(out (+ 1 (* 2 3)))`},
		{"{{ 2 ** 3 ** 2 }}", `(out (** (** 2 3) 2))`},
		{"{{ -1|abs }}", `(out (| (- 1) abs))`},
		{"{{ -x.y }}", `(out (- (. x y)))`},
		{"{{ 1 ~ 'a' ~ 2 + 1 }}", `(out (+ (~ 1 "a" 2) 1))`},
		{"{{ a if b else c if d }}", `(out (? b a (? d c _)))`},
		{"{{ not a and b or c }}", `(out (or (and (not a) b) c))`},
		{"{{ 1 < x <= 3 not in y }}", `(out (cmp 1 < x <= 3 notin y))`},
		{"{{ x is not none and y is divisibleby 3 }}", `(out (and (isnot x none) (is y divisibleby 3)))`},
		{"{{ x is defined or y }}", `(out (or (is x defined) y))`},
		{"{{ states('a.b')|float(0)|round(1, 'floor') }}", `(out (| (| (call states "a.b") float 0) round 1 "floor"))`},
		{"{{ a.b[0].c['d'](1, k=2) }}", `(out (call ([] (. ([] (. a b) 0) c) "d") 1 k=2))`},
		{"{{ a.0 }}", `(out ([] a 0))`},
		{"{{ x[1:2], x[::2], x[:-1] }}", `(out (tuple ([] x (slice 1 2 _)) ([] x (slice _ _ 2)) ([] x (slice _ (- 1) _))))`},
		{"{{ {'a': {'b': 1}} }}", `(out (dict "a" : (dict "b" : 1)))`},
		{"{{ [1, 2.5, 1e3, 0x1F, 1_000, 'a' \"b\"] }}", `(out (list 1 2.5 1000 31 1000 "ab"))`},
		{"{{ () }}{{ (1,) }}{{ (1) }}", `(out (tuple )) (out (tuple 1)) (out 1)`},
		{"{{ 'a\\n\\'b\\q' }}", `(out "a\n'b\\q")`},
		{"{{ true }}{{ None }}", `(out true) (out <nil>)`},
		{"{{ x|selectattr('a', 'eq', 1)|map(attribute='b')|list }}", `(out (| (| (| x selectattr "a" "eq" 1) map attribute="b") list))`},
		{"{% if a %}x{% elif b %}y{% else %}z{% endif %}", `(if a ["x"] elif b ["y"] else ["z"])`},
		{"{% for k, v in d.items() if v recursive %}{{ k }}{% else %}e{% endfor %}", `(for (tuple k v) in (call (. d items)) if v recursive [(out k)] else ["e"])`},
		{"{% set ns.x = ns.x + 1 %}", `(set ns.x (+ (. ns x) 1))`},
		{"{% set a, b = 1, 2 %}", `(set (tuple a b) (tuple 1 2))`},
		{"{% set x | upper %}a{% endset %}", `(setblock x (| _ upper) ["a"])`},
		{"{% macro m(a, b=1) %}{{ a }}{% endmacro %}", `(macro m [a b] [1] [(out a)])`},
		{"{{ 99999999999999999999 }}", `(out 99999999999999999999)`},
	}
	for _, tt := range tests {
		body, err := Parse(tt.src)
		if err != nil {
			t.Errorf("Parse(%q): %v", tt.src, err)
			continue
		}
		if got := dump(body); got != tt.want {
			t.Errorf("Parse(%q)\n got %s\nwant %s", tt.src, got, tt.want)
		}
	}
}

func TestParseErrors(t *testing.T) {
	for _, src := range []string{
		"{{ 1 +", "{{ }}", "{% if x %}", "{% endif %}", "{% for x %}{% endfor %}",
		"{{ x is a is b }}", "{% set true = 1 %}", "{{ (1 }}", "{{ 'abc }}", "{% unknown %}",
		"{# never closed", "{{ f(a=1, 2) }}", "{% raw %}x", "{{ 1 ] }}", "{{ x. }}",
	} {
		if body, err := Parse(src); err == nil {
			t.Errorf("Parse(%q) succeeded: %s", src, dump(body))
		}
	}
}
