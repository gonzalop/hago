package config

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

func load(t *testing.T, yaml string) (*Config, string, error) {
	t.Helper()
	dir := t.TempDir()
	if yaml != "" {
		if err := os.WriteFile(filepath.Join(dir, YAMLFile), []byte(yaml), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var b strings.Builder
	c, err := Load(dir, slog.New(slog.NewTextHandler(&b, nil)))
	return c, b.String(), err
}

func TestLoad(t *testing.T) {
	c, _, err := load(t, "")
	if err != nil || c.Data.Len() != 0 {
		t.Fatalf("missing file: %v %v", c, err)
	}
	if _, _, err := load(t, "- a\n"); err == nil ||
		err.Error() != "The configuration file configuration.yaml does not contain a dictionary" {
		t.Fatalf("list: %v", err)
	}
	c, logs, err := load(t, "group:\nfoo: []\n12: x\n\"hue \": 1\nsensor 2: {}\n")
	if err != nil {
		t.Fatal(err)
	}
	if got := pyval.Repr(c.Data); got != "{'group': {}, 'foo': {}, 'sensor 2': {}}" {
		t.Errorf("data = %s", got)
	}
	for _, want := range []string{`"Invalid domain '12'"`, `"Invalid domain 'hue ' at configuration.yaml, line 4"`} {
		if !strings.Contains(logs, want) {
			t.Errorf("logs lack %s:\n%s", want, logs)
		}
	}
}
