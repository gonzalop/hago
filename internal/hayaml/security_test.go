package hayaml

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

func TestUntrustedLoaderDisablesIncludesAndEnvVar(t *testing.T) {
	t.Setenv("HAGO_TEST_SECRET_ENV", "supersecret")

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.yaml")
	if err := os.WriteFile(outsideFile, []byte("key: leaked\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		yaml string
	}{
		{"include", "a: !include " + outsideFile + "\n"},
		{"include_dir_list", "a: !include_dir_list " + outsideDir + "\n"},
		{"env_var", "a: !env_var HAGO_TEST_SECRET_ENV\n"},
		{"secret", "a: !secret foo\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v, err := (&Loader{}).Parse("<yaml>", []byte(tc.yaml))
			if err == nil {
				t.Fatalf("expected error for %s, got value %+v", tc.name, v)
			}
			if !strings.Contains(err.Error(), "not supported") {
				t.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
		})
	}
}

func TestConfigDirIncludeContainmentAndCycleDetection(t *testing.T) {
	base := t.TempDir()
	cfgDir := filepath.Join(base, "config")
	if err := os.MkdirAll(filepath.Join(cfgDir, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}

	outsideFile := filepath.Join(base, "outside.yaml")
	if err := os.WriteFile(outsideFile, []byte("secret: leaked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(base, "secrets.yaml"), []byte("top: leaked\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "ok.yaml"), []byte("val: 42\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(cfgDir, "escape.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "dir", "good.yaml"), []byte("x: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(cfgDir, "dir", "bad.yaml")); err != nil {
		t.Fatal(err)
	}

	t.Run("rejects absolute include outside configDir", func(t *testing.T) {
		p := filepath.Join(cfgDir, "abs.yaml")
		if err := os.WriteFile(p, []byte("a: !include "+outsideFile+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := (&Loader{ConfigDir: cfgDir}).LoadFile(p); err == nil {
			t.Fatal("expected error for absolute include outside configDir")
		}
	})

	t.Run("rejects relative traversal outside configDir", func(t *testing.T) {
		p := filepath.Join(cfgDir, "rel.yaml")
		if err := os.WriteFile(p, []byte("a: !include ../outside.yaml\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := (&Loader{ConfigDir: cfgDir}).LoadFile(p); err == nil {
			t.Fatal("expected error for ../ include outside configDir")
		}
	})

	t.Run("rejects symlink escaping configDir", func(t *testing.T) {
		p := filepath.Join(cfgDir, "sym.yaml")
		if err := os.WriteFile(p, []byte("a: !include escape.yaml\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := (&Loader{ConfigDir: cfgDir}).LoadFile(p); err == nil {
			t.Fatal("expected error for symlink escaping configDir")
		}
	})

	t.Run("include_dir skips symlinks escaping configDir", func(t *testing.T) {
		p := filepath.Join(cfgDir, "dirtest.yaml")
		if err := os.WriteFile(p, []byte("items: !include_dir_named dir\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		v, err := (&Loader{ConfigDir: cfgDir}).LoadFile(p)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		items := v.Get("items")
		if items == nil || items.Get("good") == nil {
			t.Fatalf("expected good.yaml to be loaded, got %+v", v)
		}
		if items.Get("bad") != nil {
			t.Fatalf("expected escaping symlink bad.yaml to be skipped, got %+v", items)
		}
	})

	t.Run("rejects circular include", func(t *testing.T) {
		a := filepath.Join(cfgDir, "cycle_a.yaml")
		b := filepath.Join(cfgDir, "cycle_b.yaml")
		if err := os.WriteFile(a, []byte("b: !include cycle_b.yaml\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(b, []byte("a: !include cycle_a.yaml\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := (&Loader{ConfigDir: cfgDir}).LoadFile(a)
		if err == nil || !strings.Contains(err.Error(), "Circular include") {
			t.Fatalf("expected circular include error, got %v", err)
		}
	})

	t.Run("secret does not escape configDir via uncleaned path", func(t *testing.T) {
		uncleaned := cfgDir + "/sub/../../foo.yaml"
		if _, err := (&Loader{ConfigDir: cfgDir}).Parse(uncleaned, []byte("x: !secret top\n")); err == nil {
			t.Fatal("expected error reading secret outside configDir")
		}
	})

	t.Run("allows normal in-tree include and env_var", func(t *testing.T) {
		t.Setenv("HAGO_TEST_OK_ENV", "hello")
		p := filepath.Join(cfgDir, "good.yaml")
		if err := os.WriteFile(p, []byte("inc: !include ok.yaml\nenv: !env_var HAGO_TEST_OK_ENV\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		v, err := (&Loader{ConfigDir: cfgDir}).LoadFile(p)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if v.Get("env") == nil || v.Get("env").S != "hello" {
			t.Fatalf("unexpected env value: %+v", v.Get("env"))
		}
	})
}

func TestYAMLBillionLaughsGuards(t *testing.T) {
	t.Run("rejects exponential merge key expansion", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("m0: &m0 {k0: 1}\n")
		for i := 1; i <= 25; i++ {
			fmt.Fprintf(&sb, "m%d: &m%d {<<: [*m%d, *m%d], k%d: %d}\n", i, i, i-1, i-1, i, i)
		}
		_, err := (&Loader{}).Parse("bomb.yaml", []byte(sb.String()))
		if err == nil {
			t.Fatal("expected error for exponential merge key bomb, got nil")
		}
		if !strings.Contains(err.Error(), "merge key expansion exceeds maximum") {
			t.Fatalf("err = %v, want merge key expansion error", err)
		}
	})

	t.Run("rejects exponential alias expansion in Parse", func(t *testing.T) {
		var sb strings.Builder
		sb.WriteString("a0: &a0 [x, x]\n")
		for i := 1; i <= 25; i++ {
			fmt.Fprintf(&sb, "a%d: &a%d [*a%d, *a%d]\n", i, i, i-1, i-1)
		}
		_, err := (&Loader{}).Parse("alias_bomb.yaml", []byte(sb.String()))
		if err == nil {
			t.Fatal("expected error for exponential alias bomb, got nil")
		}
		if !strings.Contains(err.Error(), "alias expansion exceeds maximum") {
			t.Fatalf("err = %v, want alias expansion error", err)
		}
	})

	t.Run("bounds alias DAG in ExtractInputs, Substitute, FromPy, and Dump", func(t *testing.T) {
		var cur any = InputRef{Name: "x"}
		for range 25 {
			cur = &pyval.List{Items: []any{cur, cur}}
		}
		py := pyval.DictOf("root", cur)

		inputs := ExtractInputs(py)
		if !inputs["x"] || len(inputs) != 1 {
			t.Fatalf("ExtractInputs = %v, want {x: true}", inputs)
		}

		sub, err := Substitute(py, pyval.DictOf("x", "ok"))
		if err != nil {
			t.Fatalf("Substitute failed: %v", err)
		}

		val := FromPy(sub)
		if val == nil {
			t.Fatal("FromPy returned nil")
		}

		if _, err := Dump(val); err == nil {
			t.Fatal("Dump succeeded for exponential alias DAG; want node-count error")
		} else if !strings.Contains(err.Error(), "maximum node count") {
			t.Fatalf("Dump err = %v, want maximum node count error", err)
		}
	})
}
