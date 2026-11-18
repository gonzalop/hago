package dtutil

import (
	"fmt"
	"testing"
)

// The expected values are HA's parse_duration, _get_timestring and
// parse_time run on the same inputs.

func TestParseDuration(t *testing.T) {
	for _, c := range []struct {
		s    string
		want []int64 // days, seconds, microseconds; nil: no match
	}{
		{"PT10M", []int64{0, 600, 0}}, {"T10M", nil}, {"1:02:03", []int64{0, 3723, 0}},
		{"-1:02:03", []int64{-1, 82677, 0}}, {"2 days, 1:00:00", []int64{2, 3600, 0}},
		{"3 days 04:05:06", []int64{3, 14706, 0}}, {"-P1DT2H", []int64{-2, 79200, 0}},
		{"P1.5D", []int64{1, 43200, 0}}, {"PT0,5S", []int64{0, 0, 500000}}, {"15", []int64{0, 15, 0}},
		{"1:30", []int64{0, 90, 0}}, {"10:15:30.5", []int64{0, 36930, 500000}},
		{"1 day 10:15:30", []int64{1, 36930, 0}}, {"+P1D", []int64{1, 0, 0}}, {"-15", []int64{-1, 86385, 0}},
		{"1 day, -1:00:00", []int64{0, 82800, 0}}, {"4 days -10:00:00.000001", []int64{3, 50399, 999999}},
	} {
		d, ok := ParseDuration(c.s)
		got := fmt.Sprint([]int64{d.Days, d.Seconds, d.Microseconds})
		if !ok {
			got = "[]"
		}
		if want := fmt.Sprint(c.want); got != want {
			t.Errorf("ParseDuration(%q) = %s, want %s", c.s, got, want)
		}
	}
}

func TestTimeString(t *testing.T) {
	for _, c := range []struct {
		v         int64
		precision int
		want      string
	}{
		{0, 1, "0 seconds"}, {1, 1, "1 second"}, {5400, 1, "2 hours"}, {5400, 2, "1 hour 30 minutes"},
		{6873, 3, "1 hour 54 minutes 33 seconds"}, {6873, 0, "1 hour 54 minutes 33 seconds"},
		{29548800, 1, "11 months"}, {31449600, 1, "1 year"}, {31449600, 2, "12 months 4 days"},
		{34617600, 0, "1 year 1 month 5 days 16 hours"}, {86399, 1, "1 day"}, {31017600, 1, "1 year"},
		{45, 1, "45 seconds"}, {90, 1, "2 minutes"}, {150, 1, "2 minutes"},
	} {
		if got := TimeString(c.v, c.precision); got != c.want {
			t.Errorf("TimeString(%d, %d) = %q, want %q", c.v, c.precision, got, c.want)
		}
	}
}

func TestParseTime(t *testing.T) {
	for _, c := range []struct {
		s    string
		want string
	}{
		{"10:00", "10:00:00"}, {"10:00:30", "10:00:30"}, {"24:00", ""}, {"10", ""}, {"a:b", ""},
		{"1:2:3:4", "01:02:03"}, {" 9: 05", "09:05:00"},
	} {
		got := ""
		if tm, ok := ParseTime(c.s); ok {
			got = tm.PyStr()
		}
		if got != c.want {
			t.Errorf("ParseTime(%q) = %q, want %q", c.s, got, c.want)
		}
	}
}
