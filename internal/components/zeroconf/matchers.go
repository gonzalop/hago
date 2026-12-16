package zeroconf

import "strings"

// Matcher describes a zeroconf discovery rule from generated/zeroconf.py.
type Matcher struct {
	Domain     string
	Name       string            // optional fnmatch pattern matched against lowercase ServiceInfo.Name
	Properties map[string]string // optional fnmatch patterns matched against lowercase property values
}

// defaultMatchers holds the zeroconf service types and domain matchers
// supported by hago (filtered from HA's generated/zeroconf.py).
var defaultMatchers = map[string][]Matcher{
	"_esphomelib._tcp.local.": {
		{Domain: "esphome"},
		{Domain: "zha", Name: "tube*"},
	},
	"_hap._tcp.local.": {
		{Domain: "homekit_controller"},
	},
	"_meshcop._udp.local.": {
		{Domain: "thread"},
	},
	"_zwave-js-server._tcp.local.": {
		{Domain: "zwave_js"},
	},
}

func matchDomains(matchers map[string][]Matcher, info ServiceInfo) []string {
	rules := matchers[strings.ToLower(info.Type)]
	if len(rules) == 0 {
		return nil
	}
	var out []string
	lowerName := strings.ToLower(info.Name)
	for _, m := range rules {
		if m.Name != "" && !fnmatch(lowerName, m.Name) {
			continue
		}
		if len(m.Properties) > 0 && !matchProps(m.Properties, info.Properties) {
			continue
		}
		out = append(out, m.Domain)
	}
	return out
}

func matchProps(want map[string]string, props map[string]string) bool {
	for k, pat := range want {
		val, ok := props[k]
		if !ok || !fnmatch(strings.ToLower(val), pat) {
			return false
		}
	}
	return true
}

// fnmatch implements Python-style globbing ('*' and '?') without path-separator
// restrictions.
func fnmatch(s, pattern string) bool {
	si, pi := 0, 0
	star, match := -1, 0
	for si < len(s) {
		if pi < len(pattern) && (pattern[pi] == '?' || pattern[pi] == s[si]) {
			si++
			pi++
		} else if pi < len(pattern) && pattern[pi] == '*' {
			star = pi
			match = si
			pi++
		} else if star != -1 {
			pi = star + 1
			match++
			si = match
		} else {
			return false
		}
	}
	for pi < len(pattern) && pattern[pi] == '*' {
		pi++
	}
	return pi == len(pattern)
}
