// Package zeroconf implements mDNS/DNS-SD discovery and local Home Assistant
// service advertisement (_home-assistant._tcp.local.).
package zeroconf

import (
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/components/network"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
	"github.com/miekg/dns"
)

// Domain is the zeroconf integration domain.
const Domain = "zeroconf"

const (
	haServiceType      = "_home-assistant._tcp.local."
	maxPropertyValLen  = 230
	maxInstanceNameLen = 63
)

// Options configures the zeroconf integration.
type Options struct {
	Hass          *core.Hass
	ConfigEntries *configentries.Manager
	WS            *wsapi.API
	Log           *slog.Logger
	InstanceID    string
	LocationName  string
	HTTP          *httpapi.Server
	Network       *network.Network
	Offline       bool
	Matchers      map[string][]Matcher
}

// Zeroconf runs mDNS discovery and local service advertisement.
type Zeroconf struct {
	o        Options
	b        *browser
	matchers map[string][]Matcher

	mu           sync.Mutex
	serviceTypes map[string]string // info.Name -> info.Type
}

// Setup creates the zeroconf integration, registers its WebSocket API, and
// wires discovery callbacks into ConfigEntries.
func Setup(o Options) *Zeroconf {
	matchers := o.Matchers
	if matchers == nil {
		matchers = defaultMatchers
	}
	types := make([]string, 0, len(matchers)+1)
	for t := range matchers {
		types = append(types, t)
	}
	types = append(types, haServiceType)

	b := newBrowser(o.Log, types)
	if o.Network != nil {
		b.pick = func() []mdnsIface {
			var out []mdnsIface
			for _, m := range o.Network.MDNSInterfaces() {
				out = append(out, mdnsIface{net.Interface{Index: m.Index, Name: m.Name}, m.IPv4, m.IPv6})
			}
			return out
		}
	}
	z := &Zeroconf{o: o, b: b, matchers: matchers, serviceTypes: map[string]string{}}
	b.subscribe(z.onServiceUpdate, z.onServiceRemove)
	z.registerWS(o.WS)
	return z
}

// Start opens the mDNS sockets (unless Offline) and starts browsing/announcing.
func (z *Zeroconf) Start() error {
	if z.o.Offline {
		return nil
	}
	if ls := z.buildLocalService(); ls != nil {
		z.b.setLocalService(ls)
	}
	return z.b.start()
}

// Stop stops the mDNS browser and sends a goodbye for the local service.
func (z *Zeroconf) Stop() {
	if z.o.Offline {
		return
	}
	z.b.stop()
}

// Services returns a snapshot of currently resolved services.
func (z *Zeroconf) Services() []ServiceInfo {
	return z.b.services(time.Now())
}

// LookupHost returns cached mDNS IP addresses for hostname (e.g. "esp.local.").
func (z *Zeroconf) LookupHost(hostname string) []netip.Addr {
	return z.b.lookupHost(hostname)
}

// WatchHost registers fn to run whenever mDNS A/AAAA records arrive for hostname.
func (z *Zeroconf) WatchHost(hostname string, fn func()) func() {
	return z.b.watchHost(hostname, fn)
}

// Subscribe registers callbacks for service updates and removals.
func (z *Zeroconf) Subscribe(onUpdate func(ServiceInfo), onRemove func(string)) func() {
	return z.b.subscribe(onUpdate, onRemove)
}

// SimulateMessage injects a decoded mDNS DNS packet directly into the browser
// for deterministic offline discovery testing.
func (z *Zeroconf) SimulateMessage(msg *dns.Msg) {
	z.b.handleMessage(msg, time.Now())
}

func (z *Zeroconf) onServiceUpdate(info ServiceInfo) {
	if z.o.ConfigEntries == nil {
		return
	}
	z.mu.Lock()
	z.serviceTypes[info.Name] = info.Type
	z.mu.Unlock()

	domains := matchDomains(z.matchers, info)
	if len(domains) == 0 {
		return
	}
	flowDomains := z.o.ConfigEntries.FlowDomains()
	data := info.Dict()
	dk := configentries.DiscoveryKey(Domain, pyval.Tuple{info.Type, info.Name}, 1)
	for _, d := range domains {
		if !slices.Contains(flowDomains, d) {
			continue
		}
		ctx := pyval.DictOf("source", Domain, "discovery_key", dk)
		z.o.ConfigEntries.CreateDiscoveryFlow(d, ctx, data)
	}
}

func (z *Zeroconf) onServiceRemove(name string) {
	if z.o.ConfigEntries == nil {
		return
	}
	z.mu.Lock()
	typ := z.serviceTypes[name]
	delete(z.serviceTypes, name)
	z.mu.Unlock()

	z.o.ConfigEntries.DismissDiscoveryFlows(func(f *flow.Flow) bool {
		fctx := f.Context()
		if fctx == nil {
			return false
		}
		src, _ := fctx.GetStr("source")
		if src != Domain {
			return false
		}
		dkVal, ok := fctx.GetStr("discovery_key")
		if !ok {
			return false
		}
		dk, ok := dkVal.(*pyval.Dict)
		if !ok {
			return false
		}
		key, ok := dk.GetStr("key")
		if !ok {
			return false
		}
		if typ != "" && pyval.Equal(key, pyval.Tuple{typ, name}) {
			return true
		}
		if tup, ok := key.(pyval.Tuple); ok && len(tup) == 2 && tup[1] == name {
			return true
		}
		return key == name
	})
}

func (z *Zeroconf) buildLocalService() *localService {
	if z.o.Hass == nil || z.o.InstanceID == "" || z.o.HTTP == nil {
		return nil
	}
	port := z.o.HTTP.Port()
	if port <= 0 {
		return nil
	}
	locName := z.o.LocationName
	if locName == "" {
		locName = "Home"
	}
	locName = truncateUTF8(strings.ReplaceAll(locName, ".", " "), maxInstanceNameLen)

	var extURL, intURL string
	if u, err := z.o.HTTP.ExternalURL(); err == nil {
		extURL = u
	}
	if u, err := z.o.HTTP.InternalURL(); err == nil {
		intURL = u
	}
	baseURL := extURL
	if baseURL == "" {
		baseURL = intURL
	}

	props := []struct{ k, v string }{
		{"location_name", locName},
		{"uuid", z.o.InstanceID},
		{"version", compat.HAVersion},
		{"external_url", extURL},
		{"internal_url", intURL},
		{"base_url", baseURL},
	}
	txt := make([]string, 0, len(props))
	for _, p := range props {
		val := p.v
		if len(val) > maxPropertyValLen {
			if z.o.Log != nil {
				z.o.Log.Error("zeroconf property too long, suppressing", "property", p.k, "len", len(val))
			}
			val = ""
		}
		txt = append(txt, fmt.Sprintf("%s=%s", p.k, val))
	}

	var addrs []netip.Addr
	if z.o.Network != nil {
		addrs = z.o.Network.AnnounceAddresses()
	}

	return &localService{
		Instance:    locName + "." + haServiceType,
		ServiceType: haServiceType,
		Hostname:    z.o.InstanceID + ".local.",
		Port:        uint16(port),
		TXT:         txt,
		Addrs:       addrs,
	}
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	size := 0
	for i := range s {
		if i <= maxBytes {
			size = i
		}
	}
	return s[:size]
}
