package recorderws

import (
	"math"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

func TestCalendarOffsetBounds(t *testing.T) {
	s := schema.NewDict(schema.PreventExtra, periodFields...)
	for _, off := range []int64{math.MinInt64, -maxCalendarOffset - 1, maxCalendarOffset + 1, math.MaxInt64} {
		in := pyval.DictOf("calendar", pyval.DictOf("period", "hour", "offset", off))
		if _, err := s.Validate(in); err == nil {
			t.Fatalf("expected offset %d to be rejected", off)
		}
	}
	for _, off := range []int64{-maxCalendarOffset, -1, 0, 1, maxCalendarOffset} {
		in := pyval.DictOf("calendar", pyval.DictOf("period", "hour", "offset", off))
		if _, err := s.Validate(in); err != nil {
			t.Fatalf("expected offset %d to be accepted, got %v", off, err)
		}
	}
}
