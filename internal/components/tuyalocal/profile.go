package tuyalocal

import (
	"embed"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

//go:embed devices/*.yaml
var embeddedDevicesFS embed.FS

// Profile is a make-all/tuya-local YAML device definition.
type Profile struct {
	Type     string        `yaml:"-"`
	Name     string        `yaml:"name"`
	Products []ProductSpec `yaml:"products"`
	Entities []EntitySpec  `yaml:"entities"`
}

// ProductSpec identifies a hardware product in a tuya-local profile.
type ProductSpec struct {
	ID           string `yaml:"id"`
	Manufacturer string `yaml:"manufacturer"`
	Model        string `yaml:"model"`
	ModelID      string `yaml:"model_id"`
}

// EntitySpec defines one Home Assistant entity mapped to one or more Tuya DPs.
type EntitySpec struct {
	Entity   string   `yaml:"entity"`
	Name     string   `yaml:"name"`
	Class    string   `yaml:"class"`
	Category string   `yaml:"category"`
	Icon     string   `yaml:"icon"`
	DPs      []DPSpec `yaml:"dps"`
}

// DPSpec defines a single Tuya data point binding on an entity.
type DPSpec struct {
	ID       int           `yaml:"id"`
	Type     string        `yaml:"type"` // boolean, integer, bitfield, string
	Name     string        `yaml:"name"` // switch, value, sensor, hour, minute, or extra attr name
	Unit     string        `yaml:"unit"`
	Optional bool          `yaml:"optional"`
	Force    bool          `yaml:"force"`
	Range    *RangeSpec    `yaml:"range"`
	Mapping  []MappingSpec `yaml:"mapping"`
}

// RangeSpec defines min/max bounds for numeric DPs.
type RangeSpec struct {
	Min float64 `yaml:"min"`
	Max float64 `yaml:"max"`
}

// MappingSpec defines value mapping or step/scale rules for a DP.
type MappingSpec struct {
	HasDPSVal bool     `yaml:"-"`
	DPSVal    any      `yaml:"dps_val"`
	HasValue  bool     `yaml:"-"`
	Value     any      `yaml:"value"`
	Step      *float64 `yaml:"step"`
	Scale     *float64 `yaml:"scale"`
}

// UnmarshalYAML tracks explicit presence of dps_val (including null) and value.
func (m *MappingSpec) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode {
		return fmt.Errorf("tuya_local: mapping entry must be a YAML map")
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		k := node.Content[i].Value
		v := node.Content[i+1]
		switch k {
		case "dps_val":
			m.HasDPSVal = true
			if v.Tag != "!!null" {
				var val any
				if err := v.Decode(&val); err != nil {
					return err
				}
				m.DPSVal = val
			}
		case "value":
			m.HasValue = true
			if v.Tag != "!!null" {
				var val any
				if err := v.Decode(&val); err != nil {
					return err
				}
				m.Value = val
			}
		case "step":
			var f float64
			if err := v.Decode(&f); err != nil {
				return err
			}
			m.Step = &f
		case "scale":
			var f float64
			if err := v.Decode(&f); err != nil {
				return err
			}
			m.Scale = &f
		}
	}
	return nil
}

// loadProfiles loads embedded device profiles and overlays any YAML profiles
// found in <configDir>/custom_components/tuya_local/devices/*.yaml.
func loadProfiles(configDir string) map[string]*Profile {
	profiles := make(map[string]*Profile)
	_ = fs.WalkDir(embeddedDevicesFS, "devices", func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(d.Name(), ".yaml") {
			return nil
		}
		b, err := embeddedDevicesFS.ReadFile(p)
		if err != nil {
			return nil
		}
		prof, err := parseProfile(strings.TrimSuffix(d.Name(), ".yaml"), b)
		if err == nil {
			profiles[prof.Type] = prof
		}
		return nil
	})
	if configDir != "" {
		dir := filepath.Join(configDir, "custom_components", "tuya_local", "devices")
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.IsDir() || !strings.HasSuffix(e.Name(), ".yaml") {
					continue
				}
				b, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					continue
				}
				prof, err := parseProfile(strings.TrimSuffix(e.Name(), ".yaml"), b)
				if err == nil {
					profiles[prof.Type] = prof
				}
			}
		}
	}
	return profiles
}

func parseProfile(typ string, raw []byte) (*Profile, error) {
	var p Profile
	if err := yaml.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	p.Type = typ
	return &p, nil
}

// forceUpdateDPIDs returns sorted unique DP IDs marked force:true or optional:true
// that should be requested via UPDATEDPS after connecting.
func (p *Profile) forceUpdateDPIDs() []int {
	seen := make(map[int]struct{})
	var ids []int
	for _, ent := range p.Entities {
		for _, dp := range ent.DPs {
			if dp.Force || dp.Optional {
				if _, ok := seen[dp.ID]; !ok {
					seen[dp.ID] = struct{}{}
					ids = append(ids, dp.ID)
				}
			}
		}
	}
	slices.Sort(ids)
	return ids
}

func (e *EntitySpec) dpByName(name string) *DPSpec {
	for i := range e.DPs {
		if e.DPs[i].Name == name {
			return &e.DPs[i]
		}
	}
	return nil
}

func (d *DPSpec) key() string {
	return strconv.Itoa(d.ID)
}

func (d *DPSpec) step() *float64 {
	for _, m := range d.Mapping {
		if m.Step != nil {
			v := *m.Step
			return &v
		}
	}
	return nil
}

// mapBool evaluates a DP value (possibly absent/nil) to a bool using mapping rules
// if present, or direct boolean/non-zero conversion otherwise.
func (d *DPSpec) mapBool(raw any, present bool) (bool, bool) {
	if len(d.Mapping) > 0 {
		var val any
		if present {
			val = raw
		}
		for _, m := range d.Mapping {
			if !m.HasDPSVal {
				// Default fallback rule.
				if b, ok := m.Value.(bool); ok {
					return b, true
				}
				continue
			}
			if dpValuesEqual(m.DPSVal, val) {
				if b, ok := m.Value.(bool); ok {
					return b, true
				}
			}
		}
		return false, false
	}
	if !present || raw == nil {
		return false, false
	}
	switch v := raw.(type) {
	case bool:
		return v, true
	case int64:
		return v != 0, true
	case int:
		return v != 0, true
	case float64:
		return v != 0, true
	default:
		return false, false
	}
}

func dpValuesEqual(a, b any) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if fa, ok := toFloat64(a); ok {
		if fb, ok := toFloat64(b); ok {
			return fa == fb
		}
	}
	return a == b
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case float64:
		return x, true
	default:
		return 0, false
	}
}

func toInt(v any) (int, bool) {
	switch x := v.(type) {
	case int:
		return x, true
	case int64:
		return int(x), true
	case float64:
		return int(x), true
	default:
		return 0, false
	}
}

func slugify(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	prevUnderscore := false
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
			prevUnderscore = false
		} else if !prevUnderscore && b.Len() > 0 {
			b.WriteByte('_')
			prevUnderscore = true
		}
	}
	return strings.TrimRight(b.String(), "_")
}
