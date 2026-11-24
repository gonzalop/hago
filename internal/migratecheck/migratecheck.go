// Package migratecheck inspects an existing Home Assistant config directory
// without modifying it and reports readiness for migrating to hago.
package migratecheck

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/config"
)

// Options configures a migrate-check run.
type Options struct {
	Dir      string
	HAPython string
	Now      time.Time
	Log      *slog.Logger
}

// Report is the structured output of migrate-check.
type Report struct {
	ConfigDir         string             `json:"config_dir"`
	HAVersion         string             `json:"ha_version,omitempty"`
	HagoCompatVersion string             `json:"hago_compat_version"`
	Summary           Summary            `json:"summary"`
	Integrations      IntegrationsReport `json:"integrations"`
	Storage           StorageReport      `json:"storage"`
	Validation        ValidationReport   `json:"validation"`
	Templates         TemplatesReport    `json:"templates"`
}

// Summary rolls up the readiness verdict and counts across every check.
type Summary struct {
	Status   string   `json:"status"` // ready | needs_review | blocked
	Blockers []string `json:"blockers,omitempty"`
	Warnings []string `json:"warnings,omitempty"`
}

var defaultNow = time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)

// Run analyzes opts.Dir without modifying it and returns a migration report.
func Run(ctx context.Context, opts Options) (*Report, error) {
	if strings.TrimSpace(opts.Dir) == "" {
		return nil, fmt.Errorf("config directory is required")
	}
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return nil, err
	}
	st, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", dir)
	}
	now := opts.Now
	if now.IsZero() {
		now = defaultNow
	}
	log := opts.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}

	rep := &Report{
		ConfigDir:         dir,
		HAVersion:         readVersionFile(dir),
		HagoCompatVersion: compat.HAVersion,
	}

	var yamlCfg *config.Config
	yamlPath := filepath.Join(dir, config.YAMLFile)
	if fi, err := os.Stat(yamlPath); err == nil && fi.Mode().IsRegular() {
		yamlCfg, _ = config.LoadFile(dir, slog.New(slog.DiscardHandler))
	}

	rep.Integrations = classifyIntegrations(dir, yamlCfg)
	rep.Storage = checkStorage(dir, rep.HAVersion)
	rep.Validation = checkValidation(dir, yamlCfg, log)
	markAutomationIntegrationStatus(&rep.Integrations, rep.Validation)

	tpls, err := checkTemplates(ctx, dir, yamlCfg, opts.HAPython, now, log)
	if err != nil {
		return nil, err
	}
	rep.Templates = tpls
	rep.Summary = buildSummary(rep)
	return rep, nil
}

func readVersionFile(dir string) string {
	b, err := os.ReadFile(filepath.Join(dir, ".HA_VERSION"))
	if err != nil {
		return ""
	}
	ver, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(ver)
}

func buildSummary(rep *Report) Summary {
	var s Summary
	if len(rep.Validation.CheckConfigErrors) > 0 {
		s.Blockers = append(s.Blockers, fmt.Sprintf("%d check-config error(s)", len(rep.Validation.CheckConfigErrors)))
	}
	if rep.Storage.Counts.Error > 0 {
		s.Blockers = append(s.Blockers, fmt.Sprintf("%d .storage file(s) failed to load or require HA storage migration", rep.Storage.Counts.Error))
	}
	if rep.Storage.Counts.Diff > 0 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%d .storage file(s) would be rewritten on save", rep.Storage.Counts.Diff))
	}
	if rep.Integrations.Counts.Unsupported > 0 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%d unsupported integration(s)", rep.Integrations.Counts.Unsupported))
	}
	if rep.Integrations.Counts.CustomComponent > 0 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%d custom component(s) (hago does not run Python custom_components)", rep.Integrations.Counts.CustomComponent))
	}
	if rep.Integrations.Counts.Partial > 0 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%d partially supported integration(s)", rep.Integrations.Counts.Partial))
	}
	if n := len(rep.Validation.UnsupportedTriggers) + len(rep.Validation.UnsupportedConditions) + len(rep.Validation.UnsupportedActions); n > 0 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%d unsupported trigger/condition/action item(s)", n))
	}
	if n := len(rep.Validation.BlueprintErrors); n > 0 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%d blueprint error(s)", n))
	}
	if rep.Templates.CompileErrors > 0 {
		s.Blockers = append(s.Blockers, fmt.Sprintf("%d Jinja template compile error(s)", rep.Templates.CompileErrors))
	}
	if len(rep.Templates.CustomTemplateErrors) > 0 {
		s.Blockers = append(s.Blockers, fmt.Sprintf("%d custom_templates error(s)", len(rep.Templates.CustomTemplateErrors)))
	}
	if rep.Templates.HADiffs > 0 {
		s.Blockers = append(s.Blockers, fmt.Sprintf("%d template render difference(s) vs real HA", rep.Templates.HADiffs))
	}
	if rep.Templates.RenderErrors > 0 {
		s.Warnings = append(s.Warnings, fmt.Sprintf("%d template runtime render error(s)", rep.Templates.RenderErrors))
	}

	switch {
	case len(s.Blockers) > 0:
		s.Status = "blocked"
	case len(s.Warnings) > 0:
		s.Status = "needs_review"
	default:
		s.Status = "ready"
	}
	return s
}
