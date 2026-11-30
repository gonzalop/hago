package homekitcontroller

import (
	"context"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/miekg/dns"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/climate"
	selectent "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/zeroconf"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func (s *fakeHAPServer) rebindNewPort(t *testing.T) int {
	t.Helper()
	s.mu.Lock()
	oldLn := s.ln
	for c := range s.subConns {
		_ = c.raw.Close()
	}
	s.subConns = make(map[*hapSessionConn]bool)
	s.mu.Unlock()
	_ = oldLn.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("rebind listen: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	s.mu.Lock()
	s.ln = ln
	s.port = port
	s.closed = false
	s.mu.Unlock()
	go s.acceptLoop()
	return port
}

func hapMDNSMessage(instanceName, hkid string, port int, sf string) *dns.Msg {
	full := instanceName + "._hap._tcp.local."
	host := "ecobee.local."
	return &dns.Msg{
		Response: true,
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_hap._tcp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120},
				Ptr: full,
			},
			&dns.SRV{
				Hdr:    dns.RR_Header{Name: full, Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120},
				Port:   uint16(port),
				Target: host,
			},
			&dns.TXT{
				Hdr: dns.RR_Header{Name: full, Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120},
				Txt: []string{"id=" + hkid, "sf=" + sf, "md=ecobee3", "c#=2"},
			},
			&dns.A{
				Hdr: dns.RR_Header{Name: host, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
				A:   net.IPv4(127, 0, 0, 1),
			},
		},
	}
}

func setupHKTestEnv(t *testing.T) (*core.Hass, *configentries.Manager, *registry.Registries, *zeroconf.Zeroconf) {
	t.Helper()
	hass := core.New(core.Options{ConfigDir: t.TempDir()})
	ce := configentries.New(hass, configentries.Options{})
	if err := ce.Load(); err != nil {
		t.Fatalf("ce.Load: %v", err)
	}
	reg := registry.New(hass, registry.Options{ConfigEntries: ce})
	if err := reg.Load(); err != nil {
		t.Fatalf("reg.Load: %v", err)
	}
	em := entity.NewManager(hass, reg, entity.Options{})
	climate.Setup(em)
	sensor.Setup(em)
	binarysensor.Setup(em)
	selectent.Setup(em)
	button.Setup(em)

	ce.Attach(configentries.Env{
		Registries: reg,
		Component:  em.Component,
	})
	zc := zeroconf.Setup(zeroconf.Options{
		Hass:          hass,
		ConfigEntries: ce,
		Offline:       true,
	})
	Setup(Options{
		Hass:             hass,
		Entries:          ce,
		Entities:         em,
		Reg:              reg,
		Zeroconf:         zc,
		PollInterval:     500 * time.Millisecond,
		ReconnectBackoff: 50 * time.Millisecond,
	})
	hass.Start()
	t.Cleanup(func() { hass.Stop(context.Background()) })
	return hass, ce, reg, zc
}

func entryPort(entry *configentries.Entry) int {
	v, ok := entry.Data().GetStr(KeyAccessoryPort)
	if !ok {
		return 0
	}
	p, _ := toInt(v)
	return p
}

func TestZeroconfPortChangeWhileSetupRetry(t *testing.T) {
	srv := newFakeHAPServer(t, "111-22-333", ecobeeFixtureAccessories())
	pairing, err := PairSetup(context.Background(), srv.host, srv.port, "111-22-333")
	if err != nil {
		t.Fatalf("PairSetup: %v", err)
	}
	stalePort := srv.port
	newPort := srv.rebindNewPort(t)
	if newPort == stalePort {
		t.Fatalf("expected different port after rebind, got %d", newPort)
	}

	_, ce, _, zc := setupHKTestEnv(t)

	// Add config entry with the stale port (simulating .storage/core.config_entries after accessory reboot).
	uid := normalizeHKID(pairing.AccessoryPairingID)
	entry, err := ce.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Title:    "My ecobee",
		UniqueID: &uid,
		Version:  1,
		Data:     pairingToDict(pairing),
	})
	if err != nil {
		t.Fatalf("ce.Add: %v", err)
	}
	// Setup fails on stale port and enters SetupRetry.
	_, _ = ce.Setup(context.Background(), entry.EntryID)
	if st, _ := entry.State(); st != configentries.SetupRetry {
		t.Fatalf("entry state after stale port = %v, want SetupRetry", st)
	}

	// Zeroconf discovers the paired accessory on the new port.
	zc.SimulateMessage(hapMDNSMessage("My ecobee", pairing.AccessoryPairingID, newPort, "0"))

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st, _ := entry.State()
		if st == configentries.Loaded && entryPort(entry) == newPort {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	st, _ := entry.State()
	t.Fatalf("after zeroconf port update: state=%v port=%d, want Loaded and port=%d", st, entryPort(entry), newPort)
}

func TestZeroconfPortChangeWhileLoaded(t *testing.T) {
	srv := newFakeHAPServer(t, "111-22-333", ecobeeFixtureAccessories())
	hass, ce, reg, zc := setupHKTestEnv(t)

	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("flow init: %v", err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		"host", srv.host,
		"port", strconv.Itoa(srv.port),
		"pairing_code", "111-22-333",
	))
	if err != nil || res.Type != "create_entry" {
		t.Fatalf("flow configure: type=%q err=%v", res.Type, err)
	}

	entries := ce.Entries(Domain, false, false)
	if len(entries) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(entries))
	}
	entry := entries[0]

	// Accessory moves to a new TCP port.
	newPort := srv.rebindNewPort(t)
	zc.SimulateMessage(hapMDNSMessage("My ecobee", srv.accessoryID, newPort, "0"))

	// Config entry data must be persisted with the new port and entity must stay/become available.
	climateID := reg.Entities.GetEntityID(climate.Domain, Domain, srv.accessoryID+"_1_16")
	if climateID == "" {
		t.Fatal("climate entity not found")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		gotPort := entryPort(entry)
		st := hass.States.Get(climateID)
		srv.mu.Lock()
		conns := len(srv.subConns)
		srv.mu.Unlock()
		if gotPort == newPort && conns > 0 && st != nil && st.State != "unavailable" {
			return
		}
		time.Sleep(25 * time.Millisecond)
	}
	gotPort := entryPort(entry)
	st := hass.States.Get(climateID)
	srv.mu.Lock()
	conns := len(srv.subConns)
	srv.mu.Unlock()
	t.Fatalf("after live port change: entry port=%d (want %d), reconnected conns=%d, climate state=%v", gotPort, newPort, conns, st)
}

func TestZeroconfDiscoveryUnpairedAndAlreadyPaired(t *testing.T) {
	_, ce, _, _ := setupHKTestEnv(t)

	// Already paired to another controller (sf=0) and not configured -> abort already_paired.
	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", zeroconf.Domain), pyval.DictOf(
		"host", "127.0.0.1",
		"port", int64(40141),
		"name", "Other Device._hap._tcp.local.",
		"properties", pyval.DictOf("id", "11:22:33:44:55:66", "sf", "0", "md", "ecobee3"),
	))
	if err != nil {
		t.Fatalf("init paired: %v", err)
	}
	if res.Type != "abort" || res.Reason != "already_paired" {
		t.Fatalf("paired unknown device: type=%q reason=%q, want abort/already_paired", res.Type, res.Reason)
	}

	// Unpaired (sf=1) -> show pair form.
	res, err = ce.Flows().Init(Domain, pyval.DictOf("source", zeroconf.Domain), pyval.DictOf(
		"host", "127.0.0.1",
		"port", int64(40141),
		"name", "New Device._hap._tcp.local.",
		"properties", pyval.DictOf("id", "22:33:44:55:66:77", "sf", "1", "md", "ecobee3"),
	))
	if err != nil {
		t.Fatalf("init unpaired: %v", err)
	}
	if res.Type != "form" || res.StepID != "pair" {
		t.Fatalf("unpaired device: type=%q step=%q, want form/pair", res.Type, res.StepID)
	}
}
