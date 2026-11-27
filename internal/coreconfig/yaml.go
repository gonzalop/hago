package coreconfig

import (
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/entityfilter"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

func inSet(set map[string]bool, msg string) schema.Validator {
	return func(v any) (any, error) {
		if s, ok := v.(string); ok && set[s] {
			return s, nil
		}
		return nil, schema.Errorf(msg)
	}
}

// The locale validators (cv.currency, cv.country, cv.language).
var (
	Currency = inSet(ActiveCurrencies, "invalid ISO 4217 formatted currency")
	Country  = inSet(metadata.Countries, "invalid ISO 3166 formatted country")
	Language = inSet(metadata.Languages, "invalid RFC 5646 formatted language")
)

// currencyOrHistoric is _validate_currency.
func currencyOrHistoric(v any) (any, error) {
	s, err := Currency(v)
	if err == nil {
		return s, nil
	}
	if s, herr := inSet(HistoricCurrencies, "")(v); herr == nil {
		return s, nil
	}
	return nil, err
}

// timeZone is cv.time_zone.
func timeZone(v any) (any, error) {
	if s, ok := v.(string); ok {
		if _, err := LoadTimeZone(s); err == nil {
			return s, nil
		}
	}
	return nil, schema.Errorf("Invalid time zone passed in. Valid options can be found here: " +
		"http://en.wikipedia.org/wiki/List_of_tz_database_time_zones")
}

// temperatureUnit is cv.temperature_unit.
func temperatureUnit(v any) (any, error) {
	switch strings.ToUpper(pyval.Str(v)) {
	case "C":
		return "°C", nil
	case "F":
		return "°F", nil
	}
	return nil, schema.Errorf("invalid temperature unit (expected C or F)")
}

func unitSystemName(v any) (any, error) {
	if s, ok := v.(string); ok && (s == "metric" || s == "us_customary" || s == "imperial") {
		return s, nil
	}
	return nil, schema.Errorf("expected 'metric' or 'us_customary' or 'imperial'")
}

// stunOrTurnURL is validate_stun_or_turn_url.
func stunOrTurnURL(v any) (any, error) {
	s := pyval.Str(v)
	if u, err := url.Parse(s); err == nil && slices.Contains([]string{"stun", "stuns", "turn", "turns"}, u.Scheme) {
		return s, nil
	}
	return nil, schema.Errorf("invalid url")
}

func dictOrList(v any) (any, error) {
	switch v.(type) {
	case *pyval.Dict, *pyval.List:
		return v, nil
	}
	return nil, schema.Errorf("expected dict or list")
}

func notIn(bad, msg string) schema.Validator {
	return func(v any) (any, error) {
		if v == bad {
			return nil, schema.Errorf(msg)
		}
		return v, nil
	}
}

// noDuplicates is _no_duplicate_auth_provider (mfa false) and
// _no_duplicate_auth_mfa_module (mfa true).
func noDuplicates(kind string, mfa bool) schema.Validator {
	return func(v any) (any, error) {
		seen := map[string]bool{}
		for _, it := range v.(*pyval.List).Items {
			d := it.(*pyval.Dict)
			typ, _ := d.GetStr("type")
			id, hasID := d.GetStr("id")
			key := pyval.Str(typ) + "\x00" + pyval.Repr(id)
			if mfa {
				key = pyval.Str(typ)
				if hasID {
					key = pyval.Str(id)
				}
			}
			if seen[key] {
				return nil, schema.Errorf(fmt.Sprintf("Duplicate %s %s found. Please add unique IDs "+
					"if you want to have the same %s twice", kind, pyval.Str(typ), kind))
			}
			seen[key] = true
		}
		return v, nil
	}
}

// authSchema is AUTH_PROVIDER_SCHEMA / MULTI_FACTOR_AUTH_MODULE_SCHEMA
// with insecure_example refused.
func authSchema(kind, insecure string) schema.Validator {
	return schema.All(schema.EnsureList, schema.ListOf(schema.NewDict(schema.AllowExtra,
		schema.F(schema.Required("type"), schema.All(schema.Str, notIn("insecure_example", insecure))),
		schema.F(schema.Optional("name"), schema.Str),
		schema.F(schema.Optional("id"), schema.Str)).Validate), noDuplicates(kind, kind == "mfa module"))
}

var (
	customizeDict = schema.NewDict(schema.AllowExtra,
		schema.F(schema.Optional("friendly_name"), schema.String),
		schema.F(schema.Optional("assumed_state"), schema.Boolean)).Validate
	customizeFields = []schema.Field{
		schema.F(schema.Default("customize", pyval.NewDict()), schema.KeyedBy(entity.ID, customizeDict)),
		schema.F(schema.Default("customize_domain", pyval.NewDict()), schema.KeyedBy(schema.String, customizeDict)),
		schema.F(schema.Default("customize_glob", pyval.NewDict()), schema.KeyedBy(schema.String, customizeDict)),
	}
	// customizeSchema is _CUSTOMIZE_CONFIG_SCHEMA.
	customizeSchema = schema.NewDict(schema.PreventExtra, customizeFields...).Validate

	dirs = schema.All(schema.EnsureList, schema.ListOf(schema.IsDir))
	// coreSchema is CORE_CONFIG_SCHEMA without _filter_bad_internal_external_urls.
	coreSchema = schema.NewDict(schema.PreventExtra, append(slices.Clone(customizeFields),
		schema.F(schema.Optional("name"), schema.CoerceStr),
		schema.F(schema.Optional("latitude"), schema.Latitude),
		schema.F(schema.Optional("longitude"), schema.Longitude),
		schema.F(schema.Optional("elevation"), schema.CoerceInt),
		schema.F(schema.Optional("radius"), schema.PositiveInt),
		schema.F(schema.Remove("temperature_unit"), temperatureUnit),
		schema.F(schema.Optional("unit_system"), unitSystemName),
		schema.F(schema.Optional("time_zone"), timeZone),
		schema.F(schema.Optional("internal_url"), schema.URL),
		schema.F(schema.Optional("external_url"), schema.URL),
		schema.F(schema.Optional("allowlist_external_dirs"), dirs),
		schema.F(schema.Optional("whitelist_external_dirs"), dirs),
		schema.F(schema.Optional("allowlist_external_urls"), schema.All(schema.EnsureList, schema.ListOf(schema.URL))),
		schema.F(schema.Default("packages", pyval.NewDict()), schema.KeyedBy(schema.String, dictOrList)),
		schema.F(schema.Optional("auth_providers"), authSchema("auth provider", "The insecure_example auth provider is for testing only.")),
		schema.F(schema.Optional("auth_mfa_modules"), authSchema("mfa module", "The insecure_example mfa module is for testing only.")),
		schema.F(schema.Optional("media_dirs"), schema.SlugKeys(schema.IsDir)),
		schema.F(schema.Remove("legacy_templates"), schema.Boolean),
		schema.F(schema.Optional("currency"), currencyOrHistoric),
		schema.F(schema.Optional("country"), Country),
		schema.F(schema.Optional("language"), Language),
		schema.F(schema.Optional("debug"), schema.Boolean),
		schema.F(schema.Optional("webrtc"), schema.NewDict(schema.PreventExtra,
			schema.F(schema.Required("ice_servers"), schema.All(schema.EnsureList, schema.ListOf(schema.NewDict(schema.PreventExtra,
				schema.F(schema.Required("url"), schema.All(schema.EnsureList, schema.ListOf(stunOrTurnURL))),
				schema.F(schema.Optional("username"), schema.String),
				schema.F(schema.Optional("credential"), schema.String)).Validate)))).Validate),
	)...).Validate
)

// ValidateYAML is CORE_CONFIG_SCHEMA: the homeassistant section of
// configuration.yaml, validated. log gets the warnings about URLs with a
// path.
func ValidateYAML(conf any, log *slog.Logger) (*pyval.Dict, error) {
	v, err := coreSchema(conf)
	if err != nil {
		return nil, err
	}
	d := v.(*pyval.Dict)
	for _, k := range []string{"internal_url", "external_url"} {
		if u, ok := d.GetStr(k); ok && hasPath(u.(string)) {
			log.Warn("Invalid " + k + " set. It's not allowed to have a path (/bla)")
		}
	}
	return d, nil
}

// yamlKeys are the options that make the configuration's source yaml.
var yamlKeys = []string{"country", "currency", "elevation", "external_url", "internal_url", "language",
	"latitude", "longitude", "name", "radius", "time_zone", "unit_system"}

// ProcessYAML is async_process_ha_core_config: conf (the homeassistant
// section) is validated, core.config is loaded and the options set in
// YAML override it.
//
// shortcut: auth_mfa_modules is validated but hago always runs totp;
// webrtc is validated and ignored (hago has no WebRTC).
func (c *Config) ProcessYAML(conf any) error {
	d, err := ValidateYAML(conf, c.log)
	if err != nil {
		return err
	}
	if c.issues != nil {
		if v, _ := d.GetStr("unit_system"); v == "imperial" {
			learnMore := "homeassistant://config/general"
			_, _ = c.issues.GetOrCreate(issueDomain, "imperial_unit_system", registry.IssueCreate{
				LearnMoreURL: &learnMore, Severity: registry.SeverityWarning, TranslationKey: "imperial_unit_system",
			})
		} else {
			c.issues.Delete(issueDomain, "imperial_unit_system")
		}
	}
	if v, _ := d.GetStr("unit_system"); v == "imperial" {
		_ = d.Set("unit_system", "us_customary")
	}
	var providers []*pyval.Dict
	if v, _ := d.GetStr("auth_providers"); pyval.Truthy(v) {
		if l, ok := v.(*pyval.List); ok {
			for _, item := range l.Items {
				if pd, ok := item.(*pyval.Dict); ok {
					providers = append(providers, pd)
				}
			}
		}
	}
	c.mu.Lock()
	c.authProviders = providers
	c.mu.Unlock()
	if v, _ := d.GetStr("auth_mfa_modules"); pyval.Truthy(v) {
		c.log.Warn("hago does not support auth_mfa_modules yet; the option is ignored")
	}
	if err := c.Load(); err != nil {
		return err
	}
	kw := pyval.NewDict()
	source := c.Source()
	for _, k := range yamlKeys {
		if v, ok := d.GetStr(k); ok {
			source = SourceYAML
			if k == "name" {
				k = "location_name"
			}
			_ = kw.Set(k, v)
		}
	}
	if err := c.update(kw, source); err != nil {
		return err
	}
	c.RaiseIssues()

	mediaDirs := []string{c.Path("media")}
	if isDockerEnv() {
		mediaDirs = []string{"/media"}
	}
	if v, ok := d.GetStr("media_dirs"); ok {
		mediaDirs = nil
		for _, p := range v.(*pyval.Dict).Values() {
			mediaDirs = append(mediaDirs, p.(string))
		}
	}
	allow := append([]string{c.Path("www")}, mediaDirs...)
	extra, ok := d.GetStr("allowlist_external_dirs")
	if !ok {
		if extra, ok = d.GetStr("whitelist_external_dirs"); ok {
			c.log.Warn("Key whitelist_external_dirs has been replaced with allowlist_external_dirs. Please update your config")
		}
	}
	if ok {
		for _, p := range extra.(*pyval.List).Items {
			allow = append(allow, pyval.Str(p))
		}
	}
	cust := c.customizeFrom(d)

	c.mu.Lock()
	defer c.mu.Unlock()
	if b, _ := d.GetStr("debug"); b == true {
		c.debug = true
	}
	c.allowDirs = nil
	for _, p := range allow {
		if !slices.Contains(c.allowDirs, p) {
			c.allowDirs = append(c.allowDirs, p)
		}
	}
	if v, ok := d.GetStr("allowlist_external_urls"); ok {
		for _, u := range v.(*pyval.List).Items {
			s := u.(string)
			if !strings.HasSuffix(s, "/") {
				s += "/"
			}
			if !slices.Contains(c.allowURLs, s) {
				c.allowURLs = append(c.allowURLs, s)
			}
		}
	}
	c.customize = cust
	return nil
}

// customize is EntityValues: the customize, customize_domain and
// customize_glob overrides.
type customize struct {
	exact, domain *pyval.Dict
	glob          []globValues
}

type globValues struct {
	re     *regexp.Regexp
	values *pyval.Dict
}

// customizeFrom merges the validated section's customize options with the
// homeassistant customize of each package.
func (c *Config) customizeFrom(d *pyval.Dict) *customize {
	exact, domain, glob := pyval.NewDict(), pyval.NewDict(), pyval.NewDict()
	merge := func(src *pyval.Dict) {
		for _, p := range []struct {
			dst *pyval.Dict
			key string
		}{{exact, "customize"}, {domain, "customize_domain"}, {glob, "customize_glob"}} {
			v, _ := src.GetStr(p.key)
			s := v.(*pyval.Dict)
			for i := range s.Len() {
				k, x := s.At(i)
				_ = p.dst.Set(k, x)
			}
		}
	}
	merge(d)
	pkgs, _ := d.GetStr("packages")
	for i := range pkgs.(*pyval.Dict).Len() {
		name, pkg := pkgs.(*pyval.Dict).At(i)
		p, _ := pkg.(*pyval.Dict)
		if p == nil {
			continue
		}
		pc, _ := p.GetStr("homeassistant")
		if pc == nil {
			continue
		}
		v, err := customizeSchema(pc)
		if err != nil {
			c.log.Warn(fmt.Sprintf("Package %s contains invalid customize", pyval.Str(name)))
			continue
		}
		merge(v.(*pyval.Dict))
	}
	out := &customize{exact: exact, domain: domain}
	for i := range glob.Len() {
		k, v := glob.At(i)
		out.glob = append(out.glob, globValues{regexp.MustCompile(`^` + entityfilter.Translate(k.(string))), v.(*pyval.Dict)})
	}
	return out
}

// get is EntityValues.get: domain, then glob, then exact values.
func (cu *customize) get(entityID string) *pyval.Dict {
	out := pyval.NewDict()
	update := func(v any) {
		src := v.(*pyval.Dict)
		for i := range src.Len() {
			k, x := src.At(i)
			_ = out.Set(k, x)
		}
	}
	domain, _, _ := strings.Cut(entityID, ".")
	if v, ok := cu.domain.GetStr(domain); ok {
		update(v)
	}
	for _, g := range cu.glob {
		if g.re.MatchString(entityID) {
			update(g.values)
		}
	}
	if v, ok := cu.exact.GetStr(entityID); ok {
		update(v)
	}
	return out
}

// Customize returns the YAML customize overrides for an entity id, nil
// when there are none.
func (c *Config) Customize(entityID string) *pyval.Dict {
	c.mu.RLock()
	cu := c.customize
	c.mu.RUnlock()
	if cu == nil {
		return nil
	}
	if d := cu.get(entityID); d.Len() > 0 {
		return d
	}
	return nil
}
