// Package coreconfig is the instance's core configuration (HA's
// homeassistant.core_config.Config): location, unit system, time zone,
// currency, country, language and URLs, persisted in .storage/core.config,
// plus the set of loaded components.
package coreconfig

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/units"
)

// Storage key and version of core.config.
const (
	StorageKey          = "core.config"
	StorageVersion      = 1
	StorageMinorVersion = 4
)

// DefaultRadius is the home zone radius in meters (DEFAULT_RADIUS).
const DefaultRadius = 100

// Source is where the configuration came from (ConfigSource).
type Source string

// Configuration sources.
const (
	SourceDefault    Source = "default"
	SourceDiscovered Source = "discovered"
	SourceStorage    Source = "storage"
	SourceYAML       Source = "yaml"
)

// issueDomain is the domain of the issues core config raises.
const issueDomain = "homeassistant"

// Config is the core configuration. Numeric location fields keep the Python
// type they were loaded or set with (int64 or float64), so a file written
// by Home Assistant is written back unchanged.
type Config struct {
	hass   *core.Hass
	store  *storage.Store
	issues *registry.IssueRegistry
	log    *slog.Logger

	mu           sync.RWMutex
	latitude     any
	longitude    any
	elevation    any
	radius       any
	locationName string
	timeZone     string
	units        *units.System
	internalURL  *string
	externalURL  *string
	currency     string
	country      *string
	language     string
	source       Source
	debug        bool
	// allowDirs and allowURLs are allowlist_external_dirs and
	// allowlist_external_urls (sets in HA, kept in insertion order).
	allowDirs     []string
	allowURLs     []string
	authProviders []*pyval.Dict
	customize     *customize

	components ComponentSet
}

// AuthProviders returns the validated auth_providers from configuration.yaml,
// or nil when not configured.
func (c *Config) AuthProviders() []*pyval.Dict {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if len(c.authProviders) == 0 {
		return nil
	}
	return append([]*pyval.Dict(nil), c.authProviders...)
}

// Options configure New.
type Options struct {
	// Issues receives the currency and country issues; nil disables them.
	Issues *registry.IssueRegistry
	// ReadOnly loads but never writes core.config.
	ReadOnly bool
}

// New returns the default configuration of h (Config.__init__ plus
// async_initialize). It sets h's time zone to UTC and unit system to metric.
func New(h *core.Hass, o Options) *Config {
	c := &Config{
		hass: h,
		store: storage.New(h, StorageVersion, StorageMinorVersion, StorageKey, storage.Options{
			Private:  true,
			ReadOnly: o.ReadOnly,
			Migrate:  migrateCoreConfig,
		}),
		issues:       o.Issues,
		log:          h.Log,
		latitude:     int64(0),
		longitude:    int64(0),
		elevation:    int64(0),
		radius:       int64(DefaultRadius),
		locationName: "Home",
		timeZone:     "UTC",
		units:        units.Metric,
		currency:     "EUR",
		language:     "en",
		source:       SourceDefault,
	}
	c.components.init()
	media := c.Path("media")
	if isDockerEnv() {
		media = "/media"
	}
	c.allowDirs = []string{c.Path("www"), media}
	h.SetTimeZone(time.UTC)
	units.SetFor(h, units.Metric)
	return c
}

// resolvePathSafe resolves symlinks on the deepest existing ancestor of p,
// failing if any existing path component (including a dangling leaf symlink)
// cannot be resolved.
func resolvePathSafe(p string) (string, error) {
	cur := filepath.Clean(p)
	var tail []string
	for {
		_, err := os.Lstat(cur)
		if err == nil {
			resolved, evalErr := filepath.EvalSymlinks(cur)
			if evalErr != nil {
				return "", evalErr
			}
			for _, t := range slices.Backward(tail) {
				resolved = filepath.Join(resolved, t)
			}
			return resolved, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return cur, nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// IsAllowedPath is is_allowed_path: path (or its parent when it does not
// exist), resolved, is inside an allowlist_external_dirs directory.
func (c *Config) IsAllowedPath(path string) bool {
	p, err := filepath.Abs(path)
	if err != nil {
		return false
	}
	p, err = resolvePathSafe(p)
	if err != nil {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, d := range c.allowDirs {
		d = filepath.Clean(d)
		if rd, err := filepath.EvalSymlinks(d); err == nil {
			d = rd
		}
		if p == d || strings.HasPrefix(p, d+string(filepath.Separator)) || d == string(filepath.Separator) {
			return true
		}
	}
	return false
}

func isDockerEnv() bool {
	for _, p := range []string{"/.dockerenv", "/run/.containerenv"} {
		if _, err := os.Stat(p); err == nil {
			return true
		}
	}
	_, k8s := os.LookupEnv("KUBERNETES_SERVICE_HOST")
	return k8s
}

// Path returns a path inside the config dir (Config.path).
func (c *Config) Path(elem ...string) string {
	return filepath.Join(append([]string{c.hass.ConfigDir}, elem...)...)
}

// Location returns latitude and longitude.
func (c *Config) Location() (lat, lon float64) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	lat, _ = pyval.AsFloat(c.latitude)
	lon, _ = pyval.AsFloat(c.longitude)
	return lat, lon
}

// HomeZone returns latitude, longitude and radius as stored: an int stays
// an int, as on hass.config.
func (c *Config) HomeZone() (lat, lon, radius any) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.latitude, c.longitude, c.radius
}

// Elevation returns the elevation in meters.
func (c *Config) Elevation() float64 {
	c.mu.RLock()
	defer c.mu.RUnlock()
	f, _ := pyval.AsFloat(c.elevation)
	return f
}

// LocationName returns the instance name.
func (c *Config) LocationName() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.locationName
}

// TimeZone returns the time zone name.
func (c *Config) TimeZone() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.timeZone
}

// Units returns the unit system.
func (c *Config) Units() *units.System {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.units
}

// Currency returns the currency code.
func (c *Config) Currency() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.currency
}

// Country returns the country code, nil when not configured.
func (c *Config) Country() *string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.country
}

// Language returns the language code.
func (c *Config) Language() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.language
}

// InternalURL returns the configured internal URL, nil when unset.
func (c *Config) InternalURL() *string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.internalURL
}

// ExternalURL returns the configured external URL, nil when unset.
func (c *Config) ExternalURL() *string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.externalURL
}

// Source returns where the configuration came from.
func (c *Config) Source() Source {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.source
}

// Components returns the loaded components and platforms.
func (c *Config) Components() *ComponentSet { return &c.components }

func hasPath(u string) bool {
	p, err := url.Parse(u)
	return err == nil && p.Path != "" && p.Path != "/"
}

// Load reads core.config (Config.async_load). A missing file keeps the
// defaults.
func (c *Config) Load() error {
	raw, err := c.store.Load()
	if err != nil {
		return err
	}
	data, _ := raw.(*pyval.Dict)
	if data == nil || data.Len() == 0 {
		return nil
	}
	for _, k := range []string{"external_url", "internal_url"} {
		if v, _ := data.GetStr(k); pyval.Truthy(v) {
			if s, ok := v.(string); ok && hasPath(s) {
				c.log.Warn(fmt.Sprintf("Invalid %s set. It's not allowed to have a path", k))
			}
		}
	}
	kw := pyval.NewDict()
	for _, k := range []string{"latitude", "longitude", "elevation", "unit_system_v2", "location_name",
		"time_zone", "currency", "country", "language"} {
		v, _ := data.GetStr(k)
		if k == "unit_system_v2" {
			k = "unit_system"
		}
		_ = kw.Set(k, v)
	}
	// external_url / internal_url default to Undefined (keep), the rest to
	// None (keep, except country which None clears).
	for _, k := range []string{"external_url", "internal_url"} {
		if v, ok := data.GetStr(k); ok {
			_ = kw.Set(k, v)
		}
	}
	r, ok := data.GetStr("radius")
	if !ok {
		return &storage.CorruptError{Key: StorageKey, Path: c.store.Path(), Err: errors.New("missing radius")}
	}
	_ = kw.Set("radius", r)
	return c.update(kw, SourceStorage)
}

// Save writes core.config now (Config._async_store).
func (c *Config) Save() error { return c.store.Save(c.dataToSave()) }

// updateKeys are the keyword arguments of Config._async_update.
var updateKeys = []string{"country", "currency", "elevation", "external_url", "internal_url", "language",
	"latitude", "location_name", "longitude", "radius", "time_zone", "unit_system"}

// Update applies kw (async_update's keyword arguments, already validated),
// stores the configuration, fires core_config_updated with kw and raises or
// clears the currency and country issues.
func (c *Config) Update(kw *pyval.Dict) error {
	for _, k := range kw.Keys() {
		if s, _ := k.(string); !slices.Contains(updateKeys, s) {
			return fmt.Errorf("_async_update() got an unexpected keyword argument '%v'", k)
		}
	}
	if err := c.update(kw, SourceStorage); err != nil {
		return err
	}
	if err := c.Save(); err != nil {
		return err
	}
	_ = c.hass.Bus.Fire(core.EventCoreConfigUpdate, kw.Copy(), core.OriginLocal, nil)
	c.RaiseIssues()
	return nil
}

// update is Config._async_update. None leaves a field unchanged except
// country, external_url and internal_url, where only an absent key does.
func (c *Config) update(kw *pyval.Dict, source Source) error {
	get := func(k string) (any, bool) {
		v, ok := kw.GetStr(k)
		return v, ok && v != nil
	}
	var (
		hasTZ  bool
		tzName string
		tzLoc  *time.Location
	)
	if v, ok := get("time_zone"); ok {
		tzName, _ = v.(string)
		loc, err := LoadTimeZone(tzName)
		if err != nil {
			return err
		}
		hasTZ = true
		tzLoc = loc
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.source = source
	if v, ok := kw.GetStr("country"); ok {
		c.country = optStr(v)
	}
	if v, ok := get("currency"); ok {
		c.currency, _ = v.(string)
	}
	if v, ok := get("elevation"); ok {
		c.elevation = v
	}
	if v, ok := kw.GetStr("external_url"); ok {
		c.externalURL = optStr(v)
	}
	if v, ok := kw.GetStr("internal_url"); ok {
		c.internalURL = optStr(v)
	}
	if v, ok := get("language"); ok {
		c.language, _ = v.(string)
	}
	if v, ok := get("latitude"); ok {
		c.latitude = v
	}
	if v, ok := get("location_name"); ok {
		c.locationName, _ = v.(string)
	}
	if v, ok := get("longitude"); ok {
		c.longitude = v
	}
	if v, ok := get("radius"); ok {
		c.radius = v
	}
	if hasTZ {
		c.timeZone = tzName
		c.hass.SetTimeZone(tzLoc)
	}
	if v, ok := get("unit_system"); ok {
		s, _ := v.(string)
		sys, err := units.SystemFor(s)
		if err != nil {
			sys = units.Metric
		}
		c.units = sys
		units.SetFor(c.hass, sys)
	}
	return nil
}

// LoadTimeZone returns the zone for an IANA name (dt_util.get_time_zone),
// with HA's error message for an unknown one.
func LoadTimeZone(name string) (*time.Location, error) {
	// Go accepts "" and "Local" as the process zone; zoneinfo does not.
	// Absolute paths are refused by Go itself.
	if name != "" && name != "Local" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc, nil
		}
	}
	return nil, fmt.Errorf("Received invalid time zone %s", name)
}

func optStr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

// dataToSave is Config._async_store's payload.
func (c *Config) dataToSave() *pyval.Dict {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return pyval.DictOf(
		"latitude", c.latitude,
		"longitude", c.longitude,
		"elevation", c.elevation,
		"unit_system_v2", c.units.Name,
		"location_name", c.locationName,
		"time_zone", c.timeZone,
		"external_url", pyval.Ptr(c.externalURL),
		"internal_url", pyval.Ptr(c.internalURL),
		"currency", c.currency,
		"country", pyval.Ptr(c.country),
		"language", c.language,
		"radius", c.radius,
	)
}

// RaiseIssues creates or deletes the historic_currency and
// country_not_configured issues.
func (c *Config) RaiseIssues() {
	if c.issues == nil {
		return
	}
	currency, country := c.Currency(), c.Country()
	learnMore := "homeassistant://config/general"
	if HistoricCurrencies[currency] {
		_, _ = c.issues.GetOrCreate(issueDomain, "historic_currency", registry.IssueCreate{
			LearnMoreURL: &learnMore, Severity: registry.SeverityWarning, TranslationKey: "historic_currency",
			TranslationPlaceholders: pyval.DictOf("currency", currency),
		})
	} else {
		c.issues.Delete(issueDomain, "historic_currency")
	}
	if country == nil {
		_, _ = c.issues.GetOrCreate(issueDomain, "country_not_configured", registry.IssueCreate{
			LearnMoreURL: &learnMore, Severity: registry.SeverityWarning, TranslationKey: "country_not_configured",
		})
	} else {
		c.issues.Delete(issueDomain, "country_not_configured")
	}
}

// AsDict is Config.as_dict (the get_config payload).
func (c *Config) AsDict() *pyval.Dict {
	c.mu.RLock()
	defer c.mu.RUnlock()
	unitDict := pyval.NewDict()
	for _, kv := range c.units.AsDict() {
		_ = unitDict.Set(kv[0], kv[1])
	}
	dirs := make([]any, len(c.allowDirs))
	for i, d := range c.allowDirs {
		dirs[i] = d
	}
	urls := make([]any, len(c.allowURLs))
	for i, u := range c.allowURLs {
		urls[i] = u
	}
	comps := c.components.List()
	compList := make([]any, len(comps))
	for i, s := range comps {
		compList[i] = s
	}
	return pyval.DictOf(
		"allowlist_external_dirs", pyval.NewList(dirs...),
		"allowlist_external_urls", pyval.NewList(urls...),
		"components", pyval.NewList(compList...),
		"config_dir", c.hass.ConfigDir,
		"config_source", string(c.source),
		"country", pyval.Ptr(c.country),
		"currency", c.currency,
		"debug", c.debug,
		"elevation", c.elevation,
		"external_url", pyval.Ptr(c.externalURL),
		"internal_url", pyval.Ptr(c.internalURL),
		"language", c.language,
		"latitude", c.latitude,
		"location_name", c.locationName,
		"logging", pyval.DictOf("log_file_disabled_reason", nil),
		"longitude", c.longitude,
		"radius", c.radius,
		"recovery_mode", false,
		"safe_mode", false,
		"state", string(c.hass.State()),
		"time_zone", c.timeZone,
		"unit_system", unitDict,
		"version", compat.HAVersion,
		"whitelist_external_dirs", pyval.NewList(dirs...),
	)
}

// migrateCoreConfig is ConfigStore._async_migrate_func (1.1 → 1.4).
func migrateCoreConfig(oldMajor, oldMinor int, oldData any) (any, error) {
	if oldMajor > 1 {
		return nil, &storage.UnsupportedVersionError{Key: StorageKey, Found: oldMajor, Max: StorageVersion}
	}
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	if oldMajor == 1 && oldMinor < 2 {
		// 1.2 replaces "imperial" with "us_customary" under unit_system_v2.
		orig, _ := d.GetStr("unit_system")
		if s, ok := orig.(string); ok && s == "imperial" {
			_ = d.Set("unit_system_v2", "us_customary")
		} else {
			_ = d.Set("unit_system_v2", orig)
		}
	}
	if oldMajor == 1 && oldMinor < 3 {
		// 1.3 adds language (defaults to "en"; shortcut: does not read owner's frontend user store).
		_ = d.Set("language", "en")
	}
	if oldMajor == 1 && oldMinor < 4 {
		// 1.4 adds radius with DefaultRadius.
		if _, present := d.GetStr("radius"); !present {
			_ = d.Set("radius", int64(DefaultRadius))
		}
	}
	return d, nil
}
