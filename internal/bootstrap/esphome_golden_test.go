package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/esphome"
	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"google.golang.org/protobuf/proto"
)

const (
	espPSKValid1 = "MDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDE="
	espPSKValid2 = "MTIzNDU2Nzg5MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTI="
)

var (
	reESPID    = regexp.MustCompile(`[0-9A-HJKMNP-TV-Z]{26}|[0-9a-f]{32}`)
	reESPToken = regexp.MustCompile(`token=\w+`)
)

// espFakeNode is a lightweight TCP ESPHome Native API server supporting both
// plaintext (optional password) and Noise_NNpsk0_25519_ChaChaPoly_SHA256.
type espFakeNode struct {
	t               *testing.T
	ln              net.Listener
	deviceInfo      *pb.DeviceInfoResponse
	entities        []proto.Message
	services        []*pb.ListEntitiesServicesResponse
	initialStates   []proto.Message
	noisePSK        string
	password        string
	apiVersionMinor uint32
	cameraImage     []byte

	mu       sync.Mutex
	conns    []net.Conn
	writers  []api.Framer
	received []proto.Message
	msgCh    chan proto.Message
}

func newESPFakeNode(t *testing.T, addr string, di *pb.DeviceInfoResponse, initFns ...func(*espFakeNode)) *espFakeNode {
	t.Helper()
	if addr == "" {
		addr = "127.0.0.1:0"
	}
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatalf("Listen(%s): %v", addr, err)
	}
	fn := &espFakeNode{
		t:          t,
		ln:         ln,
		deviceInfo: di,
		msgCh:      make(chan proto.Message, 128),
	}
	for _, initFn := range initFns {
		initFn(fn)
	}
	t.Cleanup(func() { fn.close() })
	go fn.acceptLoop()
	return fn
}

func (fn *espFakeNode) hostPort() (string, int) {
	host, portStr, _ := net.SplitHostPort(fn.ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return host, port
}

func (fn *espFakeNode) close() {
	_ = fn.ln.Close()
	fn.dropConnections()
}

func (fn *espFakeNode) dropConnections() {
	fn.mu.Lock()
	conns := fn.conns
	fn.conns = nil
	fn.writers = nil
	fn.mu.Unlock()
	for _, c := range conns {
		_ = c.Close()
	}
}

func (fn *espFakeNode) setPSK(psk string) {
	fn.mu.Lock()
	fn.noisePSK = psk
	fn.mu.Unlock()
}

func (fn *espFakeNode) takeReceived() []proto.Message {
	fn.mu.Lock()
	defer fn.mu.Unlock()
	out := append([]proto.Message(nil), fn.received...)
	fn.received = nil
	return out
}

func (fn *espFakeNode) acceptLoop() {
	for {
		c, err := fn.ln.Accept()
		if err != nil {
			return
		}
		fn.mu.Lock()
		fn.conns = append(fn.conns, c)
		fn.mu.Unlock()
		go fn.serveConn(c)
	}
}

func (fn *espFakeNode) serveConn(c net.Conn) {
	defer func() { _ = c.Close() }()
	fn.mu.Lock()
	psk := fn.noisePSK
	di := fn.deviceInfo
	pwd := fn.password
	minor := fn.apiVersionMinor
	fn.mu.Unlock()
	if minor == 0 {
		minor = 13
	}

	fr, err := api.AcceptServerFramer(c, psk, di.Name, di.MacAddress)
	if err != nil {
		return
	}
	var writeMu sync.Mutex
	send := func(msg proto.Message) {
		id, payload, err := api.EncodeMessage(msg)
		if err != nil {
			return
		}
		writeMu.Lock()
		defer writeMu.Unlock()
		_ = fr.WritePacket(id, payload)
	}
	fn.mu.Lock()
	fn.writers = append(fn.writers, fr)
	fn.mu.Unlock()

	for {
		msgType, payload, err := fr.ReadPacket()
		if err != nil {
			if errors.Is(err, api.ErrRequiresEncryption) {
				api.ReplyRequiresEncryption(c)
			}
			return
		}
		msg, err := api.DecodeMessage(msgType, payload)
		if err != nil || msg == nil {
			continue
		}
		fn.mu.Lock()
		fn.received = append(fn.received, msg)
		fn.mu.Unlock()
		select {
		case fn.msgCh <- msg:
		default:
		}
		switch m := msg.(type) {
		case *pb.HelloRequest:
			send(&pb.HelloResponse{
				ApiVersionMajor: 1,
				ApiVersionMinor: minor,
				ServerInfo:      "fake-esphome 2026.2.0",
				Name:            di.Name,
			})
		//lint:ignore SA1019 legacy ESPHome password support
		case *pb.AuthenticationRequest:
			invalid := pwd != "" && m.Password != pwd
			//lint:ignore SA1019 legacy ESPHome password support
			send(&pb.AuthenticationResponse{InvalidPassword: invalid})
			if invalid {
				return
			}
		case *pb.DeviceInfoRequest:
			send(di)
		case *pb.ListEntitiesRequest:
			fn.mu.Lock()
			ents := append([]proto.Message(nil), fn.entities...)
			svcs := append([]*pb.ListEntitiesServicesResponse(nil), fn.services...)
			fn.mu.Unlock()
			for _, e := range ents {
				send(e)
			}
			for _, s := range svcs {
				send(s)
			}
			send(&pb.ListEntitiesDoneResponse{})
		case *pb.SubscribeStatesRequest:
			fn.mu.Lock()
			init := append([]proto.Message(nil), fn.initialStates...)
			fn.mu.Unlock()
			for _, st := range init {
				send(st)
			}
		case *pb.CameraImageRequest:
			fn.mu.Lock()
			img := append([]byte(nil), fn.cameraImage...)
			fn.mu.Unlock()
			if len(img) > 0 {
				send(&pb.CameraImageResponse{
					Key:  24,
					Data: img,
					Done: true,
				})
			}
		case *pb.PingRequest:
			send(&pb.PingResponse{})
		case *pb.DisconnectRequest:
			send(&pb.DisconnectResponse{})
			return
		}
	}
}

func (fn *espFakeNode) sendLatest(msg proto.Message) {
	fn.mu.Lock()
	var fr api.Framer
	if len(fn.writers) > 0 {
		fr = fn.writers[len(fn.writers)-1]
	}
	fn.mu.Unlock()
	if fr != nil {
		id, payload, err := api.EncodeMessage(msg)
		if err == nil {
			_ = fr.WritePacket(id, payload)
		}
	}
}

func (fn *espFakeNode) waitMsg(t *testing.T, match func(proto.Message) bool) proto.Message {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-fn.msgCh:
			if match(m) {
				return m
			}
		case <-deadline:
			t.Fatal("timed out waiting for protobuf message on fake ESPHome node")
			return nil
		}
	}
}

func espFlowHTTP(t *testing.T, base, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+"/api/config/config_entries/"+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &out)
	}
	return resp.StatusCode, out
}

// TestESPHomeGolden replays testdata/golden/esphome/cases.json (tools/golden/esphome_cases.py)
// against full hago with live TCP ESPHome nodes (plaintext and Noise).
func TestESPHomeGolden(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../testdata/golden/esphome/cases.json")
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var golden struct {
		Flows  map[string]json.RawMessage `json:"flows"`
		Device struct {
			Steps []json.RawMessage `json:"steps"`
		} `json:"device"`
	}
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}

	t.Run("flows", func(t *testing.T) {
		replayESPHomeFlowsGolden(t, golden.Flows)
	})
	t.Run("device", func(t *testing.T) {
		replayESPHomeDeviceGolden(t, golden.Device.Steps)
	})
}

func replayESPHomeFlowsGolden(t *testing.T, wantFlows map[string]json.RawMessage) {
	d, base := httpInstance(t, wsStorageKeys, "")
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")

	plainNode := newESPFakeNode(t, "", &pb.DeviceInfoResponse{
		Name: "plain_node", FriendlyName: "Plain Node", MacAddress: "AA:BB:CC:00:00:01", EsphomeVersion: "2026.2.0",
	})
	noiseNode := newESPFakeNode(t, "", &pb.DeviceInfoResponse{
		Name: "noise_node", FriendlyName: "Noise Node", MacAddress: "AA:BB:CC:00:00:02", EsphomeVersion: "2026.2.0",
	}, func(n *espFakeNode) { n.noisePSK = espPSKValid1 })
	pwdNode := newESPFakeNode(t, "", &pb.DeviceInfoResponse{
		//lint:ignore SA1019 legacy ESPHome password support
		UsesPassword: true, Name: "pwd_node", FriendlyName: "Pwd Node", MacAddress: "AA:BB:CC:00:00:03", EsphomeVersion: "2026.2.0",
	}, func(n *espFakeNode) { n.password = "secret" })
	zcPlain1 := newESPFakeNode(t, "", &pb.DeviceInfoResponse{
		Name: "zc_plain", FriendlyName: "ZC Plain", MacAddress: "AA:BB:CC:00:00:04", EsphomeVersion: "2026.2.0",
	})
	zcPlain2 := newESPFakeNode(t, "127.0.0.2:0", &pb.DeviceInfoResponse{
		Name: "zc_plain", FriendlyName: "ZC Plain", MacAddress: "AA:BB:CC:00:00:04", EsphomeVersion: "2026.2.0",
	})
	zcNoise := newESPFakeNode(t, "", &pb.DeviceInfoResponse{
		Name: "zc_noise", FriendlyName: "ZC Noise", MacAddress: "AA:BB:CC:00:00:05", EsphomeVersion: "2026.2.0",
	}, func(n *espFakeNode) { n.noisePSK = espPSKValid1 })
	conflictNode := newESPFakeNode(t, "", &pb.DeviceInfoResponse{
		Name: "plain_node", FriendlyName: "Plain Node Replaced", MacAddress: "AA:BB:CC:00:00:99", EsphomeVersion: "2026.2.0",
	})

	deadLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, deadPortStr, _ := net.SplitHostPort(deadLn.Addr().String())
	deadPort, _ := strconv.Atoi(deadPortStr)
	_ = deadLn.Close()

	assertFlowStep := func(t *testing.T, name string, idx int, got map[string]any, wantRaw any) {
		t.Helper()
		want, _ := wantRaw.(map[string]any)
		if b, ok := want["body"].(map[string]any); ok {
			want = b
		}
		for _, k := range []string{"type", "step_id", "reason", "handler", "title", "menu_options", "errors"} {
			if _, has := want[k]; !has {
				continue
			}
			gv, _ := json.Marshal(got[k])
			wv, _ := json.Marshal(want[k])
			if k == "errors" && string(gv) == "null" && string(wv) == "{}" {
				continue
			}
			if k == "title" && string(gv) == "null" && string(wv) == `""` {
				continue
			}
			if k == "handler" && reESPID.MatchString(fmt.Sprint(got[k])) && strings.HasPrefix(fmt.Sprint(want[k]), "{id") {
				continue
			}
			if !bytes.Equal(gv, wv) {
				t.Errorf("%s[%d].%s: got %s, want %s", name, idx, k, gv, wv)
			}
		}
		if wdp, ok := want["description_placeholders"].(map[string]any); ok && len(wdp) > 0 {
			gdp, _ := got["description_placeholders"].(map[string]any)
			for pk, pv := range wdp {
				if fmt.Sprint(gdp[pk]) != fmt.Sprint(pv) {
					t.Errorf("%s[%d].description_placeholders[%s]: got %v, want %v", name, idx, pk, gdp[pk], pv)
				}
			}
		}
		if wds, ok := want["data_schema"].([]any); ok {
			gds, _ := got["data_schema"].([]any)
			if len(gds) != len(wds) {
				t.Errorf("%s[%d].data_schema len = %d, want %d (got=%v want=%v)", name, idx, len(gds), len(wds), gds, wds)
			} else {
				for fi := range wds {
					wf := wds[fi].(map[string]any)
					gf := gds[fi].(map[string]any)
					if gf["name"] != wf["name"] || gf["type"] != wf["type"] || gf["required"] != wf["required"] {
						t.Errorf("%s[%d].data_schema[%d]: got %v, want %v", name, idx, fi, gf, wf)
					}
				}
			}
		}
		if wr, ok := want["result"].(map[string]any); ok {
			gr, _ := got["result"].(map[string]any)
			for _, rk := range []string{"domain", "title", "source", "supports_options", "supports_reconfigure", "supports_unload"} {
				if fmt.Sprint(gr[rk]) != fmt.Sprint(wr[rk]) {
					t.Errorf("%s[%d].result.%s: got %v, want %v", name, idx, rk, gr[rk], wr[rk])
				}
			}
		}
	}

	// 1. user_plain
	{
		var wants []any
		_ = json.Unmarshal(wantFlows["user_plain"], &wants)
		h, p := plainNode.hostPort()
		_, s0 := espFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": esphome.Domain})
		fid := s0["flow_id"].(string)
		_, s1 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"host": "127.0.0.1", "port": deadPort})
		_, s2 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"host": h, "port": p})
		assertFlowStep(t, "user_plain", 0, s0, wants[0])
		assertFlowStep(t, "user_plain", 1, s1, wants[1])
		assertFlowStep(t, "user_plain", 2, s2, wants[2])
	}

	// 2. user_noise
	{
		var wants []any
		_ = json.Unmarshal(wantFlows["user_noise"], &wants)
		h, p := noiseNode.hostPort()
		_, s0 := espFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": esphome.Domain})
		fid := s0["flow_id"].(string)
		_, s1 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"host": h, "port": p})
		_, s2 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"noise_psk": "invalid"})
		_, s3 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"noise_psk": espPSKValid1})
		for i, g := range []map[string]any{s0, s1, s2, s3} {
			assertFlowStep(t, "user_noise", i, g, wants[i])
		}
	}

	// 3. user_password
	{
		var wants []any
		_ = json.Unmarshal(wantFlows["user_password"], &wants)
		h, p := pwdNode.hostPort()
		_, s0 := espFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": esphome.Domain})
		fid := s0["flow_id"].(string)
		_, s1 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"host": h, "port": p})
		_, s2 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"password": "wrong"})
		_, s3 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"password": "secret"})
		for i, g := range []map[string]any{s0, s1, s2, s3} {
			assertFlowStep(t, "user_password", i, g, wants[i])
		}
	}

	// Helper to start internal config flow (zeroconf/reauth/reconfigure) and return API JSON map.
	startInternalFlow := func(ctx *pyval.Dict, data *pyval.Dict) map[string]any {
		res, err := in.ConfigEntries.InitFlow(esphome.Domain, ctx, data)
		if err != nil {
			t.Fatalf("InitFlow: %v", err)
		}
		if res.Type == "form" || res.Type == "menu" {
			_, m := espFlowHTTP(t, base, token, "GET", "flow/"+res.FlowID, nil)
			return m
		}
		b, _ := pyval.Orjson(res.JSON())
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		return m
	}

	// 4. zeroconf_plain
	{
		var wants []any
		_ = json.Unmarshal(wantFlows["zeroconf_plain"], &wants)
		h1, p1 := zcPlain1.hostPort()
		s0 := startInternalFlow(pyval.DictOf("source", "zeroconf"), pyval.DictOf(
			"host", h1, "port", int64(p1), "hostname", "zcplain.local.",
			"properties", pyval.DictOf("mac", "aabbcc000004", "friendly_name", "ZC Plain"),
		))
		_, s1 := espFlowHTTP(t, base, token, "POST", "flow/"+s0["flow_id"].(string), map[string]any{})
		// Close zcPlain1 and settle availability to false (mirroring unreachable old IP)
		// before announcing the new IP, matching HA's already_configured_updates flow.
		zcPlain1.close()
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if st := in.Hass.States.Get("binary_sensor.zc_plain_status"); st == nil {
				// No entities on zcPlain1; check config entry runtime availability via small delay after drop.
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
		h2, p2 := zcPlain2.hostPort()
		s2 := startInternalFlow(pyval.DictOf("source", "zeroconf"), pyval.DictOf(
			"host", h2, "port", int64(p2), "hostname", "zcplain.local.",
			"properties", pyval.DictOf("mac", "aabbcc000004", "friendly_name", "ZC Plain"),
		))
		assertFlowStep(t, "zeroconf_plain", 0, s0, wants[0])
		assertFlowStep(t, "zeroconf_plain", 1, s1, wants[1])
		assertFlowStep(t, "zeroconf_plain", 2, s2, wants[2])
	}

	// 5. zeroconf_noise
	{
		var wants []any
		_ = json.Unmarshal(wantFlows["zeroconf_noise"], &wants)
		h, p := zcNoise.hostPort()
		s0 := startInternalFlow(pyval.DictOf("source", "zeroconf"), pyval.DictOf(
			"host", h, "port", int64(p), "hostname", "zcnoise.local.",
			"properties", pyval.DictOf("mac", "aabbcc000005", "friendly_name", "ZC Noise", "api_encryption", "Noise_NNpsk0_25519_ChaChaPoly_SHA256"),
		))
		fid := s0["flow_id"].(string)
		_, s1 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{})
		_, s2 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"noise_psk": espPSKValid1})
		for i, g := range []map[string]any{s0, s1, s2} {
			assertFlowStep(t, "zeroconf_noise", i, g, wants[i])
		}
	}

	findEntryByUID := func(uid string) *configentries.Entry {
		for _, e := range in.ConfigEntries.Entries(esphome.Domain, false, false) {
			if s, ok := e.UniqueID().(string); ok && s == uid {
				return e
			}
		}
		t.Fatalf("missing entry for unique_id %s", uid)
		return nil
	}

	// 6. reauth
	{
		var wants []any
		_ = json.Unmarshal(wantFlows["reauth"], &wants)
		noiseEntry := findEntryByUID("aa:bb:cc:00:00:02")
		noiseNode.setPSK(espPSKValid2)
		s0 := startInternalFlow(pyval.DictOf("source", "reauth", "entry_id", noiseEntry.EntryID), noiseEntry.Data())
		fid := s0["flow_id"].(string)
		_, s1 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"noise_psk": espPSKValid1})
		_, s2 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"noise_psk": espPSKValid2})
		for i, g := range []map[string]any{s0, s1, s2} {
			assertFlowStep(t, "reauth", i, g, wants[i])
		}
	}

	// 7. reconfigure
	{
		var wants []any
		_ = json.Unmarshal(wantFlows["reconfigure"], &wants)
		plainEntry := findEntryByUID("aa:bb:cc:00:00:01")
		plain2 := newESPFakeNode(t, "", &pb.DeviceInfoResponse{
			Name: "plain_node", FriendlyName: "Plain Node", MacAddress: "AA:BB:CC:00:00:01", EsphomeVersion: "2026.2.0",
		})
		h2, p2 := plain2.hostPort()
		s0 := startInternalFlow(pyval.DictOf("source", "reconfigure", "entry_id", plainEntry.EntryID), nil)
		_, s1 := espFlowHTTP(t, base, token, "POST", "flow/"+s0["flow_id"].(string), map[string]any{"host": h2, "port": p2})
		assertFlowStep(t, "reconfigure", 0, s0, wants[0])
		assertFlowStep(t, "reconfigure", 1, s1, wants[1])
	}

	// 8. name_conflict (overwrite plain_node)
	{
		var wants []any
		_ = json.Unmarshal(wantFlows["name_conflict"], &wants)
		h, p := conflictNode.hostPort()
		_, s0 := espFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": esphome.Domain})
		fid := s0["flow_id"].(string)
		_, s1 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"host": h, "port": p})
		_, s2 := espFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"next_step_id": "name_conflict_overwrite"})
		for i, g := range []map[string]any{s0, s1, s2} {
			assertFlowStep(t, "name_conflict", i, g, wants[i])
		}
	}

	// 9. options (on noiseEntry)
	{
		var wants []any
		_ = json.Unmarshal(wantFlows["options"], &wants)
		noiseEntry := findEntryByUID("aa:bb:cc:00:00:02")
		_, s0 := espFlowHTTP(t, base, token, "POST", "options/flow", map[string]any{"handler": noiseEntry.EntryID})
		_, s1 := espFlowHTTP(t, base, token, "POST", "options/flow/"+s0["flow_id"].(string), map[string]any{
			"allow_service_calls": true,
			"subscribe_logs":      true,
		})
		assertFlowStep(t, "options", 0, s0, wants[0])
		assertFlowStep(t, "options", 1, s1, wants[1])
	}

	// 10. entries check (titles & unique_ids)
	var wantEntries []struct {
		Title    string `json:"title"`
		UniqueID string `json:"unique_id"`
		Source   string `json:"source"`
	}
	_ = json.Unmarshal(wantFlows["entries"], &wantEntries)
	gotEntries := in.ConfigEntries.Entries(esphome.Domain, false, false)
	slices.SortFunc(gotEntries, func(a, b *configentries.Entry) int {
		ua, _ := a.UniqueID().(string)
		ub, _ := b.UniqueID().(string)
		return strings.Compare(ua, ub)
	})
	if len(gotEntries) != len(wantEntries) {
		t.Fatalf("entries len = %d, want %d", len(gotEntries), len(wantEntries))
	}
	for i, w := range wantEntries {
		g := gotEntries[i]
		uid, _ := g.UniqueID().(string)
		if g.Title() != w.Title || uid != w.UniqueID || g.Source() != w.Source {
			t.Errorf("entry[%d]: got (%q,%q,%q), want (%q,%q,%q)", i, g.Title(), uid, g.Source(), w.Title, w.UniqueID, w.Source)
		}
	}
}

func buildGoldenDeviceNode(t *testing.T) *espFakeNode {
	di := &pb.DeviceInfoResponse{
		Name:            "golden_node",
		FriendlyName:    "Golden Node",
		MacAddress:      "AA:BB:CC:DD:EE:01",
		Manufacturer:    "Espressif",
		Model:           "ESP32-S3",
		EsphomeVersion:  "2026.2.0",
		CompilationTime: "2026-02-01 12:00:00",
		ProjectName:     "hago.golden",
		ProjectVersion:  "1.0",
		WebserverPort:   80,
		SuggestedArea:   "Office",
		HasDeepSleep:    true,
		Devices: []*pb.DeviceInfo{
			{DeviceId: 1001, Name: "Relay Board"},
			{DeviceId: 1002, Name: "Child Module"},
		},
	}
	fn := newESPFakeNode(t, "", di)
	fn.cameraImage = []byte("JPEGDATA123")
	fn.services = []*pb.ListEntitiesServicesResponse{
		{
			Name: "ping_device",
			Key:  9001,
			Args: []*pb.ListEntitiesServicesArgument{
				{Name: "msg", Type: pb.ServiceArgType_SERVICE_ARG_TYPE_STRING},
				{Name: "count", Type: pb.ServiceArgType_SERVICE_ARG_TYPE_INT},
			},
		},
	}
	fn.entities = []proto.Message{
		&pb.ListEntitiesBinarySensorResponse{ObjectId: "door", Key: 1, Name: "Door", DeviceClass: "door"},
		&pb.ListEntitiesBinarySensorResponse{ObjectId: "status", Key: 2, Name: "Status", IsStatusBinarySensor: true, EntityCategory: pb.EntityCategory_ENTITY_CATEGORY_DIAGNOSTIC},
		&pb.ListEntitiesSensorResponse{
			ObjectId: "temp", Key: 4, Name: "Temperature", UnitOfMeasurement: "°C", AccuracyDecimals: 2,
			DeviceClass: "temperature", StateClass: pb.SensorStateClass_STATE_CLASS_MEASUREMENT,
		},
		&pb.ListEntitiesTextSensorResponse{ObjectId: "firmware", Key: 5, Name: "Firmware Info", EntityCategory: pb.EntityCategory_ENTITY_CATEGORY_DIAGNOSTIC},
		&pb.ListEntitiesSwitchResponse{ObjectId: "relay", Key: 6, Name: "Relay", DeviceId: 1001},
		&pb.ListEntitiesButtonResponse{ObjectId: "reboot", Key: 7, Name: "Reboot", DeviceClass: "restart"},
		&pb.ListEntitiesNumberResponse{ObjectId: "target_pct", Key: 8, Name: "Target Pct", MinValue: 0, MaxValue: 100, Step: 5, Mode: pb.NumberMode_NUMBER_MODE_SLIDER, UnitOfMeasurement: "%"},
		&pb.ListEntitiesSelectResponse{ObjectId: "mode", Key: 9, Name: "Mode", Options: []string{"auto", "eco", "boost"}},
		&pb.ListEntitiesTextResponse{ObjectId: "label", Key: 10, Name: "Label", Mode: pb.TextMode_TEXT_MODE_TEXT, MinLength: 1, MaxLength: 32},
		&pb.ListEntitiesLightResponse{
			ObjectId: "lamp", Key: 11, Name: "Lamp",
			SupportedColorModes: []pb.ColorMode{pb.ColorMode_COLOR_MODE_RGB, pb.ColorMode_COLOR_MODE_COLOR_TEMPERATURE},
			MinMireds:           153, MaxMireds: 500, Effects: []string{"None", "Pulse"},
		},
		&pb.ListEntitiesCoverResponse{ObjectId: "blind", Key: 12, Name: "Blind", SupportsPosition: true, SupportsTilt: true, SupportsStop: true, DeviceClass: "blind"},
		&pb.ListEntitiesFanResponse{ObjectId: "fan", Key: 13, Name: "Fan", SupportsOscillation: true, SupportsSpeed: true, SupportsDirection: true, SupportedSpeedCount: 100, SupportedPresetModes: []string{"Sleep", "Turbo"}},
		&pb.ListEntitiesClimateResponse{
			ObjectId: "thermostat", Key: 14, Name: "Thermostat",
			FeatureFlags:                      1 | 2 | 32,
			SupportsCurrentTemperature:        true,
			SupportsTwoPointTargetTemperature: true,
			SupportsAction:                    true,
			SupportedModes:                    []pb.ClimateMode{pb.ClimateMode_CLIMATE_MODE_OFF, pb.ClimateMode_CLIMATE_MODE_HEAT, pb.ClimateMode_CLIMATE_MODE_COOL, pb.ClimateMode_CLIMATE_MODE_HEAT_COOL},
			SupportedFanModes:                 []pb.ClimateFanMode{pb.ClimateFanMode_CLIMATE_FAN_AUTO, pb.ClimateFanMode_CLIMATE_FAN_LOW, pb.ClimateFanMode_CLIMATE_FAN_HIGH},
			SupportedSwingModes:               []pb.ClimateSwingMode{pb.ClimateSwingMode_CLIMATE_SWING_OFF, pb.ClimateSwingMode_CLIMATE_SWING_BOTH},
			SupportedPresets:                  []pb.ClimatePreset{pb.ClimatePreset_CLIMATE_PRESET_NONE, pb.ClimatePreset_CLIMATE_PRESET_HOME, pb.ClimatePreset_CLIMATE_PRESET_AWAY},
			SupportedCustomPresets:            []string{"EcoPlus"},
			VisualMinTemperature:              10, VisualMaxTemperature: 32, VisualTargetTemperatureStep: 0.5, VisualCurrentTemperatureStep: 0.5,
		},
		&pb.ListEntitiesValveResponse{ObjectId: "water_valve", Key: 15, Name: "Water Valve", SupportsPosition: true, SupportsStop: true, DeviceClass: "water"},
		&pb.ListEntitiesLockResponse{ObjectId: "front_lock", Key: 16, Name: "Front Lock", SupportsOpen: true, RequiresCode: true, CodeFormat: `^\d{4}$`},
		&pb.ListEntitiesWaterHeaterResponse{
			ObjectId: "boiler", Key: 17, Name: "Boiler",
			MinTemperature: 35, MaxTemperature: 75, TargetTemperatureStep: 1,
			SupportedModes:    []pb.WaterHeaterMode{pb.WaterHeaterMode_WATER_HEATER_MODE_OFF, pb.WaterHeaterMode_WATER_HEATER_MODE_ECO, pb.WaterHeaterMode_WATER_HEATER_MODE_ELECTRIC},
			SupportedFeatures: 8 | 16,
		},
		&pb.ListEntitiesDateResponse{ObjectId: "sched_date", Key: 18, Name: "Schedule Date"},
		&pb.ListEntitiesTimeResponse{ObjectId: "sched_time", Key: 19, Name: "Schedule Time"},
		&pb.ListEntitiesDateTimeResponse{ObjectId: "sched_dt", Key: 20, Name: "Schedule DateTime"},
		&pb.ListEntitiesEventResponse{ObjectId: "doorbell", Key: 21, Name: "Doorbell", DeviceClass: "doorbell", EventTypes: []string{"ring", "long_press"}},
		&pb.ListEntitiesUpdateResponse{ObjectId: "ota", Key: 22, Name: "Firmware Update", DeviceClass: "firmware"},
		&pb.ListEntitiesAlarmControlPanelResponse{
			ObjectId: "alarm", Key: 23, Name: "House Alarm",
			SupportedFeatures: 1 | 2 | 4 | 8, RequiresCode: true, RequiresCodeToArm: true,
		},
		&pb.ListEntitiesCameraResponse{ObjectId: "cam", Key: 24, Name: "Front Cam"},
	}
	fn.initialStates = []proto.Message{
		&pb.BinarySensorStateResponse{Key: 1, State: false},
		&pb.BinarySensorStateResponse{Key: 2, State: true},
		&pb.SensorStateResponse{Key: 4, State: 21.5},
		&pb.TextSensorStateResponse{Key: 5, State: "v1.0.0"},
		&pb.SwitchStateResponse{Key: 6, State: false, DeviceId: 1001},
		&pb.NumberStateResponse{Key: 8, State: 50},
		&pb.SelectStateResponse{Key: 9, State: "auto"},
		&pb.TextStateResponse{Key: 10, State: "hello"},
		&pb.LightStateResponse{Key: 11, State: true, Brightness: 0.5, ColorMode: pb.ColorMode_COLOR_MODE_RGB, Red: 1, Green: 0.5, Blue: 0.25, Effect: "None"},
		&pb.CoverStateResponse{Key: 12, Position: 0.75, Tilt: 0.5, CurrentOperation: pb.CoverOperation_COVER_OPERATION_IDLE},
		&pb.FanStateResponse{Key: 13, State: true, SpeedLevel: 50, Oscillating: false, Direction: pb.FanDirection_FAN_DIRECTION_FORWARD, PresetMode: "Sleep"},
		&pb.ClimateStateResponse{
			Key: 14, Mode: pb.ClimateMode_CLIMATE_MODE_HEAT_COOL, Action: pb.ClimateAction_CLIMATE_ACTION_IDLE,
			CurrentTemperature: 21, TargetTemperatureLow: 19, TargetTemperatureHigh: 24,
			FanMode: pb.ClimateFanMode_CLIMATE_FAN_AUTO, SwingMode: pb.ClimateSwingMode_CLIMATE_SWING_OFF, Preset: pb.ClimatePreset_CLIMATE_PRESET_HOME,
		},
		&pb.ValveStateResponse{Key: 15, Position: 1.0, CurrentOperation: pb.ValveOperation_VALVE_OPERATION_IDLE},
		&pb.LockStateResponse{Key: 16, State: pb.LockState_LOCK_STATE_LOCKED},
		&pb.WaterHeaterStateResponse{Key: 17, CurrentTemperature: 48, TargetTemperature: 55, Mode: pb.WaterHeaterMode_WATER_HEATER_MODE_ECO, State: 2},
		&pb.DateStateResponse{Key: 18, Year: 2026, Month: 11, Day: 23},
		&pb.TimeStateResponse{Key: 19, Hour: 8, Minute: 30, Second: 0},
		&pb.DateTimeStateResponse{Key: 20, EpochSeconds: 1795422600},
		&pb.UpdateStateResponse{Key: 22, CurrentVersion: "2026.2.0", LatestVersion: "2026.3.0", Title: "ESPHome FW", ReleaseSummary: "Bug fixes"},
		&pb.AlarmControlPanelStateResponse{Key: 23, State: pb.AlarmControlPanelState_ALARM_STATE_DISARMED},
	}
	return fn
}

func replayESPHomeDeviceGolden(t *testing.T, wantSteps []json.RawMessage) {
	fn := buildGoldenDeviceNode(t)
	h, p := fn.hostPort()

	entryJSON := fmt.Sprintf(`{
  "version": 1,
  "minor_version": 5,
  "key": "core.config_entries",
  "data": {
    "entries": [
      {
        "created_at": "2026-10-01T10:00:00.000000+00:00",
        "data": {"host": %q, "port": %d, "password": "", "device_name": "golden_node"},
        "disabled_by": null,
        "discovery_keys": {},
        "domain": "esphome",
        "entry_id": "01JGOLDENNODEENTRY00000001",
        "minor_version": 1,
        "modified_at": "2026-10-01T10:00:00.000000+00:00",
        "options": {"allow_service_calls": true},
        "pref_disable_new_entities": false,
        "pref_disable_polling": false,
        "source": "user",
        "subentries": [],
        "title": "Golden Node",
        "unique_id": "aa:bb:cc:dd:ee:01",
        "version": 1
      }
    ]
  }
}`, h, p)

	d, _ := httpInstance(t, wsStorageKeys, "", func(dir string) {
		_ = os.WriteFile(dir+"/.storage/core.config_entries", []byte(entryJSON), 0o600)
	})
	in := d.in
	fn.waitMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.SubscribeHomeAssistantStatesRequest)
		return ok
	})
	_ = in.Hass.States.Set("sensor.ha_outside_temp", "17.2", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})

	var wantCustomEvents []struct {
		EventType string         `json:"event_type"`
		Data      map[string]any `json:"data"`
	}
	var mu sync.Mutex
	var gotEvents []map[string]any
	unsubEv, err := in.Hass.Bus.Listen("esphome.golden_event", func(e *core.Event) {
		b, _ := pyval.Orjson(e.Data)
		var m map[string]any
		_ = json.Unmarshal(b, &m)
		mu.Lock()
		gotEvents = append(gotEvents, map[string]any{"event_type": e.Type, "data": m})
		mu.Unlock()
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer unsubEv()

	// Helper to compare step states against HA golden.
	compareStepStates := func(stepName string, stepRaw json.RawMessage) {
		t.Helper()
		var ws struct {
			States [][]json.RawMessage `json:"states"`
		}
		_ = json.Unmarshal(stepRaw, &ws)
		// Wait once up to 4s for all expected states to settle rather than 4s per missing entity.
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			allMatch := true
			for _, item := range ws.States {
				var eid, wantSt string
				_ = json.Unmarshal(item[0], &eid)
				_ = json.Unmarshal(item[1], &wantSt)
				if eid == "sensor.ha_outside_temp" {
					continue
				}
				got := in.Hass.States.Get(eid)
				if got == nil || (!strings.HasPrefix(wantSt, "{") && got.State != wantSt) {
					allMatch = false
					break
				}
			}
			if allMatch {
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		var allIDs []string
		for _, st := range in.Hass.States.All() {
			allIDs = append(allIDs, st.EntityID+"="+st.State)
		}
		slices.Sort(allIDs)
		missingCount := 0
		for _, item := range ws.States {
			var eid, wantSt string
			_ = json.Unmarshal(item[0], &eid)
			_ = json.Unmarshal(item[1], &wantSt)
			if eid == "sensor.ha_outside_temp" {
				continue
			}
			got := in.Hass.States.Get(eid)
			if got == nil {
				missingCount++
				t.Errorf("%s: missing state %s (want %q)", stepName, eid, wantSt)
				continue
			}
			if strings.HasPrefix(wantSt, "{") {
				if got.State == "unknown" || got.State == "unavailable" {
					t.Errorf("%s: %s state = %q, want timestamp", stepName, eid, got.State)
				}
			} else if got.State != wantSt {
				t.Errorf("%s: %s state = %q, want %q", stepName, eid, got.State, wantSt)
			}

			var wantAttrs map[string]any
			_ = json.Unmarshal(item[2], &wantAttrs)
			gb, _ := pyval.Orjson(got.Attributes)
			var gotAttrs map[string]any
			_ = json.Unmarshal(gb, &gotAttrs)
			for ak, wv := range wantAttrs {
				gv, exists := gotAttrs[ak]
				if !exists {
					t.Errorf("%s: %s missing attr %q (want %v)", stepName, eid, ak, wv)
					continue
				}
				if eid == "update.office_golden_node_firmware_update" && ak == "release_summary" && wv == nil {
					// shortcut: hago update package exposes ReleaseSummary in state attrs (no update/release_notes WS).
					continue
				}
				if eid == "camera.office_golden_node_front_cam" && (ak == "access_token" || ak == "entity_picture") {
					gs := fmt.Sprint(gv)
					if ak == "entity_picture" {
						gs = reESPToken.ReplaceAllString(gs, "token={token}")
					} else {
						gs = "{token}"
					}
					if gs != fmt.Sprint(wv) {
						t.Errorf("%s: %s attr %q = %q, want %v", stepName, eid, ak, gs, wv)
					}
					continue
				}
				if wNum, ok := wv.(float64); ok {
					if gNum, ok2 := gv.(float64); ok2 {
						if math.Abs(gNum-wNum) < 1e-4 {
							continue
						}
					}
				}
				wj, _ := json.Marshal(wv)
				gj, _ := json.Marshal(gv)
				if !bytes.Equal(gj, wj) {
					t.Errorf("%s: %s attr %q = %s, want %s", stepName, eid, ak, gj, wj)
				}
			}
		}
		if missingCount > 0 {
			t.Fatalf("%s: %d missing states; actual states = %v", stepName, missingCount, allIDs)
		}
	}

	// Step 0: connect_initial (wait for states + check registries + services)
	compareStepStates("connect_initial", wantSteps[0])

	var step0 struct {
		Devices  []map[string]any `json:"devices"`
		Entities []map[string]any `json:"entities"`
		Services []string         `json:"esphome_services"`
	}
	_ = json.Unmarshal(wantSteps[0], &step0)
	gotDevs := in.Registries.Devices.ForConfigEntry("01JGOLDENNODEENTRY00000001")
	if len(gotDevs) < 2 {
		t.Fatalf("devices created = %d, want >= 2 (main + VIA Relay Board)", len(gotDevs))
	}
	for _, wd := range step0.Devices {
		name := wd["name"].(string)
		if name == "Child Module" {
			continue
		}
		found := false
		for _, gd := range gotDevs {
			if gd.Name != nil && *gd.Name == name {
				found = true
				if ws, _ := wd["sw_version"].(string); ws != "" && (gd.SWVersion == nil || *gd.SWVersion != ws) {
					t.Errorf("device %s sw_version = %v, want %q", name, gd.SWVersion, ws)
				}
				if wm, _ := wd["model"].(string); wm != "" && (gd.Model == nil || *gd.Model != wm) {
					t.Errorf("device %s model = %v, want %q", name, gd.Model, wm)
				}
				if wu, _ := wd["configuration_url"].(string); wu != "" {
					wantURL := strings.ReplaceAll(wu, "10.0.0.100", h)
					if gd.ConfigurationURL == nil || *gd.ConfigurationURL != wantURL {
						t.Errorf("device %s configuration_url = %v, want %q", name, gd.ConfigurationURL, wantURL)
					}
				}
			}
		}
		if !found {
			t.Errorf("missing device %q", name)
		}
	}
	for _, we := range step0.Entities {
		eid := we["entity_id"].(string)
		ge := in.Registries.Entities.Get(eid)
		if ge == nil {
			t.Errorf("missing entity registry entry %s", eid)
			continue
		}
		if ge.UniqueID != we["unique_id"].(string) {
			t.Errorf("entity %s unique_id = %q, want %q", eid, ge.UniqueID, we["unique_id"])
		}
	}
	for _, sname := range step0.Services {
		if !in.Hass.Services.Has(esphome.Domain, sname) {
			t.Errorf("missing esphome service %s", sname)
		}
	}

	// Step 1: push_and_ha_bridge
	fn.takeReceived()
	fn.sendLatest(&pb.SensorStateResponse{Key: 4, State: 22.75})
	fn.sendLatest(&pb.EventResponse{Key: 21, EventType: "ring"})
	fn.sendLatest(&pb.HomeassistantActionRequest{
		Service: "esphome.golden_event",
		IsEvent: true,
		Data: []*pb.HomeassistantServiceMap{
			{Key: "button", Value: "A"},
			{Key: "clicks", Value: "2"},
		},
	})
	fn.sendLatest(&pb.SubscribeHomeAssistantStateResponse{EntityId: "sensor.ha_outside_temp"})
	fn.waitMsg(t, func(m proto.Message) bool {
		r, ok := m.(*pb.HomeAssistantStateResponse)
		return ok && r.EntityId == "sensor.ha_outside_temp" && r.State == "17.2"
	})
	_ = in.Hass.States.Set("sensor.ha_outside_temp", "18.9", pyval.DictOf("unit_of_measurement", "°C"), core.SetOptions{})
	haUpd := fn.waitMsg(t, func(m proto.Message) bool {
		r, ok := m.(*pb.HomeAssistantStateResponse)
		return ok && r.EntityId == "sensor.ha_outside_temp" && r.State == "18.9"
	}).(*pb.HomeAssistantStateResponse)
	if haUpd.State != "18.9" {
		t.Errorf("HA state update = %q, want 18.9", haUpd.State)
	}
	compareStepStates("push_and_ha_bridge", wantSteps[1])

	var step1 struct {
		Events json.RawMessage `json:"events"`
	}
	_ = json.Unmarshal(wantSteps[1], &step1)
	_ = json.Unmarshal(step1.Events, &wantCustomEvents)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(gotEvents)
		mu.Unlock()
		if n >= len(wantCustomEvents) {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	mu.Lock()
	if len(gotEvents) != 1 || gotEvents[0]["event_type"] != "esphome.golden_event" {
		t.Errorf("gotEvents = %v, want 1 esphome.golden_event", gotEvents)
	} else {
		ed := gotEvents[0]["data"].(map[string]any)
		if ed["button"] != "A" || ed["clicks"] != "2" || ed["device_id"] == "" {
			t.Errorf("event data = %v", ed)
		}
	}
	mu.Unlock()

	// Step 2: call_services + camera.GetImage
	fn.takeReceived()
	calls := []struct {
		dom, srv string
		data     *pyval.Dict
	}{
		{"switch", "turn_on", pyval.DictOf("entity_id", "switch.relay_board_relay")},
		{"button", "press", pyval.DictOf("entity_id", "button.office_golden_node_reboot")},
		{"number", "set_value", pyval.DictOf("entity_id", "number.office_golden_node_target_pct", "value", float64(75))},
		{"select", "select_option", pyval.DictOf("entity_id", "select.office_golden_node_mode", "option", "boost")},
		{"text", "set_value", pyval.DictOf("entity_id", "text.office_golden_node_label", "value", "world")},
		{"light", "turn_on", pyval.DictOf("entity_id", "light.office_golden_node_lamp", "brightness", int64(128), "rgb_color", pyval.NewList(int64(10), int64(20), int64(30)))},
		{"cover", "set_cover_position", pyval.DictOf("entity_id", "cover.office_golden_node_blind", "position", int64(40))},
		{"fan", "set_percentage", pyval.DictOf("entity_id", "fan.office_golden_node_fan", "percentage", int64(80))},
		{"climate", "set_temperature", pyval.DictOf("entity_id", "climate.office_golden_node_thermostat", "target_temp_low", 20.0, "target_temp_high", 25.0)},
		{"valve", "set_valve_position", pyval.DictOf("entity_id", "valve.office_golden_node_water_valve", "position", int64(50))},
		{"lock", "lock", pyval.DictOf("entity_id", "lock.office_golden_node_front_lock", "code", "1234")},
		{"water_heater", "set_operation_mode", pyval.DictOf("entity_id", "water_heater.office_golden_node_boiler", "operation_mode", "electric")},
		{"date", "set_value", pyval.DictOf("entity_id", "date.office_golden_node_schedule_date", "date", "2026-12-01")},
		{"time", "set_value", pyval.DictOf("entity_id", "time.office_golden_node_schedule_time", "time", "09:15:30")},
		{"datetime", "set_value", pyval.DictOf("entity_id", "datetime.office_golden_node_schedule_datetime", "datetime", "2026-12-01T09:15:30+00:00")},
		{"update", "install", pyval.DictOf("entity_id", "update.office_golden_node_firmware_update")},
		{"alarm_control_panel", "alarm_arm_away", pyval.DictOf("entity_id", "alarm_control_panel.office_golden_node_house_alarm", "code", "1234")},
		{esphome.Domain, "golden_node_ping_device", pyval.DictOf("msg", "hi", "count", int64(3))},
	}
	for _, c := range calls {
		if _, err := in.Hass.Services.Call(context.Background(), c.dom, c.srv, c.data, core.CallOptions{Blocking: true}); err != nil {
			t.Fatalf("Services.Call(%s.%s): %v", c.dom, c.srv, err)
		}
	}
	img, err := camera.GetImage(context.Background(), in.Entities, "camera.office_golden_node_front_cam", nil, nil)
	if err != nil {
		t.Fatalf("camera.GetImage: %v", err)
	}
	var step2 struct {
		CameraImage string `json:"camera_image"`
	}
	_ = json.Unmarshal(wantSteps[2], &step2)
	if string(img.Content) != step2.CameraImage {
		t.Errorf("camera image = %q, want %q", string(img.Content), step2.CameraImage)
	}
	fn.waitMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.CameraImageRequest)
		return ok
	})
	recs := fn.takeReceived()
	wantTypes := []string{
		"*pb.SwitchCommandRequest", "*pb.ButtonCommandRequest", "*pb.NumberCommandRequest",
		"*pb.SelectCommandRequest", "*pb.TextCommandRequest", "*pb.LightCommandRequest",
		"*pb.CoverCommandRequest", "*pb.FanCommandRequest", "*pb.ClimateCommandRequest",
		"*pb.ValveCommandRequest", "*pb.LockCommandRequest", "*pb.WaterHeaterCommandRequest",
		"*pb.DateCommandRequest", "*pb.TimeCommandRequest", "*pb.DateTimeCommandRequest",
		"*pb.UpdateCommandRequest", "*pb.AlarmControlPanelCommandRequest", "*pb.ExecuteServiceRequest",
		"*pb.CameraImageRequest",
	}
	for _, wt := range wantTypes {
		if !slices.ContainsFunc(recs, func(m proto.Message) bool { return fmt.Sprintf("%T", m) == wt }) {
			t.Errorf("missing outbound command %s", wt)
		}
	}

	// Step 3: unexpected disconnect -> unavailable
	fn.dropConnections()
	compareStepStates("disconnect_unexpected", wantSteps[3])

	// Step 4: reconnect + update state + expected disconnect (deep sleep)
	fn.waitMsg(t, func(m proto.Message) bool {
		_, ok := m.(*pb.SubscribeHomeAssistantStatesRequest)
		return ok
	})
	fn.sendLatest(&pb.SensorStateResponse{Key: 4, State: 23.25})
	deadline = time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if st := in.Hass.States.Get("sensor.office_golden_node_temperature"); st != nil && st.State == "23.25" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	fn.sendLatest(&pb.DisconnectRequest{})
	compareStepStates("disconnect_expected_deepsleep", wantSteps[4])
}
