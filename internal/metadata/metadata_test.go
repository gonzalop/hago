package metadata

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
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
