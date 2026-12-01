package ssdp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
	"golang.org/x/net/ipv4"
)

const (
	defaultMulticastAddr = "239.255.255.250:1900"
	maxServices          = 1000
	maxMaxAge            = 24 * 60 * 60
	searchInterval       = 15 * time.Minute
	maxXMLBytes          = 256 * 1024
)

// Change is an SsdpChange event kind.
type Change string

// SSDP service change kinds.
const (
	Alive  Change = "alive"
	Update Change = "update"
	ByeBye Change = "byebye"
)

// ServiceInfo represents a discovered SSDP/UPnP service (SsdpServiceInfo).
type ServiceInfo struct {
	SSDPUSN      string
	SSDPUDN      string
	SSDPST       string
	SSDPLocation string
	SSDPServer   string
	SSDPNT       string
	SSDPExt      string
	SSDPHeaders  map[string]string
	UPnP         map[string]string
	Expires      time.Time
	LastSeen     time.Time
}

// Dict returns ServiceInfo as the dict passed to config flows.
func (s ServiceInfo) Dict() *pyval.Dict {
	headers := pyval.NewDict()
	for k, v := range s.SSDPHeaders {
		_ = headers.Set(k, v)
	}
	upnp := pyval.NewDict()
	for k, v := range s.UPnP {
		_ = upnp.Set(k, v)
	}
	return pyval.DictOf(
		"ssdp_usn", s.SSDPUSN,
		"ssdp_udn", s.SSDPUDN,
		"ssdp_st", s.SSDPST,
		"ssdp_location", s.SSDPLocation,
		"ssdp_server", s.SSDPServer,
		"ssdp_nt", s.SSDPNT,
		"ssdp_ext", s.SSDPExt,
		"ssdp_headers", headers,
		"upnp", upnp,
	)
}

// WSJSON returns ServiceInfo serialized for ssdp/subscribe_discovery.
func (s ServiceInfo) WSJSON() *pyval.Dict {
	d := s.Dict()
	if name, ok := s.UPnP["friendlyName"]; ok && name != "" {
		_ = d.Set("name", name)
	} else {
		_ = d.Set("name", nil)
	}
	return d
}

type xmlLocationEntry struct {
	upnp    map[string]string
	fetched time.Time
}

type scanner struct {
	multicastAddr string
	log           *slog.Logger
	httpClient    *http.Client

	mu       sync.Mutex
	services map[string]*ServiceInfo
	xmlCache map[string]xmlLocationEntry
	subs     []*func(ServiceInfo, Change)

	conn   *net.UDPConn
	search *net.UDPConn
	cancel context.CancelFunc
	wg     sync.WaitGroup
}

func newScanner(log *slog.Logger, client *http.Client) *scanner {
	if log == nil {
		log = slog.Default()
	}
	if client == nil {
		client = &http.Client{
			Timeout: 5 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}
	return &scanner{
		multicastAddr: defaultMulticastAddr,
		log:           log,
		httpClient:    client,
		services:      make(map[string]*ServiceInfo),
		xmlCache:      make(map[string]xmlLocationEntry),
	}
}

func (s *scanner) subscribe(fn func(ServiceInfo, Change)) func() {
	p := &fn
	s.mu.Lock()
	s.subs = append(s.subs, p)
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		s.subs = slices.DeleteFunc(s.subs, func(x *func(ServiceInfo, Change)) bool { return x == p })
		s.mu.Unlock()
	}
}

func (s *scanner) notify(info ServiceInfo, ch Change) {
	s.mu.Lock()
	subs := slices.Clone(s.subs)
	s.mu.Unlock()
	for _, fn := range subs {
		(*fn)(info, ch)
	}
}

func (s *scanner) start() error {
	addr, err := net.ResolveUDPAddr("udp4", s.multicastAddr)
	if err != nil {
		return fmt.Errorf("resolving udp addr: %w", err)
	}
	conn, err := net.ListenUDP("udp4", addr)
	if err != nil {
		return fmt.Errorf("listening multicast udp: %w", err)
	}
	p := ipv4.NewPacketConn(conn)
	if err := p.SetMulticastLoopback(true); err != nil {
		s.log.Warn("failed to enable SSDP multicast loopback", "error", err)
	}

	ifaces := validInterfaces()
	for _, iface := range ifaces {
		if err := p.JoinGroup(iface, &net.UDPAddr{IP: addr.IP}); err != nil {
			s.log.Warn("failed to join SSDP multicast group", "interface", iface.Name, "error", err)
		}
	}

	search, err := net.ListenUDP("udp4", &net.UDPAddr{})
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("listening udp for SSDP search replies: %w", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.conn = conn
	s.search = search
	searchConn := ipv4.NewPacketConn(search)

	s.wg.Go(func() { s.readLoop(ctx, conn) })
	s.wg.Go(func() { s.readLoop(ctx, search) })
	s.wg.Go(func() { s.cleanupLoop(ctx) })
	s.wg.Go(func() { s.searchLoop(ctx, p, searchConn, ifaces, addr) })
	return nil
}

func (s *scanner) stop() error {
	if s.cancel != nil {
		s.cancel()
	}
	var errs []error
	if s.conn != nil {
		errs = append(errs, s.conn.Close())
	}
	if s.search != nil {
		errs = append(errs, s.search.Close())
	}
	s.wg.Wait()
	return errors.Join(errs...)
}

func validInterfaces() []*net.Interface {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var valid []*net.Interface
	for i := range ifaces {
		iface := &ifaces[i]
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagMulticast == 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			prefix, err := netip.ParsePrefix(a.String())
			var ip netip.Addr
			if err != nil {
				ip, err = netip.ParseAddr(a.String())
				if err != nil {
					continue
				}
			} else {
				ip = prefix.Addr()
			}
			if !ip.IsLoopback() && ip.Is4() {
				valid = append(valid, iface)
				break
			}
		}
	}
	return valid
}

func (s *scanner) listServices(now time.Time) []ServiceInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	list := make([]ServiceInfo, 0, len(s.services))
	for _, svc := range s.services {
		if !svc.Expires.IsZero() && now.After(svc.Expires) {
			continue
		}
		list = append(list, *svc)
	}
	slices.SortFunc(list, func(a, b ServiceInfo) int { return strings.Compare(a.SSDPUSN, b.SSDPUSN) })
	return list
}

const maxConcurrentXMLFetches = 8

func (s *scanner) readLoop(ctx context.Context, conn *net.UDPConn) {
	buf := make([]byte, 65535)
	sem := make(chan struct{}, maxConcurrentXMLFetches)
	for {
		n, raddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return
			}
			s.log.Debug("SSDP read error", "error", err)
			continue
		}
		var srcIP net.IP
		if raddr != nil {
			srcIP = raddr.IP
		}
		pkt := append([]byte(nil), buf[:n]...)
		now := time.Now()
		select {
		case sem <- struct{}{}:
			s.wg.Go(func() {
				defer func() { <-sem }()
				s.handlePacketFrom(ctx, pkt, srcIP, now)
			})
		default:
			s.log.Debug("SSDP worker pool full, dropping packet")
		}
	}
}

func (s *scanner) searchLoop(ctx context.Context, p, searchConn *ipv4.PacketConn, ifaces []*net.Interface, group *net.UDPAddr) {
	ticker := time.NewTicker(searchInterval)
	defer ticker.Stop()
	for {
		s.sendSearch(searchConn, ifaces, group)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			ifaces = validInterfaces()
			for _, iface := range ifaces {
				_ = p.JoinGroup(iface, &net.UDPAddr{IP: group.IP})
			}
		}
	}
}

func (s *scanner) sendSearch(p *ipv4.PacketConn, ifaces []*net.Interface, group *net.UDPAddr) {
	msg := []byte("M-SEARCH * HTTP/1.1\r\n" +
		"HOST: " + group.String() + "\r\n" +
		"MAN: \"ssdp:discover\"\r\n" +
		"MX: 2\r\n" +
		"ST: ssdp:all\r\n" +
		"\r\n")
	if len(ifaces) == 0 {
		_, _ = s.search.WriteTo(msg, group)
	} else {
		for _, iface := range ifaces {
			if p.SetMulticastInterface(iface) != nil {
				continue
			}
			_, _ = s.search.WriteTo(msg, group)
		}
	}
	// Also send IPv4 broadcast M-SEARCH (255.255.255.255:1900) for devices such as Sonos.
	bcastAddr := &net.UDPAddr{IP: net.IPv4bcast, Port: group.Port}
	bcastMsg := []byte("M-SEARCH * HTTP/1.1\r\n" +
		"HOST: " + bcastAddr.String() + "\r\n" +
		"MAN: \"ssdp:discover\"\r\n" +
		"MX: 2\r\n" +
		"ST: ssdp:all\r\n" +
		"\r\n")
	_, _ = s.search.WriteTo(bcastMsg, bcastAddr)
}

func (s *scanner) handlePacket(data []byte, now time.Time) {
	s.handlePacketFrom(context.Background(), data, nil, now)
}

func (s *scanner) handlePacketFrom(ctx context.Context, data []byte, srcIP net.IP, now time.Time) {
	isReply := bytes.HasPrefix(data, []byte("HTTP/"))
	if !isReply && !bytes.HasPrefix(data, []byte("NOTIFY ")) {
		return
	}
	var headers http.Header
	r := bufio.NewReader(bytes.NewReader(data))
	if isReply {
		resp, err := http.ReadResponse(r, nil)
		if err != nil {
			return
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return
		}
		headers = resp.Header
	} else {
		req, err := http.ReadRequest(r)
		if err != nil {
			return
		}
		_ = req.Body.Close()
		headers = req.Header
	}

	usn := headers.Get("USN")
	if usn == "" {
		return
	}
	nts := headers.Get("NTS")
	location := headers.Get("Location")
	server := headers.Get("Server")
	nt := headers.Get("NT")
	st := headers.Get("ST")
	if st == "" {
		st = nt
	}
	ext := headers.Get("EXT")
	cc := headers.Get("Cache-Control")

	if nts == "ssdp:byebye" {
		s.mu.Lock()
		prev := s.services[usn]
		delete(s.services, usn)
		s.mu.Unlock()
		if prev != nil {
			s.notify(*prev, ByeBye)
		} else {
			s.notify(ServiceInfo{SSDPUSN: usn, SSDPST: st, SSDPLocation: location}, ByeBye)
		}
		return
	}

	if nts != "" && nts != "ssdp:alive" {
		return
	}

	maxAge := 1800
	if cc != "" {
		for part := range strings.SplitSeq(cc, ",") {
			part = strings.TrimSpace(part)
			if strings.HasPrefix(strings.ToLower(part), "max-age=") {
				if val, err := strconv.Atoi(part[8:]); err == nil {
					maxAge = min(max(val, 1), maxMaxAge)
				}
			}
		}
	}

	hdrMap := make(map[string]string, len(headers))
	for k, vals := range headers {
		if len(vals) > 0 {
			hdrMap[strings.ToLower(k)] = vals[0]
		}
	}

	upnp := s.fetchXMLCached(ctx, location, srcIP, now)
	udn := extractUDN(usn, upnp)

	svc := &ServiceInfo{
		SSDPUSN:      usn,
		SSDPUDN:      udn,
		SSDPST:       st,
		SSDPLocation: location,
		SSDPServer:   server,
		SSDPNT:       nt,
		SSDPExt:      ext,
		SSDPHeaders:  hdrMap,
		UPnP:         upnp,
		Expires:      now.Add(time.Duration(maxAge) * time.Second),
		LastSeen:     now,
	}

	s.mu.Lock()
	prev, known := s.services[usn]
	if !known && len(s.services) >= maxServices {
		s.pruneLocked(now)
	}
	full := !known && len(s.services) >= maxServices
	if !full {
		s.services[usn] = svc
	}
	s.mu.Unlock()
	if full {
		return
	}

	if !known {
		s.notify(*svc, Alive)
	} else if prev.SSDPLocation != svc.SSDPLocation || prev.SSDPST != svc.SSDPST || prev.SSDPServer != svc.SSDPServer {
		s.notify(*svc, Update)
	}
}

func extractUDN(usn string, upnp map[string]string) string {
	if u := upnp["UDN"]; u != "" {
		return u
	}
	if i := strings.Index(usn, "::"); i > 0 {
		return usn[:i]
	}
	return usn
}

func validSSDPLocation(location string, srcIP net.IP) bool {
	u, err := url.Parse(location)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	if srcIP == nil {
		return true
	}
	srcAddr, ok := netip.AddrFromSlice(srcIP)
	if !ok {
		return false
	}
	srcAddr = srcAddr.Unmap()
	hostAddr, err := netip.ParseAddr(u.Hostname())
	if err != nil {
		return false
	}
	hostAddr = hostAddr.Unmap()
	if hostAddr != srcAddr {
		return false
	}
	if hostAddr.IsLoopback() || hostAddr.IsLinkLocalUnicast() || hostAddr.IsLinkLocalMulticast() ||
		hostAddr.IsMulticast() || hostAddr.IsUnspecified() {
		return false
	}
	return true
}

func (s *scanner) fetchXMLCached(ctx context.Context, location string, srcIP net.IP, now time.Time) map[string]string {
	if !validSSDPLocation(location, srcIP) {
		return map[string]string{}
	}
	s.mu.Lock()
	entry, ok := s.xmlCache[location]
	s.mu.Unlock()
	if ok && now.Sub(entry.fetched) < 5*time.Minute {
		return entry.upnp
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return map[string]string{}
	}
	resp, err := s.httpClient.Do(req)
	if err != nil {
		return map[string]string{}
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return map[string]string{}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxXMLBytes))
	if err != nil {
		return map[string]string{}
	}
	upnp := parseDeviceXML(body)
	s.mu.Lock()
	if len(s.xmlCache) >= maxServices {
		clear(s.xmlCache)
	}
	s.xmlCache[location] = xmlLocationEntry{upnp: upnp, fetched: now}
	s.mu.Unlock()
	return upnp
}

type xmlRoot struct {
	Device xmlDevice `xml:"device"`
}

type xmlDevice struct {
	DeviceType       string `xml:"deviceType"`
	FriendlyName     string `xml:"friendlyName"`
	Manufacturer     string `xml:"manufacturer"`
	ManufacturerURL  string `xml:"manufacturerURL"`
	ModelDescription string `xml:"modelDescription"`
	ModelName        string `xml:"modelName"`
	ModelNumber      string `xml:"modelNumber"`
	ModelURL         string `xml:"modelURL"`
	SerialNumber     string `xml:"serialNumber"`
	UDN              string `xml:"UDN"`
	PresentationURL  string `xml:"presentationURL"`
}

func parseDeviceXML(data []byte) map[string]string {
	var root xmlRoot
	if err := xml.Unmarshal(data, &root); err != nil {
		return map[string]string{}
	}
	out := make(map[string]string)
	add := func(k, v string) {
		if v != "" {
			out[k] = v
		}
	}
	d := root.Device
	add("deviceType", d.DeviceType)
	add("friendlyName", d.FriendlyName)
	add("manufacturer", d.Manufacturer)
	add("manufacturerURL", d.ManufacturerURL)
	add("modelDescription", d.ModelDescription)
	add("modelName", d.ModelName)
	add("modelNumber", d.ModelNumber)
	add("modelURL", d.ModelURL)
	add("serialNumber", d.SerialNumber)
	add("UDN", d.UDN)
	add("presentationURL", d.PresentationURL)
	return out
}

func (s *scanner) cleanupLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			now := time.Now()
			s.mu.Lock()
			expired := s.pruneLocked(now)
			s.mu.Unlock()
			for _, svc := range expired {
				s.notify(svc, ByeBye)
			}
		}
	}
}

func (s *scanner) pruneLocked(now time.Time) []ServiceInfo {
	var expired []ServiceInfo
	for usn, svc := range s.services {
		if !svc.Expires.IsZero() && now.After(svc.Expires) {
			expired = append(expired, *svc)
			delete(s.services, usn)
		}
	}
	return expired
}
