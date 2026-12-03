package script

import (
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

func newValidationTestEngine() *Engine {
	h := core.New(core.Options{})
	v := cv.New(template.NewProductionEnv(h, testConfig{}, nil))
	return NewEngine(h, v, nil)
}

func TestCollectBlockErrorsListVsSingleDict(t *testing.T) {
	e := newValidationTestEngine()

	t.Run("list prefixes item index and collects all items", func(t *testing.T) {
		raw := pyval.NewList(
			pyval.DictOf("trigger", "state", "entity_id", "bad_entity_1"),
			pyval.DictOf("trigger", "state", "entity_id", "bad_entity_2"),
		)
		errs := e.CollectBlockErrors("triggers", raw)
		if len(errs) != 2 {
			t.Fatalf("got %d errors (%v), want 2", len(errs), errs)
		}
		if got := schema.RenderPath(errs[0].Path); got != "[0].entity_id" {
			t.Errorf("errs[0].Path = %q, want [0].entity_id", got)
		}
		if got := schema.RenderPath(errs[1].Path); got != "[1].entity_id" {
			t.Errorf("errs[1].Path = %q, want [1].entity_id", got)
		}
		text := HumanizeValidationErrors(raw, errs...)
		if strings.Contains(text, "Got None") {
			t.Errorf("unexpected Got None in humanized errors:\n%s", text)
		}
		if !strings.Contains(text, "Got 'bad_entity_1'") || !strings.Contains(text, "Got 'bad_entity_2'") {
			t.Errorf("expected offending values in humanized errors:\n%s", text)
		}
	})

	t.Run("single dict does not add fake 0 index", func(t *testing.T) {
		for _, tc := range []struct {
			kind    string
			raw     *pyval.Dict
			wantGot string
		}{
			{"triggers", pyval.DictOf("trigger", "state", "entity_id", "bad_entity"), "Got 'bad_entity'"},
			{"conditions", pyval.DictOf("condition", "state", "entity_id", "bad_entity", "state", "on"), "Got 'bad_entity'"},
			{"actions", pyval.DictOf("action", "not_a_valid_service"), "Got 'not_a_valid_service'"},
		} {
			t.Run(tc.kind, func(t *testing.T) {
				errs := e.CollectBlockErrors(tc.kind, tc.raw)
				if len(errs) == 0 {
					t.Fatalf("expected validation errors for %s", tc.kind)
				}
				for _, err := range errs {
					if len(err.Path) > 0 {
						if _, isInt := err.Path[0].(int64); isInt {
							t.Errorf("single-dict %s path %v has unexpected int index prefix", tc.kind, err.Path)
						}
					}
				}
				text := HumanizeValidationErrors(tc.raw, errs...)
				if strings.Contains(text, "Got None") {
					t.Errorf("single-dict %s produced Got None:\n%s", tc.kind, text)
				}
				if !strings.Contains(text, tc.wantGot) {
					t.Errorf("single-dict %s missing %q:\n%s", tc.kind, tc.wantGot, text)
				}
			})
		}
	})
}
