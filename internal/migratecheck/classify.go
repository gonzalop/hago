package migratecheck

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/components/platforms"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// IntegrationStatus classifies how hago handles a discovered integration.
const (
	StatusSupported       = "supported"
	StatusPartial         = "partial"
	StatusUnsupported     = "unsupported"
	StatusCustomComponent = "custom_component"
)

// IntegrationsReport summarizes all integrations referenced in YAML, config
// entries, or custom_components/.
type IntegrationsReport struct {
	Counts IntegrationCounts   `json:"counts"`
	Items  []IntegrationStatus `json:"items,omitempty"`
}

// IntegrationCounts counts integrations by classification.
type IntegrationCounts struct {
	Supported       int `json:"supported"`
	Partial         int `json:"partial"`
	Unsupported     int `json:"unsupported"`
	CustomComponent int `json:"custom_component"`
}

// IntegrationStatus describes a single integration domain and its usage.
type IntegrationStatus struct {
	Domain        string   `json:"domain"`
	Status        string   `json:"status"`
	Sources       []string `json:"sources,omitempty"`
	ConfigEntries int      `json:"config_entries,omitempty"`
	ActiveEntries int      `json:"active_entries,omitempty"`
	IgnoredOnly   bool     `json:"ignored_only,omitempty"`
	YAMLPlatforms []string `json:"yaml_platforms,omitempty"`
	CustomName    string   `json:"custom_name,omitempty"`
	CustomVersion string   `json:"custom_version,omitempty"`
	Details       []string `json:"details,omitempty"`
	// platformOK is set when hago sets up this integration's YAML platforms.
	platformOK bool
}

var supportedYAMLIntegrations = map[string]bool{
	"analytics":               true,
	"api":                     true,
	"auth":                    true,
	"automation":              true,
	"aws":                     true,
	"backup":                  true,
	"blueprint":               true,
	"brands":                  true,
	"calendar":                true,
	"command_line":            true,
	"config":                  true,
	"counter":                 true,
	"default_config":          true,
	"device_automation":       true,
	"diagnostics":             true,
	"energy":                  true,
	"fileupload":              true,
	"file_upload":             true,
	"frontend":                true,
	"generic_hygrostat":       true,
	"group":                   true,
	"hardware":                true,
	"history":                 true,
	"homeassistant":           true,
	"http":                    true,
	"input_boolean":           true,
	"input_button":            true,
	"input_datetime":          true,
	"input_number":            true,
	"input_select":            true,
	"input_text":              true,
	"labs":                    true,
	"logbook":                 true,
	"logger":                  true,
	"lovelace":                true,
	"map_tiles":               true,
	"mobile_app":              true,
	"mqtt":                    true,
	"network":                 true,
	"onboarding":              true,
	"persistent_notification": true,
	"person":                  true,
	"prometheus":              true,
	"recorder":                true,
	"repairs":                 true,
	"rest":                    true,
	"rest_command":            true,
	"scene":                   true,
	"schedule":                true,
	"script":                  true,
	"shell_command":           true,
	"ssdp":                    true,
	"sun":                     true,
	"system_health":           true,
	"system_log":              true,
	"tag":                     true,
	"template":                true,
	"timer":                   true,
	"trace":                   true,
	"utility_meter":           true,
	"webhook":                 true,
	"websocket_api":           true,
	"zeroconf":                true,
	"zone":                    true,
}

var supportedConfigEntryDomains = map[string]bool{
	"analytics":          true,
	"aws":                true,
	"backup":             true,
	"derivative":         true,
	"esphome":            true,
	"filter":             true,
	"generic_hygrostat":  true,
	"generic_thermostat": true,
	"group":              true,
	"integration":        true,
	"local_calendar":     true,
	"min_max":            true,
	"mobile_app":         true,
	"mqtt":               true,
	"nws":                true,
	"sun":                true,
	"switch_as_x":        true,
	"tasmota":            true,
	"template":           true,
	"threshold":          true,
	"tod":                true,
	"trend":              true,
	"tuya_local":         true,
	"utility_meter":      true,
	"homekit_controller": true,
	"wyzeapi":            true,
	"zwave_js":           true,
}

var supportedTemplatePlatforms = map[string]bool{
	"binary_sensor": true,
	"button":        true,
	"cover":         true,
	"light":         true,
	"number":        true,
	"select":        true,
	"sensor":        true,
	"switch":        true,
}

var supportedGroupHelperTypes = map[string]bool{
	"binary_sensor": true,
	"button":        true,
	"cover":         true,
	"light":         true,
	"sensor":        true,
	"switch":        true,
}

var missingDefaultConfigDeps = []string{
	"assist_pipeline", "bluetooth", "cloud", "conversation", "dhcp", "file",
	"go2rtc", "homeassistant_alerts", "media_source", "my", "stream",
	"usage_prediction", "usb",
}

type customInfo struct {
	name    string
	version string
}

func readCustomComponents(dir string) map[string]customInfo {
	out := map[string]customInfo{}
	root := filepath.Join(dir, "custom_components")
	entries, err := os.ReadDir(root)
	if err != nil {
		return out
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") || e.Name() == "__pycache__" {
			continue
		}
		dom := e.Name()
		var info customInfo
		if raw, err := os.ReadFile(filepath.Join(root, dom, "manifest.json")); err == nil {
			var m struct {
				Domain  string `json:"domain"`
				Name    string `json:"name"`
				Version string `json:"version"`
			}
			if json.Unmarshal(raw, &m) == nil {
				if m.Domain != "" {
					dom = m.Domain
				}
				info.name = m.Name
				info.version = m.Version
			}
		}
		out[dom] = info
	}
	return out
}

func classifyIntegrations(dir string, yamlCfg *config.Config) IntegrationsReport {
	customs := readCustomComponents(dir)
	acc := map[string]*IntegrationStatus{}
	get := func(dom string) *IntegrationStatus {
		if it, ok := acc[dom]; ok {
			return it
		}
		it := &IntegrationStatus{Domain: dom}
		acc[dom] = it
		return it
	}
	addSource := func(it *IntegrationStatus, src string) {
		if !slices.Contains(it.Sources, src) {
			it.Sources = append(it.Sources, src)
		}
	}
	addDetail := func(it *IntegrationStatus, msg string) {
		if msg != "" && !slices.Contains(it.Details, msg) {
			it.Details = append(it.Details, msg)
		}
	}

	for dom, ci := range customs {
		it := get(dom)
		addSource(it, "custom_components")
		it.CustomName = ci.name
		it.CustomVersion = ci.version
	}

	// Config entries from .storage/core.config_entries (read-only).
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	entries := configentries.New(h, configentries.Options{ReadOnly: true, Log: slog.New(slog.DiscardHandler)})
	if err := entries.Load(); err == nil {
		for _, e := range entries.Entries("", true, true) {
			it := get(e.Domain)
			addSource(it, "config_entries")
			it.ConfigEntries++
			if e.Source() != configentries.SourceIgnore && e.DisabledBy() == nil {
				it.ActiveEntries++
			}
			switch e.Domain {
			case "group":
				if gt, ok := e.Options().GetStr("group_type"); ok {
					t := pyval.Str(gt)
					if t != "" && !supportedGroupHelperTypes[t] {
						addDetail(it, fmt.Sprintf("unsupported group helper type %q (%s)", t, e.Title()))
					}
				}
			case "template":
				if tt, ok := e.Options().GetStr("template_type"); ok {
					t := pyval.Str(tt)
					if t != "" && !supportedTemplatePlatforms[t] {
						addDetail(it, fmt.Sprintf("unsupported template helper type %q (%s)", t, e.Title()))
					}
				}
			}
		}
		for _, it := range acc {
			if it.ConfigEntries > 0 && it.ActiveEntries == 0 && len(it.Sources) == 1 && it.Sources[0] == "config_entries" {
				allIgnored := true
				for _, e := range entries.Entries(it.Domain, true, true) {
					if e.Source() != configentries.SourceIgnore {
						allIgnored = false
						break
					}
				}
				it.IgnoredOnly = allIgnored
			}
		}
	}

	// Check backup agents in .storage/backup if present.
	if raw, err := os.ReadFile(filepath.Join(dir, ".storage", "backup")); err == nil {
		var bData struct {
			Data struct {
				Config struct {
					CreateBackup struct {
						AgentIDs []string `json:"agent_ids"`
					} `json:"create_backup"`
				} `json:"config"`
			} `json:"data"`
		}
		if json.Unmarshal(raw, &bData) == nil {
			for _, aid := range bData.Data.Config.CreateBackup.AgentIDs {
				if aid != "" && aid != "backup.local" {
					it := get("backup")
					addSource(it, "storage")
					addDetail(it, fmt.Sprintf("non-local backup agent %q is not available in hago", aid))
				}
			}
		}
	}

	// YAML configuration inspections.
	if yamlCfg != nil {
		var topDomains []string
		for i := range yamlCfg.Data.Len() {
			k, _ := yamlCfg.Data.At(i)
			d, err := config.DomainKey(k)
			if err != nil {
				continue
			}
			if !slices.Contains(topDomains, d) {
				topDomains = append(topDomains, d)
			}
			it := get(d)
			addSource(it, "yaml")
		}

		for _, d := range topDomains {
			it := get(d)
			switch {
			case d == "default_config":
				addDetail(it, "core default integrations supported; not implemented: "+strings.Join(missingDefaultConfigDeps, ", "))
			case d == "recorder":
				if sec, ok := yamlCfg.Domain(d).(*pyval.Dict); ok {
					if dbURL, ok := sec.GetStr("db_url"); ok {
						u := strings.ToLower(pyval.Str(dbURL))
						if strings.HasPrefix(u, "postgres://") || strings.HasPrefix(u, "postgresql://") || strings.Contains(u, "postgresql+") {
							addDetail(it, "hago does not support PostgreSQL yet; use SQLite or MariaDB")
						}
					}
				}
			case d == "homeassistant":
				if sec, ok := yamlCfg.Domain(d).(*pyval.Dict); ok {
					if _, hasAuth := sec.GetStr("auth_providers"); hasAuth {
						addDetail(it, "only the homeassistant auth provider is active; auth_providers entries are ignored")
					}
					if _, hasMFA := sec.GetStr("auth_mfa_modules"); hasMFA {
						addDetail(it, "auth_mfa_modules are validated only and not enforced")
					}
				}
			case d == "history":
				if pyval.Truthy(yamlCfg.Domain(d)) {
					addDetail(it, "history YAML include/exclude options are ignored")
				}
			case d == "template":
				for _, item := range yamlCfg.PerPlatform(d) {
					m, ok := item.Config.(*pyval.Dict)
					if !ok {
						continue
					}
					if _, isBP := m.GetStr("use_blueprint"); isBP {
						continue
					}
					for i := range m.Len() {
						pk, _ := m.At(i)
						ps := pyval.Str(pk)
						if ps == "trigger" || ps == "triggers" || ps == "condition" || ps == "conditions" ||
							ps == "action" || ps == "actions" || ps == "variables" || ps == "trigger_variables" ||
							ps == "unique_id" {
							continue
						}
						if !supportedTemplatePlatforms[ps] {
							addDetail(it, fmt.Sprintf("unsupported template YAML platform %q", ps))
						}
					}
				}
			case d == "mqtt":
				for _, item := range yamlCfg.PerPlatform(d) {
					m, ok := item.Config.(*pyval.Dict)
					if !ok {
						continue
					}
					for i := range m.Len() {
						pk, _ := m.At(i)
						ps := pyval.Str(pk)
						if platforms.Domains[ps] == nil {
							addDetail(it, fmt.Sprintf("unsupported MQTT YAML platform %q", ps))
						}
					}
				}
			case platforms.Domains[d] != nil:
				// platforms.Check is what bootstrap and check_config use, so
				// the report follows the YAML platforms hago sets up.
				for _, e := range platforms.Check(yamlCfg, d) {
					plat := e.Platform
					if plat == "" || (d == "scene" && plat == "homeassistant") {
						continue
					}
					pit := get(plat)
					addSource(pit, "yaml:"+d)
					if !slices.Contains(pit.YAMLPlatforms, d) {
						pit.YAMLPlatforms = append(pit.YAMLPlatforms, d)
					}
					if e.Kind == platforms.Valid && plat != "template" {
						pit.platformOK = true
						continue
					}
					addDetail(it, fmt.Sprintf("YAML platform %q on %s is not supported", plat, d))
				}
			}
		}
	}

	// Assign final status per discovered domain.
	var rep IntegrationsReport
	domains := make([]string, 0, len(acc))
	for d := range acc {
		domains = append(domains, d)
	}
	slices.Sort(domains)
	for _, d := range domains {
		it := acc[d]
		classifyOne(it, customs)
		if it.IgnoredOnly && it.Status == StatusUnsupported {
			// Still surface ignored-only entries cleanly without failing readiness.
			addDetail(it, "only ignored config entries exist")
		}
		rep.Items = append(rep.Items, *it)
		switch it.Status {
		case StatusSupported:
			rep.Counts.Supported++
		case StatusPartial:
			rep.Counts.Partial++
		case StatusUnsupported:
			if !it.IgnoredOnly {
				rep.Counts.Unsupported++
			}
		case StatusCustomComponent:
			rep.Counts.CustomComponent++
		}
	}
	return rep
}

func classifyOne(it *IntegrationStatus, customs map[string]customInfo) {
	if ci, isCustom := customs[it.Domain]; isCustom {
		if !supportedConfigEntryDomains[it.Domain] && !supportedYAMLIntegrations[it.Domain] {
			it.Status = StatusCustomComponent
			return
		}
		// A custom component hago ports natively (wyzeapi, tuya_local).
		name := strings.TrimSpace(ci.name + " " + ci.version)
		if name == "" {
			name = it.Domain
		}
		it.Status = StatusSupported
		it.Details = append(it.Details, "custom component "+name+" is replaced by hago's native port")
		return
	}
	hasEntry := slices.Contains(it.Sources, "config_entries")
	hasYAML := slices.Contains(it.Sources, "yaml")
	hasPlatform := false
	for _, s := range it.Sources {
		if strings.HasPrefix(s, "yaml:") {
			hasPlatform = true
		}
	}
	yamlOK := supportedYAMLIntegrations[it.Domain] || platforms.Domains[it.Domain] != nil || it.platformOK
	entryOK := supportedConfigEntryDomains[it.Domain]

	switch {
	case hasEntry && !entryOK:
		if hasYAML && yamlOK {
			it.Status = StatusPartial
			it.Details = append(it.Details, "YAML integration is supported, but config entries for "+it.Domain+" are not supported")
		} else {
			it.Status = StatusUnsupported
		}
	case (hasYAML && !yamlOK) || (hasPlatform && !yamlOK):
		it.Status = StatusUnsupported
	case len(it.Details) > 0:
		it.Status = StatusPartial
	default:
		it.Status = StatusSupported
	}
}

func markAutomationIntegrationStatus(rep *IntegrationsReport, val ValidationReport) {
	hasAuto, hasScript := false, false
	for _, list := range [][]UnsupportedAutomItem{val.UnsupportedTriggers, val.UnsupportedConditions, val.UnsupportedActions} {
		for _, it := range list {
			switch {
			case strings.HasPrefix(it.Location, "automation"), strings.HasPrefix(it.Location, "blueprint/automation"):
				hasAuto = true
			case strings.HasPrefix(it.Location, "script"), strings.HasPrefix(it.Location, "blueprint/script"):
				hasScript = true
			}
		}
	}
	for i := range rep.Items {
		it := &rep.Items[i]
		if (it.Domain == "automation" && hasAuto) || (it.Domain == "script" && hasScript) {
			if it.Status == StatusSupported {
				it.Status = StatusPartial
				it.Details = append(it.Details, "contains unsupported triggers, conditions, or actions")
				rep.Counts.Supported--
				rep.Counts.Partial++
			}
		}
	}
}
