package httpapi

import (
	"errors"
	"fmt"
	"net/netip"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

// HTTP config storage (components/http/config.py).
const (
	ConfigStorageKey   = "http"
	configVersion      = 3
	configMinorVersion = 2

	keyStable            = "stable"
	keyPending           = "pending"
	keyYAMLMigrationDone = "yaml_migration_done"

	keyCreatedAt    = "created_at"
	keyError        = "error"
	keyErrorMessage = "error_message"

	// ErrorApplyFailed and ErrorNotPromoted are the error codes recorded on
	// a pending config that failed its trial.
	ErrorApplyFailed = "apply_failed"
	ErrorNotPromoted = "not_promoted"

	// AutoRevertDelay is how long a pending config is on trial.
	AutoRevertDelay = 5 * time.Minute
)

// Config keys (components/http/const.py).
const (
	ConfServerHost               = "server_host"
	ConfServerPort               = "server_port"
	ConfSSLCertificate           = "ssl_certificate"
	ConfSSLPeerCertificate       = "ssl_peer_certificate"
	ConfSSLPeerCertificateRemote = "ssl_peer_certificate_remote"
	ConfSSLKey                   = "ssl_key"
	ConfCORSOrigins              = "cors_allowed_origins"
	ConfUseXForwardedFor         = "use_x_forwarded_for"
	ConfTrustedProxies           = "trusted_proxies"
	ConfLoginAttemptsThreshold   = "login_attempts_threshold"
	ConfIPBanEnabled             = "ip_ban_enabled"
	ConfSSLProfile               = "ssl_profile"
	ConfUseXFrameOptions         = "use_x_frame_options"
)

// Defaults and environment (const.py, config.default_server_port).
const (
	ServerPort              = 8123
	supervisorDefaultPort   = 80
	envSetupPort            = "SETUP_PORT"
	envSupervisor           = "SUPERVISOR"
	NoLoginAttemptThreshold = -1
	DefaultCORS             = "https://cast.home-assistant.io"
)

// MaxUnauthenticatedBodySize bounds the body of views reachable without
// authentication (login flow, token, onboarding).
const MaxUnauthenticatedBodySize = 64 * 1024

// SSL profiles (util/ssl.py SSLProfile).
const (
	SSLModernV4       = "modern_v4"
	SSLIntermediateV4 = "intermediate_v4"
	SSLModernV6       = "modern_v6"
	SSLIntermediateV6 = "intermediate_v6"
	// DefaultSSLProfile is the recommended profile.
	DefaultSSLProfile = SSLIntermediateV6
)

// ActiveConfigType is the config slot the running server was started with.
type ActiveConfigType string

// Config slots.
const (
	ActiveStable  ActiveConfigType = "stable"
	ActivePending ActiveConfigType = "pending"
)

func validSSLProfile(p string) bool {
	switch p {
	case SSLModernV4, SSLIntermediateV4, SSLModernV6, SSLIntermediateV6:
		return true
	}
	return false
}

// defaultServerPort is config.default_server_port.
func defaultServerPort(log func(string)) int64 {
	def := int64(ServerPort)
	if _, ok := os.LookupEnv(envSupervisor); ok {
		def = supervisorDefaultPort
	}
	v, ok := os.LookupEnv(envSetupPort)
	if !ok {
		return def
	}
	if p, err := strconv.ParseInt(v, 10, 64); err == nil && p >= 1 && p <= 65535 {
		return p
	}
	log(fmt.Sprintf("Invalid port %s in %s environment variable; falling back to %d", pyval.Repr(v), envSetupPort, def))
	return def
}

// ConfigStore is HA's HTTPConfigStore: a confirmed-working "stable" config
// and an optional "pending" one on trial, in .storage/http. Slots are kept
// as stored (key order included) so the file round-trips.
type ConfigStore struct {
	hass  *core.Hass
	store *storage.Store
	// Restart is called when a pending config was not promoted in time
	// (homeassistant.restart); nil only logs.
	Restart func()

	mu                sync.Mutex
	def               *pyval.Dict
	stable            *pyval.Dict
	pending           *pyval.Dict
	yamlMigrationDone bool
	active            ActiveConfigType
	cancelRevert      func()
	revertDeadline    time.Time
}

// LoadConfigStore loads .storage/http. A missing file yields the default
// config as stable, not yet persisted.
func LoadConfigStore(h *core.Hass) (*ConfigStore, error) {
	s := &ConfigStore{
		hass: h,
	}
	port := defaultServerPort(func(m string) { h.Log.Warn(m) })
	s.def = pyval.DictOf(
		ConfServerPort, port,
		ConfSSLPeerCertificateRemote, false,
		ConfCORSOrigins, pyval.NewList(DefaultCORS),
		ConfLoginAttemptsThreshold, int64(NoLoginAttemptThreshold),
		ConfIPBanEnabled, true,
		ConfSSLProfile, DefaultSSLProfile,
		ConfUseXFrameOptions, true,
		keyCreatedAt, core.IsoFormat(h.Now()),
		keyError, nil,
		keyErrorMessage, nil,
	)
	s.stable = s.def.Copy()
	s.store = storage.New(h, configVersion, configMinorVersion, ConfigStorageKey, storage.Options{
		Migrate: s.migrateStore,
	})
	raw, err := s.store.Load()
	if err != nil {
		return nil, err
	}
	if data, ok := raw.(*pyval.Dict); ok && data.Len() > 0 {
		bad := func(what string) error {
			return &storage.CorruptError{Key: ConfigStorageKey, Path: s.store.Path(), Err: errors.New(what)}
		}
		st, _ := data.GetStr(keyStable)
		var ok bool
		if s.stable, ok = st.(*pyval.Dict); !ok {
			return nil, bad("invalid stable config")
		}
		switch p, _ := data.GetStr(keyPending); p := p.(type) {
		case nil:
		case *pyval.Dict:
			s.pending = p
		default:
			return nil, bad("invalid pending config")
		}
		y, _ := data.GetStr(keyYAMLMigrationDone)
		s.yamlMigrationDone, _ = y.(bool)
		for _, c := range []*pyval.Dict{s.stable, s.pending} {
			if c == nil {
				continue
			}
			if p, _ := c.GetStr(ConfSSLProfile); !validSSLProfile(fmt.Sprint(p)) {
				return nil, fmt.Errorf("%s is not a valid SSLProfile", pyval.Repr(p))
			}
		}
	}
	return s, nil
}

// Stable returns the last confirmed-working config.
func (s *ConfigStore) Stable() *pyval.Dict {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stable.Copy()
}

// Pending returns the config on trial, nil if none.
func (s *ConfigStore) Pending() *pyval.Dict {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending == nil {
		return nil
	}
	return s.pending.Copy()
}

// Default returns the built-in default config.
func (s *ConfigStore) Default() *pyval.Dict { return s.def.Copy() }

// ActiveType returns the slot the server was started with.
func (s *ConfigStore) ActiveType() ActiveConfigType {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.active
}

// RevertDeadline returns when the pending config reverts; zero if none.
func (s *ConfigStore) RevertDeadline() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revertDeadline
}

// YAMLMigrationDone reports whether the http: YAML has been migrated.
func (s *ConfigStore) YAMLMigrationDone() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.yamlMigrationDone
}

// Activate picks the config to apply at start (async_activate_config): the
// pending one unless it already failed a trial, else stable. LoadConfig
// starts the trial of a pending one.
func (s *ConfigStore) Activate() *pyval.Dict {
	s.mu.Lock()
	conf := s.stable
	s.active = ActiveStable
	if s.pending != nil {
		if e, _ := s.pending.GetStr(keyError); e == nil {
			conf, s.active = s.pending, ActivePending
		}
	}
	s.mu.Unlock()
	return conf.Copy()
}

// Fallback returns the config to try after the active one could not be
// applied (async_get_fallback_config, without recovery mode): a pending
// config gets the error recorded and stable is used; a failing stable
// config is fatal.
func (s *ConfigStore) Fallback(cause error) (*pyval.Dict, error) {
	s.mu.Lock()
	if s.active == ActivePending && s.pending != nil {
		s.hass.Log.Error(fmt.Sprintf("The new HTTP configuration could not be applied, reverting to the previous configuration: %v", cause))
		_ = s.pending.Set(keyError, ErrorApplyFailed)
		_ = s.pending.Set(keyErrorMessage, cause.Error())
		s.cancelRevertLocked()
		s.active = ActiveStable
		conf := s.stable.Copy()
		s.mu.Unlock()
		return conf, s.persist()
	}
	// In-memory only: persist never stores an error on stable.
	_ = s.stable.Set(keyError, ErrorApplyFailed)
	_ = s.stable.Set(keyErrorMessage, cause.Error())
	port, _ := s.stable.GetStr(ConfServerPort)
	s.mu.Unlock()
	if he, ok := errors.AsType[*core.HomeAssistantError](cause); ok {
		return nil, he
	}
	return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("Failed to create HTTP server at port %v: %v", port, cause)}
}

// stripMeta returns c without created_at and the error fields.
func stripMeta(c *pyval.Dict) *pyval.Dict {
	out := c.Copy()
	for _, k := range []string{keyCreatedAt, keyError, keyErrorMessage} {
		out.Delete(k)
	}
	return out
}

// SetPending stages (or with nil clears) a validated config for trial
// (async_set_pending).
func (s *ConfigStore) SetPending(conf *pyval.Dict) error {
	s.mu.Lock()
	if conf != nil {
		conf = conf.Copy()
		if pyval.Equal(stripMeta(conf), stripMeta(s.stable)) {
			conf = nil
		}
	}
	if conf != nil && s.pending != nil {
		if e, _ := s.pending.GetStr(keyError); e == nil && pyval.Equal(stripMeta(conf), stripMeta(s.pending)) {
			s.mu.Unlock()
			return nil
		}
	}
	s.pending = conf
	if conf != nil {
		_ = conf.Set(keyCreatedAt, core.IsoFormat(s.hass.Now()))
		_ = conf.Set(keyError, nil)
		_ = conf.Set(keyErrorMessage, nil)
	}
	s.mu.Unlock()
	return s.persist()
}

// Promote makes the pending config stable (async_promote_pending).
func (s *ConfigStore) Promote() error {
	s.mu.Lock()
	if s.pending == nil {
		s.mu.Unlock()
		return &core.HomeAssistantError{Msg: "No pending HTTP config to promote"}
	}
	if e, _ := s.pending.GetStr(keyError); e != nil {
		s.mu.Unlock()
		return &core.HomeAssistantError{Msg: fmt.Sprintf("Cannot promote pending HTTP config with error: %v", e)}
	}
	s.stable, s.pending = s.pending, nil
	if s.active == ActivePending {
		s.active = ActiveStable
	}
	s.cancelRevertLocked()
	s.mu.Unlock()
	return s.persist()
}

// ScheduleRevert starts the trial of the pending config: unless promoted
// within AutoRevertDelay it is marked not_promoted and the instance
// restarts on the stable config.
func (s *ConfigStore) ScheduleRevert() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelRevertLocked()
	s.revertDeadline = s.hass.Now().Add(AutoRevertDelay)
	s.cancelRevert = s.hass.CallLater(AutoRevertDelay, func(time.Time) { s.revert() })
}

// CancelRevert cancels a scheduled revert.
func (s *ConfigStore) CancelRevert() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelRevertLocked()
}

func (s *ConfigStore) cancelRevertLocked() {
	if s.cancelRevert != nil {
		s.cancelRevert()
		s.cancelRevert = nil
	}
	s.revertDeadline = time.Time{}
}

// SetRestart installs the restart callback invoked when an unconfirmed
// pending config reverts or when a new pending config is staged.
func (s *ConfigStore) SetRestart(fn func()) {
	s.mu.Lock()
	s.Restart = fn
	s.mu.Unlock()
}

func (s *ConfigStore) revert() {
	s.mu.Lock()
	s.cancelRevert, s.revertDeadline = nil, time.Time{}
	if s.pending == nil {
		s.mu.Unlock()
		return
	}
	_ = s.pending.Set(keyError, ErrorNotPromoted)
	restart := s.Restart
	s.mu.Unlock()
	if err := s.persist(); err != nil {
		s.hass.Log.Error("Saving HTTP config", "err", err)
	}
	if restart != nil {
		s.hass.Log.Warn("Pending HTTP config was not confirmed within 0:05:00; reverting to the stable config and restarting")
		restart()
		return
	}
	s.hass.Log.Warn("Pending HTTP config was not confirmed within 0:05:00; restart to apply the stable config")
}

// persist writes both slots; an error on stable is never stored.
func (s *ConfigStore) persist() error {
	s.mu.Lock()
	stable := s.stable.Copy()
	_ = stable.Set(keyError, nil)
	_ = stable.Set(keyErrorMessage, nil)
	var pending any
	if s.pending != nil {
		pending = s.pending.Copy()
	}
	data := pyval.DictOf(keyStable, stable, keyPending, pending, keyYAMLMigrationDone, s.yamlMigrationDone)
	s.mu.Unlock()
	return s.store.Save(data)
}

// ServerConfig is a config slot parsed for the server.
type ServerConfig struct {
	// ServerHost are the bind addresses; nil binds all (0.0.0.0 and ::).
	ServerHost               []string
	ServerPort               int
	SSLCertificate           string
	SSLPeerCertificate       string
	SSLPeerCertificateRemote bool
	SSLKey                   string
	CORSOrigins              []string
	UseXForwardedFor         bool
	TrustedProxies           []netip.Prefix
	LoginAttemptsThreshold   int
	IPBanEnabled             bool
	SSLProfile               string
	UseXFrameOptions         bool
}

// ParseServerConfig reads a config slot as stored.
func ParseServerConfig(c *pyval.Dict) (*ServerConfig, error) {
	sc := &ServerConfig{}
	strs := func(k string) ([]string, error) {
		v, ok := c.GetStr(k)
		if !ok || v == nil {
			return nil, nil
		}
		l, ok := v.(*pyval.List)
		if !ok {
			return nil, fmt.Errorf("http config: %s is not a list", k)
		}
		out := make([]string, len(l.Items))
		for i, it := range l.Items {
			if out[i], ok = it.(string); !ok {
				return nil, fmt.Errorf("http config: %s holds a non-string", k)
			}
		}
		return out, nil
	}
	str := func(k string) string {
		v, _ := c.GetStr(k)
		s, _ := v.(string)
		return s
	}
	var err error
	if sc.ServerHost, err = strs(ConfServerHost); err != nil {
		return nil, err
	}
	port, _ := c.GetStr(ConfServerPort)
	p, ok := port.(int64)
	if !ok || p < 1 || p > 65535 {
		return nil, fmt.Errorf("http config: invalid %s %v", ConfServerPort, pyval.Repr(port))
	}
	sc.ServerPort = int(p)
	sc.SSLCertificate, sc.SSLPeerCertificate, sc.SSLKey = str(ConfSSLCertificate), str(ConfSSLPeerCertificate), str(ConfSSLKey)
	sc.SSLPeerCertificateRemote = c.BoolOr(ConfSSLPeerCertificateRemote, false)
	if sc.CORSOrigins, err = strs(ConfCORSOrigins); err != nil {
		return nil, err
	}
	proxies, err := strs(ConfTrustedProxies)
	if err != nil {
		return nil, err
	}
	for _, s := range proxies {
		pfx, err := ParseNetwork(s)
		if err != nil {
			return nil, fmt.Errorf("http config: %s: %w", ConfTrustedProxies, err)
		}
		sc.TrustedProxies = append(sc.TrustedProxies, pfx)
	}
	sc.UseXForwardedFor = c.BoolOr(ConfUseXForwardedFor, false)
	sc.IPBanEnabled = c.BoolOr(ConfIPBanEnabled, true)
	sc.UseXFrameOptions = c.BoolOr(ConfUseXFrameOptions, true)
	if th, ok := c.Value(ConfLoginAttemptsThreshold).(int64); ok {
		sc.LoginAttemptsThreshold = int(th)
	} else {
		sc.LoginAttemptsThreshold = NoLoginAttemptThreshold
	}
	sc.SSLProfile = str(ConfSSLProfile)
	if !validSSLProfile(sc.SSLProfile) {
		sc.SSLProfile = DefaultSSLProfile
	}
	return sc, nil
}

// ParseNetwork is ipaddress.ip_network with strict=True: an address is a
// host network, host bits must be zero.
func ParseNetwork(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil {
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%s does not appear to be an IPv4 or IPv6 network", pyval.Repr(s))
	}
	if p.Masked() != p {
		return netip.Prefix{}, fmt.Errorf("%s has host bits set", s)
	}
	return p, nil
}

func migrateSSLProfile(cfg *pyval.Dict) {
	if cfg == nil {
		return
	}
	v, ok := cfg.GetStr(ConfSSLProfile)
	if !ok {
		return
	}
	name, ok := v.(string)
	if !ok {
		return
	}
	profile, ok := unversionedSSLProfiles[name]
	if !ok {
		return
	}
	if _, hasCert := cfg.GetStr(ConfSSLCertificate); !hasCert {
		profile = DefaultSSLProfile
	}
	_ = cfg.Set(ConfSSLProfile, profile)
}

// migrateStore is _HTTPStore._async_migrate_func (1.x / 2.x / 3.1 → 3.2).
func (s *ConfigStore) migrateStore(oldMajor, oldMinor int, oldData any) (any, error) {
	d, ok := oldData.(*pyval.Dict)
	if !ok {
		return oldData, nil
	}
	if oldMajor == 1 {
		migrateSSLProfile(d)
		stable := s.def.Copy()
		if v, err := httpStorageSchema.Validate(d); err == nil {
			if valid, ok := v.(*pyval.Dict); ok {
				stable = valid
			}
		} else if s.hass != nil && s.hass.Log != nil {
			s.hass.Log.Warn("Discarding invalid v1 HTTP config during migration; falling back to defaults")
		}
		d = pyval.DictOf(
			keyStable, stable,
			keyPending, nil,
			keyYAMLMigrationDone, false,
		)
	}
	if oldMajor < 2 || (oldMajor == 2 && oldMinor < 2) {
		nowISO := core.IsoFormat(s.hass.Now())
		addMeta := func(slot *pyval.Dict) {
			if slot == nil {
				return
			}
			_ = slot.Set(keyCreatedAt, nowISO)
			_ = slot.Set(keyError, nil)
			_ = slot.Set(keyErrorMessage, nil)
		}
		if st, ok := d.GetStr(keyStable); ok {
			if sd, ok := st.(*pyval.Dict); ok {
				addMeta(sd)
			}
		}
		if pend, ok := d.GetStr(keyPending); ok && pend != nil {
			if pd, ok := pend.(*pyval.Dict); ok {
				addMeta(pd)
			}
		}
	}
	if oldMajor < 3 {
		if st, ok := d.GetStr(keyStable); ok {
			if sd, ok := st.(*pyval.Dict); ok {
				migrateSSLProfile(sd)
			}
		}
		if pend, ok := d.GetStr(keyPending); ok && pend != nil {
			if pd, ok := pend.(*pyval.Dict); ok {
				migrateSSLProfile(pd)
			}
		}
	}
	if oldMajor < 3 || (oldMajor == 3 && oldMinor < 2) {
		setPeerRemote := func(slot *pyval.Dict) {
			if slot != nil && !slot.HasStr(ConfSSLPeerCertificateRemote) {
				_ = slot.Set(ConfSSLPeerCertificateRemote, false)
			}
		}
		if st, ok := d.GetStr(keyStable); ok {
			if sd, ok := st.(*pyval.Dict); ok {
				setPeerRemote(sd)
			}
		}
		if pend, ok := d.GetStr(keyPending); ok && pend != nil {
			if pd, ok := pend.(*pyval.Dict); ok {
				setPeerRemote(pd)
			}
		}
	}
	return d, nil
}
