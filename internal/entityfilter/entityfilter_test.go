package entityfilter

import "testing"

// Cases follow tests/helpers/test_entityfilter.py.
func TestMatch(t *testing.T) {
	for _, c := range []struct {
		name string
		cfg  Config
		in   []string
		out  []string
	}{
		{"empty", Config{}, []string{"sensor.x"}, nil},
		{"include only", Config{IncludeDomains: []string{"light"}, IncludeEntities: []string{"switch.a"}, IncludeGlobs: []string{"binary_sensor.*_door"}},
			[]string{"light.x", "switch.a", "binary_sensor.front_door"}, []string{"switch.b", "binary_sensor.front_window"}},
		{"exclude only", Config{ExcludeDomains: []string{"light"}, ExcludeGlobs: []string{"sensor.temp_?"}},
			[]string{"switch.a", "sensor.temp_10"}, []string{"light.x", "sensor.temp_1"}},
		{"4a", Config{IncludeDomains: []string{"light"}, ExcludeEntities: []string{"light.no"}, ExcludeGlobs: []string{"light.x*"},
			IncludeEntities: []string{"switch.yes"}},
			[]string{"light.ok", "switch.yes"}, []string{"light.no", "light.xyz", "switch.other"}},
		{"4b", Config{ExcludeDomains: []string{"light"}, IncludeEntities: []string{"light.yes"}, ExcludeEntities: []string{"switch.no"}},
			[]string{"light.yes", "switch.ok"}, []string{"light.other", "switch.no"}},
		{"4c", Config{IncludeEntities: []string{"light.a"}, ExcludeEntities: []string{"light.b"}},
			[]string{"light.a"}, []string{"light.b", "light.c"}},
		{"class", Config{IncludeGlobs: []string{"sensor.[ab]?", "sensor.[!x]z"}},
			[]string{"sensor.a1", "sensor.yz"}, []string{"sensor.c1", "sensor.xz", "sensor.a12"}},
		{"invalid class", Config{IncludeGlobs: []string{"sensor.[z-a]*", "sensor.[[:bogus:]]*"}},
			[]string{"sensor.[z-a]1", "sensor.[[:bogus:]]x"}, []string{"sensor.a", "sensor.z"}},
	} {
		f := New(c.cfg)
		for _, id := range c.in {
			if !f.Match(id) {
				t.Errorf("%s: %s should pass", c.name, id)
			}
		}
		for _, id := range c.out {
			if f.Match(id) {
				t.Errorf("%s: %s should not pass", c.name, id)
			}
		}
	}
}
