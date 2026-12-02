// Package network is the network component: the host's network adapters
// and the instance URLs.
package network

import (
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// mdnsTarget is MDNS_TARGET_IP: the route to it picks the default adapter.
const mdnsTarget = "224.0.0.251:1"

// adapter is an Adapter; addresses are kept for the auto detection.
type adapter struct {
	name                 string
	index                int
	enabled, auto, deflt bool
	ipv4, ipv6           *pyval.List
	addrs                []netip.Addr
}

func (a *adapter) dict() *pyval.Dict {
	return pyval.DictOf("name", a.name, "index", int64(a.index), "enabled", a.enabled, "auto", a.auto,
		"default", a.deflt, "ipv4", a.ipv4, "ipv6", a.ipv6)
}

// external is _ip_address_is_external.
func external(ip netip.Addr) bool {
	return !ip.IsMulticast() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast()
}

// sourceIP is async_get_source_ip: the local address that routes to target.
func sourceIP(target string) netip.Addr {
	c, err := net.Dial("udp4", target)
	if err != nil {
		return netip.Addr{}
	}
	defer func() { _ = c.Close() }()
	ap, err := netip.ParseAddrPort(c.LocalAddr().String())
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// loadAdapters is async_load_adapters: the interfaces with an address.
func loadAdapters() []*adapter {
	src := sourceIP(mdnsTarget)
	ifs, _ := net.Interfaces()
	var out []*adapter
	for _, ifc := range ifs {
		addrs, _ := ifc.Addrs()
		a := &adapter{name: ifc.Name, index: ifc.Index, ipv4: pyval.NewList(), ipv6: pyval.NewList()}
		for _, ad := range addrs {
			n, ok := ad.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(n.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			ones, _ := n.Mask.Size()
			if ip.Is4() {
				a.ipv4.Items = append(a.ipv4.Items, pyval.DictOf("address", ip.String(), "network_prefix", int64(ones)))
			} else {
				scope := int64(0)
				if ip.IsLinkLocalUnicast() {
					scope = int64(ifc.Index)
				}
				a.ipv6.Items = append(a.ipv6.Items, pyval.DictOf("address", ip.String(), "flowinfo", int64(0),
					"scope_id", scope, "network_prefix", int64(ones)))
			}
			a.addrs = append(a.addrs, ip)
			if ip == src {
				a.deflt = true
				a.auto = a.auto || external(ip)
			}
		}
		if len(a.addrs) > 0 {
			out = append(out, a)
		}
	}
	if !slices.ContainsFunc(out, func(a *adapter) bool { return a.deflt && a.auto }) {
		for _, a := range out {
			if slices.ContainsFunc(a.addrs, external) {
				a.auto = true
			}
		}
	}
	return out
}

// Network is the Network helper: adapters and the configured ones.
type Network struct {
	store *storage.Store

	once       sync.Once
	mu         sync.Mutex
	adapters   []*adapter
	configured []string
}

// configure is async_configure: the configured adapters are enabled, or
// the auto-detected ones when none of them exists.
func (n *Network) configure() {
	found := false
	for _, a := range n.adapters {
		a.enabled = slices.Contains(n.configured, a.name)
		found = found || a.enabled
	}
	if !found {
		for _, a := range n.adapters {
			a.enabled = a.auto
		}
	}
}

// load is async_get_network's first call.
func (n *Network) load() {
	n.once.Do(func() {
		n.adapters = loadAdapters()
		if v, err := n.store.Load(); err == nil {
			if d, ok := v.(*pyval.Dict); ok {
				if l, ok := d.GetStr("configured_adapters"); ok {
					n.configured = pyval.Strings(l)
				}
			}
		}
		n.configure()
	})
}

func (n *Network) configuredList() *pyval.List {
	l := pyval.NewList()
	for _, s := range n.configured {
		l.Items = append(l.Items, s)
	}
	return l
}

// MDNSInterface is one interface zeroconf uses, with the IP versions on it.
type MDNSInterface struct {
	Index      int
	Name       string
	IPv4, IPv6 bool
}

// MDNSInterfaces is zeroconf's _async_get_zc_args on Linux: only the default
// adapter (IPv4) when it is the only one enabled and no enabled adapter has
// IPv6, else every enabled adapter with a non-loopback IPv4 or a non-global
// IPv6 source address.
// shortcut: assumes a functional dual stack (the FreeBSD/macOS branch is not ported).
func (n *Network) MDNSInterfaces() []MDNSInterface {
	n.load()
	n.mu.Lock()
	defer n.mu.Unlock()
	useV6, onlyDefault := false, true
	for _, a := range n.adapters {
		if a.enabled {
			useV6 = useV6 || len(a.ipv6.Items) > 0
			onlyDefault = onlyDefault && a.deflt
		}
	}
	var out []MDNSInterface
	for _, a := range n.adapters {
		if !useV6 && onlyDefault {
			if a.deflt {
				out = append(out, MDNSInterface{Index: a.index, Name: a.name, IPv4: true})
			}
			continue
		}
		if !a.enabled {
			continue
		}
		m := MDNSInterface{Index: a.index, Name: a.name}
		for _, ip := range a.addrs {
			switch {
			case ip.IsLoopback():
			case ip.Is4():
				m.IPv4 = true
			case useV6 && (!ip.IsGlobalUnicast() || ip.IsPrivate()):
				m.IPv6 = true // not IPv6Address.is_global (link-local, ULA)
			}
		}
		if m.IPv4 || m.IPv6 {
			out = append(out, m)
		}
	}
	return out
}

// AnnounceAddresses returns the enabled non-loopback IP addresses, with the
// default source IP first (matching async_get_announce_addresses).
func (n *Network) AnnounceAddresses() []netip.Addr {
	n.load()
	n.mu.Lock()
	defer n.mu.Unlock()
	var out []netip.Addr
	var first4 netip.Addr
	src := sourceIP(mdnsTarget)
	hasSrc := false
	for _, a := range n.adapters {
		if !a.enabled {
			continue
		}
		for _, ip := range a.addrs {
			if ip.IsLoopback() || ip.IsLinkLocalMulticast() {
				continue
			}
			if ip == src {
				hasSrc = true
				continue
			}
			if ip.Is4() && !first4.IsValid() {
				first4 = ip
			}
			out = append(out, ip)
		}
	}
	if hasSrc {
		out = append([]netip.Addr{src}, out...)
	} else if first4.IsValid() {
		out = append([]netip.Addr{first4}, slices.DeleteFunc(out, func(ip netip.Addr) bool { return ip == first4 })...)
	}
	return out
}

// SystemHealthInfo is network's system_health_info.
func (n *Network) SystemHealthInfo() (*pyval.Dict, error) {
	n.load()
	n.mu.Lock()
	defer n.mu.Unlock()
	var adapters, ipv4, ipv6, announce, enabled4 []string
	ips := func(l *pyval.List) string {
		var out []string
		for _, x := range l.Items {
			d := x.(*pyval.Dict)
			a, _ := d.GetStr("address")
			p, _ := d.GetStr("network_prefix")
			out = append(out, fmt.Sprintf("%v/%v", a, p))
		}
		return strings.Join(out, ", ")
	}
	addrs := func(l *pyval.List) []string {
		var out []string
		for _, x := range l.Items {
			a, _ := x.(*pyval.Dict).GetStr("address")
			out = append(out, a.(string))
		}
		return out
	}
	for _, a := range n.adapters {
		info := a.name + " (disabled"
		if a.enabled {
			info = a.name + " (enabled"
			announce = append(announce, addrs(a.ipv4)...)
			announce = append(announce, addrs(a.ipv6)...)
			enabled4 = append(enabled4, addrs(a.ipv4)...)
		}
		if a.deflt {
			info += ", default"
		}
		if a.auto {
			info += ", auto"
		}
		adapters = append(adapters, info+")")
		ipv4 = append(ipv4, a.name+" ("+ips(a.ipv4)+")")
		ipv6 = append(ipv6, a.name+" ("+ips(a.ipv6)+")")
	}
	// async_get_announce_addresses: the source ip (async_get_source_ip)
	// first.
	src := ""
	if ip := sourceIP(mdnsTarget); ip.IsValid() {
		src = ip.String()
	}
	if len(enabled4) > 0 && !slices.Contains(enabled4, src) {
		src = enabled4[0]
	}
	if src != "" {
		announce = append([]string{src}, slices.DeleteFunc(announce, func(a string) bool { return a == src })...)
	}
	return pyval.DictOf("adapters", strings.Join(adapters, ", "), "ipv4_addresses", strings.Join(ipv4, ", "),
		"ipv6_addresses", strings.Join(ipv6, ", "), "announce_addresses", strings.Join(announce, ", ")), nil
}

// Setup registers network, network/configure and network/url.
//
// shortcut: hago has no Home Assistant Cloud URL, and adapters are read
// once (no async_reload_adapters).
func Setup(h *core.Hass, srv *httpapi.Server, ws *wsapi.API) *Network {
	n := &Network{store: storage.New(h, 1, 1, "core.network", storage.Options{})}
	ws.Register(&wsapi.Command{Type: "network", Admin: true, Async: true, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		n.load()
		n.mu.Lock()
		l := pyval.NewList()
		for _, a := range n.adapters {
			l.Items = append(l.Items, a.dict())
		}
		res := pyval.DictOf("adapters", l, "configured_adapters", n.configuredList())
		n.mu.Unlock()
		c.SendResult(m.ID, res)
		return nil
	}})
	config := schema.NewDict(schema.PreventExtra,
		schema.F(schema.Default("configured_adapters", pyval.NewList()), schema.All(schema.EnsureList, schema.ListOf(schema.String))))
	ws.Register(&wsapi.Command{Type: "network/configure", Admin: true, Async: true, Fields: []schema.Field{
		schema.F(schema.Default("config", pyval.NewDict()), config.Validate),
	}, Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		n.load()
		cfg, _ := m.Get("config").(*pyval.Dict)
		l, _ := cfg.GetStr("configured_adapters")
		res, err := n.setConfigured(pyval.Strings(l))
		if err != nil {
			return err
		}
		c.SendResult(m.ID, pyval.DictOf("configured_adapters", res))
		return nil
	}})
	ws.Register(&wsapi.Command{Type: "network/url", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		opt := func(s string, err error) any {
			if err != nil {
				return nil
			}
			return s
		}
		c.SendResult(m.ID, pyval.DictOf("internal", opt(srv.InternalURL()), "external", opt(srv.ExternalURL()), "cloud", nil))
		return nil
	}})
	return n
}

func (n *Network) setConfigured(next []string) (*pyval.List, error) {
	nextList := pyval.NewList()
	for _, s := range next {
		nextList.Items = append(nextList.Items, s)
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	// Save under the lock before mutating memory, so a failed save leaves memory matching disk.
	if err := n.store.Save(pyval.DictOf("configured_adapters", nextList)); err != nil {
		return nil, err
	}
	n.configured = next
	n.configure()
	return n.configuredList(), nil
}
