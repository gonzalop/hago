package tag

import (
	"testing"

	"github.com/gonzalop/hago/internal/dtutil"
)

// The state is the last scan to the millisecond, truncated, keeping the
// offset of the stored value.
func TestIsoMillis(t *testing.T) {
	for in, want := range map[string]string{
		"2024-01-02T03:04:05.123456+01:00": "2024-01-02T03:04:05.123+01:00",
		"2024-01-02T03:04:05.999999":       "2024-01-02T03:04:05.999",
		"2024-01-02T03:04:05+00:00":        "2024-01-02T03:04:05.000+00:00",
		"2025-05-05 05:05:05":              "2025-05-05T05:05:05.000",
	} {
		dt, ok := dtutil.ParseDatetime(in)
		if !ok {
			t.Fatalf("%s: does not parse", in)
		}
		if got := isoMillis(dt); got != want {
			t.Errorf("%s: got %s, want %s", in, got, want)
		}
	}
}
