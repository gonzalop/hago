package thread_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/miekg/dns"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/diagnostics"
	"github.com/gonzalop/hago/internal/components/thread"
	"github.com/gonzalop/hago/internal/components/zeroconf"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Upstream HA test datasets from tests/components/thread/__init__.py.
const (
	dataset1 = "0E080000000000010000000300000F35060004001FFFE0020811111111222222220708FDAD70BF" +
		"E5AA15DD051000112233445566778899AABBCCDDEEFF030E4F70656E54687265616444656D6F01" +
		"0212340410445F2B5CA6F2A93A55CE570A70EFEECB0C0402A0F7F8"

	dataset1LargerTimestamp = "0E080000000000020000000300000F35060004001FFFE0020811111111222222220708FDAD70BF" +
		"E5AA15DD051000112233445566778899AABBCCDDEEFF030E4F70656E54687265616444656D6F01" +
		"0212340410445F2B5CA6F2A93A55CE570A70EFEECB0C0402A0F7F8"

	dataset1WithWakeupAndBeacons = "0E080000000000010000000300000F35060004001FFFE0020811111111222222220708FDAD70BF" +
		"E5AA15DD051000112233445566778899AABBCCDDEEFF030E4F70656E54687265616444656D6F01" +
		"0212340410445F2B5CA6F2A93A55CE570A70EFEECB0C0402A0FFF84A0300000F"

	dataset1DifferentKey = "0E080000000000010000000300000F35060004001FFFE0020811111111222222220708FDAD70BF" +
		"E5AA15DD0510FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF030E4F70656E54687265616444656D6F01" +
		"0212340410445F2B5CA6F2A93A55CE570A70EFEECB0C0402A0F7F8"

	dataset2 = "0E080000000000010000000300000F35060004001FFFE0020811111111222222330708FDAD70BF" +
		"E5AA15DD051000112233445566778899AABBCCDDEEFF030E486f6d65417373697374616e742101" +
		"0212340410445F2B5CA6F2A93A55CE570A70EFEECB0C0402A0F7F8"

	dataset3 = "0E080000000000010000000300000F35060004001FFFE0020811111111222222440708FDAD70BF" +
		"E5AA15DD051000112233445566778899AABBCCDDEEFF030E7ef09f90a3f09f90a5f09f90a47e01" +
		"0212340410445F2B5CA6F2A93A55CE570A70EFEECB0C0402A0F7F8"
)

func TestParseTLV(t *testing.T) {
	ds, err := thread.ParseTLV(dataset1)
	if err != nil {
		t.Fatalf("ParseTLV(dataset1): %v", err)
	}
	if ch := ds.Channel(); ch == nil || *ch != 15 {
		t.Fatalf("Channel = %v, want 15", ch)
	}
	if got := ds.ExtPanID(); got != "1111111122222222" {
		t.Fatalf("ExtPanID = %q, want 1111111122222222", got)
	}
	if pan := ds.PanID(); pan == nil || *pan != "1234" {
		t.Fatalf("PanID = %v, want 1234", pan)
	}
	if name := ds.NetworkName(); name == nil || *name != "OpenThreadDemo" {
		t.Fatalf("NetworkName = %v, want OpenThreadDemo", name)
	}
	if sec, ticks, ok := ds.ActiveTimestamp(); !ok || sec != 1 || ticks != 0 {
		t.Fatalf("ActiveTimestamp = (%d, %d, %v), want (1, 0, true)", sec, ticks, ok)
	}
	if prefix, ok := ds.MeshLocalPrefix(); !ok || prefix.String() != "fdad:70bf:e5aa:15dd::" {
		t.Fatalf("MeshLocalPrefix = (%v, %v), want fdad:70bf:e5aa:15dd::", prefix, ok)
	}

	ds3, err := thread.ParseTLV(dataset3)
	if err != nil {
		t.Fatalf("ParseTLV(dataset3): %v", err)
	}
	if name := ds3.NetworkName(); name == nil || *name != "~🐣🐥🐤~" {
		t.Fatalf("dataset3 NetworkName = %v, want ~🐣🐥🐤~", name)
	}

	// NormalizedEqual ignores WakeupChannel and legacy Beacons bit.
	dsNorm, err := thread.ParseTLV(dataset1WithWakeupAndBeacons)
	if err != nil {
		t.Fatalf("ParseTLV(dataset1WithWakeupAndBeacons): %v", err)
	}
	if ds.Equal(dsNorm) {
		t.Fatal("expected Equal to be false for dataset with wakeup channel and beacons bit")
	}
	if !ds.NormalizedEqual(dsNorm) {
		t.Fatal("expected NormalizedEqual to be true")
	}

	// Invalid TLV matches HA error message.
	_, err = thread.ParseTLV("DEADBEEF")
	if err == nil || err.Error() != "expected 173 bytes for tag 222, got 2" {
		t.Fatalf("ParseTLV(DEADBEEF) err = %v, want 'expected 173 bytes for tag 222, got 2'", err)
	}
	if _, err := thread.ParseTLV("ZZZZ"); err == nil {
		t.Fatal("expected error for invalid hex")
	}
	// Duplicate tag.
	if _, err := thread.ParseTLV("0102123401021234"); err == nil || !strings.Contains(err.Error(), "duplicated tag") {
		t.Fatalf("expected duplicated tag error, got %v", err)
	}
}

func TestDatasetStoreLifecycleAndMigration(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})

	// Pre-populate a v1.1 store with duplicate + invalid datasets to test migration to v1.4.
	storageDir := filepath.Join(dir, ".storage")
	if err := os.MkdirAll(storageDir, 0o755); err != nil {
		t.Fatal(err)
	}
	v11 := map[string]any{
		"version":       1,
		"minor_version": 1,
		"key":           "thread.datasets",
		"data": map[string]any{
			"preferred_dataset": "id-old",
			"datasets": []any{
				map[string]any{"id": "id-invalid", "created": "2026-01-01T00:00:00+00:00", "source": "bad", "tlv": "01021234"},
				map[string]any{"id": "id-old", "created": "2026-01-01T00:00:00+00:00", "source": "Google", "tlv": dataset1},
				map[string]any{"id": "id-dup", "created": "2026-01-02T00:00:00+00:00", "source": "Dup", "tlv": dataset1LargerTimestamp},
			},
		},
	}
	raw, _ := json.Marshal(v11)
	if err := os.WriteFile(filepath.Join(storageDir, "thread.datasets"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	store := thread.NewDatasetStore(h, nil)
	if err := store.Load(); err != nil {
		t.Fatalf("Load migrated v1.1 store: %v", err)
	}
	list, pref := store.List()
	if len(list) != 1 || list[0].ID != "id-old" || pref == nil || *pref != "id-old" {
		t.Fatalf("after v1.1 migration: list=%+v pref=%v", list, pref)
	}

	// Adding a same-timestamp functionally equivalent dataset is stored.
	res, err := store.Add("OTBR", dataset1WithWakeupAndBeacons, nil, nil)
	if err != nil || res != thread.DatasetStored {
		t.Fatalf("Add normalized-equal: res=%q err=%v", res, err)
	}

	// Adding a same-timestamp conflicting dataset is discarded.
	res, err = store.Add("Conflict", dataset1DifferentKey, nil, nil)
	if err != nil || res != thread.DatasetDiscarded {
		t.Fatalf("Add conflicting same-ts: res=%q err=%v", res, err)
	}

	// Adding a newer timestamp updates the entry.
	res, err = store.Add("Google", dataset1LargerTimestamp, nil, nil)
	if err != nil || res != thread.DatasetStored {
		t.Fatalf("Add newer ts: res=%q err=%v", res, err)
	}
	got, ok := store.Get("id-old")
	if !ok || got.TLV != dataset1LargerTimestamp {
		t.Fatalf("Get after update: ok=%v tlv=%q", ok, got.TLV)
	}

	// Adding older timestamp after update is discarded.
	res, err = store.Add("Old", dataset1, nil, nil)
	if err != nil || res != thread.DatasetDiscarded {
		t.Fatalf("Add older ts: res=%q err=%v", res, err)
	}

	// Preferred border agent refresh when border_agent_id matches.
	baID := "230c6a1ac57f6f4be262acf32e5ef52c"
	ext1 := "aeeb2f594b570bbf"
	ext2 := "1122334455667788"
	if err := store.SetPreferredBorderAgent("id-old", &baID, ext1); err != nil {
		t.Fatalf("SetPreferredBorderAgent: %v", err)
	}
	if _, err := store.Add("OTBR", dataset1LargerTimestamp, &baID, &ext2); err != nil {
		t.Fatalf("Add refresh border agent: %v", err)
	}
	got, _ = store.Get("id-old")
	if got.PreferredExtendedAddress == nil || *got.PreferredExtendedAddress != ext2 {
		t.Fatalf("expected refreshed extended address %q, got %v", ext2, got.PreferredExtendedAddress)
	}
}

func TestDiscoveryDataFromService(t *testing.T) {
	base := func(props map[string]string) zeroconf.ServiceInfo {
		return zeroconf.ServiceInfo{
			IPAddress:   netip.MustParseAddr("192.168.0.115"),
			IPAddresses: []netip.Addr{netip.MustParseAddr("192.168.0.115")},
			Port:        49153,
			Hostname:    "core-silabs-multiprotocol.local.",
			Type:        thread.ThreadServiceType,
			Name:        `HomeAssistant\032OpenThreadBorderRouter\032#0BBF._meshcop._udp.local.`,
			Properties:  props,
		}
	}

	// Full Home Assistant OTBR.
	data, ok := thread.DiscoveryDataFromService(base(map[string]string{
		"id": "\x23\x0c\x6a\x1a\xc5\x7f\x6f\x4b\xe2\x62\xac\xf3\x2e\x5e\xf5\x2c",
		"vn": "HomeAssistant",
		"mn": "OpenThreadBorderRouter",
		"nn": "OpenThread HC",
		"xp": "\xe6\x0f\xc7\xc1\x86\x21\x2c\xe5",
		"tv": "1.3.0",
		"xa": "\xae\xeb\x2f\x59\x4b\x57\x0b\xbf",
		"sb": "\x00\x00\x01\xb1",
		"at": "\x00\x00\x00\x00\x00\x01\x00\x00",
	}))
	if !ok {
		t.Fatal("expected valid discovery data")
	}
	if data.InstanceName != "HomeAssistant OpenThreadBorderRouter #0BBF" {
		t.Fatalf("InstanceName = %q", data.InstanceName)
	}
	if data.Brand == nil || *data.Brand != "homeassistant" {
		t.Fatalf("Brand = %v, want homeassistant", data.Brand)
	}
	if data.ExtendedAddress != "aeeb2f594b570bbf" || data.ExtendedPanID != "e60fc7c186212ce5" {
		t.Fatalf("xa=%q xp=%q", data.ExtendedAddress, data.ExtendedPanID)
	}
	if data.BorderAgentID == nil || *data.BorderAgentID != "230c6a1ac57f6f4be262acf32e5ef52c" {
		t.Fatalf("BorderAgentID = %v", data.BorderAgentID)
	}
	if data.Unconfigured != nil {
		t.Fatalf("Unconfigured = %v, want nil", *data.Unconfigured)
	}

	// Inactive state bitmap -> unconfigured = true.
	inactive, ok := thread.DiscoveryDataFromService(base(map[string]string{
		"vn": "HomeAssistant",
		"xp": "\xe6\x0f\xc7\xc1\x86\x21\x2c\xe5",
		"xa": "\xae\xeb\x2f\x59\x4b\x57\x0b\xbf",
		"sb": "\x00\x00\x01\x31",
		"at": "\x00\x00\x00\x00\x00\x01\x00\x00",
	}))
	if !ok || inactive.Unconfigured == nil || !*inactive.Unconfigured {
		t.Fatalf("inactive state bitmap: ok=%v unconfigured=%v, want true", ok, inactive.Unconfigured)
	}

	// Bad state bitmap (reserved bits set) -> unconfigured = nil.
	badSB, ok := thread.DiscoveryDataFromService(base(map[string]string{
		"vn": "HomeAssistant",
		"xp": "\xe6\x0f\xc7\xc1\x86\x21\x2c\xe5",
		"xa": "\xae\xeb\x2f\x59\x4b\x57\x0b\xbf",
		"sb": "\xff\x00\x01\xb1",
		"at": "\x00\x00\x00\x00\x00\x01\x00\x00",
	}))
	if !ok || badSB.Unconfigured != nil {
		t.Fatalf("bad state bitmap: ok=%v unconfigured=%v, want nil", ok, badSB.Unconfigured)
	}

	// Missing at -> unconfigured = true.
	noAT, ok := thread.DiscoveryDataFromService(base(map[string]string{
		"vn": "HomeAssistant",
		"xp": "\xe6\x0f\xc7\xc1\x86\x21\x2c\xe5",
		"xa": "\xae\xeb\x2f\x59\x4b\x57\x0b\xbf",
		"sb": "\x00\x00\x01\xb1",
	}))
	if !ok || noAT.Unconfigured == nil || !*noAT.Unconfigured {
		t.Fatalf("missing at: ok=%v unconfigured=%v, want true", ok, noAT.Unconfigured)
	}

	// Missing xa or xp -> rejected.
	if _, ok := thread.DiscoveryDataFromService(base(map[string]string{"xp": "\x01"})); ok {
		t.Fatal("expected missing xa to be rejected")
	}
	if _, ok := thread.DiscoveryDataFromService(base(map[string]string{"xa": "\x01"})); ok {
		t.Fatal("expected missing xp to be rejected")
	}
}

func TestThreadWSAndConfigFlow(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	cfg := coreconfig.New(h, coreconfig.Options{})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	owner, err := am.CreateUser("Test", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cid := "http://localhost/"
	rt, err := am.CreateRefreshToken(owner, auth.RefreshTokenCreate{ClientID: &cid})
	if err != nil {
		t.Fatal(err)
	}
	token, err := am.CreateAccessToken(rt, nil)
	if err != nil {
		t.Fatal(err)
	}

	entries := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	entries.Attach(configentries.Env{Registries: reg})
	cs, err := httpapi.LoadConfigStore(h)
	if err != nil {
		t.Fatal(err)
	}
	conf, err := httpapi.ParseServerConfig(cs.Default())
	if err != nil {
		t.Fatal(err)
	}
	srv := httpapi.NewServer(h, conf, httpapi.Options{Log: log, Issues: reg.Issues, Config: cfg, Auth: am.HTTPAuth()})
	ws, err := wsapi.Setup(h, wsapi.Options{Auth: am, HTTP: srv, Config: cfg, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	zc := zeroconf.Setup(zeroconf.Options{
		Hass:          h,
		ConfigEntries: entries,
		WS:            ws,
		Offline:       true,
	})
	diag := diagnostics.Setup(diagnostics.Options{
		Hass:          h,
		Registries:    reg,
		ConfigEntries: entries,
		WS:            ws,
		HTTP:          srv,
	})

	thread.Register(thread.Options{
		Hass:          h,
		ConfigEntries: entries,
		WS:            ws,
		Zeroconf:      zc,
		Diagnostics:   diag,
		Log:           log,
		AutoImport:    true,
	})
	if len(entries.Entries(thread.Domain, false, false)) != 1 {
		t.Fatalf("expected 1 auto-imported thread config entry, got %d", len(entries.Entries(thread.Domain, false, false)))
	}
	// Second user flow aborts because SingleConfigEntry is true.
	if res, err := entries.InitFlow(thread.Domain, pyval.DictOf("source", configentries.SourceUser), nil); err != nil || res.Type != flow.Abort {
		t.Fatalf("second user flow: res=%+v err=%v, want abort", res, err)
	}

	h.Start()
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(ts.URL, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatalf("ws dial: %v", err)
	}
	defer func() { _ = conn.Close(websocket.StatusNormalClosure, "") }()

	readMsg := func() map[string]any {
		t.Helper()
		_, b, err := conn.Read(ctx)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		var m map[string]any
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return m
	}
	sendMsg := func(v map[string]any) {
		t.Helper()
		b, _ := json.Marshal(v)
		if err := conn.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatalf("ws write: %v", err)
		}
	}

	// Auth handshake.
	_ = readMsg() // auth_required
	sendMsg(map[string]any{"type": "auth", "access_token": token})
	if m := readMsg(); m["type"] != "auth_ok" {
		t.Fatalf("expected auth_ok, got %v", m)
	}

	// 1. Add dataset1 -> stored.
	sendMsg(map[string]any{"id": 1, "type": "thread/add_dataset_tlv", "source": "Google", "tlv": dataset1})
	m := readMsg()
	if m["success"] != true || m["result"].(map[string]any)["result"] != "stored" {
		t.Fatalf("add dataset1: %v", m)
	}

	// 2. Add invalid TLV -> invalid_format.
	sendMsg(map[string]any{"id": 2, "type": "thread/add_dataset_tlv", "source": "Bad", "tlv": "DEADBEEF"})
	m = readMsg()
	if m["success"] != false || m["error"].(map[string]any)["code"] != "invalid_format" {
		t.Fatalf("add invalid tlv: %v", m)
	}

	// 3. Add dataset2 -> stored.
	sendMsg(map[string]any{"id": 3, "type": "thread/add_dataset_tlv", "source": "OTBR", "tlv": dataset2})
	_ = readMsg()

	// 4. List datasets.
	sendMsg(map[string]any{"id": 4, "type": "thread/list_datasets"})
	m = readMsg()
	datasets := m["result"].(map[string]any)["datasets"].([]any)
	if len(datasets) != 2 {
		t.Fatalf("list_datasets len = %d, want 2", len(datasets))
	}
	id1 := datasets[0].(map[string]any)["dataset_id"].(string)
	id2 := datasets[1].(map[string]any)["dataset_id"].(string)

	// 5. Get dataset TLV.
	sendMsg(map[string]any{"id": 5, "type": "thread/get_dataset_tlv", "dataset_id": id1})
	m = readMsg()
	if m["result"].(map[string]any)["tlv"] != dataset1 {
		t.Fatalf("get_dataset_tlv: %v", m)
	}

	// 6. Set preferred dataset + preferred border agent.
	sendMsg(map[string]any{"id": 6, "type": "thread/set_preferred_dataset", "dataset_id": id1})
	if m := readMsg(); m["success"] != true {
		t.Fatalf("set_preferred_dataset: %v", m)
	}
	sendMsg(map[string]any{
		"id":               7,
		"type":             "thread/set_preferred_border_agent",
		"dataset_id":       id1,
		"border_agent_id":  "bc3740c3e963aa8735bebecd7cc503c7",
		"extended_address": "f6a99b425a67abed",
	})
	if m := readMsg(); m["success"] != true {
		t.Fatalf("set_preferred_border_agent: %v", m)
	}

	// 7. Delete preferred dataset -> not_allowed; delete non-preferred -> ok; delete again -> not_found.
	sendMsg(map[string]any{"id": 8, "type": "thread/delete_dataset", "dataset_id": id1})
	if m := readMsg(); m["success"] != false || m["error"].(map[string]any)["code"] != "not_allowed" {
		t.Fatalf("delete preferred: %v", m)
	}
	sendMsg(map[string]any{"id": 9, "type": "thread/delete_dataset", "dataset_id": id2})
	if m := readMsg(); m["success"] != true {
		t.Fatalf("delete non-preferred: %v", m)
	}
	sendMsg(map[string]any{"id": 10, "type": "thread/delete_dataset", "dataset_id": id2})
	if m := readMsg(); m["success"] != false || m["error"].(map[string]any)["code"] != "not_found" {
		t.Fatalf("delete missing: %v", m)
	}

	// 8. Discover routers via simulated _meshcop._udp.local. mDNS packet.
	sendMsg(map[string]any{"id": 11, "type": "thread/discover_routers"})
	if m := readMsg(); m["success"] != true {
		t.Fatalf("discover_routers subscribe: %v", m)
	}
	msg := &dns.Msg{
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_meshcop._udp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120},
				Ptr: "Google-TV-Streamer._meshcop._udp.local.",
			},
			&dns.SRV{
				Hdr:    dns.RR_Header{Name: "Google-TV-Streamer._meshcop._udp.local.", Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120},
				Port:   49191,
				Target: "streamer.local.",
			},
			&dns.TXT{
				Hdr: dns.RR_Header{Name: "Google-TV-Streamer._meshcop._udp.local.", Rrtype: dns.TypeTXT, Class: dns.ClassINET, Ttl: 120},
				Txt: []string{
					"vn=Google Inc.",
					"mn=Google TV Streamer",
					"nn=NEST-PAN-E1AF",
					"tv=1.3.0",
					`xa=\246\169\155BZg\171\237`,
					`xp=\158u\226V\246\020\009\163`,
				},
			},
			&dns.A{
				Hdr: dns.RR_Header{Name: "streamer.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
				A:   net.ParseIP("192.168.1.50").To4(),
			},
		},
	}
	zc.SimulateMessage(msg)

	ev := readMsg()
	if ev["type"] != "event" {
		t.Fatalf("expected event, got %v", ev)
	}
	evData := ev["event"].(map[string]any)
	if evData["type"] != "router_discovered" || evData["key"] != "f6a99b425a67abed" {
		t.Fatalf("unexpected router_discovered event: %v", evData)
	}
	rd := evData["data"].(map[string]any)
	if rd["brand"] != "google" || rd["model_name"] != "Google TV Streamer" {
		t.Fatalf("unexpected router data: %v", rd)
	}

	// Verify diagnostics endpoint includes our dataset and discovered router.
	entry := entries.Entries(thread.Domain, false, false)[0]
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/api/diagnostics/config_entry/"+entry.EntryID, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("diagnostics HTTP GET: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("diagnostics status = %d, want 200", resp.StatusCode)
	}

	// Send TTL=0 goodbye PTR and verify router_removed event.
	zc.SimulateMessage(&dns.Msg{
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_meshcop._udp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 0},
				Ptr: "Google-TV-Streamer._meshcop._udp.local.",
			},
		},
	})
	ev = readMsg()
	if ev["type"] != "event" {
		t.Fatalf("expected router_removed event, got %v", ev)
	}
	evData = ev["event"].(map[string]any)
	if evData["type"] != "router_removed" || evData["key"] != "f6a99b425a67abed" {
		t.Fatalf("unexpected router_removed event: %v", evData)
	}
}

func TestZeroconfDiscoveryConfirmFlow(t *testing.T) {
	dir := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	h := core.New(core.Options{ConfigDir: dir, Log: log})
	entries := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	entries.Attach(configentries.Env{Registries: reg})
	zc := zeroconf.Setup(zeroconf.Options{
		Hass:          h,
		ConfigEntries: entries,
		Offline:       true,
	})
	thread.Register(thread.Options{
		Hass:          h,
		ConfigEntries: entries,
		Zeroconf:      zc,
		Log:           log,
	})
	h.Start()

	added := make(chan string, 1)
	unsub := entries.SubscribeFlows(func(change, flowID string) {
		if change == "added" {
			select {
			case added <- flowID:
			default:
			}
		}
	})
	defer unsub()

	// Simulate _meshcop._udp.local. discovery -> should create a confirm flow.
	zc.SimulateMessage(&dns.Msg{
		Answer: []dns.RR{
			&dns.PTR{
				Hdr: dns.RR_Header{Name: "_meshcop._udp.local.", Rrtype: dns.TypePTR, Class: dns.ClassINET, Ttl: 120},
				Ptr: "Google-TV-Streamer._meshcop._udp.local.",
			},
			&dns.SRV{
				Hdr:    dns.RR_Header{Name: "Google-TV-Streamer._meshcop._udp.local.", Rrtype: dns.TypeSRV, Class: dns.ClassINET, Ttl: 120},
				Port:   49191,
				Target: "streamer.local.",
			},
			&dns.A{
				Hdr: dns.RR_Header{Name: "streamer.local.", Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 120},
				A:   net.ParseIP("192.168.1.50").To4(),
			},
		},
	})

	select {
	case <-added:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for thread zeroconf discovery flow")
	}
	flows := entries.Flows().ProgressByHandler(thread.Domain, false, nil)
	if len(flows) != 1 || flows[0].StepID == nil || *flows[0].StepID != "confirm" {
		t.Fatalf("expected 1 confirm flow from zeroconf discovery, got %+v", flows)
	}

	// Submitting the confirm form creates the Thread config entry.
	res, err := entries.Flows().Configure(flows[0].FlowID, pyval.NewDict())
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("Configure confirm: res=%+v err=%v, want create_entry", res, err)
	}
	if got := len(entries.Entries(thread.Domain, false, false)); got != 1 {
		t.Fatalf("entries after confirm = %d, want 1", got)
	}
}
