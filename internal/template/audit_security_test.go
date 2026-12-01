package template

import (
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

func TestAuditSecurityFiltersAndRecursion(t *testing.T) {
	env := NewEnv()

	t.Run("attr_blocks_mutating_method", func(t *testing.T) {
		d := pyval.DictOf("k", "v")
		tmpl, err := env.Compile(`{{ (d|attr('clear'))() }}`)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tmpl.Render(map[string]any{"d": d}, nil); err == nil {
			t.Fatal("expected error calling mutating method via attr filter")
		}
		if d.Len() != 1 {
			t.Fatalf("dict was mutated: len=%d, want 1", d.Len())
		}
	})

	errorCases := []struct {
		name string
		src  string
	}{
		{"wordwrap_neg", `{{ "a"|wordwrap(-1) }}`},
		{"wordwrap_zero", `{{ "a"|wordwrap(0) }}`},
		{"tojson_huge_indent", `{{ {"a": 1}|tojson(1000000000) }}`},
		{"batch_huge_pad", `{{ [1]|batch(1000000000, 0)|list }}`},
		{"slice_huge_count", `{{ [1]|slice(1000000000)|list }}`},
		{"replace_amp", `{{ ("a"*10000)|replace("a", "b"*10000) }}`},
		{"join_amp", `{{ (["a"*10000]*2000)|join }}`},
		{"indent_amp", `{{ ("\n"*10000)|indent(2000, blank=true) }}`},
	}
	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := env.Compile(tc.src)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tmpl.Render(nil, nil); err == nil {
				t.Fatalf("%s: expected error, got nil", tc.name)
			}
		})
	}

	t.Run("flatten_recursion_limit", func(t *testing.T) {
		var nested any = pyval.NewList(int64(1))
		for range maxCallDepth + 10 {
			nested = pyval.NewList(nested)
		}
		if _, err := flatten(nested, -1); err == nil || !strings.Contains(err.Error(), "RecursionError") {
			t.Fatalf("expected RecursionError, got %v", err)
		}
	})

	t.Run("deepCopy_recursion_limit", func(t *testing.T) {
		var nested any = pyval.NewList(int64(1))
		for range maxCallDepth + 10 {
			nested = pyval.NewList(nested)
		}
		if _, err := deepCopy(nested, 0); err == nil || !strings.Contains(err.Error(), "RecursionError") {
			t.Fatalf("expected RecursionError, got %v", err)
		}
	})

	t.Run("combine_recursion_limit", func(t *testing.T) {
		mkNested := func(val int64) *pyval.Dict {
			d := pyval.DictOf("leaf", val)
			for range maxCallDepth + 10 {
				d = pyval.DictOf("k", d)
			}
			return d
		}
		if _, err := combine([]any{mkNested(1), mkNested(2)}, true); err == nil || !strings.Contains(err.Error(), "RecursionError") {
			t.Fatalf("expected RecursionError, got %v", err)
		}
	})
}
