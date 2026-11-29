package template

import (
	"strings"
	"testing"
	"time"
)

func TestRecursionLimits(t *testing.T) {
	env := NewEnv()

	cases := []struct {
		name string
		src  string
	}{
		{
			name: "recursive macro",
			src:  `{% macro f() %}{{ f() }}{% endmacro %}{{ f() }}`,
		},
		{
			name: "recursive for loop",
			src:  `{% for x in [1] recursive %}{{ loop([1]) }}{% endfor %}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := env.Compile(tc.src)
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			_, err = tmpl.Render(nil, nil)
			if err == nil {
				t.Fatalf("expected RecursionError, got nil")
			}
			if !strings.Contains(err.Error(), "RecursionError") {
				t.Fatalf("err = %v, want RecursionError", err)
			}
		})
	}
}

func TestParseDepthLimits(t *testing.T) {
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "nested parens",
			src:  "{{ " + strings.Repeat("(", 300) + "1" + strings.Repeat(")", 300) + " }}",
		},
		{
			name: "nested if blocks",
			src:  strings.Repeat("{% if 1 %}", 300) + "ok" + strings.Repeat("{% endif %}", 300),
		},
		{
			name: "chained not",
			src:  "{{ " + strings.Repeat("not ", 300) + "true }}",
		},
		{
			name: "chained unary minus",
			src:  "{{ " + strings.Repeat("-", 300) + "1 }}",
		},
		{
			name: "nested lists",
			src:  "{{ " + strings.Repeat("[", 300) + "1" + strings.Repeat("]", 300) + " }}",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse(tc.src)
			if err == nil {
				t.Fatalf("Parse succeeded for deeply nested %s; want SyntaxError", tc.name)
			}
			if !strings.Contains(err.Error(), "nesting depth") {
				t.Fatalf("err = %v, want nesting depth error", err)
			}
		})
	}
}

func TestAllocationAndOverflowGuards(t *testing.T) {
	env := NewEnv()

	errorCases := []struct {
		name    string
		src     string
		wantErr string
	}{
		{
			name:    "string repeat int overflow",
			src:     `{{ "ab" * 4611686018427387904 }}`,
			wantErr: "MemoryError",
		},
		{
			name:    "list repeat int overflow",
			src:     `{{ [1, 2] * 4611686018427387904 }}`,
			wantErr: "MemoryError",
		},
		{
			name:    "string concat cap",
			src:     `{% set s = "a" * 6000000 %}{{ s + s }}`,
			wantErr: "MemoryError",
		},
		{
			name:    "pow int64 overflow",
			src:     `{{ 2 ** 4611686018427387904 }}`,
			wantErr: "OverflowError",
		},
		{
			name:    "range len signed overflow",
			src:     `{{ range(-9223372036854775808, 9223372036854775807) }}`,
			wantErr: "OverflowError",
		},
		{
			name:    "range len negative step overflow",
			src:     `{{ range(9223372036854775807, -9223372036854775808, -1) }}`,
			wantErr: "OverflowError",
		},
		{
			name:    "str.format huge width",
			src:     `{{ "{:999999999}".format(1) }}`,
			wantErr: "MemoryError",
		},
		{
			name:    "percent format huge width",
			src:     `{{ "%999999999s" % "a" }}`,
			wantErr: "MemoryError",
		},
		{
			name:    "percent format huge precision",
			src:     `{{ "%.999999999d" % 1 }}`,
			wantErr: "MemoryError",
		},
		{
			name:    "zfill huge width",
			src:     `{{ "1".zfill(999999999) }}`,
			wantErr: "MemoryError",
		},
		{
			name:    "center method huge width",
			src:     `{{ "a".center(999999999) }}`,
			wantErr: "MemoryError",
		},
		{
			name:    "center filter huge width",
			src:     `{{ "a"|center(999999999) }}`,
			wantErr: "MemoryError",
		},
		{
			name:    "indent filter huge width",
			src:     `{{ "a"|indent(999999999) }}`,
			wantErr: "MemoryError",
		},
	}

	for _, tc := range errorCases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := env.Compile(tc.src)
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			_, err = tmpl.Render(nil, nil)
			if err == nil {
				t.Fatalf("expected %s, got nil", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want %s", err, tc.wantErr)
			}
		})
	}

	// Verify unit-magnitude bases still work in O(1) for huge exponents.
	for _, tc := range []struct {
		src  string
		want string
	}{
		{`{{ 1 ** 4611686018427387904 }}`, "1"},
		{`{{ (-1) ** 4611686018427387904 }}`, "1"},
		{`{{ (-1) ** 4611686018427387905 }}`, "-1"},
		{`{{ 0 ** 4611686018427387904 }}`, "0"},
	} {
		tmpl, err := env.Compile(tc.src)
		if err != nil {
			t.Fatalf("Compile(%q) failed: %v", tc.src, err)
		}
		got, err := tmpl.Render(nil, nil)
		if err != nil {
			t.Fatalf("Render(%q) failed: %v", tc.src, err)
		}
		if got != tc.want {
			t.Fatalf("Render(%q) = %q, want %q", tc.src, got, tc.want)
		}
	}
}

func TestEmptyLoopRespectsTimeout(t *testing.T) {
	env := NewEnv()
	cases := []struct {
		name string
		src  string
	}{
		{
			name: "nested empty for loops",
			src:  `{% for i in range(100000) %}{% for j in range(100000) %}{% endfor %}{% endfor %}`,
		},
		{
			name: "filtered for loop",
			src:  `{% for i in range(100000) %}{% for j in range(100000) if j > 100000 %}{% endfor %}{% endfor %}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpl, err := env.Compile(tc.src)
			if err != nil {
				t.Fatalf("Compile failed: %v", err)
			}
			start := time.Now()
			_, err = tmpl.Render(nil, func(r *Renderer) {
				r.deadline = time.Now().Add(50 * time.Millisecond)
			})
			elapsed := time.Since(start)
			if err == nil {
				t.Fatalf("expected TimeoutError, got nil")
			}
			if !strings.Contains(err.Error(), "TimeoutError") {
				t.Fatalf("err = %v, want TimeoutError", err)
			}
			if elapsed > 2*time.Second {
				t.Fatalf("timeout took too long: %v", elapsed)
			}
		})
	}
}
