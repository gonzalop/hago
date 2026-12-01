package template

import (
	"fmt"
	"math"
	"testing"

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
}
