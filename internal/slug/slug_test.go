package slug

import (
	"encoding/json"
	"os"
	"testing"
)

// testdata/ha_slugify.json was produced by homeassistant.util.slugify in the
// pinned HA environment (python-slugify 9.1.3, text-unidecode 1.3).
func TestSlugifyMatchesHA(t *testing.T) {
	b, err := os.ReadFile("testdata/ha_slugify.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct{ In, Out, Dash string }
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		if got := Slugify(c.In, "_"); got != c.Out {
			t.Errorf("Slugify(%q) = %q, want %q", c.In, got, c.Out)
		}
		if got := Slugify(c.In, "-"); got != c.Dash {
			t.Errorf("Slugify(%q, -) = %q, want %q", c.In, got, c.Dash)
		}
	}
}
