package zeroconf

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/miekg/dns"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

const (
	allTypes      = "_services._dns-sd._udp.local."
	queryInterval = time.Minute
	staleAfter    = 5 * time.Minute
	maxQuestions  = 20
	maxEntries    = 1000
	defaultTTL    = 120
)

var (
	mdnsIPv4 = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353}
	mdnsIPv6 = &net.UDPAddr{IP: net.ParseIP("ff02::fb"), Port: 5353}
)

// ServiceInfo is a resolved mDNS service instance (ZeroconfServiceInfo).
type ServiceInfo struct {
	IPAddress   netip.Addr
	IPAddresses []netip.Addr
	Port        int
	Hostname    string
	Type        string
	Name        string
	Properties  map[string]string
}

// Dict returns ServiceInfo as the dict passed to config flows.
func (s ServiceInfo) Dict() *pyval.Dict {
	addrs := pyval.NewList()
	for _, ip := range s.IPAddresses {
		addrs.Items = append(addrs.Items, ip.String())
	}
	props := pyval.NewDict()
	for k, v := range s.Properties {
		_ = props.Set(k, v)
	}
	host := ""
	if s.IPAddress.IsValid() {
		host = s.IPAddress.String()
	}
	return pyval.DictOf(
		"host", host,
		"addresses", addrs,
		"port", int64(s.Port),
		"hostname", s.Hostname,
		"type", s.Type,
		"name", s.Name,
		"properties", props,
	)
}

// WSJSON returns ServiceInfo serialized for zeroconf/subscribe_discovery.
func (s ServiceInfo) WSJSON() *pyval.Dict {
	addrs := pyval.NewList()
	for _, ip := range s.IPAddresses {
		addrs.Items = append(addrs.Items, ip.String())
	}
	props := pyval.NewDict()
	for k, v := range s.Properties {
		_ = props.Set(k, v)
	}
	return pyval.DictOf(
		"name", s.Name,
		"type", s.Type,
		"port", int64(s.Port),
		"properties", props,
		"ip_addresses", addrs,
	)
}

// InstanceName returns the unescaped DNS-SD service instance label
// (e.g. "HomeAssistant OpenThreadBorderRouter #0BBF" from
// "HomeAssistant\032OpenThreadBorderRouter\032#0BBF._meshcop._udp.local.").
func (s ServiceInfo) InstanceName() string {
	label, _ := splitInstance(s.Name)
	return label
}

func (s ServiceInfo) equal(o ServiceInfo) bool {
	return s.IPAddress == o.IPAddress &&
		s.Port == o.Port &&
		s.Hostname == o.Hostname &&
		s.Type == o.Type &&
		s.Name == o.Name &&
		slices.Equal(s.IPAddresses, o.IPAddresses) &&
		maps.Equal(s.Properties, o.Properties)
}

type localService struct {
	Instance    string
	ServiceType string
	Hostname    string
	Port        uint16
	TXT         []string
	Addrs       []netip.Addr
}

type instance struct {
	name     string // original-case full instance name
	typ      string // lowercase service type e.g. "_esphomelib._tcp.local."
	hostname string // lowercase target host e.g. "esp.local."
	port     int
	text     []string
	seen     time.Time
	emitted  *ServiceInfo
}

type hostEntry struct {
	ipv4, ipv6 []netip.Addr
	seen       time.Time
}

type subEntry struct {
	onUpdate func(ServiceInfo)
	onRemove func(string)
}

type browser struct {
	log   *slog.Logger
	all   bool
	kick  chan struct{}
	local *localService

	mu        sync.Mutex
	types     map[string]time.Time
	instances map[string]*instance // keyed by lowercase full name
	hosts     map[string]*hostEntry
	subs      []*subEntry
	hostWatch map[string][]*func()

	// pick returns the interfaces to use; nil means every multicast one.
	pick   func() []mdnsIface
	ifaces []mdnsIface
	conn4  *ipv4.PacketConn
	conn6  *ipv6.PacketConn
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newBrowser(log *slog.Logger, serviceTypes []string) *browser {
	if log == nil {
		log = slog.Default()
	}
	b := &browser{
		log:       log,
		all:       len(serviceTypes) == 0,
		kick:      make(chan struct{}, 1),
		types:     make(map[string]time.Time),
		instances: make(map[string]*instance),
		hosts:     make(map[string]*hostEntry),
		hostWatch: make(map[string][]*func()),
	}
	for _, t := range serviceTypes {
		t = normalizeType(t)
		b.types[t] = time.Time{}
	}
	return b
}

func normalizeType(t string) string {
	t = strings.ToLower(strings.TrimSuffix(t, "."))
	if !strings.HasSuffix(t, ".local") {
		t += ".local"
	}
	return t + "."
}

func (b *browser) setLocalService(ls *localService) {
	b.mu.Lock()
	b.local = ls
	b.mu.Unlock()
}

func (b *browser) subscribe(onUpdate func(ServiceInfo), onRemove func(string)) func() {
	s := &subEntry{onUpdate: onUpdate, onRemove: onRemove}
	b.mu.Lock()
	b.subs = append(b.subs, s)
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		b.subs = slices.DeleteFunc(b.subs, func(x *subEntry) bool { return x == s })
		b.mu.Unlock()
	}
}

func (b *browser) watchHost(hostname string, fn func()) func() {
	key := strings.ToLower(dns.Fqdn(hostname))
	p := &fn
	b.mu.Lock()
	b.hostWatch[key] = append(b.hostWatch[key], p)
	b.mu.Unlock()
	return func() {
		b.mu.Lock()
		list := slices.DeleteFunc(b.hostWatch[key], func(x *func()) bool { return x == p })
		if len(list) == 0 {
			delete(b.hostWatch, key)
		} else {
			b.hostWatch[key] = list
		}
		b.mu.Unlock()
	}
}

func (b *browser) lookupHost(hostname string) []netip.Addr {
	key := strings.ToLower(dns.Fqdn(hostname))
	b.mu.Lock()
	defer b.mu.Unlock()
	h := b.hosts[key]
	if h == nil || time.Since(h.seen) > staleAfter {
		return nil
	}
	out := make([]netip.Addr, 0, len(h.ipv4)+len(h.ipv6))
	for _, ip := range h.ipv4 {
		if !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() {
			out = append(out, ip)
		}
	}
	for _, ip := range h.ipv6 {
		if !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() {
			out = append(out, ip)
		}
	}
	return out
}

func (b *browser) start() error {
	b.ifaces = b.interfaces()
	if len(b.ifaces) == 0 {
		// shortcut: no INADDR_ANY fallback (InterfaceChoice.Default) without a default route.
		return errors.New("no interface enabled for mDNS")
	}
	var err4, err6 error
	if slices.ContainsFunc(b.ifaces, func(m mdnsIface) bool { return m.v4 }) {
		b.conn4, err4 = listen4(b.ifaces)
	}
	if slices.ContainsFunc(b.ifaces, func(m mdnsIface) bool { return m.v6 }) {
		b.conn6, err6 = listen6(b.ifaces) // skipped for IPVersion.V4Only
	}
	if b.conn4 == nil && b.conn6 == nil {
		return fmt.Errorf("no usable mDNS socket: %w", errors.Join(err4, err6))
	}
	if err4 != nil {
		b.log.Warn("mDNS over IPv4 unavailable", "error", err4)
	}
	if err6 != nil {
		b.log.Warn("mDNS over IPv6 unavailable", "error", err6)
	}

	ctx, cancel := context.WithCancel(context.Background())
	b.cancel = cancel
	if b.conn4 != nil {
		b.wg.Go(func() {
			b.readLoop(func(buf []byte) (int, net.Addr, error) {
				n, _, src, err := b.conn4.ReadFrom(buf)
				return n, src, err
			})
		})
	}
	if b.conn6 != nil {
		b.wg.Go(func() {
			b.readLoop(func(buf []byte) (int, net.Addr, error) {
				n, _, src, err := b.conn6.ReadFrom(buf)
				return n, src, err
			})
		})
	}
	b.wg.Go(func() { b.queryLoop(ctx) })
	b.announceLocal(defaultTTL)
	return nil
}

func (b *browser) stop() {
	b.announceLocal(0)
	if b.cancel != nil {
		b.cancel()
	}
	if b.conn4 != nil {
		_ = b.conn4.Close()
	}
	if b.conn6 != nil {
		_ = b.conn6.Close()
	}
	b.wg.Wait()
}

// mdnsIface is an interface mDNS uses and the IP versions joined on it.
type mdnsIface struct {
	net.Interface
	v4, v6 bool
}

// interfaces returns the up, multicast-capable interfaces that pick allows.
func (b *browser) interfaces() []mdnsIface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var allowed []mdnsIface
	if b.pick != nil {
		allowed = b.pick()
	}
	var list []mdnsIface
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		if b.pick == nil {
			list = append(list, mdnsIface{iface, true, true})
			continue
		}
		for _, a := range allowed {
			if a.Name == iface.Name && (a.v4 || a.v6) {
				list = append(list, mdnsIface{iface, a.v4, a.v6})
			}
		}
	}
	return list
}

func listen4(ifaces []mdnsIface) (*ipv4.PacketConn, error) {
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(224, 0, 0, 0), Port: 5353})
	if err != nil {
		return nil, err
	}
	p := ipv4.NewPacketConn(c)
	joined := 0
	for i := range ifaces {
		if ifaces[i].v4 && p.JoinGroup(&ifaces[i].Interface, &net.UDPAddr{IP: mdnsIPv4.IP}) == nil {
			joined++
		}
	}
	if joined == 0 {
		_ = p.Close()
		return nil, fmt.Errorf("could not join %v on any interface", mdnsIPv4.IP)
	}
	return p, nil
}

func listen6(ifaces []mdnsIface) (*ipv6.PacketConn, error) {
	c, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.ParseIP("ff02::"), Port: 5353})
	if err != nil {
		return nil, err
	}
	p := ipv6.NewPacketConn(c)
	joined := 0
	for i := range ifaces {
		if ifaces[i].v6 && p.JoinGroup(&ifaces[i].Interface, &net.UDPAddr{IP: mdnsIPv6.IP}) == nil {
			joined++
		}
	}
	if joined == 0 {
		_ = p.Close()
		return nil, fmt.Errorf("could not join %v on any interface", mdnsIPv6.IP)
	}
	return p, nil
}

func (b *browser) readLoop(read func([]byte) (int, net.Addr, error)) {
	buf := make([]byte, 65536)
	for {
		n, src, err := read(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			b.log.Debug("mDNS read error", "error", err)
			continue
		}
		b.handlePacket(buf[:n], src)
	}
}

func (b *browser) handlePacket(data []byte, src net.Addr) {
	u, ok := src.(*net.UDPAddr)
	if !ok || u.Port != 5353 || !isLocalAddr(u.IP) {
		return
	}
	var msg dns.Msg
	if err := msg.Unpack(data); err != nil {
		return
	}
	if !msg.Response {
		if resp := b.handleQuery(&msg); resp != nil {
			b.sendResponse(resp)
		}
		return
	}
	b.handleMessage(&msg, time.Now())
}

func isLocalAddr(ip net.IP) bool {
	return ip != nil && (ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLoopback())
}

func (b *browser) handleMessage(msg *dns.Msg, now time.Time) {
	b.mu.Lock()
	newType := false
	var goneTypes []string
	var addrs4 map[string][]netip.Addr
	var addrs6 map[string][]netip.Addr
	var touchedInst map[string]bool
	var removedNames []string

	touch := func(key string) {
		if touchedInst == nil {
			touchedInst = make(map[string]bool)
		}
		touchedInst[key] = true
	}

	removeInst := func(key string) {
		if in, ok := b.instances[key]; ok {
			delete(b.instances, key)
			if in.emitted != nil {
				removedNames = append(removedNames, in.name)
			}
		}
	}

	for _, sections := range [][]dns.RR{msg.Answer, msg.Ns, msg.Extra} {
		for _, rr := range sections {
			h := rr.Header()
			name := strings.ToLower(h.Name)
			gone := h.Ttl == 0
			switch rr := rr.(type) {
			case *dns.PTR:
				switch {
				case name == allTypes && b.all:
					t := strings.ToLower(rr.Ptr)
					if gone {
						goneTypes = append(goneTypes, t)
					} else {
						_, known := b.types[t]
						if !known && len(b.types) >= maxEntries {
							continue
						}
						newType = newType || !known
						b.types[t] = now
					}
				case b.watched(name):
					key := strings.ToLower(rr.Ptr)
					if gone {
						removeInst(key)
					} else {
						b.instanceLocked(rr.Ptr, now)
						touch(key)
					}
				}
			case *dns.SRV:
				if _, t := splitInstance(name); !b.watched(t) {
					continue
				}
				if gone {
					removeInst(name)
					continue
				}
				in := b.instanceLocked(h.Name, now)
				in.hostname = strings.ToLower(rr.Target)
				in.port = int(rr.Port)
				touch(name)
			case *dns.TXT:
				if _, t := splitInstance(name); !b.watched(t) {
					continue
				}
				if gone {
					removeInst(name)
					continue
				}
				in := b.instanceLocked(h.Name, now)
				in.text = slices.Clone(rr.Txt)
				touch(name)
			case *dns.A:
				ip, ok := netip.AddrFromSlice(rr.A)
				if !ok {
					continue
				}
				ip = ip.Unmap()
				if addrs4 == nil {
					addrs4 = make(map[string][]netip.Addr)
				}
				ips := addrs4[name]
				if !gone && !slices.Contains(ips, ip) {
					ips = append(ips, ip)
				}
				addrs4[name] = ips
			case *dns.AAAA:
				ip, ok := netip.AddrFromSlice(rr.AAAA)
				if !ok {
					continue
				}
				ip = ip.Unmap()
				if addrs6 == nil {
					addrs6 = make(map[string][]netip.Addr)
				}
				ips := addrs6[name]
				if !gone && !slices.Contains(ips, ip) {
					ips = append(ips, ip)
				}
				addrs6[name] = ips
			}
		}
	}
	for _, t := range goneTypes {
		delete(b.types, t)
	}

	var updatedHosts map[string]bool
	if len(addrs4) > 0 || len(addrs6) > 0 {
		updatedHosts = make(map[string]bool, len(addrs4)+len(addrs6))
		for name, ips := range addrs4 {
			b.hostLocked(name, now).ipv4 = ips
			updatedHosts[name] = true
		}
		for name, ips := range addrs6 {
			b.hostLocked(name, now).ipv6 = ips
			updatedHosts[name] = true
		}
	}

	var updates []ServiceInfo
	if len(touchedInst) > 0 || len(updatedHosts) > 0 {
		for key, in := range b.instances {
			if !touchedInst[key] && !updatedHosts[in.hostname] {
				continue
			}
			info, ok := b.buildServiceInfoLocked(in, now)
			if !ok {
				continue
			}
			if in.emitted == nil || !in.emitted.equal(info) {
				cp := info
				in.emitted = &cp
				updates = append(updates, info)
			}
		}
	}

	var hostCallbacks []*func()
	for hname := range updatedHosts {
		hostCallbacks = append(hostCallbacks, b.hostWatch[hname]...)
	}
	var subs []*subEntry
	if len(removedNames) > 0 || len(updates) > 0 {
		subs = slices.Clone(b.subs)
	}
	b.mu.Unlock()

	if newType {
		select {
		case b.kick <- struct{}{}:
		default:
		}
	}
	for _, fn := range hostCallbacks {
		(*fn)()
	}
	for _, name := range removedNames {
		for _, s := range subs {
			if s.onRemove != nil {
				s.onRemove(name)
			}
		}
	}
	for _, info := range updates {
		for _, s := range subs {
			if s.onUpdate != nil {
				s.onUpdate(info)
			}
		}
	}
}

func (b *browser) watched(t string) bool {
	_, ok := b.types[t]
	return ok
}

func (b *browser) instanceLocked(name string, now time.Time) *instance {
	key := strings.ToLower(name)
	in, ok := b.instances[key]
	if !ok {
		_, t := splitInstance(name)
		in = &instance{
			name: name,
			typ:  t,
		}
		if len(b.instances) < maxEntries {
			b.instances[key] = in
		}
	} else {
		in.name = name
	}
	in.seen = now
	return in
}

func (b *browser) hostLocked(name string, now time.Time) *hostEntry {
	h, ok := b.hosts[name]
	if !ok {
		h = &hostEntry{}
		if len(b.hosts) < maxEntries {
			b.hosts[name] = h
		}
	}
	h.seen = now
	return h
}

func (b *browser) buildServiceInfoLocked(in *instance, now time.Time) (ServiceInfo, bool) {
	if in.hostname == "" || now.Sub(in.seen) > staleAfter {
		return ServiceInfo{}, false
	}
	h := b.hosts[in.hostname]
	if h == nil || now.Sub(h.seen) > staleAfter {
		return ServiceInfo{}, false
	}
	var addrs []netip.Addr
	addrs = append(addrs, h.ipv4...)
	addrs = append(addrs, h.ipv6...)
	if len(addrs) == 0 {
		return ServiceInfo{}, false
	}
	var primary netip.Addr
	for _, ip := range addrs {
		if !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() {
			primary = ip
			break
		}
	}
	if !primary.IsValid() {
		return ServiceInfo{}, false
	}
	props := decodeTXT(in.text)
	return ServiceInfo{
		IPAddress:   primary,
		IPAddresses: addrs,
		Port:        in.port,
		Hostname:    in.hostname,
		Type:        in.typ,
		Name:        in.name,
		Properties:  props,
	}, true
}

func decodeTXT(txt []string) map[string]string {
	props := make(map[string]string, len(txt))
	for _, s := range txt {
		if k, v, ok := strings.Cut(s, "="); ok {
			props[unescape(k)] = unescape(v)
		} else if s != "" {
			props[unescape(s)] = ""
		}
	}
	return props
}

func splitInstance(name string) (label, serviceType string) {
	idx := dns.Split(name)
	if len(idx) < 2 {
		return unescape(strings.TrimSuffix(name, ".")), ""
	}
	return unescape(name[:idx[1]-1]), strings.ToLower(name[idx[1]:])
}

func unescape(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	isDigit := func(c byte) bool { return '0' <= c && c <= '9' }
	var out strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '\\' && i+1 < len(s) {
			if i+3 < len(s) && isDigit(s[i+1]) && isDigit(s[i+2]) && isDigit(s[i+3]) {
				c = (s[i+1]-'0')*100 + (s[i+2]-'0')*10 + (s[i+3] - '0')
				i += 3
			} else {
				i++
				c = s[i]
			}
		}
		out.WriteByte(c)
	}
	return out.String()
}

func (b *browser) queryLoop(ctx context.Context) {
	ticker := time.NewTicker(queryInterval)
	defer ticker.Stop()
	var lastQuery time.Time
	for {
		select {
		case <-b.kick:
		default:
		}
		b.query()
		lastQuery = time.Now()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			b.prune(time.Now())
			b.refreshInterfaces()
		case <-b.kick:
			if wait := time.Second - time.Since(lastQuery); wait > 0 {
				t := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					t.Stop()
					return
				case <-t.C:
				}
			}
		}
	}
}

func (b *browser) questions() []dns.Question {
	b.mu.Lock()
	defer b.mu.Unlock()

	seen := make(map[dns.Question]bool)
	var qs []dns.Question
	ask := func(name string, qtype uint16) {
		q := dns.Question{Name: name, Qtype: qtype, Qclass: dns.ClassINET}
		if !seen[q] {
			seen[q] = true
			qs = append(qs, q)
		}
	}
	if b.all {
		ask(allTypes, dns.TypePTR)
	}
	for t := range b.types {
		ask(t, dns.TypePTR)
	}
	for key, in := range b.instances {
		switch h := b.hosts[in.hostname]; {
		case in.hostname == "":
			ask(key, dns.TypeSRV)
			ask(key, dns.TypeTXT)
		case h == nil || len(h.ipv4)+len(h.ipv6) == 0:
			ask(in.hostname, dns.TypeA)
			ask(in.hostname, dns.TypeAAAA)
		}
	}
	return qs
}

func (b *browser) refreshInterfaces() {
	ifaces := b.interfaces()
	b.mu.Lock()
	b.ifaces = ifaces
	b.mu.Unlock()
	for i := range ifaces {
		if b.conn4 != nil && ifaces[i].v4 {
			_ = b.conn4.JoinGroup(&ifaces[i].Interface, &net.UDPAddr{IP: mdnsIPv4.IP})
		}
		if b.conn6 != nil && ifaces[i].v6 {
			_ = b.conn6.JoinGroup(&ifaces[i].Interface, &net.UDPAddr{IP: mdnsIPv6.IP})
		}
	}
}

func packQueries(qs []dns.Question) ([][]byte, error) {
	var packets [][]byte
	for len(qs) > 0 {
		n := min(len(qs), maxQuestions)
		msg := dns.Msg{Question: qs[:n]}
		qs = qs[n:]
		buf, err := msg.Pack()
		if err != nil {
			return packets, err
		}
		packets = append(packets, buf)
	}
	return packets, nil
}

func (b *browser) query() {
	packets, err := packQueries(b.questions())
	if err != nil {
		b.log.Warn("failed to pack mDNS query", "error", err)
		return
	}
	for _, buf := range packets {
		b.sendMulticast(buf)
	}
}

func (b *browser) sendMulticast(buf []byte) {
	b.mu.Lock()
	ifaces := b.ifaces
	b.mu.Unlock()
	for i := range ifaces {
		idx := ifaces[i].Index
		if b.conn4 != nil && ifaces[i].v4 {
			if _, err := b.conn4.WriteTo(buf, &ipv4.ControlMessage{IfIndex: idx}, mdnsIPv4); err != nil {
				b.log.Debug("mDNS send failed", "interface", ifaces[i].Name, "error", err)
			}
		}
		if b.conn6 != nil && ifaces[i].v6 {
			if _, err := b.conn6.WriteTo(buf, &ipv6.ControlMessage{IfIndex: idx}, mdnsIPv6); err != nil {
				b.log.Debug("mDNS send failed", "interface", ifaces[i].Name, "error", err)
			}
		}
	}
}

func (b *browser) prune(now time.Time) {
	b.mu.Lock()
	var removed []string
	for key, in := range b.instances {
		if now.Sub(in.seen) > staleAfter {
			delete(b.instances, key)
			if in.emitted != nil {
				removed = append(removed, in.name)
			}
		}
	}
	for name, h := range b.hosts {
		if now.Sub(h.seen) > staleAfter {
			delete(b.hosts, name)
		}
	}
	for t, seen := range b.types {
		if !seen.IsZero() && now.Sub(seen) > staleAfter {
			delete(b.types, t)
		}
	}
	var subs []*subEntry
	if len(removed) > 0 {
		subs = slices.Clone(b.subs)
	}
	b.mu.Unlock()

	for _, name := range removed {
		for _, s := range subs {
			if s.onRemove != nil {
				s.onRemove(name)
			}
		}
	}
}

func (b *browser) services(now time.Time) []ServiceInfo {
	b.mu.Lock()
	defer b.mu.Unlock()
	var list []ServiceInfo
	for _, in := range b.instances {
		if info, ok := b.buildServiceInfoLocked(in, now); ok {
			list = append(list, info)
		}
	}
	return list
}

func (b *browser) handleQuery(qmsg *dns.Msg) *dns.Msg {
	b.mu.Lock()
	ls := b.local
	b.mu.Unlock()
	if ls == nil {
		return nil
	}
	resp := &dns.Msg{Response: true, Authoritative: true}
	wantPTR := false
	wantSRV := false
	wantTXT := false
	wantAddr := false
	for _, q := range qmsg.Question {
		qname := strings.ToLower(q.Name)
		switch qname {
		case allTypes:
			if q.Qtype == dns.TypePTR || q.Qtype == dns.TypeANY {
				resp.Answer = append(resp.Answer, &dns.PTR{
					Hdr: dns.RR_Header{Name: allTypes, Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: defaultTTL},
					Ptr: ls.ServiceType,
				})
			}
		case strings.ToLower(ls.ServiceType):
			if q.Qtype == dns.TypePTR || q.Qtype == dns.TypeANY {
				wantPTR = true
			}
		case strings.ToLower(ls.Instance):
			switch q.Qtype {
			case dns.TypeSRV:
				wantSRV = true
			case dns.TypeTXT:
				wantTXT = true
			case dns.TypeANY:
				wantSRV, wantTXT = true, true
			}
		case strings.ToLower(ls.Hostname):
			if q.Qtype == dns.TypeA || q.Qtype == dns.TypeAAAA || q.Qtype == dns.TypeANY {
				wantAddr = true
			}
		}
	}
	if !wantPTR && !wantSRV && !wantTXT && !wantAddr && len(resp.Answer) == 0 {
		return nil
	}
	if wantPTR {
		resp.Answer = append(resp.Answer, ls.ptrRR(defaultTTL))
		resp.Extra = append(resp.Extra, ls.srvRR(defaultTTL), ls.txtRR(defaultTTL))
		resp.Extra = append(resp.Extra, ls.addrRRs(defaultTTL)...)
	}
	if wantSRV {
		resp.Answer = append(resp.Answer, ls.srvRR(defaultTTL))
		resp.Extra = append(resp.Extra, ls.addrRRs(defaultTTL)...)
	}
	if wantTXT {
		resp.Answer = append(resp.Answer, ls.txtRR(defaultTTL))
	}
	if wantAddr {
		resp.Answer = append(resp.Answer, ls.addrRRs(defaultTTL)...)
	}
	return resp
}

func (b *browser) announceLocal(ttl uint32) {
	b.mu.Lock()
	ls := b.local
	b.mu.Unlock()
	if ls == nil {
		return
	}
	msg := &dns.Msg{
		Response: true, Authoritative: true,
		Answer: []dns.RR{ls.ptrRR(ttl), ls.srvRR(ttl), ls.txtRR(ttl)},
	}
	msg.Answer = append(msg.Answer, ls.addrRRs(ttl)...)
	b.sendResponse(msg)
}

func (b *browser) sendResponse(msg *dns.Msg) {
	buf, err := msg.Pack()
	if err != nil {
		b.log.Debug("failed to pack mDNS response", "error", err)
		return
	}
	b.sendMulticast(buf)
}

func (ls *localService) ptrRR(ttl uint32) dns.RR {
	return &dns.PTR{
		Hdr: dns.RR_Header{Name: ls.ServiceType, Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: ttl},
		Ptr: ls.Instance,
	}
}

func (ls *localService) srvRR(ttl uint32) dns.RR {
	return &dns.SRV{
		Hdr:    dns.RR_Header{Name: ls.Instance, Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: ttl},
		Port:   ls.Port,
		Target: ls.Hostname,
	}
}

func (ls *localService) txtRR(ttl uint32) dns.RR {
	return &dns.TXT{
		Hdr: dns.RR_Header{Name: ls.Instance, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: ttl},
		Txt: ls.TXT,
	}
}

func (ls *localService) addrRRs(ttl uint32) []dns.RR {
	var out []dns.RR
	for _, ip := range ls.Addrs {
		if ip.Is4() {
			out = append(out, &dns.A{
				Hdr: dns.RR_Header{Name: ls.Hostname, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: ttl},
				A:   ip.AsSlice(),
			})
		} else if ip.Is6() {
			out = append(out, &dns.AAAA{
				Hdr:  dns.RR_Header{Name: ls.Hostname, Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: ttl},
				AAAA: ip.AsSlice(),
			})
		}
	}
	return out
}
