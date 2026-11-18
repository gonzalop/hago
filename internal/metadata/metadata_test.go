package metadata

import (
	"bytes"
	"encoding/json"
	"math"
	"slices"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

func TestEmbeddedDomains(t *testing.T) {
	domains := Domains()
	if !slices.Contains(domains, "switch") {
		t.Fatalf("switch not embedded: %v", domains)
	}
	for _, d := range domains {
		b, ok := File(d, "manifest.json")
		if !ok {
			t.Errorf("%s: no manifest.json", d)
			continue
		}
		var m struct{ Domain string }
		if err := json.Unmarshal(b, &m); err != nil || m.Domain != d {
			t.Errorf("%s: manifest domain %q, err %v", d, m.Domain, err)
		}
		if s, ok := File(d, "strings.json"); ok && bytes.Contains(s, []byte("[%key:")) {
			t.Errorf("%s: strings.json has unresolved key references", d)
		}
	}
	if _, ok := File(CoreDomain, "strings.json"); !ok {
		t.Error("core strings missing")
	}
	if !slices.Contains(EntityPlatforms, "light") {
		t.Error("EntityPlatforms missing light")
	}
}

func TestServicesYAML(t *testing.T) {
	for _, d := range Domains() {
		v, ok, err := YAML(d, "services.yaml")
		if err != nil {
			t.Errorf("%s: %v", d, err)
		}
		if ok && v != nil {
			if _, isDict := v.(*pyval.Dict); !isDict {
				t.Errorf("%s: services.yaml is %T", d, v)
			}
		}
	}
	for in, want := range map[string]any{"yes": true, "Off": false, "1e3": "1e3", "1.5": 1.5, "0x10": int64(16),
		"010": int64(8), "~": nil, "-.inf": math.Inf(-1), "12_0": int64(120), "abc": "abc"} {
		got, err := plainScalar(in)
		if err != nil || got != want {
			t.Errorf("plainScalar(%q) = %v %v, want %v", in, got, err, want)
		}
	}
}
