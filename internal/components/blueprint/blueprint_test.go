package blueprint_test

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/compat"
	automationcomp "github.com/gonzalop/hago/internal/components/automation"
	"github.com/gonzalop/hago/internal/components/blueprint"
	scriptcomp "github.com/gonzalop/hago/internal/components/script"
	templatecomp "github.com/gonzalop/hago/internal/components/template"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestDefaultBlueprintsPopulateAndValidate(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: func(time.Duration, func()) func() bool { return func() bool { return true } }}})
	_ = reg.Load()
	m := entity.NewManager(h, reg, entity.Options{Log: slog.New(slog.DiscardHandler), Translator: func(string, string, string) map[string]string { return nil }})

	cfg := &config.Config{Dir: dir, Data: pyval.NewDict()}
	load := func() (*config.Config, error) { return cfg, nil }
	ctx := context.Background()

	if _, err := automationcomp.Setup(ctx, automationcomp.Options{Entities: m, Issues: reg.Issues, Config: cfg, Load: load}); err != nil {
		t.Fatal(err)
	}
	if _, err := scriptcomp.Setup(ctx, scriptcomp.Options{Entities: m, Issues: reg.Issues, Config: cfg, Load: load}); err != nil {
		t.Fatal(err)
	}
	if _, err := templatecomp.Setup(ctx, templatecomp.Options{Entities: m, Config: cfg, Load: load}); err != nil {
		t.Fatal(err)
	}

	want := map[string][]string{
		"automation": {"homeassistant/motion_light.yaml", "homeassistant/notify_leaving_zone.yaml"},
		"script":     {"homeassistant/confirmable_notification.yaml"},
		"template":   {"homeassistant/inverted_binary_sensor.yaml"},
	}
	bpReg := blueprint.ForHass(h)
	for dom, paths := range want {
		db := bpReg.Domain(dom)
		if db == nil {
			t.Fatalf("missing DomainBlueprints for %s", dom)
		}
		got := db.GetBlueprints()
		for _, p := range paths {
			e, ok := got[p]
			if !ok {
				t.Errorf("%s: missing populated blueprint %s", dom, p)
				continue
			}
			if e.Err != nil {
				t.Errorf("%s/%s: error %v", dom, p, e.Err)
			}
			if _, err := os.Stat(filepath.Join(dir, "blueprints", dom, p)); err != nil {
				t.Errorf("%s/%s stat: %v", dom, p, err)
			}
		}
	}
}

func TestCheckConfigTemplateBlueprint(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, content string) {
		p := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("blueprints/template/local/valid.yaml", `
blueprint:
  name: Good
  domain: template
  input:
    src:
sensor:
  state: !input src
`)
	write("configuration.yaml", `
template:
  - use_blueprint:
      path: local/valid.yaml
      input:
        src: "{{ 1 + 1 }}"
    name: Good BP Sensor
  - use_blueprint:
      path: local/missing.yaml
    name: Missing BP Sensor
`)
	r := checkconfig.Check(dir, slog.New(slog.DiscardHandler))
	if len(r.Errors) != 0 {
		t.Fatalf("unexpected errors: %+v", r.Errors)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0].Message, "Unable to find local/missing.yaml") {
		t.Fatalf("warnings = %+v, want single Unable to find local/missing.yaml warning", r.Warnings)
	}
}

func TestWSRequiresAdmin(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: func(time.Duration, func()) func() bool { return func() bool { return true } }}})
	_ = reg.Load()
	m := entity.NewManager(h, reg, entity.Options{Log: slog.New(slog.DiscardHandler), Translator: func(string, string, string) map[string]string { return nil }})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := am.CreateUser("Owner", []string{auth.GroupIDAdmin}, nil); err != nil {
		t.Fatal(err)
	}
	user, err := am.CreateUser("NonAdmin", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	sc, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	ws, err := wsapi.Setup(h, wsapi.Options{
		Auth:     am,
		HTTP:     httpapi.NewServer(h, sc, httpapi.Options{}),
		Config:   coreconfig.New(h, coreconfig.Options{}),
		Entities: m,
		Log:      h.Log,
	})
	if err != nil {
		t.Fatal(err)
	}
	blueprint.Setup(h, ws)

	var got []string
	lc := ws.LocalConn(user, func(b []byte) { got = append(got, string(b)) })
	lc.Handle(pyval.DictOf("id", int64(1), "type", "blueprint/list", "domain", "automation"))
	h.BlockTillDone()
	if len(got) != 1 || !strings.Contains(got[0], `"unauthorized"`) {
		t.Fatalf("non-admin blueprint/list = %v, want unauthorized", got)
	}
}
