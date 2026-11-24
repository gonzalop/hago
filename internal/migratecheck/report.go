package migratecheck

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// WriteJSON encodes r as indented JSON to w.
func (r *Report) WriteJSON(w io.Writer) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

// WriteText writes a concise human-readable readiness report to w.
func (r *Report) WriteText(w io.Writer) {
	haVer := r.HAVersion
	if haVer == "" {
		haVer = "none"
	}
	fmt.Fprintf(w, "Migration readiness for %s\n", r.ConfigDir)
	fmt.Fprintf(w, "HA version: %s (hago compat: %s)\n\n", haVer, r.HagoCompatVersion)

	// 1. Integrations
	ic := r.Integrations.Counts
	fmt.Fprintf(w, "Integrations: %d supported, %d partial, %d unsupported, %d custom_component\n",
		ic.Supported, ic.Partial, ic.Unsupported, ic.CustomComponent)
	for _, status := range []string{StatusCustomComponent, StatusUnsupported, StatusPartial, StatusSupported} {
		var group []IntegrationStatus
		for _, it := range r.Integrations.Items {
			if it.Status == status {
				group = append(group, it)
			}
		}
		if len(group) == 0 {
			continue
		}
		if status == StatusSupported {
			names := make([]string, len(group))
			for i, it := range group {
				names[i] = it.Domain
			}
			fmt.Fprintf(w, "  supported: %s\n", strings.Join(names, ", "))
			continue
		}
		fmt.Fprintf(w, "  %s:\n", status)
		for _, it := range group {
			meta := formatIntegrationMeta(it)
			if len(it.Details) > 0 {
				fmt.Fprintf(w, "    - %s%s: %s\n", it.Domain, meta, strings.Join(it.Details, "; "))
			} else {
				fmt.Fprintf(w, "    - %s%s\n", it.Domain, meta)
			}
		}
	}
	fmt.Fprintln(w)

	// 2. .storage
	sc := r.Storage.Counts
	fmt.Fprintf(w, ".storage: %d ok, %d diff, %d error, %d ignored\n", sc.OK, sc.Diff, sc.Error, sc.Ignored)
	for _, f := range r.Storage.Files {
		if f.Status == StorageError || f.Status == StorageDiff {
			fmt.Fprintf(w, "  %-5s %s: %s\n", strings.ToUpper(f.Status), f.Key, f.Detail)
		}
	}
	fmt.Fprintln(w)

	// 3. Validation
	v := r.Validation
	fmt.Fprintf(w, "Validation: %d check-config error(s), %d warning(s); %d blueprint(s) checked (%d error(s))\n",
		len(v.CheckConfigErrors), len(v.CheckConfigWarnings), v.BlueprintsChecked, len(v.BlueprintErrors))
	for _, e := range v.CheckConfigErrors {
		printIssue(w, "ERROR", e.Domain, e.Message)
	}
	for _, warn := range v.CheckConfigWarnings {
		printIssue(w, "WARN ", warn.Domain, warn.Message)
	}
	for _, bp := range v.BlueprintErrors {
		fmt.Fprintf(w, "  BLUEPRINT %s/%s: %s\n", bp.Domain, bp.Path, bp.Message)
	}
	fmt.Fprintf(w, "Unsupported automation items: %d trigger(s), %d condition(s), %d action(s)\n",
		len(v.UnsupportedTriggers), len(v.UnsupportedConditions), len(v.UnsupportedActions))
	for _, list := range [][]UnsupportedAutomItem{v.UnsupportedTriggers, v.UnsupportedConditions, v.UnsupportedActions} {
		for _, item := range list {
			fmt.Fprintf(w, "  - [%s] %s (%s): %s\n", item.Kind, item.Location, item.Specifier, item.Reason)
		}
	}
	fmt.Fprintln(w)

	// 4. Templates
	t := r.Templates
	haInfo := "not run (pass -ha-python <venv> to diff against real HA)"
	if t.HAChecked {
		haInfo = fmt.Sprintf("%d diff(s) vs real HA", t.HADiffs)
	}
	fmt.Fprintf(w, "Templates: %d total (%d ok, %d needs_context, %d compile_error, %d render_error); HA diff: %s\n",
		t.Total, t.OK, t.NeedsContext, t.CompileErrors, t.RenderErrors, haInfo)
	for _, ce := range t.CustomTemplateErrors {
		fmt.Fprintf(w, "  CUSTOM_TEMPLATE ERROR: %s\n", ce)
	}
	for _, item := range t.Items {
		switch item.Status {
		case TemplateCompileError:
			fmt.Fprintf(w, "  COMPILE_ERROR %s: %s (at %s)\n", truncateStr(item.Template, 72), item.CompileError, strings.Join(item.Locations, ", "))
		case TemplateHADiff:
			fmt.Fprintf(w, "  HA_DIFF       %s: %s (at %s)\n", truncateStr(item.Template, 72), item.Diff, strings.Join(item.Locations, ", "))
		case TemplateRenderError:
			fmt.Fprintf(w, "  RENDER_ERROR  %s: %s (at %s)\n", truncateStr(item.Template, 72), item.RenderError, strings.Join(item.Locations, ", "))
		}
	}
	fmt.Fprintln(w)

	// 5. Summary
	fmt.Fprintf(w, "Summary: %s\n", strings.ToUpper(strings.ReplaceAll(r.Summary.Status, "_", " ")))
	for _, b := range r.Summary.Blockers {
		fmt.Fprintf(w, "  BLOCKER: %s\n", b)
	}
	for _, warn := range r.Summary.Warnings {
		fmt.Fprintf(w, "  WARNING: %s\n", warn)
	}
}

func formatIntegrationMeta(it IntegrationStatus) string {
	var parts []string
	if it.CustomName != "" {
		if it.CustomVersion != "" {
			parts = append(parts, fmt.Sprintf("%s v%s", it.CustomName, it.CustomVersion))
		} else {
			parts = append(parts, it.CustomName)
		}
	}
	if len(it.Sources) > 0 {
		parts = append(parts, strings.Join(it.Sources, "+"))
	}
	if it.ConfigEntries > 0 {
		parts = append(parts, fmt.Sprintf("%d config_entry(%d active)", it.ConfigEntries, it.ActiveEntries))
	}
	if it.IgnoredOnly {
		parts = append(parts, "ignored-only")
	}
	if len(parts) == 0 {
		return ""
	}
	return " (" + strings.Join(parts, ", ") + ")"
}

func printIssue(w io.Writer, label, dom, msg string) {
	if dom != "" {
		fmt.Fprintf(w, "  %s [%s] %s\n", label, dom, msg)
	} else {
		fmt.Fprintf(w, "  %s %s\n", label, msg)
	}
}

func truncateStr(s string, maxLen int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) <= maxLen {
		return fmt.Sprintf("%q", s)
	}
	return fmt.Sprintf("%q...", s[:maxLen-3])
}
