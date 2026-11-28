package ssdp

import "strings"

// MatchAll matches any non-empty header or UPnP value (HA's MATCH_ALL).
const MatchAll = "*"

// defaultMatchers holds SSDP discovery matchers for hago domains.
var defaultMatchers = map[string][]map[string]string{}

func matchDomains(matchers map[string][]map[string]string, info ServiceInfo) []string {
	var out []string
	for domain, rules := range matchers {
		for _, rule := range rules {
			if matchRule(rule, info) {
				out = append(out, domain)
				break
			}
		}
	}
	return out
}

func matchRule(rule map[string]string, info ServiceInfo) bool {
	for k, want := range rule {
		var got string
		switch k {
		case "st":
			got = info.SSDPST
		case "nt":
			got = info.SSDPNT
		case "usn":
			got = info.SSDPUSN
		case "server":
			got = info.SSDPServer
		case "location":
			got = info.SSDPLocation
		case "ext":
			got = info.SSDPExt
		default:
			if v, ok := info.UPnP[k]; ok {
				got = v
			} else {
				got = info.SSDPHeaders[strings.ToLower(k)]
			}
		}
		if want == MatchAll {
			if got == "" {
				return false
			}
		} else if got != want {
			return false
		}
	}
	return true
}
