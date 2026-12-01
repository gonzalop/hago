package template

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestAuditFixesTemplateFiltersAndStruct(t *testing.T) {
	env := NewHassEnv(&Hass{})

	t.Run("truncate overflow does not panic", func(t *testing.T) {
		_, got, err := env.RenderHA(fmt.Sprintf(`{{ "hello"|truncate(%d) }}`, math.MaxInt64), nil, RenderOptions{})
		if err != nil {
			t.Fatalf("truncate overflow err: %v", err)
		}
		if got != "hello" {
			t.Fatalf("truncate overflow = %q, want %q", got, "hello")
		}
	})

	t.Run("roundInt huge negative ndigits and MinInt", func(t *testing.T) {
		for _, nd := range []int{-1_000_000_000, math.MinInt} {
			got, err := roundInt(int64(42), nd)
			if err != nil || !pyval.Equal(got, int64(0)) {
				t.Fatalf("roundInt(42, %d) = (%v, %v), want (0, nil)", nd, got, err)
			}
		}
	})

	t.Run("slice filter does not append fill_with on even division", func(t *testing.T) {
		_, got, err := env.RenderHA(`{{ [1,2,3,4]|slice(2,'x')|list }}`, nil, RenderOptions{})
		if err != nil {
			t.Fatalf("slice filter err: %v", err)
		}
		if got != "[[1, 2], [3, 4]]" {
			t.Fatalf("slice filter = %q, want [[1, 2], [3, 4]]", got)
		}
	})

	t.Run("parseStruct rejects huge format size", func(t *testing.T) {
		if _, err := structPack("2147483647xB", int64(1)); err == nil {
			t.Fatal("expected error for huge struct format size, got nil")
		}
	})

	t.Run("Range.PyGetItem O(1) index and slice", func(t *testing.T) {
		r := Range{Start: 0, Stop: 1_000_000, Step: 1}
		v, err := r.PyGetItem(int64(0))
		if err != nil || v != int64(0) {
			t.Fatalf("range[0] = (%v, %v), want 0", v, err)
		}
		v, err = r.PyGetItem(int64(-1))
		if err != nil || v != int64(999_999) {
			t.Fatalf("range[-1] = (%v, %v), want 999999", v, err)
		}
		sub, err := (Range{Start: 0, Stop: 5, Step: 1}).PyGetItem(pyval.SliceSpec{Step: int64(-1)})
		if err != nil {
			t.Fatalf("range[::-1] err: %v", err)
		}
		got, err := pyval.ToSlice(sub)
		if err != nil || len(got) != 5 || got[0] != int64(4) || got[4] != int64(0) {
			t.Fatalf("range[::-1] = %v (%v), want [4 3 2 1 0]", got, err)
		}
		subMax, err := (Range{Start: 0, Stop: 10, Step: 2}).PyGetItem(pyval.SliceSpec{Step: int64(math.MaxInt64)})
		if err != nil {
			t.Fatalf("range[::MaxInt64] err: %v", err)
		}
		gotMax, err := pyval.ToSlice(subMax)
		if err != nil || len(gotMax) != 1 || gotMax[0] != int64(0) {
			t.Fatalf("range[::MaxInt64] = %v (%v), want [0]", gotMax, err)
		}
	})

	t.Run("Range.PyGetItem avoids int64 Stop overflow", func(t *testing.T) {
		r := Range{Start: 0, Stop: 9_000_000_000_000_000_000, Step: 3_000_000_000_000_000_000}
		sub, err := r.PyGetItem(pyval.SliceSpec{Step: int64(2)})
		if err != nil {
			t.Fatalf("range[::2] err: %v", err)
		}
		got, err := pyval.ToSlice(sub)
		if err != nil || len(got) != 2 || got[0] != int64(0) || got[1] != int64(6_000_000_000_000_000_000) {
			t.Fatalf("range[::2] = %v (%v), want [0 6000000000000000000]", got, err)
		}
		r1 := Range{Start: 0, Stop: 9_000_000_000_000_000_000, Step: 5_000_000_000_000_000_000}
		sub1, err := r1.PyGetItem(pyval.SliceSpec{Start: int64(1), Stop: int64(2)})
		if err != nil {
			t.Fatalf("range[1:2] err: %v", err)
		}
		got1, err := pyval.ToSlice(sub1)
		if err != nil || len(got1) != 1 || got1[0] != int64(5_000_000_000_000_000_000) {
			t.Fatalf("range[1:2] = %v (%v), want [5000000000000000000]", got1, err)
		}
	})

	t.Run("zip strict rejects unequal lengths", func(t *testing.T) {
		_, got, err := env.RenderHA(`{{ zip([1, 2], [3, 4], strict=true)|list }}`, nil, RenderOptions{})
		if err != nil {
			t.Fatalf("zip strict equal err: %v", err)
		}
		if got != "[(1, 3), (2, 4)]" {
			t.Fatalf("zip strict equal = %q", got)
		}
		_, _, err = env.RenderHA(`{{ zip([1, 2], [3], strict=true)|list }}`, nil, RenderOptions{})
		if err == nil || !strings.Contains(err.Error(), "ValueError") {
			t.Fatalf("zip strict unequal err = %v, want ValueError", err)
		}
	})

	t.Run("expand terminates on cyclic groups", func(t *testing.T) {
		h := core.New(core.Options{})
		_ = h.States.Set("group.a", "on", pyval.DictOf("entity_id", pyval.NewList("group.b", "light.lamp")), core.SetOptions{})
		_ = h.States.Set("group.b", "on", pyval.DictOf("entity_id", pyval.NewList("group.a")), core.SetOptions{})
		_ = h.States.Set("light.lamp", "on", pyval.NewDict(), core.SetOptions{})
		henv := NewHassEnv(&Hass{States: h.States})
		_, got, err := henv.RenderHA(`{{ expand('group.a') | map(attribute='entity_id') | list }}`, nil, RenderOptions{})
		if err != nil {
			t.Fatalf("expand cyclic group err: %v", err)
		}
		if got != "['light.lamp']" {
			t.Fatalf("expand cyclic group = %q, want ['light.lamp']", got)
		}
	})
}
