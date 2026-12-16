// Package thread implements Home Assistant's Thread integration: MeshCoP
// Operational Dataset storage (.storage/thread.datasets), _meshcop._udp.local.
// Thread Border Router discovery, config flow, WebSocket API, and diagnostics.
package thread

import (
	"context"
	"log/slog"
	"sort"
	"sync"

	"github.com/gonzalop/hago/internal/components/diagnostics"
	"github.com/gonzalop/hago/internal/components/onboarding"
	"github.com/gonzalop/hago/internal/components/zeroconf"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

const (
	// Domain is the thread integration domain.
	Domain = "thread"
	// DefaultName is the default config entry title.
	DefaultName = "Thread"
)

// Options configures the Thread integration in bootstrap.
type Options struct {
	Hass          *core.Hass
	ConfigEntries *configentries.Manager
	WS            *wsapi.API
	Zeroconf      *zeroconf.Zeroconf
	Diagnostics   *diagnostics.Diagnostics
	Onboarding    *onboarding.Onboarding
	Log           *slog.Logger
	AutoImport    bool // true when thread: is present in configuration.yaml
}

// Thread holds the runtime state for the Thread integration.
type Thread struct {
	o     Options
	store *DatasetStore

	wsOnce sync.Once
}

// Register wires the Thread config flow, config entry setup/unload, WebSocket
// API, and diagnostics.
func Register(o Options) *Thread {
	t := &Thread{
		o:     o,
		store: NewDatasetStore(o.Hass, o.Log),
	}

	if o.ConfigEntries != nil {
		o.ConfigEntries.Register(&configentries.Integration{
			Domain:            Domain,
			SingleConfigEntry: true,
			Flow: &configentries.Flow{
				Version: 1,
				New: func(cf *configentries.ConfigFlow) flow.Handler {
					return t.newConfigFlow(cf)
				},
			},
			Setup: func(context.Context, *configentries.Entry) error {
				t.ensureSetup()
				return t.store.Load()
			},
			Unload: func(context.Context, *configentries.Entry) error {
				return nil
			},
		})
	}

	if o.AutoImport || (o.ConfigEntries != nil && len(o.ConfigEntries.Entries(Domain, false, false)) > 0) {
		t.ensureSetup()
	}

	if o.AutoImport && o.ConfigEntries != nil && len(o.ConfigEntries.Entries(Domain, false, false)) == 0 {
		_, _ = o.ConfigEntries.InitFlow(Domain, pyval.DictOf("source", configentries.SourceImport), nil)
	}

	return t
}

func (t *Thread) ensureSetup() {
	t.wsOnce.Do(func() {
		t.registerWS(t.o.WS)
		if t.o.Diagnostics != nil {
			t.o.Diagnostics.Register(Domain, diagnostics.Platform{
				ConfigEntry: t.configEntryDiagnostics,
			})
		}
	})
}

func (t *Thread) newConfigFlow(cf *configentries.ConfigFlow) flow.Handler {
	defaultUID := configentries.DefaultDiscoveryUniqueID
	confirm := func(userInput *pyval.Dict) (*flow.Result, error) {
		if userInput != nil || (t.o.Onboarding != nil && !t.o.Onboarding.IsOnboarded()) {
			return cf.CreateEntry(configentries.ConfigEntryOpts{
				Title: DefaultName,
				Data:  pyval.NewDict(),
			})
		}
		return cf.ShowForm(flow.FormOpts{StepID: "confirm"}), nil
	}
	return flow.Steps{
		configentries.SourceImport: func(*pyval.Dict) (*flow.Result, error) {
			if _, err := cf.SetUniqueID(&defaultUID, false); err != nil {
				return nil, err
			}
			return cf.CreateEntry(configentries.ConfigEntryOpts{
				Title: DefaultName,
				Data:  pyval.NewDict(),
			})
		},
		configentries.SourceUser: func(*pyval.Dict) (*flow.Result, error) {
			if _, err := cf.SetUniqueID(&defaultUID, false); err != nil {
				return nil, err
			}
			return cf.CreateEntry(configentries.ConfigEntryOpts{
				Title: DefaultName,
				Data:  pyval.NewDict(),
			})
		},
		zeroconf.Domain: func(*pyval.Dict) (*flow.Result, error) {
			if _, err := cf.SetUniqueID(&defaultUID, true); err != nil {
				return nil, err
			}
			if err := cf.AbortIfUniqueIDConfigured(nil, true); err != nil {
				return nil, err
			}
			if err := cf.AbortEntriesMatch(nil); err != nil {
				return nil, err
			}
			return confirm(nil)
		},
		"confirm": confirm,
	}
}

// configEntryDiagnostics returns diagnostics for all known Thread networks.
//
// shortcut: host IPv6 route and neighbour tables (pyroute2 NDB in HA) are not
// collected; reports known datasets, mesh-local prefixes, and discovered border
// routers from zeroconf.
func (t *Thread) configEntryDiagnostics(_ context.Context, _ *registry.ConfigEntry) (any, error) {
	if err := t.store.Load(); err != nil {
		return nil, err
	}
	type netDiag struct {
		name     *string
		routers  map[string]*pyval.Dict
		prefixes map[string]struct{}
	}
	networks := map[string]*netDiag{}
	getNet := func(extPanID string, name *string) *netDiag {
		n, ok := networks[extPanID]
		if !ok {
			n = &netDiag{
				name:     name,
				routers:  map[string]*pyval.Dict{},
				prefixes: map[string]struct{}{},
			}
			networks[extPanID] = n
		}
		return n
	}

	entries, _ := t.store.List()
	for _, rec := range entries {
		extPan := rec.Dataset.ExtPanID()
		if extPan == "" {
			continue
		}
		n := getNet(extPan, rec.Dataset.NetworkName())
		if prefix, ok := rec.Dataset.MeshLocalPrefix(); ok {
			n.prefixes[prefix.String()] = struct{}{}
		}
	}

	if t.o.Zeroconf != nil {
		for _, info := range t.o.Zeroconf.Services() {
			data, ok := DiscoveryDataFromService(info)
			if !ok || data.ExtendedPanID == "" {
				continue
			}
			n := getNet(data.ExtendedPanID, data.NetworkName)
			if data.Server == nil || *data.Server == "" {
				continue
			}
			addrs := pyval.NewList()
			for _, a := range data.Addresses {
				addrs.Items = append(addrs.Items, a)
			}
			n.routers[*data.Server] = pyval.DictOf(
				"server", *data.Server,
				"addresses", addrs,
				"neighbours", pyval.NewDict(),
				"thread_version", optStr(data.ThreadVersion),
				"model", optStr(data.ModelName),
				"vendor", optStr(data.VendorName),
				"routes", pyval.NewDict(),
			)
		}
	}

	netDict := pyval.NewDict()
	keys := make([]string, 0, len(networks))
	for k := range networks {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		n := networks[k]
		routers := pyval.NewDict()
		rkeys := make([]string, 0, len(n.routers))
		for rk := range n.routers {
			rkeys = append(rkeys, rk)
		}
		sort.Strings(rkeys)
		for _, rk := range rkeys {
			_ = routers.Set(rk, n.routers[rk])
		}
		prefixes := pyval.NewList()
		pkeys := make([]string, 0, len(n.prefixes))
		for pk := range n.prefixes {
			pkeys = append(pkeys, pk)
		}
		sort.Strings(pkeys)
		for _, pk := range pkeys {
			prefixes.Items = append(prefixes.Items, pk)
		}
		_ = netDict.Set(k, pyval.DictOf(
			"name", optStr(n.name),
			"routers", routers,
			"prefixes", prefixes,
			"unexpected_routers", pyval.NewList(),
		))
	}
	return pyval.DictOf("networks", netDict), nil
}
