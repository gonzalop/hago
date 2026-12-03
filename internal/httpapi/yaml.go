package httpapi

import (
	"net/netip"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// Domain is the integration's domain.
const Domain = "http"

const (
	confBaseURL = "base_url"
	// The unversioned SSL profiles of the YAML (SSL_INTERMEDIATE, SSL_MODERN).
	sslIntermediate = "intermediate"
	sslModern       = "modern"
	// breaksIn is the breaks_in_ha_version of the YAML issues.
	breaksIn = "2027.2.0"
)

// unversionedSSLProfiles is UNVERSIONED_SSL_PROFILES.
var unversionedSSLProfiles = map[string]string{sslIntermediate: SSLIntermediateV4, sslModern: SSLModernV4}

// ipNetwork is ipaddress.ip_network (strict) as a plain validator: the
// network's string form.
func ipNetwork(v any) (any, error) {
	var p netip.Prefix
	var err error
	switch x := v.(type) {
	case string:
		p, err = ParseNetwork(x)
	case int64:
		// An int is an IPv4 address when it fits, else IPv6.
		var a netip.Addr
		if x >= 0 && x < 1<<32 {
			a = netip.AddrFrom4([4]byte{byte(x >> 24), byte(x >> 16), byte(x >> 8), byte(x)})
		} else if x >= 0 {
			var b [16]byte
			for i := range 8 {
				b[15-i] = byte(x >> (8 * i))
			}
			a = netip.AddrFrom16(b)
		}
		if !a.IsValid() {
			return nil, schema.Errorf("not a valid value: " + pyval.Repr(v) + " does not appear to be an IPv4 or IPv6 network")
		}
		p = netip.PrefixFrom(a, a.BitLen())
	default:
		return nil, schema.Errorf("not a valid value: " + pyval.Repr(v) + " does not appear to be an IPv4 or IPv6 network")
	}
	if err != nil {
		return nil, schema.Errorf("not a valid value: " + err.Error())
	}
	return p.String(), nil
}

var strList = schema.All(schema.EnsureList, schema.ListOf(schema.String))

// httpSchema is HTTP_SCHEMA without cv.deprecated(base_url).
var httpSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Optional(ConfServerHost), schema.All(schema.EnsureList, schema.NonEmpty, schema.ListOf(schema.String))),
	schema.F(schema.Optional(ConfServerPort), schema.Port),
	schema.F(schema.Optional(confBaseURL), schema.String),
	schema.F(schema.Optional(ConfSSLCertificate), schema.IsFile),
	schema.F(schema.Optional(ConfSSLPeerCertificate), schema.IsFile),
	schema.F(schema.Optional(ConfSSLKey), schema.IsFile),
	schema.F(schema.Default(ConfCORSOrigins, pyval.NewList(DefaultCORS)), strList),
	schema.F(schema.Inclusive(ConfUseXForwardedFor, "proxy"), schema.Boolean),
	schema.F(schema.Inclusive(ConfTrustedProxies, "proxy"), schema.All(schema.EnsureList, schema.ListOf(ipNetwork))),
	schema.F(schema.Default(ConfLoginAttemptsThreshold, int64(NoLoginAttemptThreshold)),
		schema.Any(schema.PositiveInt, schema.Literal(int64(NoLoginAttemptThreshold)))),
	schema.F(schema.Default(ConfIPBanEnabled, true), schema.Boolean),
	schema.F(schema.Default(ConfSSLProfile, sslModern), schema.In(sslIntermediate, sslModern)),
	schema.F(schema.Default(ConfUseXFrameOptions, true), schema.Boolean),
)

// httpStorageSchema is HTTP_STORAGE_SCHEMA.
var httpStorageSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Remove(confBaseURL), schema.Any()),
	schema.F(schema.Optional(ConfServerHost), schema.All(schema.EnsureList, schema.NonEmpty, schema.ListOf(schema.String))),
	schema.F(schema.Default(ConfServerPort, int64(ServerPort)), schema.Port),
	schema.F(schema.Optional(ConfSSLCertificate), schema.IsFile),
	schema.F(schema.Optional(ConfSSLPeerCertificate), schema.IsFile),
	schema.F(schema.Default(ConfSSLPeerCertificateRemote, false), schema.Boolean),
	schema.F(schema.Optional(ConfSSLKey), schema.IsFile),
	schema.F(schema.Default(ConfCORSOrigins, pyval.NewList(DefaultCORS)), strList),
	schema.F(schema.Optional(ConfUseXForwardedFor), schema.Boolean),
	schema.F(schema.Optional(ConfTrustedProxies), schema.All(schema.EnsureList, schema.ListOf(ipNetwork))),
	schema.F(schema.Default(ConfLoginAttemptsThreshold, int64(NoLoginAttemptThreshold)),
		schema.Any(schema.PositiveInt, schema.Literal(int64(NoLoginAttemptThreshold)))),
	schema.F(schema.Default(ConfIPBanEnabled, true), schema.Boolean),
	schema.F(schema.Default(ConfSSLProfile, DefaultSSLProfile),
		schema.In(SSLModernV4, SSLIntermediateV4, SSLModernV6, SSLIntermediateV6)),
	schema.F(schema.Default(ConfUseXFrameOptions, true), schema.Boolean),
)

// StorageSchema validates an HTTP storage config (HTTP_STORAGE_SCHEMA +
// _validate_trusted_proxies).
var StorageSchema schema.Validator = func(v any) (any, error) {
	out, err := httpStorageSchema.Validate(v)
	if err != nil {
		return nil, err
	}
	d := out.(*pyval.Dict)
	if use, _ := d.GetStr(ConfUseXForwardedFor); use == true {
		proxies, _ := d.GetStr(ConfTrustedProxies)
		lst, _ := proxies.(*pyval.List)
		if lst == nil || len(lst.Items) == 0 {
			return nil, &schema.Invalid{
				Msg:  "at least one trusted proxy is required to use X-Forwarded-For",
				Path: []any{ConfTrustedProxies},
			}
		}
	}
	if remote, _ := d.GetStr(ConfSSLPeerCertificateRemote); remote == true {
		if peer, ok := d.GetStr(ConfSSLPeerCertificate); !ok || peer == nil || peer == "" {
			return nil, &schema.Invalid{
				Msg:  "an SSL peer certificate is required to require it on remote access",
				Path: []any{ConfSSLPeerCertificate},
			}
		}
	}
	return d, nil
}

// ConfigSchema is CONFIG_SCHEMA: the validated http section of a
// configuration.yaml, nil when there is none. logWarn gets the
// deprecated base_url warning (with near, the "near file:line " of a
// mapping).
func ConfigSchema(logWarn func(string), near func(any) string) schema.Validator {
	return func(c any) (any, error) {
		sec, ok := c.(*pyval.Dict).GetStr(Domain)
		if !ok {
			return nil, nil
		}
		if d, ok := sec.(*pyval.Dict); ok {
			if _, ok := d.GetStr(confBaseURL); ok {
				logWarn("The '" + confBaseURL + "' option " + near(d) + "is deprecated, please remove it from your configuration")
			}
		}
		out, err := httpSchema.Validate(sec)
		if err != nil {
			return nil, schema.Prepend(err, Domain)
		}
		return out, nil
	}
}

// storageConfig is HTTP_STORAGE_SCHEMA applied to {server_port: 8123,
// **yaml} after _migrate_ssl_profile, for a section ConfigSchema already
// validated: base_url is dropped, the files must still exist.
func storageConfig(yaml *pyval.Dict) (*pyval.Dict, error) {
	out := pyval.NewDict()
	port, ok := yaml.GetStr(ConfServerPort)
	if !ok {
		port = int64(ServerPort)
	}
	_ = out.Set(ConfServerPort, port)
	for i := range yaml.Len() {
		k, v := yaml.At(i)
		switch k {
		case ConfServerPort, confBaseURL:
			continue
		case ConfSSLCertificate, ConfSSLPeerCertificate, ConfSSLKey:
			var err error
			if v, err = schema.IsFile(v); err != nil {
				return nil, schema.Prepend(err, k)
			}
		case ConfSSLProfile:
			if p, ok := unversionedSSLProfiles[pyval.Str(v)]; ok {
				v = DefaultSSLProfile
				if _, cert := yaml.GetStr(ConfSSLCertificate); cert {
					v = p
				}
			}
		}
		_ = out.Set(k, v)
	}
	if !out.HasStr(ConfSSLPeerCertificateRemote) {
		_ = out.Set(ConfSSLPeerCertificateRemote, false)
	}
	return out, nil
}

// migrateYAML is async_migrate_yaml: the YAML becomes the pending config
// unless it matches stable.
func (s *ConfigStore) migrateYAML(yaml *pyval.Dict) error {
	conf, err := storageConfig(yaml)
	if err != nil {
		return err
	}
	s.mu.Lock()
	if s.differsOnlyByLostProxyMasks(conf) {
		created, _ := s.stable.GetStr(keyCreatedAt)
		s.stable = withMeta(conf, created)
	}
	s.pending = nil
	if !pyval.Equal(conf, stripMeta(s.stable)) {
		s.pending = withMeta(conf, core.IsoFormat(s.hass.Now()))
	}
	s.yamlMigrationDone = true
	s.mu.Unlock()
	return s.persist()
}

func withMeta(conf *pyval.Dict, createdAt any) *pyval.Dict {
	out := conf.Copy()
	_ = out.Set(keyCreatedAt, createdAt)
	_ = out.Set(keyError, nil)
	_ = out.Set(keyErrorMessage, nil)
	return out
}

// differsOnlyByLostProxyMasks is _stable_differs_only_by_lost_proxy_masks:
// stable is conf with each trusted proxy cut to its network address
// (what releases up to 2026.7.1 stored).
func (s *ConfigStore) differsOnlyByLostProxyMasks(conf *pyval.Dict) bool {
	v, ok := conf.GetStr(ConfTrustedProxies)
	proxies, _ := v.(*pyval.List)
	if !ok || proxies == nil {
		return false
	}
	lost := pyval.NewList()
	for _, p := range proxies.Items {
		pfx, err := ParseNetwork(pyval.Str(p))
		if err != nil {
			return false
		}
		lost.Items = append(lost.Items, netip.PrefixFrom(pfx.Addr(), pfx.Addr().BitLen()).String())
	}
	want := conf.Copy()
	_ = want.Set(ConfTrustedProxies, lost)
	return pyval.Equal(stripMeta(s.stable), want)
}

func (s *ConfigStore) markYAMLMigrationDone() error {
	s.mu.Lock()
	s.yamlMigrationDone = true
	s.mu.Unlock()
	return s.persist()
}

// LoadConfig is async_load_config: the config to apply on this start.
// The http: YAML (yaml, nil when absent) is migrated into the store
// once, with repair issues telling the user to remove it; later starts
// use the store only. A pending config starts its trial.
//
// shortcut: an invalid http: section fails HA's http setup (and so the
// start, into recovery mode); hago logs and notifies it (bootstrap) and,
// with invalidYAML, uses the store as recovery mode does, migrating
// nothing.
func (s *ConfigStore) LoadConfig(yaml *pyval.Dict, invalidYAML bool, issues *registry.IssueRegistry) *pyval.Dict {
	conf := s.Activate()
	issue := func(id, sev string) {
		if issues != nil {
			_, _ = issues.GetOrCreate(Domain, id, registry.IssueCreate{
				BreaksInHAVersion: new(breaksIn), Severity: sev, TranslationKey: id,
			})
		}
	}
	switch {
	case invalidYAML:
	case s.YAMLMigrationDone():
		if yaml != nil {
			issue("yaml_still_present_after_migration", registry.SeverityWarning)
		} else if issues != nil {
			for _, id := range []string{"deprecated_yaml_import_error", "deprecated_yaml", "yaml_still_present_after_migration"} {
				issues.Delete(Domain, id)
			}
		}
	case yaml == nil:
		if err := s.markYAMLMigrationDone(); err != nil {
			s.hass.Log.Error("Saving HTTP config", "err", err)
		}
	default:
		if err := s.migrateYAML(yaml); err != nil {
			s.hass.Log.Error("Failed to migrate HTTP YAML configuration to storage", "err", err)
			issue("deprecated_yaml_import_error", registry.SeverityError)
		} else {
			conf = s.Activate()
			issue("deprecated_yaml", registry.SeverityWarning)
		}
	}
	if s.ActiveType() == ActivePending {
		s.hass.Log.Info("Using pending HTTP config")
		s.ScheduleRevert()
	} else {
		s.hass.Log.Info("Using stable HTTP config")
	}
	return conf
}
