package wsapi

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
)

// TestGoldenServicesYAML loads every embedded services.yaml as
// tools/golden/services_cases.py records HA loading it.
func TestGoldenServicesYAML(t *testing.T) {
	b, err := os.ReadFile("../../testdata/golden/schema/services.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden map[string]string
	if err := json.Unmarshal(b, &golden); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, d := range metadata.Domains() {
		yml, ok, err := metadata.YAML(d, "services.yaml")
		if !ok {
			continue
		}
		n++
		if err != nil {
			t.Fatal(d, err)
		}
		d0, _ := yml.(*pyval.Dict) // an empty file is None
		if d0 == nil {
			d0 = pyval.NewDict()
		}
		got, err := loadServices(d0)
		if err != nil {
			t.Errorf("%s: %v", d, err)
			continue
		}
		g, _ := pyval.Orjson(got)
		if want, ok := golden[d]; !ok || string(g) != want {
			t.Errorf("%s:\n got  %s\n want %s", d, g, want)
		}
	}
	if n != len(golden) {
		t.Errorf("%d embedded services.yaml, %d recorded", n, len(golden))
	}
	if _, err := loadServices(pyval.DictOf("svc", pyval.DictOf("fields", pyval.DictOf("f",
		pyval.DictOf("selector", pyval.DictOf("no_such", nil)))))); err == nil {
		t.Error("unknown selector type accepted")
	}
	bad := pyval.DictOf("entity", pyval.DictOf("filter", pyval.DictOf("supported_features",
		pyval.NewList("light.ColorMode.HS"))))
	if _, err := loadServices(pyval.DictOf("svc", pyval.DictOf("fields", pyval.DictOf("f",
		pyval.DictOf("selector", bad))))); err == nil {
		t.Error("a colour mode accepted as a supported feature")
	}
}
