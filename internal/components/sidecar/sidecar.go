package sidecar

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

const defaultConnectTimeout = 5 * time.Second

// Options configure the sidecar integration.
type Options struct {
	Hass          *core.Hass
	ConfigEntries *configentries.Manager
	Registries    *registry.Registries
	Entities      *entity.Manager
	Config        *coreconfig.Config
	// EnsureComponent ensures a native entity component (like light or sensor)
	// is initialized before sidecar adds proxy entities to it.
	EnsureComponent func(domain string) *entity.Component
	// AddComponent records a component domain in hass.config.components.
	AddComponent func(domain string)
	Log          *slog.Logger

	// Optional overrides for tests.
	ConnectTimeout time.Duration
	NewClient      func(rawURL, token string, opts client.Options) (*client.Client, error)
}

// Sidecar coordinates the sidecar config entry, WS/REST client, and registry/state mirroring.
type Sidecar struct {
	o   Options
	log *slog.Logger

	mu            sync.RWMutex
	entries       map[string]*EntryRuntime
	cfgSubMu      sync.Mutex
	entrySubs     []*sidecarEntrySub
	flowSubs      []*sidecarFlowSub
	evMu          sync.Mutex
	triggerEvents map[string]int
}

// Register registers the sidecar integration with ConfigEntries.
func Register(o Options) *Sidecar {
	log := o.Log
	if log == nil {
		if o.Hass != nil && o.Hass.Log != nil {
			log = o.Hass.Log
		} else {
			log = slog.Default()
		}
	}
	log = log.With("logger", "homeassistant.components."+Domain)
	if o.ConnectTimeout <= 0 {
		o.ConnectTimeout = defaultConnectTimeout
	}

	s := &Sidecar{
		o:             o,
		log:           log,
		entries:       make(map[string]*EntryRuntime),
		triggerEvents: make(map[string]int),
	}

	o.ConfigEntries.Register(&configentries.Integration{
		Domain:            Domain,
		SingleConfigEntry: true,
		Flow: &configentries.Flow{
			Version:             ConfigFlowVersion,
			MinorVersion:        ConfigFlowMinorVersion,
			SupportsReconfigure: true,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return newConfigFlow(s, cf)
			},
		},
		Setup:  s.setupEntry,
		Unload: s.unloadEntry,
	})

	return s
}

func (s *Sidecar) newClient(rawURL, token string, opts client.Options) (*client.Client, error) {
	if s.o.NewClient != nil {
		return s.o.NewClient(rawURL, token, opts)
	}
	return client.New(rawURL, token, opts)
}

// SetupYAML processes the optional sidecar: section of configuration.yaml and
// creates or updates the imported sidecar config entry. It returns false if
// the section is invalid (after notifying the setup error).
func (s *Sidecar) SetupYAML(yamlCfg *config.Config, notifyError func(component, link string)) bool {
	if !HasConfig(yamlCfg) {
		return true
	}
	v, ok := yamlCfg.ProcessSetup(s.log, Domain, ConfigSchema)
	if !ok {
		if notifyError != nil {
			notifyError(Domain, metadata.Documentation(Domain))
		}
		return false
	}
	sec, _ := v.(*pyval.Dict)
	if sec == nil {
		return true
	}

	data := buildEntryData(
		strFromDict(sec, ConfURL),
		strFromDict(sec, ConfToken),
		boolFromDict(sec, ConfVerifySSL, true),
		strSliceFromDict(sec, ConfIncludeDomains),
		strSliceFromDict(sec, ConfExcludeDomains),
		strSliceFromDict(sec, ConfForwardEvents),
	)

	existing := s.o.ConfigEntries.Entries(Domain, false, true)
	if len(existing) == 0 {
		uid := Domain
		if _, err := s.o.ConfigEntries.Add(context.Background(), configentries.NewEntry{
			Domain:       Domain,
			Title:        Title,
			Source:       configentries.SourceImport,
			UniqueID:     &uid,
			Data:         data,
			Version:      ConfigFlowVersion,
			MinorVersion: ConfigFlowMinorVersion,
		}); err != nil {
			s.log.Error("sidecar: failed to create imported config entry", "error", err)
			return false
		}
		return true
	}

	for _, e := range existing {
		if e.Source() == configentries.SourceImport {
			if !pyval.Equal(e.Data(), data) {
				_, _ = s.o.ConfigEntries.Update(e, configentries.Update{Data: data})
			}
			break
		}
	}
	return true
}

// Runtime returns the active EntryRuntime for a loaded sidecar entry, or nil.
func (s *Sidecar) Runtime(entryID string) *EntryRuntime {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.entries[entryID]
}

// ActiveRuntime returns the single active EntryRuntime, if one is loaded.
func (s *Sidecar) ActiveRuntime() *EntryRuntime {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, rt := range s.entries {
		return rt
	}
	return nil
}

func (s *Sidecar) ensureComponent(domain string) *entity.Component {
	if c := s.o.Entities.Component(domain); c != nil {
		if s.o.AddComponent != nil {
			s.o.AddComponent(domain)
		}
		return c
	}
	if s.o.EnsureComponent != nil {
		if c := s.o.EnsureComponent(domain); c != nil {
			return c
		}
	}
	c := s.o.Entities.NewComponent(domain, 0)
	if s.o.AddComponent != nil {
		s.o.AddComponent(domain)
	}
	return c
}
