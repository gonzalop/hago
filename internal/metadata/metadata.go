// Package metadata exposes integration metadata copied from the pinned Home
// Assistant Core release by tools/hagen: manifests, resolved English strings,
// service descriptions, icons, and trigger/condition descriptions.
//
// The files under data/ are Apache-2.0 licensed material from
// https://github.com/home-assistant/core and must not be edited by hand.
package metadata

import (
	"embed"
	"encoding/json"
	"io/fs"
	"slices"
	"sort"
)

//go:generate go run ../../tools/hagen -core ../../scratch/github.com/home-assistant/core -out .

//go:embed all:data
var data embed.FS

// CoreDomain is the pseudo-domain holding strings shared by all integrations.
const CoreDomain = "_core"

// VirtualAutomationDomains are purpose-specific trigger/condition domains
// (battery, door, window, etc.) that provide triggers.yaml / conditions.yaml
// without being loaded as standalone components in hass.config.components.
var VirtualAutomationDomains = []string{
	"battery", "door", "doorbell", "garage_door", "gate",
	"humidity", "illuminance", "moisture", "motion", "occupancy",
	"power", "temperature", "vibration", "window",
}

// File returns the named metadata file (for example "services.yaml") of a
// domain. ok is false when the domain is not embedded or has no such file.
func File(domain, name string) (b []byte, ok bool) {
	b, err := data.ReadFile("data/" + domain + "/" + name)
	if err == nil {
		return b, true
	}
	return hagoFile(domain, name)
}

// Blueprints returns the built-in blueprint files (name -> YAML bytes)
// embedded for domain, or nil when the domain has none.
func Blueprints(domain string) map[string][]byte {
	dir := "data/" + domain + "/blueprints"
	entries, err := fs.ReadDir(data, dir)
	if err != nil {
		return nil
	}
	out := make(map[string][]byte, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if b, err := data.ReadFile(dir + "/" + e.Name()); err == nil {
			out[e.Name()] = b
		}
	}
	return out
}

// Domains returns the embedded integration domains in sorted order.
func Domains() []string {
	entries, err := fs.ReadDir(data, "data")
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() && e.Name() != CoreDomain {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// Documentation is the manifest's documentation URL, or "".
func Documentation(domain string) string {
	b, ok := File(domain, "manifest.json")
	if !ok {
		return ""
	}
	var m struct {
		Documentation string `json:"documentation"`
	}
	if json.Unmarshal(b, &m) != nil {
		return ""
	}
	return m.Documentation
}

// Integration reports whether domain is an integration of the pinned Home
// Assistant release or a built-in hago integration.
func Integration(domain string) bool {
	if _, ok := hagoIntegrations[domain]; ok {
		return true
	}
	_, ok := slices.BinarySearch(integrations, domain)
	return ok
}

// IntegrationType is the manifest's integration_type of an integration of
// the pinned release ("hub" when unset); ok is false for other domains.
func IntegrationType(domain string) (t string, ok bool) {
	if m, has := hagoIntegrations[domain]; has {
		if m.integrationType != "" {
			return m.integrationType, true
		}
		return "hub", true
	}
	if !Integration(domain) {
		return "", false
	}
	if t, ok := integrationTypes[domain]; ok {
		return t, true
	}
	return "hub", true
}

// IntegrationDescriptions is generated/integrations.json, the brands and
// integrations the integration/descriptions command lists.
func IntegrationDescriptions() []byte {
	b, _ := File(CoreDomain, "integrations.json")
	return b
}

// HasConditions reports whether an integration of the pinned release has
// a condition platform.
func HasConditions(domain string) bool {
	_, ok := slices.BinarySearch(ConditionPlatforms, domain)
	return ok
}

// HasTriggers reports whether an integration of the pinned release has a
// trigger platform.
func HasTriggers(domain string) bool {
	_, ok := slices.BinarySearch(TriggerPlatforms, domain)
	return ok
}

// HasDeviceTriggers reports whether an integration of the pinned release has a
// device_trigger platform.
func HasDeviceTriggers(domain string) bool {
	_, ok := slices.BinarySearch(DeviceTriggerPlatforms, domain)
	return ok
}

// HasDeviceConditions reports whether an integration of the pinned release has a
// device_condition platform.
func HasDeviceConditions(domain string) bool {
	_, ok := slices.BinarySearch(DeviceConditionPlatforms, domain)
	return ok
}

// HasDeviceActions reports whether an integration of the pinned release has a
// device_action platform.
func HasDeviceActions(domain string) bool {
	_, ok := slices.BinarySearch(DeviceActionPlatforms, domain)
	return ok
}
