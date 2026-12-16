package zeroconf

import (
	"context"
	"net"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/miekg/dns"
)

type testZCFlow struct {
	cf  *configentries.ConfigFlow
	got chan *pyval.Dict
}

func (f *testZCFlow) Step(id string) flow.StepFunc {
	if id == "zeroconf" {
		return func(data *pyval.Dict) (*flow.Result, error) {
			f.got <- data
			return f.cf.ShowForm(flow.FormOpts{StepID: "confirm"}), nil
		}
	}
	return nil
}

func TestBrowserResolveUpdateRemoveAndWatchHost(t *testing.T) {
	b := newBrowser(nil, []string{"_esphomelib._tcp"})

	var updates []ServiceInfo
	var removes []string
	b.subscribe(
		func(s ServiceInfo) { updates = append(updates, s) },
		func(name string) { removes = append(removes, name) },
	)

	var hostWoke atomic.Int32
	unwatch := b.watchHost("esp1.local.", func() { hostWoke.Add(1) })
	defer unwatch()

	now := time.Now()
	resp := &dns.Msg{
		Response: true, Authoritative: true,
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_esphomelib._tcp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120},
				Ptr: "esp1._esphomelib._tcp.local.",
			},
			&dns.SRV{
				Hdr:    dns.RR_Header{Name: "esp1._esphomelib._tcp.local.", Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120},
				Port:   6053,
				Target: "esp1.local.",
			},
			&dns.TXT{
				Hdr: dns.RR_Header{Name: "esp1._esphomelib._tcp.local.", Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120},
				Txt: []string{"version=2025.1.0", "mac=aabbccddeeff"},
			},
			&dns.A{
				Hdr: dns.RR_Header{Name: "esp1.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
				A:   net.IPv4(192, 168, 1, 50),
			},
		},
	}

	b.handleMessage(resp, now)
	if len(updates) != 1 {
		t.Fatalf("got %d updates, want 1", len(updates))
	}
	u := updates[0]
	if u.Name != "esp1._esphomelib._tcp.local." || u.Port != 6053 || u.IPAddress != netip.MustParseAddr("192.168.1.50") {
		t.Fatalf("unexpected service info: %+v", u)
	}
	if u.Properties["mac"] != "aabbccddeeff" {
		t.Fatalf("unexpected properties: %+v", u.Properties)
	}
	if got := hostWoke.Load(); got != 1 {
		t.Fatalf("hostWoke = %d, want 1", got)
	}
	if addrs := b.lookupHost("esp1.local."); len(addrs) != 1 || addrs[0] != netip.MustParseAddr("192.168.1.50") {
		t.Fatalf("lookupHost = %v", addrs)
	}

	// Duplicate packet with no changes should not re-emit OnUpdate, but still wakes WatchHost.
	b.handleMessage(resp, now.Add(time.Second))
	if len(updates) != 1 {
		t.Fatalf("duplicate packet emitted update: len = %d", len(updates))
	}
	if got := hostWoke.Load(); got != 2 {
		t.Fatalf("hostWoke = %d, want 2", got)
	}

	// TXT change emits OnUpdate.
	resp2 := resp.Copy()
	resp2.Answer[2] = &dns.TXT{
		Hdr: dns.RR_Header{Name: "esp1._esphomelib._tcp.local.", Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120},
		Txt: []string{"version=2025.2.0", "mac=aabbccddeeff"},
	}
	b.handleMessage(resp2, now.Add(2*time.Second))
	if len(updates) != 2 || updates[1].Properties["version"] != "2025.2.0" {
		t.Fatalf("TXT update not emitted: %+v", updates)
	}

	// Goodbye (TTL 0) fires OnRemove.
	bye := &dns.Msg{
		Response: true,
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_esphomelib._tcp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 0},
				Ptr: "esp1._esphomelib._tcp.local.",
			},
		},
	}
	b.handleMessage(bye, now.Add(3*time.Second))
	if len(removes) != 1 || removes[0] != "esp1._esphomelib._tcp.local." {
		t.Fatalf("removes = %v", removes)
	}
}

func TestLocalServiceQueryResponse(t *testing.T) {
	b := newBrowser(nil, []string{"_esphomelib._tcp"})
	b.setLocalService(&localService{
		Instance:    "Home._home-assistant._tcp.local.",
		ServiceType: "_home-assistant._tcp.local.",
		Hostname:    "abc123.local.",
		Port:        8123,
		TXT:         []string{"location_name=Home", "uuid=abc123"},
		Addrs:       []netip.Addr{netip.MustParseAddr("192.168.1.10")},
	})

	q := &dns.Msg{
		Question: []dns.Question{
			{Name: "_home-assistant._tcp.local.", Qtype: dns.TypePTR, Qclass: dns.ClassINET},
		},
	}
	resp := b.handleQuery(q)
	if resp == nil || !resp.Response || len(resp.Answer) != 1 || len(resp.Extra) != 3 {
		t.Fatalf("unexpected query response: %+v", resp)
	}
}

func TestZeroconfTriggersDiscoveryFlow(t *testing.T) {
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clk, Timers: clk})
	entries := configentries.New(h, configentries.Options{
		Store: storage.Options{AfterFunc: func(time.Duration, func()) func() bool { return func() bool { return true } }},
	})
	if err := entries.Load(); err != nil {
		t.Fatal(err)
	}
	got := make(chan *pyval.Dict, 1)
	entries.Register(&configentries.Integration{
		Domain: "esphome",
		Setup:  func(context.Context, *configentries.Entry) error { return nil },
		Flow: &configentries.Flow{
			New: func(cf *configentries.ConfigFlow) flow.Handler { return &testZCFlow{cf: cf, got: got} },
		},
	})
	h.Start()
	defer h.Stop(context.Background())

	zc := Setup(Options{Hass: h, ConfigEntries: entries, Offline: true})
	zc.b.handleMessage(&dns.Msg{
		Response: true,
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_esphomelib._tcp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120},
				Ptr: "esp._esphomelib._tcp.local.",
			},
			&dns.SRV{
				Hdr:    dns.RR_Header{Name: "esp._esphomelib._tcp.local.", Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120},
				Port:   6053,
				Target: "esp.local.",
			},
			&dns.A{
				Hdr: dns.RR_Header{Name: "esp.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
				A:   net.IPv4(192, 168, 1, 77),
			},
		},
	}, time.Now())

	select {
	case d := <-got:
		host, _ := d.GetStr("host")
		if host != "192.168.1.77" {
			t.Fatalf("host = %v, want 192.168.1.77", host)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for esphome zeroconf discovery flow")
	}
}

func TestMatchDomainsZWaveJS(t *testing.T) {
	got := matchDomains(defaultMatchers, ServiceInfo{
		Type:       "_zwave-js-server._tcp.local.",
		Name:       "zwave-js._zwave-js-server._tcp.local.",
		Properties: map[string]string{"homeId": "3536101667"},
	})
	if len(got) != 1 || got[0] != "zwave_js" {
		t.Fatalf("matchDomains = %v, want [zwave_js]", got)
	}
}

func TestMatchDomainsHomeKitController(t *testing.T) {
	got := matchDomains(defaultMatchers, ServiceInfo{
		Type:       "_hap._tcp.local.",
		Name:       "My ecobee._hap._tcp.local.",
		Properties: map[string]string{"id": "AA:BB:CC:DD:EE:FF", "sf": "0"},
	})
	if len(got) != 1 || got[0] != "homekit_controller" {
		t.Fatalf("matchDomains = %v, want [homekit_controller]", got)
	}
}

func TestBrowserHandlePacketFilter(t *testing.T) {
	b := newBrowser(nil, []string{"_esphomelib._tcp"})
	var updates []ServiceInfo
	b.subscribe(func(s ServiceInfo) { updates = append(updates, s) }, nil)

	resp := &dns.Msg{
		Response: true, Authoritative: true,
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_esphomelib._tcp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120},
				Ptr: "esp2._esphomelib._tcp.local.",
			},
			&dns.SRV{
				Hdr:    dns.RR_Header{Name: "esp2._esphomelib._tcp.local.", Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120},
				Port:   6053,
				Target: "esp2.local.",
			},
			&dns.A{
				Hdr: dns.RR_Header{Name: "esp2.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
				A:   net.IPv4(192, 168, 1, 51),
			},
		},
	}
	wire, err := resp.Pack()
	if err != nil {
		t.Fatal(err)
	}

	// Non-UDP addr, wrong port, public IP, and malformed DNS must all be dropped.
	b.handlePacket(wire, &net.TCPAddr{IP: net.IPv4(192, 168, 1, 51), Port: 5353})
	b.handlePacket(wire, &net.UDPAddr{IP: net.IPv4(192, 168, 1, 51), Port: 5354})
	b.handlePacket(wire, &net.UDPAddr{IP: net.IPv4(8, 8, 8, 8), Port: 5353})
	b.handlePacket([]byte{0xff, 0x00, 0x01}, &net.UDPAddr{IP: net.IPv4(192, 168, 1, 51), Port: 5353})
	if len(updates) != 0 {
		t.Fatalf("expected 0 updates from rejected packets, got %d", len(updates))
	}

	// Valid local-IP UDP:5353 packet is accepted.
	b.handlePacket(wire, &net.UDPAddr{IP: net.IPv4(192, 168, 1, 51), Port: 5353})
	if len(updates) != 1 || updates[0].Name != "esp2._esphomelib._tcp.local." {
		t.Fatalf("expected 1 accepted update, got %+v", updates)
	}
}

func TestBrowserPrune(t *testing.T) {
	b := newBrowser(nil, []string{"_esphomelib._tcp"})
	var removed []string
	b.subscribe(nil, func(name string) { removed = append(removed, name) })

	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	resp := &dns.Msg{
		Response: true,
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_esphomelib._tcp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120},
				Ptr: "esp3._esphomelib._tcp.local.",
			},
			&dns.SRV{
				Hdr:    dns.RR_Header{Name: "esp3._esphomelib._tcp.local.", Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120},
				Port:   6053,
				Target: "esp3.local.",
			},
			&dns.A{
				Hdr: dns.RR_Header{Name: "esp3.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
				A:   net.IPv4(192, 168, 1, 52),
			},
		},
	}
	b.handleMessage(resp, t0)
	if len(b.services(t0)) != 1 {
		t.Fatalf("expected 1 active service before prune")
	}

	// Before staleAfter: nothing pruned.
	b.prune(t0.Add(staleAfter / 2))
	if len(removed) != 0 || len(b.services(t0.Add(staleAfter/2))) != 1 {
		t.Fatalf("pruned too early: removed=%v", removed)
	}

	// After staleAfter: instance and host pruned, subscriber notified.
	b.prune(t0.Add(staleAfter + time.Second))
	if len(removed) != 1 || removed[0] != "esp3._esphomelib._tcp.local." {
		t.Fatalf("removed = %v, want [esp3._esphomelib._tcp.local.]", removed)
	}
	if len(b.lookupHost("esp3.local.")) != 0 {
		t.Fatalf("expected stale host to be pruned")
	}
}

func TestBuildLocalServiceBoundaries(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir()})

	// Helper to convert TXT "k=v" slice to a map.
	txtMap := func(txt []string) map[string]string {
		m := make(map[string]string, len(txt))
		for _, s := range txt {
			k, v, _ := strings.Cut(s, "=")
			m[k] = v
		}
		return m
	}

	t.Run("UTF-8 63-byte truncation and internal URL fallback", func(t *testing.T) {
		cc := coreconfig.New(h, coreconfig.Options{})
		intURL := "http://192.168.1.10:8123"
		if err := cc.Update(pyval.DictOf("internal_url", intURL)); err != nil {
			t.Fatal(err)
		}
		srv := httpapi.NewServer(h, &httpapi.ServerConfig{ServerPort: 8123}, httpapi.Options{Config: cc})
		// 20 x 3-byte euro runes = 60 bytes + "é" (2 bytes) + "é" (2 bytes) = 64 bytes -> truncates cleanly to 62 bytes.
		name := strings.Repeat("€", 20) + "éé"
		z := &Zeroconf{o: Options{
			Hass:         h,
			InstanceID:   "inst-1",
			LocationName: name,
			HTTP:         srv,
		}}
		ls := z.buildLocalService()
		if ls == nil {
			t.Fatal("buildLocalService returned nil")
		}
		m := txtMap(ls.TXT)
		loc := m["location_name"]
		if len(loc) > maxInstanceNameLen || !utf8.ValidString(loc) {
			t.Fatalf("invalid truncated location_name: len=%d valid=%v %q", len(loc), utf8.ValidString(loc), loc)
		}
		if len(loc) != 62 {
			t.Fatalf("truncated len = %d, want 62", len(loc))
		}
		if m["external_url"] != "" || m["internal_url"] != intURL || m["base_url"] != intURL {
			t.Fatalf("URL fallback mismatch: %v", m)
		}
	})

	t.Run("long TXT property suppressed and external URL preferred", func(t *testing.T) {
		cc := coreconfig.New(h, coreconfig.Options{})
		extURL := "https://home.example.com/" + strings.Repeat("a", maxPropertyValLen)
		intURL := "http://192.168.1.10:8123"
		if err := cc.Update(pyval.DictOf("external_url", extURL, "internal_url", intURL)); err != nil {
			t.Fatal(err)
		}
		srv := httpapi.NewServer(h, &httpapi.ServerConfig{ServerPort: 8123}, httpapi.Options{Config: cc})
		z := &Zeroconf{o: Options{
			Hass:       h,
			InstanceID: "inst-2",
			HTTP:       srv,
		}}
		ls := z.buildLocalService()
		if ls == nil {
			t.Fatal("buildLocalService returned nil")
		}
		m := txtMap(ls.TXT)
		if m["location_name"] != "Home" {
			t.Fatalf("default location_name = %q, want Home", m["location_name"])
		}
		if m["external_url"] != "" || m["base_url"] != "" {
			t.Fatalf("expected >%d-byte external_url/base_url to be suppressed, got %v", maxPropertyValLen, m)
		}
		if m["internal_url"] != intURL {
			t.Fatalf("internal_url = %q, want %q", m["internal_url"], intURL)
		}
	})
}

func TestBrowserLookupHostFiltersLinkLocalIPv6(t *testing.T) {
	b := newBrowser(nil, []string{"_esphomelib._tcp"})
	now := time.Now()
	resp := &dns.Msg{
		Response: true,
		Answer: []dns.RR{
			&dns.AAAA{
				Hdr:  dns.RR_Header{Name: "thread-node.local.", Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 120},
				AAAA: net.ParseIP("fe80::1234:5678"),
			},
			&dns.AAAA{
				Hdr:  dns.RR_Header{Name: "thread-node.local.", Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 120},
				AAAA: net.ParseIP("fd11:22::1"),
			},
			&dns.AAAA{
				Hdr:  dns.RR_Header{Name: "thread-node.local.", Rrtype: dns.TypeAAAA, Class: dns.ClassINET, Ttl: 120},
				AAAA: net.ParseIP("2001:db8::42"),
			},
		},
	}
	b.handleMessage(resp, now)

	got := b.lookupHost("thread-node.local")
	if len(got) != 2 {
		t.Fatalf("lookupHost = %v, want 2 non-link-local IPv6 addresses", got)
	}
	if got[0] != netip.MustParseAddr("fd11:22::1") || got[1] != netip.MustParseAddr("2001:db8::42") {
		t.Fatalf("lookupHost = %v, want [fd11:22::1 2001:db8::42]", got)
	}
}

func TestDecodeBinaryTXTUnpacked(t *testing.T) {
	// Simulate miekg/dns wire Pack/Unpack of binary _meshcop._udp.local. TXT
	// records (RFC 1035 \DDD escapes for non-printable bytes).
	orig := &dns.Msg{
		Response: true,
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_meshcop._udp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120},
				Ptr: `Google\032TV\032Streamer._meshcop._udp.local.`,
			},
			&dns.SRV{
				Hdr:    dns.RR_Header{Name: `Google\032TV\032Streamer._meshcop._udp.local.`, Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120},
				Port:   49191,
				Target: "streamer.local.",
			},
			&dns.TXT{
				Hdr: dns.RR_Header{Name: `Google\032TV\032Streamer._meshcop._udp.local.`, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120},
				Txt: []string{`xa=\246\169\155BZg\171\237`, `nn=Caf\195\169`},
			},
			&dns.A{
				Hdr: dns.RR_Header{Name: "streamer.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
				A:   net.IPv4(192, 168, 1, 50),
			},
		},
	}
	wire, err := orig.Pack()
	if err != nil {
		t.Fatalf("Pack: %v", err)
	}
	var unpacked dns.Msg
	if err := unpacked.Unpack(wire); err != nil {
		t.Fatalf("Unpack: %v", err)
	}

	b := newBrowser(nil, []string{"_meshcop._udp"})
	b.handleMessage(&unpacked, time.Now())
	svcs := b.services(time.Now())
	if len(svcs) != 1 {
		t.Fatalf("got %d services, want 1", len(svcs))
	}
	if got := svcs[0].InstanceName(); got != "Google TV Streamer" {
		t.Fatalf("InstanceName = %q, want %q", got, "Google TV Streamer")
	}
	wantXA := "\xf6\xa9\x9bBZg\xab\xed"
	if got := svcs[0].Properties["xa"]; got != wantXA {
		t.Fatalf("xa = %x, want %x", []byte(got), []byte(wantXA))
	}
	if got := svcs[0].Properties["nn"]; got != "Café" {
		t.Fatalf("nn = %q, want %q", got, "Café")
	}
}
