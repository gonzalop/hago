package core

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testdata/find_next_time.json comes from HA's dt_util around DST changes.
func TestFindNextTimeExpressionTimeMatchesHA(t *testing.T) {
	b, err := os.ReadFile("testdata/find_next_time.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ TZ, Now, S, M, H, Want string }
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		loc, err := time.LoadLocation(c.TZ)
		if err != nil {
			t.Fatal(err)
		}
		now, _ := time.Parse(time.RFC3339Nano, c.Now)
		want, _ := time.Parse(time.RFC3339Nano, c.Want)
		sec, _ := ParseTimeExpression(c.S, 0, 59)
		mins, _ := ParseTimeExpression(c.M, 0, 59)
		var hours []int
		if strings.Contains(c.H, ",") {
			for p := range strings.SplitSeq(c.H, ",") {
				n, _ := strconv.Atoi(p)
				hours = append(hours, n)
			}
		} else {
			hours, _ = ParseTimeExpression(c.H, 0, 23)
		}
		got, err := FindNextTimeExpressionTime(now, loc, sec, mins, hours)
		if err != nil || !got.Equal(want) {
			t.Errorf("%s now=%s (%s) pattern %s:%s:%s\n got %s\nwant %s", c.TZ, now.In(loc), c.Now, c.H, c.M, c.S, got.UTC(), want.UTC())
		}
	}
}

func TestParseTimeExpression(t *testing.T) {
	if v, _ := ParseTimeExpression("/20", 0, 59); len(v) != 3 || v[2] != 40 {
		t.Errorf("/20: %v", v)
	}
	if _, err := ParseTimeExpression("61", 0, 59); err == nil || err.Error() != "Time expression '61': parameter 61 out of range (0 to 59)" {
		t.Errorf("range error: %v", err)
	}
}
