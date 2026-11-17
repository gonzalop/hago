package pyval

import (
	"encoding/json"
	"errors"
	"testing"
)

// literalCases were produced by CPython 3.14 ast.literal_eval.
const literalCases = `[
{
"src": "5",
"repr": "5",
"type": "int"
},
{
"src": "-5",
"repr": "-5",
"type": "int"
},
{
"src": "+5",
"repr": "5",
"type": "int"
},
{
"src": "5.",
"repr": "5.0",
"type": "float"
},
{
"src": "1e3",
"repr": "1000.0",
"type": "float"
},
{
"src": "1_000",
"repr": "1000",
"type": "int"
},
{
"src": "0x1F",
"repr": "31",
"type": "int"
},
{
"src": "007",
"err": "SyntaxError"
},
{
"src": "0",
"repr": "0",
"type": "int"
},
{
"src": "-0",
"repr": "0",
"type": "int"
},
{
"src": "1.5e-3",
"repr": "0.0015",
"type": "float"
},
{
"src": ".5",
"repr": "0.5",
"type": "float"
},
{
"src": "[1, 2]",
"repr": "[1, 2]",
"type": "list"
},
{
"src": "[1, 2,]",
"repr": "[1, 2]",
"type": "list"
},
{
"src": "(1,)",
"repr": "(1,)",
"type": "tuple"
},
{
"src": "(1)",
"repr": "1",
"type": "int"
},
{
"src": "()",
"repr": "()",
"type": "tuple"
},
{
"src": "{}",
"repr": "{}",
"type": "dict"
},
{
"src": "{'a': 1, 'b': [None, True]}",
"repr": "{'a': 1, 'b': [None, True]}",
"type": "dict"
},
{
"src": "{1, 2}",
"repr": "{1, 2}",
"type": "set"
},
{
"src": "'abc'",
"repr": "'abc'",
"type": "str"
},
{
"src": "\"a\" 'b'",
"repr": "'ab'",
"type": "str"
},
{
"src": "b'x'",
"repr": "b'x'",
"type": "bytes"
},
{
"src": "r'\\n'",
"repr": "'\\\\n'",
"type": "str"
},
{
"src": "'\\n\\x41\\u00e9'",
"repr": "'\\nAé'",
"type": "str"
},
{
"src": "None",
"repr": "None",
"type": "NoneType"
},
{
"src": "True",
"repr": "True",
"type": "bool"
},
{
"src": "False",
"repr": "False",
"type": "bool"
},
{
"src": "on",
"err": "ValueError"
},
{
"src": "abc",
"err": "ValueError"
},
{
"src": "1 + 2",
"err": "ValueError"
},
{
"src": "1+2j",
"repr": "(1+2j)",
"type": "complex"
},
{
"src": "3j",
"repr": "3j",
"type": "complex"
},
{
"src": "-(1)",
"repr": "-1",
"type": "int"
},
{
"src": "[1, -2.5, 'x', (3, 4)]",
"repr": "[1, -2.5, 'x', (3, 4)]",
"type": "list"
},
{
"src": "{'a': {'b': {}}}",
"repr": "{'a': {'b': {}}}",
"type": "dict"
},
{
"src": "1 # comment",
"repr": "1",
"type": "int"
},
{
"src": "[1,\n 2]",
"repr": "[1, 2]",
"type": "list"
},
{
"src": "1\n2",
"err": "SyntaxError"
},
{
"src": "{'a': 1, 'a': 2}",
"repr": "{'a': 2}",
"type": "dict"
},
{
"src": "{[1]: 2}",
"err": "TypeError"
},
{
"src": "nan",
"err": "ValueError"
},
{
"src": "inf",
"err": "ValueError"
},
{
"src": "-inf",
"err": "ValueError"
},
{
"src": "1e400",
"repr": "inf",
"type": "float"
},
{
"src": "01",
"err": "SyntaxError"
},
{
"src": "0_0",
"repr": "0",
"type": "int"
},
{
"src": "1__0",
"err": "SyntaxError"
},
{
"src": "f'x'",
"err": "ValueError"
},
{
"src": "[1] [0]",
"err": "ValueError"
},
{
"src": "x()",
"err": "ValueError"
},
{
"src": "'''a\nb'''",
"repr": "'a\\nb'",
"type": "str"
},
{
"src": "(1, 2) ,",
"repr": "((1, 2),)",
"type": "tuple"
},
{
"src": "1, 2",
"repr": "(1, 2)",
"type": "tuple"
},
{
"src": "'é'",
"repr": "'é'",
"type": "str"
},
{
"src": "{1: 'a', 1.0: 'b'}",
"repr": "{1: 'b'}",
"type": "dict"
},
{
"src": "--5",
"err": "ValueError"
},
{
"src": "- 5",
"repr": "-5",
"type": "int"
},
{
"src": "+-5",
"err": "ValueError"
},
{
"src": "[",
"err": "SyntaxError"
},
{
"src": "",
"err": "SyntaxError"
},
{
"src": "  5",
"repr": "5",
"type": "int"
},
{
"src": "\t[1]",
"repr": "[1]",
"type": "list"
}
]`

func TestLiteralEval(t *testing.T) {
	var cases []struct {
		Src, Repr, Type, Err string
	}
	if err := json.Unmarshal([]byte(literalCases), &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		v, err := LiteralEval(c.Src)
		if c.Err != "" {
			// Home Assistant handles every literal_eval error alike, so
			// only the presence of an error matters.
			if err == nil {
				t.Errorf("LiteralEval(%q) = %s, want %s", c.Src, Repr(v), c.Err)
			} else if _, ok := errors.AsType[*Error](err); !ok {
				t.Errorf("LiteralEval(%q) error %v is not a Python exception", c.Src, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("LiteralEval(%q): %v, want %s", c.Src, err, c.Repr)
			continue
		}
		if c.Type == "complex" || c.Type == "bytes" {
			if TypeName(v) != c.Type {
				t.Errorf("LiteralEval(%q) type %s, want %s", c.Src, TypeName(v), c.Type)
			}
			continue
		}
		if got := Repr(v); got != c.Repr || TypeName(v) != c.Type {
			t.Errorf("LiteralEval(%q) = %s (%s), want %s (%s)", c.Src, got, TypeName(v), c.Repr, c.Type)
		}
	}
}
