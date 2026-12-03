package automation

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/automation/script"
	"github.com/gonzalop/hago/internal/components/blueprint"
	"github.com/gonzalop/hago/internal/configedit"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

func newValidationEngine(dir string) (*core.Hass, *script.Engine) {
	log := slog.New(slog.DiscardHandler)
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	e := script.NewEngine(h, acv.New(template.NewProductionEnv(h, testConfig{}, nil)), nil)
	return h, e
}

func TestSingularKeysYAMLValidationNoDuplicatesOrGotNone(t *testing.T) {
	_, e := newValidationEngine(t.TempDir())
	v := &validator{e: e, log: slog.New(slog.DiscardHandler)}

	t.Run("list singular keys", func(t *testing.T) {
		conf := pyval.DictOf(
			"alias", "Legacy singular",
			"trigger", pyval.NewList(pyval.DictOf("trigger", "state", "entity_id", "bad_trig_entity")),
			"condition", pyval.NewList(pyval.DictOf("condition", "state", "entity_id", "bad_cond_entity", "state", "on")),
			"action", pyval.NewList(pyval.DictOf("action", "bad_service")),
		)
		ic, err := v.item(conf, false, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ic.status == statusOK {
			t.Fatal("expected invalid automation status")
		}
		if strings.Contains(ic.errorText, "Got None") {
			t.Errorf("errorText contains Got None:\n%s", ic.errorText)
		}
		if strings.Contains(ic.errorText, "'triggers") || strings.Contains(ic.errorText, "'actions") || strings.Contains(ic.errorText, "'conditions") {
			t.Errorf("errorText should use singular keys:\n%s", ic.errorText)
		}
		for _, want := range []string{"Got 'bad_trig_entity'", "Got 'bad_cond_entity'", "Got 'bad_service'"} {
			if !strings.Contains(ic.errorText, want) {
				t.Errorf("errorText missing %q:\n%s", want, ic.errorText)
			}
		}
		lines := strings.Split(ic.errorText, "\n")
		seen := map[string]bool{}
		for _, line := range lines {
			if seen[line] {
				t.Errorf("duplicate error line %q in:\n%s", line, ic.errorText)
			}
			seen[line] = true
		}
	})

	t.Run("single dict singular keys", func(t *testing.T) {
		conf := pyval.DictOf(
			"alias", "Single dict singular",
			"trigger", pyval.DictOf("trigger", "state", "entity_id", "bad_trig_entity"),
			"action", pyval.DictOf("action", "bad_service"),
		)
		ic, err := v.item(conf, false, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if ic.status == statusOK {
			t.Fatal("expected invalid automation status")
		}
		if strings.Contains(ic.errorText, "Got None") {
			t.Errorf("errorText contains Got None:\n%s", ic.errorText)
		}
		if strings.Contains(ic.errorText, "[0]") {
			t.Errorf("single-dict errorText should not have fake [0] index:\n%s", ic.errorText)
		}
		for _, want := range []string{"Got 'bad_trig_entity'", "Got 'bad_service'"} {
			if !strings.Contains(ic.errorText, want) {
				t.Errorf("errorText missing %q:\n%s", want, ic.errorText)
			}
		}
	})
}

func TestValidateItemAndStructuredErrors(t *testing.T) {
	dir := t.TempDir()
	h, e := newValidationEngine(dir)

	t.Run("multi-error and singular remap", func(t *testing.T) {
		conf := pyval.DictOf(
			"alias", "Broken",
			"trigger", pyval.NewList(pyval.DictOf("platform", "state")),
			"action", pyval.NewList(pyval.DictOf("action", "bad_service")),
		)
		err := ValidateItem(e, nil, conf)
		var ve *configedit.ValidationErrors
		if !errors.As(err, &ve) {
			t.Fatalf("expected *configedit.ValidationErrors, got %T: %v", err, err)
		}
		if len(ve.Errors) < 2 {
			t.Fatalf("expected at least 2 errors, got %d: %v", len(ve.Errors), ve.Errors)
		}
		paths := map[string]bool{}
		for _, item := range ve.Errors {
			paths[schema.RenderPath(item.Path)] = true
		}
		if !paths["trigger[0].entity_id"] {
			t.Errorf("missing trigger[0].entity_id in paths %v", paths)
		}
		if !paths["action[0].action"] {
			t.Errorf("missing action[0].action in paths %v", paths)
		}

		// Verify configedit.View.Post returns structured errors with those paths.
		view := &configedit.View{
			Component: Domain, ConfigType: "config", Path: ConfigPath, IDBased: true, StructuredErrors: true,
			KeySchema: schema.String,
			Validate:  func(_ string, data any) error { return ValidateItem(e, nil, data) },
		}
		status, body, perr := view.Post(h, "auto1", strings.NewReader(`{"alias":"Broken","trigger":[{"platform":"state"}],"action":[{"service":"bad_service"}]}`))
		if perr != nil {
			t.Fatalf("view.Post error: %v", perr)
		}
		if status != 400 {
			t.Fatalf("status = %d, want 400", status)
		}
		bd := body.(*pyval.Dict)
		errsVal, ok := bd.GetStr("errors")
		if !ok {
			t.Fatalf("response missing errors list: %v", bd)
		}
		errsList := errsVal.(*pyval.List)
		if len(errsList.Items) < 2 {
			t.Fatalf("structured errors count = %d, want >= 2", len(errsList.Items))
		}
	})

	t.Run("blueprint errors remap unsubmitted keys to use_blueprint", func(t *testing.T) {
		bpDir := filepath.Join(dir, "blueprints", "automation", "test")
		if err := os.MkdirAll(bpDir, 0o755); err != nil {
			t.Fatal(err)
		}
		bpYAML := `blueprint:
  name: Broken BP
  domain: automation
  input:
    svc:
trigger:
  - platform: state
    entity_id: sensor.a
action:
  - service: !input svc
`
		if err := os.WriteFile(filepath.Join(bpDir, "broken.yaml"), []byte(bpYAML), 0o600); err != nil {
			t.Fatal(err)
		}
		bp := blueprint.NewDomainBlueprints(blueprint.DomainBlueprintsOptions{
			ConfigDir: dir,
			Domain:    Domain,
			Logger:    slog.New(slog.DiscardHandler),
			Schema:    automationBlueprintSchema,
		})
		conf := pyval.DictOf(
			"alias", "From BP",
			"use_blueprint", pyval.DictOf(
				"path", "test/broken.yaml",
				"input", pyval.DictOf("svc", "invalid_service_name"),
			),
		)
		err := ValidateItem(e, bp, conf)
		var ve *configedit.ValidationErrors
		if !errors.As(err, &ve) {
			t.Fatalf("expected *configedit.ValidationErrors, got %T: %v", err, err)
		}
		if len(ve.Errors) == 0 {
			t.Fatal("expected validation errors from blueprint")
		}
		for _, item := range ve.Errors {
			if got := schema.RenderPath(item.Path); got != "use_blueprint" {
				t.Errorf("blueprint error path = %q, want use_blueprint (err=%v)", got, item.Err)
			}
		}
	})
}
