package group

import (
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/config"
)

// TestConfigErrors compares the logged errors with HA's
// format_schema_error for the same configuration.yaml.
func TestConfigErrors(t *testing.T) {
	cases := []struct{ yaml, want string }{
		{"group:\n  g: 5\n", "Invalid config for 'group' at configuration.yaml, line 2: Entity IDs must be a string or a list for dictionary value 'group->g->entities', got None, please check the docs at https://www.home-assistant.io/integrations/group"},
		{"group:\n  g:\n    entities: light.a\n    icon: foo\n", "Invalid config for 'group' at configuration.yaml, line 4: Icons should be specified in the form \"prefix:name\" for dictionary value 'group->g->icon', got 'foo', please check the docs at https://www.home-assistant.io/integrations/group"},
		{"group:\n  g:\n    entities: [light.a, nope]\n", "Invalid config for 'group' at configuration.yaml, line 3: Entity ID nope is an invalid entity ID for dictionary value 'group->g->entities', got ['light.a', 'nope'], please check the docs at https://www.home-assistant.io/integrations/group"},
		{"group:\n  g:\n    entities: light.a\n    nmae: x\n", "Invalid config for 'group' at configuration.yaml, line 4: 'nmae' is an invalid option for 'group' (did you mean 'name'?), check: group->g->nmae, please check the docs at https://www.home-assistant.io/integrations/group"},
		{"group:\n  g:\n    all: maybe\n    name: [1]\n", "Invalid config for 'group' at configuration.yaml, line 3: invalid boolean value maybe for dictionary value 'group->g->all', got 'maybe', please check the docs at https://www.home-assistant.io/integrations/group\nInvalid config for 'group' at configuration.yaml, line 4: value should be a string for dictionary value 'group->g->name', got [1], please check the docs at https://www.home-assistant.io/integrations/group"},
		{"group:\n  - a\n", "Invalid config for 'group' at configuration.yaml, line 1: expected a mapping for dictionary value 'group', got ['a'], please check the docs at https://www.home-assistant.io/integrations/group"},
		{"group: hello\n", "Invalid config for 'group' at configuration.yaml, line 1: expected a mapping for dictionary value 'group', got 'hello', please check the docs at https://www.home-assistant.io/integrations/group"},
		{"group:\n  g:\n    entities:\n      - light.a\n      - 12\n", "Invalid config for 'group' at configuration.yaml, line 3: Entity ID 12 is an invalid entity ID for dictionary value 'group->g->entities', got ['light.a', 12], please check the docs at https://www.home-assistant.io/integrations/group"},
	}
	for _, c := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, config.YAMLFile), []byte(c.yaml), 0o600); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		log := slog.New(slog.NewTextHandler(&b, &slog.HandlerOptions{ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey || a.Key == slog.LevelKey {
				return slog.Attr{}
			}
			return a
		}}))
		cfg, err := config.Load(dir, log)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := cfg.Process(log, Domain, configSchema); ok {
			t.Errorf("%q: valid", c.yaml)
			continue
		}
		var got string
		for l := range strings.SplitSeq(strings.TrimSpace(b.String()), "\n") {
			if m, ok := strings.CutPrefix(l, "msg="); ok {
				if u, err := strconv.Unquote(m); err == nil {
					m = u
				}
				got = m
			}
		}
		if got != c.want {
			t.Errorf("%q:\n got %s\nwant %s", c.yaml, got, c.want)
		}
	}
}
