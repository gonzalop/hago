package template

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCustomTemplatesLoad(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, data string) {
		p := filepath.Join(dir, "custom_templates", rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var ct CustomTemplates
	if err := ct.Load(dir); err != nil {
		t.Fatalf("missing folder: %v", err)
	}
	write("test.jinja", "{% macro m() %}macro{% endmacro %}")
	write("inner/inner.jinja", "{% set v = 'inner' %}")
	write("notes.txt", "not a template")
	write("big.jinja", strings.Repeat("a", MaxCustomTemplateSize+1))
	if err := ct.Load(dir); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]bool{"test.jinja": true, "inner/inner.jinja": true, "notes.txt": false, "big.jinja": false} {
		if _, ok := ct.Get(name); ok != want {
			t.Errorf("Get(%q) = %v, want %v", name, ok, want)
		}
	}
	env := NewHAEnv()
	env.Loader = ct.Get
	got, _, err := env.RenderHA("{% import 'test.jinja' as t %}{% import 'inner/inner.jinja' as i %}{{ t.m() }} {{ i.v }}", nil, RenderOptions{})
	if err != nil || got != "macro inner" {
		t.Errorf("render = %v, %v", got, err)
	}
	write("bad.jinja", "\xff")
	if err := ct.Load(dir); err == nil {
		t.Error("invalid UTF-8 loaded")
	}
	if _, ok := ct.Get("test.jinja"); !ok {
		t.Error("failed load dropped the previous sources")
	}
}
