package sidecar

import "strings"

// defaultExcludedEntityDomains are entity-ID domains excluded by default
// because hago owns them or they represent HA core internals.
var defaultExcludedEntityDomains = map[string]bool{
	"automation":              true,
	"conversation":            true,
	"counter":                 true,
	"group":                   true,
	"input_boolean":           true,
	"input_button":            true,
	"input_datetime":          true,
	"input_number":            true,
	"input_select":            true,
	"input_text":              true,
	"persistent_notification": true,
	"person":                  true,
	"scene":                   true,
	"schedule":                true,
	"script":                  true,
	"sidecar":                 true,
	"sun":                     true,
	"timer":                   true,
	"zone":                    true,
}

// defaultExcludedPlatforms are integration platforms excluded by default
// ("native wins") because hago implements them natively or they are HA core
// plumbing.
var defaultExcludedPlatforms = map[string]bool{
	"analytics":               true,
	"api":                     true,
	"assist_pipeline":         true,
	"auth":                    true,
	"automation":              true,
	"aws":                     true,
	"backup":                  true,
	"blueprint":               true,
	"brands":                  true,
	"calendar":                true,
	"cloud":                   true,
	"command_line":            true,
	"config":                  true,
	"conversation":            true,
	"counter":                 true,
	"default_config":          true,
	"derivative":              true,
	"device_automation":       true,
	"diagnostics":             true,
	"energy":                  true,
	"esphome":                 true,
	"file_upload":             true,
	"filter":                  true,
	"frontend":                true,
	"generic_hygrostat":       true,
	"generic_thermostat":      true,
	"group":                   true,
	"hardware":                true,
	"hassio":                  true,
	"history":                 true,
	"homeassistant":           true,
	"http":                    true,
	"input_boolean":           true,
	"input_button":            true,
	"input_datetime":          true,
	"input_number":            true,
	"input_select":            true,
	"input_text":              true,
	"integration":             true,
	"labs":                    true,
	"local_calendar":          true,
	"logbook":                 true,
	"logger":                  true,
	"lovelace":                true,
	"map_tiles":               true,
	"min_max":                 true,
	"mobile_app":              true,
	"mqtt":                    true,
	"network":                 true,
	"nws":                     true,
	"onboarding":              true,
	"persistent_notification": true,
	"person":                  true,
	"prometheus":              true,
	"recorder":                true,
	"repairs":                 true,
	"rest_command":            true,
	"scene":                   true,
	"schedule":                true,
	"script":                  true,
	"shell_command":           true,
	"sidecar":                 true,
	"ssdp":                    true,
	"sun":                     true,
	"supervisor":              true,
	"switch_as_x":             true,
	"system_health":           true,
	"system_log":              true,
	"tag":                     true,
	"tasmota":                 true,
	"template":                true,
	"threshold":               true,
	"timer":                   true,
	"tod":                     true,
	"trace":                   true,
	"trend":                   true,
	"tuya_local":              true,
	"utility_meter":           true,
	"homekit_controller":      true,
	"web_rtc":                 true,
	"webhook":                 true,
	"websocket_api":           true,
	"wyzeapi":                 true,
	"zeroconf":                true,
	"zone":                    true,
	"zwave_js":                true,
}

// DomainFilter controls which sidecar entities are mirrored into hago.
type DomainFilter struct {
	include map[string]bool
	exclude map[string]bool
}

// NewDomainFilter builds a DomainFilter from explicit include/exclude lists.
func NewDomainFilter(includeDomains, excludeDomains []string) *DomainFilter {
	f := &DomainFilter{
		include: make(map[string]bool, len(includeDomains)),
		exclude: make(map[string]bool, len(excludeDomains)),
	}
	for _, d := range includeDomains {
		if d = strings.TrimSpace(strings.ToLower(d)); d != "" {
			f.include[d] = true
		}
	}
	for _, d := range excludeDomains {
		if d = strings.TrimSpace(strings.ToLower(d)); d != "" {
			f.exclude[d] = true
		}
	}
	return f
}

// AllowEntity reports whether a sidecar entity with entityDomain (the prefix
// before '.') and registry platform (empty for state-only entities) should be
// proxied into hago.
func (f *DomainFilter) AllowEntity(entityDomain, platform string) bool {
	if entityDomain == "" || entityDomain == Domain || entityDomain == "persistent_notification" || platform == Domain {
		return false
	}
	if f.exclude[entityDomain] || (platform != "" && f.exclude[platform]) {
		return false
	}
	if f.include[entityDomain] || (platform != "" && f.include[platform]) {
		return true
	}
	if platform != "" && defaultExcludedPlatforms[platform] {
		return false
	}
	if defaultExcludedEntityDomains[entityDomain] {
		return false
	}
	return true
}

// AllowDomain reports whether non-entity artifacts (services, config entries,
// config flow handlers, discovery flows) under domain from the sidecar may be
// exposed through hago without infringing on native domains.
func (f *DomainFilter) AllowDomain(domain string) bool {
	domain = strings.TrimSpace(strings.ToLower(domain))
	if domain == "" || domain == Domain || domain == "persistent_notification" {
		return false
	}
	if f.exclude[domain] {
		return false
	}
	if f.include[domain] {
		return true
	}
	return !defaultExcludedPlatforms[domain] && !defaultExcludedEntityDomains[domain]
}

// AllowServiceDomain reports whether services under domain from the sidecar's
// get_services response may be mirrored into hago (without overwriting
// natively registered services).
func (f *DomainFilter) AllowServiceDomain(domain string) bool {
	return f.AllowDomain(domain)
}
