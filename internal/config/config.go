// Package config is config.py: loading configuration.yaml and reporting
// component config errors the way HA words them.
package config

import (
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// YAMLFile is YAML_CONFIG_FILE.
const YAMLFile = "configuration.yaml"

// Config is a loaded configuration.yaml.
type Config struct {
	Dir  string
	Data *pyval.Dict
	Refs *hayaml.Refs
	// NotifySetupError, when set, is async_notify_setup_error for
	// ProcessSetup.
	NotifySetupError func(component, link string)
}

// Load is async_hass_config_yaml.
//
// shortcut: a missing configuration.yaml loads as empty (HA writes a
// default one).
func Load(dir string, log *slog.Logger) (*Config, error) {
	c, err := LoadFile(dir, log)
	// Only configuration.yaml itself: a missing !include is an error.
	if _, serr := os.Stat(filepath.Join(dir, YAMLFile)); errors.Is(serr, fs.ErrNotExist) {
		return &Config{Dir: dir, Data: pyval.NewDict(), Refs: hayaml.NewRefs()}, nil
	}
	if err != nil {
		return nil, err
	}
	var invalid []any
	for i := range c.Data.Len() {
		k, _ := c.Data.At(i)
		if !validDomainKey(k) {
			suffix := ""
			if p, ok := c.findAnnotation([]any{k}); ok {
				suffix = c.at(p)
			}
			log.Error("Invalid domain '" + pyval.Str(k) + "'" + suffix)
			invalid = append(invalid, k)
		}
	}
	for _, k := range invalid {
		c.Data.Delete(k)
	}
	if err := c.mergePackages(log); err != nil {
		return nil, err
	}
	return c, nil
}

// LoadFile is load_yaml_config_file: configuration.yaml with None
// sections made empty dicts. A missing file is an fs.ErrNotExist error.
func LoadFile(dir string, log *slog.Logger) (*Config, error) {
	c := &Config{Dir: dir, Data: pyval.NewDict(), Refs: hayaml.NewRefs()}
	path := filepath.Join(dir, YAMLFile)
	l := &hayaml.Loader{ConfigDir: dir}
	v, err := l.LoadFile(path)
	if err != nil {
		var ye *hayaml.Error
		if errors.As(err, &ye) && ye.Pos.File != "" {
			ye.Pos.File = c.rel(ye.Pos.File)
		}
		return nil, err
	}
	for _, w := range l.Warnings {
		log.Warn(w.Pos.String() + ": " + w.Msg)
	}
	if v.Kind == hayaml.Null {
		return c, nil
	}
	if v.Kind != hayaml.Map {
		msg := "The configuration file " + YAMLFile + " does not contain a dictionary"
		log.Error(msg)
		return nil, &core.HomeAssistantError{Msg: msg}
	}
	py, err := hayaml.ToPy(v, c.Refs)
	if err != nil {
		return nil, err
	}
	c.Data = py.(*pyval.Dict)
	// Convert values to dictionaries if they are None.
	for i := range c.Data.Len() {
		k, val := c.Data.At(i)
		if !pyval.Truthy(val) {
			_ = c.Data.Set(k, pyval.NewDict())
		}
	}
	return c, nil
}

// DomainKey is cv.domain_key: the domain of a top level key.
func DomainKey(k any) (string, error) {
	if !validDomainKey(k) {
		return "", &schema.Invalid{Msg: "invalid domain", Path: []any{k}}
	}
	return DomainOf(k.(string)), nil
}

// validDomainKey reports whether k is "domain" or "domain label", with no
// empty label and no surrounding spaces.
func validDomainKey(k any) bool {
	s, ok := k.(string)
	if !ok {
		return false
	}
	domain, label, _ := strings.Cut(s, " ")
	if strings.Trim(label, " ") == "" {
		domain = s
	}
	return domain != "" && strings.Trim(domain, " ") == domain
}

// Near is cv._deprecated_or_removed's "near <file>:<line> " for a
// mapping of the config, "" for a value without a source.
func (c *Config) Near(v any) string {
	if p, ok := c.Refs.Of(v); ok {
		return "near " + p.File + ":" + pyval.Str(int64(p.Line)) + " "
	}
	return ""
}

// Domain is config.get(domain): the section, or nil.
func (c *Config) Domain(domain string) any {
	v, _ := c.Data.GetStr(domain)
	return v
}

func (c *Config) rel(path string) string {
	if r, err := filepath.Rel(c.Dir, path); err == nil {
		return r
	}
	return path
}

// maxSubErrorLength is MAX_VALIDATION_ERROR_ITEM_LENGTH.
const maxSubErrorLength = 500

// SchemaError is format_schema_error: one line per error, sorted. link is
// the integration's documentation URL.
func (c *Config) SchemaError(err error, domain, link string) string {
	return c.SchemaErrorAt(err, nil, domain, link)
}

// SchemaErrorAt is SchemaError for an error of a validator run on the
// value at base (async_log_schema_error with a part of the config): the
// error paths are relative to it.
func (c *Config) SchemaErrorAt(err error, base []any, domain, link string) string {
	return c.schemaErrorAt(err, base, domain, link, false)
}

// SchemaErrorAtItem is SchemaErrorAt for an item of a validated section
// (format_schema_error of the mqtt reload): only the dicts and lists of the
// item keep their file and line, the keys and strings of the validated copy
// have none.
func (c *Config) SchemaErrorAtItem(err error, base []any, domain, link string) string {
	return c.schemaErrorAt(err, base, domain, link, true)
}

func (c *Config) schemaErrorAt(err error, base []any, domain, link string, containersOnly bool) string {
	var iv *schema.Invalid
	if !errors.As(err, &iv) {
		return err.Error()
	}
	leaves := iv.Errors
	if len(leaves) == 0 {
		leaves = []*schema.Invalid{iv}
	}
	lines := make([]string, len(leaves))
	for i, l := range leaves {
		lines[i] = c.stringifyInvalid(l, base, domain, link, containersOnly)
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// stringifyInvalid is stringify_invalid.
func (c *Config) stringifyInvalid(e *schema.Invalid, base []any, domain, link string, containersOnly bool) string {
	full := append(slices.Clone(base), e.Path...)
	at := full
	if containersOnly {
		for len(at) > len(base) {
			v, _ := c.byPath(at)
			if _, isDict := v.(*pyval.Dict); isDict {
				break
			}
			if _, isList := v.(*pyval.List); isList {
				break
			}
			at = at[:len(at)-1]
		}
	}
	var prefix string
	if integration, platform, ok := strings.Cut(domain, "."); ok {
		prefix = "Invalid config for '" + platform + "' from integration '" + integration + "'"
	} else {
		prefix = "Invalid config for '" + domain + "'"
	}
	suffix := ""
	if domain != "homeassistant" && link != "" {
		suffix = ", please check the docs at " + link
	}
	if p, ok := c.findAnnotation(at); ok {
		prefix += c.at(p)
	}
	parts := make([]string, len(e.Path))
	for i, m := range e.Path {
		parts[i] = pathStr(m)
	}
	path := strings.Join(parts, "->")
	var last string
	if len(e.Path) > 0 {
		last = pathStr(e.Path[len(e.Path)-1])
	}
	switch {
	case e.Code == schema.CodeExtraKeys:
		msg := prefix + ": '" + last + "' is an invalid option for '" + domain + "'"
		if len(e.Candidates) > 0 {
			quoted := make([]string, len(e.Candidates))
			for i, cand := range e.Candidates {
				quoted[i] = "'" + cand + "'"
			}
			msg += " (did you mean " + strings.Join(quoted, " or ") + "?)"
		}
		return msg + ", check: " + path + suffix
	case e.Msg == "required key not provided":
		return prefix + ": required key '" + last + "' not provided" + suffix
	}
	output := e.Msg
	if len(e.Path) > 0 && e.Code != schema.CodeKey {
		if _, ok := e.Path[len(e.Path)-1].(string); ok {
			output += " for dictionary value" // probatio's error_type
		}
	}
	got, _ := c.byPath(full)
	summary := pyval.Repr(got)
	if len(summary) > maxSubErrorLength {
		summary = summary[:maxSubErrorLength-3] + "..."
	}
	return fmt.Sprintf("%s: %s '%s', got %s%s", prefix, output, path, summary, suffix)
}

func pathStr(m any) string {
	switch x := m.(type) {
	case schema.Group:
		return x.PyRepr()
	case int:
		return pyval.Str(int64(x))
	}
	return pyval.Str(m)
}

// byPath is _get_by_path: the value at path, or nil.
func (c *Config) byPath(path []any) (any, bool) {
	var v any = c.Data
	for _, k := range path {
		k = bareKey(k)
		switch x := v.(type) {
		case *pyval.Dict:
			var ok bool
			if v, ok = x.Get(k); !ok {
				return nil, false
			}
		case *pyval.List:
			i, ok := k.(int64)
			if !ok {
				if n, isInt := k.(int); isInt {
					i, ok = int64(n), true
				}
			}
			if !ok || i < -int64(len(x.Items)) || i >= int64(len(x.Items)) {
				return nil, false
			}
			if i < 0 {
				i += int64(len(x.Items))
			}
			v = x.Items[i]
		case string:
			// Python indexes a str by code point.
			rs := []rune(x)
			i, ok := k.(int)
			if !ok || i < -len(rs) || i >= len(rs) {
				return nil, false
			}
			if i < 0 {
				i += len(rs)
			}
			v = string(rs[i])
		default:
			return nil, false
		}
	}
	return v, true
}

// annotation is _get_annotation of the item at path.
func (c *Config) annotation(path []any) (hayaml.Pos, bool) {
	item, ok := c.byPath(path)
	if !ok {
		return hayaml.Pos{}, false
	}
	switch item.(type) {
	case *pyval.Dict, *pyval.List:
		return c.Refs.Of(item)
	case string:
		if len(path) == 0 {
			return hayaml.Pos{}, false
		}
		parent, _ := c.byPath(path[:len(path)-1])
		k := path[len(path)-1]
		if n, ok := k.(int); ok {
			k = int64(n)
		}
		return c.Refs.Item(parent, k)
	}
	return hayaml.Pos{}, false
}

// bareKey is k, with a group's VirtualPathComponent as its name (it
// compares equal to it in Python).
func bareKey(k any) any {
	if g, ok := k.(schema.Group); ok {
		return string(g)
	}
	return k
}

// keyAnnotation is find_annotation_for_key.
func (c *Config) keyAnnotation(path []any, tail any) (hayaml.Pos, bool) {
	d, _ := c.byPath(path)
	if dict, ok := d.(*pyval.Dict); ok {
		return c.Refs.Key(dict, bareKey(tail))
	}
	return hayaml.Pos{}, false
}

// findAnnotation is find_annotation.
func (c *Config) findAnnotation(path []any) (hayaml.Pos, bool) {
	return c.findRec(slices.Clone(path), nil, false)
}

func (c *Config) findRec(path []any, tail any, hasTail bool) (hayaml.Pos, bool) {
	item, _ := c.byPath(path)
	if _, ok := item.(*pyval.Dict); ok && hasTail {
		if p, ok := c.keyAnnotation(path, tail); ok {
			return p, true
		}
	}
	switch item.(type) {
	case *pyval.Dict, *pyval.List:
		if len(path) > 0 {
			if p, ok := c.keyAnnotation(path[:len(path)-1], path[len(path)-1]); ok {
				return p, true
			}
		}
	}
	if p, ok := c.annotation(path); ok {
		return p, true
	}
	if len(path) == 0 {
		return hayaml.Pos{}, false
	}
	here := slices.Clone(path)
	tail = path[len(path)-1]
	if p, ok := c.findRec(path[:len(path)-1], tail, true); ok {
		return p, true
	}
	return c.annotation(here)
}

// Process is the schema step of async_process_component_config: section
// through sch, logging HA's error when it fails; ok is false then, and
// the integration does not set up.
//
// shortcut: only the one-schema case (CONFIG_SCHEMA); no platforms and no
// config.py validators yet.
func (c *Config) Process(log *slog.Logger, domain string, sch schema.Validator) (any, bool) {
	out, err := sch(c.Data)
	if err != nil {
		log.Error(c.SchemaError(err, domain, metadata.Documentation(domain)))
		return nil, false
	}
	return out, true
}

// ProcessSetup is Process at an integration's setup: an invalid section
// also fails the setup (_async_setup_component's "Invalid config."),
// logged and notified.
func (c *Config) ProcessSetup(log *slog.Logger, domain string, sch schema.Validator) (any, bool) {
	out, ok := c.Process(log, domain, sch)
	if !ok {
		log.Error("Setup failed for '" + domain + "': Invalid config.")
		if c.NotifySetupError != nil {
			c.NotifySetupError(domain, metadata.Documentation(domain))
		}
	}
	return out, ok
}

// ProcessReload is the validation of EntityComponent.async_prepare_reload:
// Process, but an invalid section is a config_validation_err
// ServiceValidationError for the reload service to raise.
func (c *Config) ProcessReload(log *slog.Logger, domain string, sch schema.Validator) (any, error) {
	out, err := sch(c.Data)
	if err == nil {
		return out, nil
	}
	log.Error(c.SchemaError(err, domain, metadata.Documentation(domain)))
	ph := map[string]string{"domain": domain, "error": err.Error(), "p_name": domain, "config_file": "?", "line": "?"}
	if iv, ok := errors.AsType[*schema.Invalid](err); ok {
		first := iv.Leaves()[0]
		ph["error"] = first.Error()
		if p, ok := c.findAnnotation(first.Path); ok {
			ph["config_file"], ph["line"] = c.rel(p.File), strconv.Itoa(p.Line)
		}
	}
	return nil, &core.ServiceValidationError{TranslationDomain: "homeassistant", TranslationKey: "config_validation_err",
		Placeholders: ph, Order: []string{"domain", "error", "p_name", "config_file", "line"}}
}

// LoadError is the ServiceValidationError async_prepare_reload raises
// when configuration.yaml does not load.
func LoadError(err error) error {
	return &core.ServiceValidationError{Message: "Failed to load configuration: " + err.Error()}
}

const defaultYAML = `
# Loads default set of integrations. Do not remove.
default_config:

# Load frontend themes from the themes folder
frontend:
  themes: !include_dir_merge_named themes

automation: !include automations.yaml
script: !include scripts.yaml
scene: !include scenes.yaml
`

const defaultSecretsYAML = `
# Use this file to store secrets like usernames and passwords.
# Learn more at https://www.home-assistant.io/docs/configuration/secrets/
some_password: welcome
`

// EnsureExists creates a default configuration.yaml (and its included files)
// in dir when configuration.yaml does not exist yet, matching HA's
// async_ensure_config_exists. Existing files are never overwritten.
func EnsureExists(dir, haVersion string) (bool, error) {
	cfgPath := filepath.Join(dir, YAMLFile)
	if _, err := os.Stat(cfgPath); err == nil {
		return false, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return false, err
	}
	if err := os.WriteFile(cfgPath, []byte(defaultYAML), 0o644); err != nil {
		return false, err
	}
	writeIfMissing := func(name, content string) error {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err == nil {
			return nil
		}
		return os.WriteFile(p, []byte(content), 0o644)
	}
	for _, f := range [][2]string{
		{"secrets.yaml", defaultSecretsYAML},
		{"automations.yaml", "[]\n"},
		{"scripts.yaml", ""},
		{"scenes.yaml", ""},
	} {
		if err := writeIfMissing(f[0], f[1]); err != nil {
			return false, err
		}
	}
	if haVersion != "" {
		if err := writeIfMissing(".HA_VERSION", haVersion); err != nil {
			return false, err
		}
	}
	return true, nil
}
