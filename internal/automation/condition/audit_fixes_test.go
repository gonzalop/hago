package condition

import (
	"context"
	"errors"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

type unloadTrackerChecker struct {
	unloaded *int
}

func (u unloadTrackerChecker) Check(context.Context, map[string]any) (Result, error) {
	return True, nil
}

func (u unloadTrackerChecker) Unload() {
	*u.unloaded++
}

func TestCompoundConditionPartialFailureUnloadsEarlierChildren(t *testing.T) {
	unloaded := 0
	env := &Env{
		extra: map[string]*CustomPlatform{
			"test_ok": {
				From: func(*Env, *pyval.Dict) (Checker, error) {
					return unloadTrackerChecker{unloaded: &unloaded}, nil
				},
			},
			"test_fail": {
				From: func(*Env, *pyval.Dict) (Checker, error) {
					return nil, errors.New("boom")
				},
			},
		},
	}

	cfg := pyval.DictOf(
		"condition", "and",
		"conditions", pyval.NewList(
			pyval.DictOf("condition", "test_ok"),
			pyval.DictOf("condition", "test_fail"),
		),
	)
	if _, err := env.FromConfig(cfg); err == nil {
		t.Fatal("expected error from failing second child")
	}
	if unloaded != 1 {
		t.Fatalf("earlier child Unload() called %d times, want 1", unloaded)
	}
}
