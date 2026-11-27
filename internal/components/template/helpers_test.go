package templatecomp

import (
	"context"
	"log/slog"
	"testing"

	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/template"
)

func TestHelperSetupPlatformValidatesActions(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	ce := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: ce})
	m := entity.NewManager(h, reg, entity.Options{})
	ce.Attach(configentries.Env{Registries: reg, Entities: m, Component: m.Component})
	button.Setup(m)
	env := template.NewEnv()
	SetupHelpers(m, ce, nil, env, func() error { return nil })

	// Invalid trigger inside wait_for_trigger fails ValidateActions and skips adding the entity.
	if _, err := ce.Add(context.Background(), configentries.NewEntry{
		Domain: Domain,
		Title:  "Bad Button",
		Options: pyval.DictOf(
			confTemplateType, button.Domain,
			"name", "Bad Button",
			"press", pyval.NewList(pyval.DictOf(
				"wait_for_trigger", pyval.NewList(pyval.DictOf("trigger", "nonexistent_platform")),
			)),
		),
	}); err != nil {
		t.Fatal(err)
	}
	if got := h.States.Get("button.bad_button"); got != nil {
		t.Fatalf("expected no entity for invalid action, got %v", got)
	}

	// Valid service action succeeds and adds the entity.
	good, err := ce.Add(context.Background(), configentries.NewEntry{
		Domain: Domain,
		Title:  "Good Button",
		Options: pyval.DictOf(
			confTemplateType, button.Domain,
			"name", "Good Button",
			"press", pyval.NewList(pyval.DictOf("action", "homeassistant.restart")),
		),
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := h.States.Get("button.good_button"); got == nil {
		st, reason := good.State()
		t.Fatalf("expected button.good_button to be added for valid action (entry state=%v reason=%v states=%v)", st, reason, h.States.EntityIDs(""))
	}
}
