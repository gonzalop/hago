// Package ssdp implements SSDP/UPnP discovery.
package ssdp

import (
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the ssdp integration domain.
const Domain = "ssdp"

// Options configures the ssdp integration.
type Options struct {
	Hass          *core.Hass
	ConfigEntries *configentries.Manager
	WS            *wsapi.API
	Log           *slog.Logger
	Offline       bool
	Matchers      map[string][]map[string]string
	HTTPClient    *http.Client
}

// SSDP runs SSDP/UPnP discovery.
type SSDP struct {
	o        Options
	scanner  *scanner
	matchers map[string][]map[string]string
}

// Setup creates the ssdp integration, registers its WebSocket API, and wires
// discovery callbacks into ConfigEntries.
func Setup(o Options) *SSDP {
	matchers := o.Matchers
	if matchers == nil {
		matchers = defaultMatchers
	}
	sc := newScanner(o.Log, o.HTTPClient)
	s := &SSDP{o: o, scanner: sc, matchers: matchers}
	sc.subscribe(s.onServiceChange)
	s.registerWS(o.WS)
	return s
}

// Start opens the SSDP UDP sockets (unless Offline).
func (s *SSDP) Start() error {
	if s.o.Offline {
		return nil
	}
	return s.scanner.start()
}

// Stop stops the SSDP scanner.
func (s *SSDP) Stop() error {
	if s.o.Offline {
		return nil
	}
	return s.scanner.stop()
}

// Services returns a snapshot of currently known SSDP services.
func (s *SSDP) Services() []ServiceInfo {
	return s.scanner.listServices(time.Now())
}

func (s *SSDP) onServiceChange(info ServiceInfo, ch Change) {
	if s.o.ConfigEntries == nil {
		return
	}
	key := info.SSDPUDN
	if key == "" {
		key = info.SSDPUSN
	}
	if ch == ByeBye {
		s.o.ConfigEntries.DismissDiscoveryFlows(func(f *flow.Flow) bool {
			fctx := f.Context()
			if fctx == nil {
				return false
			}
			src, _ := fctx.GetStr("source")
			if src != Domain {
				return false
			}
			if dkVal, ok := fctx.GetStr("discovery_key"); ok {
				if dk, ok := dkVal.(*pyval.Dict); ok {
					if k, ok := dk.GetStr("key"); ok && key != "" && k == key {
						return true
					}
				}
			}
			return false
		})
		return
	}
	domains := matchDomains(s.matchers, info)
	if len(domains) == 0 {
		return
	}
	flowDomains := s.o.ConfigEntries.FlowDomains()
	data := info.Dict()
	dk := configentries.DiscoveryKey(Domain, key, 1)
	for _, d := range domains {
		if !slices.Contains(flowDomains, d) {
			continue
		}
		ctx := pyval.DictOf("source", Domain, "discovery_key", dk)
		s.o.ConfigEntries.CreateDiscoveryFlow(d, ctx, data)
	}
}
