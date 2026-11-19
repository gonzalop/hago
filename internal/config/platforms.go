package config

import (
	"strings"

	"github.com/gonzalop/hago/internal/pyval"
)

// PlatformItem is one entry of config_per_platform.
type PlatformItem struct {
	// Path is the entry's path in the config: its key, then its index
	// when the section is a list.
	Path   []any
	Config any
}

// ExtractDomainConfigs is extract_domain_configs: the keys of domain's
// sections ("sensor", "sensor 2", ...), in config order.
func (c *Config) ExtractDomainConfigs(domain string) []string {
	var keys []string
	for i := range c.Data.Len() {
		k, _ := c.Data.At(i)
		s, ok := k.(string)
		if ok && (s == domain || len(s) > len(domain)+1 && strings.HasPrefix(s, domain+" ")) {
			keys = append(keys, s)
		}
	}
	return keys
}

// PerPlatform is config_per_platform: the entries of domain's sections,
// a section that is not a list being a single entry. Empty sections have
// none.
func (c *Config) PerPlatform(domain string) []PlatformItem {
	var out []PlatformItem
	for _, k := range c.ExtractDomainConfigs(domain) {
		v, _ := c.Data.GetStr(k)
		if !pyval.Truthy(v) {
			continue
		}
		items, paths := []any{v}, [][]any{{k}}
		if l, ok := v.(*pyval.List); ok {
			items, paths = l.Items, nil
			for i := range l.Items {
				paths = append(paths, []any{k, int64(i)})
			}
		}
		for i, it := range items {
			out = append(out, PlatformItem{Path: paths[i], Config: it})
		}
	}
	return out
}
