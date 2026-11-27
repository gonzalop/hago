package bootstrap

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/components/zwavejs"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
)

// zwaveFakeServer is an in-process zwave-js-server WebSocket mock for bootstrap
// golden and exit-check tests.
type zwaveFakeServer struct {
	t      *testing.T
	srv    *httptest.Server
	homeID uint32

	mu         sync.Mutex
	controller map[string]any
	nodes      []map[string]any
	conns      []*websocket.Conn
	commands   []map[string]any
	cmdCh      chan map[string]any
	onCommand  func(cmd map[string]any) (any, bool)
	rejectNew  bool
}

func newZWaveFakeServer(t *testing.T, homeID uint32, controller map[string]any, nodes ...map[string]any) *zwaveFakeServer {
	t.Helper()
	fs := &zwaveFakeServer{
		t:          t,
		homeID:     homeID,
		controller: controller,
		nodes:      nodes,
		cmdCh:      make(chan map[string]any, 128),
	}
	fs.srv = httptest.NewServer(http.HandlerFunc(fs.handleWS))
	t.Cleanup(func() {
		fs.dropConnections()
		fs.srv.Close()
	})
	return fs
}

func (fs *zwaveFakeServer) wsURL() string {
	return "ws" + strings.TrimPrefix(fs.srv.URL, "http")
}

func (fs *zwaveFakeServer) setRejecting(v bool) {
	fs.mu.Lock()
	fs.rejectNew = v
	fs.mu.Unlock()
}

func (fs *zwaveFakeServer) dropConnections() {
	fs.mu.Lock()
	conns := fs.conns
	fs.conns = nil
	fs.mu.Unlock()
	for _, c := range conns {
		_ = c.Close(websocket.StatusNormalClosure, "dropped")
	}
}

func (fs *zwaveFakeServer) takeCommands() []map[string]any {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	out := append([]map[string]any(nil), fs.commands...)
	fs.commands = nil
	return out
}

func (fs *zwaveFakeServer) sendEvent(ev map[string]any) {
	msg, _ := json.Marshal(map[string]any{
		"type":  "event",
		"event": ev,
	})
	fs.mu.Lock()
	conns := append([]*websocket.Conn(nil), fs.conns...)
	fs.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for _, c := range conns {
		_ = c.Write(ctx, websocket.MessageText, msg)
	}
}

func (fs *zwaveFakeServer) waitCommand(t *testing.T, pred func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.After(4 * time.Second)
	for {
		select {
		case cmd := <-fs.cmdCh:
			if pred(cmd) {
				return cmd
			}
		case <-deadline:
			t.Fatal("timed out waiting for Z-Wave JS command")
			return nil
		}
	}
}

func (fs *zwaveFakeServer) handleWS(w http.ResponseWriter, r *http.Request) {
	fs.mu.Lock()
	rej := fs.rejectNew
	fs.mu.Unlock()
	if rej {
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	c.SetReadLimit(16 << 20)
	fs.mu.Lock()
	fs.conns = append(fs.conns, c)
	fs.mu.Unlock()
	defer func() {
		fs.mu.Lock()
		for i, cc := range fs.conns {
			if cc == c {
				fs.conns = append(fs.conns[:i], fs.conns[i+1:]...)
				break
			}
		}
		fs.mu.Unlock()
		_ = c.CloseNow()
	}()

	ctx := r.Context()
	verMsg, _ := json.Marshal(map[string]any{
		"type":             "version",
		"driverVersion":    "15.0.0",
		"serverVersion":    "3.0.0",
		"homeId":           fs.homeID,
		"minSchemaVersion": 0,
		"maxSchemaVersion": client.DefaultMaxSchemaVersion,
	})
	if err := c.Write(ctx, websocket.MessageText, verMsg); err != nil {
		return
	}

	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		var req map[string]any
		if err := json.Unmarshal(data, &req); err != nil {
			continue
		}
		msgID, _ := req["messageId"].(string)
		cmd, _ := req["command"].(string)

		switch cmd {
		case "set_api_schema":
			fs.writeResult(ctx, c, msgID, map[string]any{})
		case "start_listening":
			fs.mu.Lock()
			ctrl := fs.controller
			nodes := fs.nodes
			fs.mu.Unlock()
			state := map[string]any{
				"driver": map[string]any{
					"logConfig": map[string]any{
						"enabled": false,
						"level":   "info",
					},
					"statisticsEnabled": false,
				},
				"controller": ctrl,
				"nodes":      nodes,
			}
			fs.writeResult(ctx, c, msgID, map[string]any{"state": state})
		case "controller.get_available_firmware_updates":
			fs.writeResult(ctx, c, msgID, map[string]any{"updates": []any{}})
		case "node.has_device_config_changed":
			fs.writeResult(ctx, c, msgID, map[string]any{"changed": false})
		case "driver.get_log_config":
			fs.writeResult(ctx, c, msgID, map[string]any{
				"config": map[string]any{"enabled": false, "level": "info"},
			})
		default:
			recorded := make(map[string]any, len(req))
			for k, v := range req {
				if k == "messageId" {
					continue
				}
				recorded[k] = v
			}
			fs.mu.Lock()
			fs.commands = append(fs.commands, recorded)
			cb := fs.onCommand
			fs.mu.Unlock()
			select {
			case fs.cmdCh <- recorded:
			default:
			}
			if cb != nil {
				if res, ok := cb(recorded); ok {
					fs.writeResult(ctx, c, msgID, res)
					continue
				}
			}
			switch cmd {
			case "node.ping":
				fs.writeResult(ctx, c, msgID, map[string]any{"responded": true})
			case "controller.get_state":
				fs.mu.Lock()
				ctrl := fs.controller
				fs.mu.Unlock()
				fs.writeResult(ctx, c, msgID, map[string]any{"state": ctrl})
			default:
				fs.writeResult(ctx, c, msgID, map[string]any{
					"result": map[string]any{"success": true, "status": 255},
				})
			}
		}
	}
}

func (fs *zwaveFakeServer) writeResult(ctx context.Context, c *websocket.Conn, msgID string, res any) {
	b, _ := json.Marshal(map[string]any{
		"type":      "result",
		"messageId": msgID,
		"success":   true,
		"result":    res,
	})
	_ = c.Write(ctx, websocket.MessageText, b)
}

func zwaveFlowHTTP(t *testing.T, base, token, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, base+"/api/config/config_entries/"+path, rdr)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out
}

type zwaveGoldenFile struct {
	HomeID   uint32                `json:"home_id"`
	Flows    []zwaveGoldenFlowCase `json:"flows"`
	Fixtures []zwaveGoldenFixCase  `json:"fixtures"`
}

type zwaveGoldenFlowCase struct {
	Name  string `json:"name"`
	Steps []struct {
		Step   string         `json:"step"`
		Status int            `json:"status"`
		Body   map[string]any `json:"body"`
	} `json:"steps"`
}

type zwaveGoldenFixCase struct {
	Name                string                   `json:"name"`
	Fixture             string                   `json:"fixture"`
	ControllerState     map[string]any           `json:"controller_state"`
	ControllerNodeState map[string]any           `json:"controller_node_state"`
	NodeState           map[string]any           `json:"node_state"`
	Devices             []zwaveGoldenDevice      `json:"devices"`
	Entities            []zwaveGoldenEntity      `json:"entities"`
	States              []zwaveGoldenState       `json:"states"`
	ServiceCalls        []zwaveGoldenServiceCall `json:"service_calls"`
}

type zwaveGoldenDevice struct {
	Identifiers  [][]string `json:"identifiers"`
	Manufacturer *string    `json:"manufacturer"`
	Model        *string    `json:"model"`
	SWVersion    *string    `json:"sw_version"`
	HWVersion    *string    `json:"hw_version"`
	Name         *string    `json:"name"`
	ViaDevice    [][]string `json:"via_device"`
}

type zwaveGoldenEntity struct {
	UniqueID            string  `json:"unique_id"`
	Domain              string  `json:"domain"`
	EntityID            string  `json:"entity_id"`
	OriginalName        *string `json:"original_name"`
	EntityCategory      *string `json:"entity_category"`
	OriginalDeviceClass *string `json:"original_device_class"`
	DisabledBy          *string `json:"disabled_by"`
}

type zwaveGoldenState struct {
	UniqueID   string         `json:"unique_id"`
	EntityID   string         `json:"entity_id"`
	Domain     string         `json:"domain"`
	State      string         `json:"state"`
	Attributes map[string]any `json:"attributes"`
}

type zwaveGoldenServiceCall struct {
	Domain   string           `json:"domain"`
	Service  string           `json:"service"`
	UniqueID string           `json:"unique_id"`
	Data     map[string]any   `json:"data"`
	Commands []map[string]any `json:"commands"`
}

func TestGoldenZWaveJS(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("../../testdata/golden/zwave_js/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	var golden zwaveGoldenFile
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatal(err)
	}

	t.Run("flows", func(t *testing.T) {
		testGoldenZWaveJSFlows(t, golden)
	})

	for _, fx := range golden.Fixtures {
		t.Run("fixture/"+fx.Name, func(t *testing.T) {
			testGoldenZWaveJSFixture(t, golden.HomeID, fx)
		})
	}
}

func testGoldenZWaveJSFlows(t *testing.T, golden zwaveGoldenFile) {
	ctrl := map[string]any{"homeId": golden.HomeID, "ownNodeId": 1}
	srv1 := newZWaveFakeServer(t, golden.HomeID, ctrl)
	srvOther := newZWaveFakeServer(t, 999999999, map[string]any{"homeId": 999999999, "ownNodeId": 1})

	// 1. user_manual
	t.Run("user_manual", func(t *testing.T) {
		d, base := httpInstance(t, wsStorageKeys, "")
		_ = d
		token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
		wantSteps := golden.Flows[0].Steps

		st, r0 := zwaveFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": zwavejs.Domain})
		checkZWaveFlowStep(t, "init", wantSteps[0].Status, wantSteps[0].Body, st, r0)
		fid := r0["flow_id"].(string)

		st, rBad := zwaveFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"url": "http://127.0.0.1:3000"})
		checkZWaveFlowStep(t, "invalid_ws_url", wantSteps[1].Status, wantSteps[1].Body, st, rBad)

		st, rConn := zwaveFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"url": "ws://127.0.0.1:1"})
		checkZWaveFlowStep(t, "cannot_connect", wantSteps[2].Status, wantSteps[2].Body, st, rConn)

		st, rOK := zwaveFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"url": srv1.wsURL()})
		checkZWaveFlowStep(t, "success", wantSteps[3].Status, wantSteps[3].Body, st, rOK)

		_, rDup0 := zwaveFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": zwavejs.Domain})
		fid2 := rDup0["flow_id"].(string)
		st, rDup1 := zwaveFlowHTTP(t, base, token, "POST", "flow/"+fid2, map[string]any{"url": srv1.wsURL()})
		checkZWaveFlowStep(t, "already_configured", wantSteps[4].Status, wantSteps[4].Body, st, rDup1)
	})

	// 2. zeroconf
	t.Run("zeroconf", func(t *testing.T) {
		d, base := httpInstance(t, wsStorageKeys, "")
		token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
		wantSteps := golden.Flows[1].Steps

		u := strings.TrimPrefix(srv1.wsURL(), "ws://")
		host, portStr, _ := strings.Cut(u, ":")
		port, _ := strconv.Atoi(portStr)
		res, err := d.in.ConfigEntries.InitFlow(zwavejs.Domain, pyval.DictOf("source", "zeroconf"), pyval.DictOf(
			"host", host,
			"port", int64(port),
			"hostname", "zwavejs.local.",
			"type", "_zwave-js-server._tcp.local.",
			"name", "zwavejs._zwave-js-server._tcp.local.",
			"properties", pyval.DictOf("homeId", strconv.FormatUint(uint64(golden.HomeID), 10)),
		))
		if err != nil {
			t.Fatal(err)
		}
		got0 := flowResultToMap(res)
		checkZWaveFlowStep(t, "zeroconf_init", wantSteps[0].Status, wantSteps[0].Body, 200, got0)

		st, r1 := zwaveFlowHTTP(t, base, token, "POST", "flow/"+res.FlowID, map[string]any{})
		checkZWaveFlowStep(t, "zeroconf_confirm", wantSteps[1].Status, wantSteps[1].Body, st, r1)
	})

	// 3. reconfigure
	t.Run("reconfigure", func(t *testing.T) {
		d, base := httpInstance(t, wsStorageKeys, "")
		token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
		wantSteps := golden.Flows[2].Steps

		// Seed initial entry.
		_, r0 := zwaveFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": zwavejs.Domain})
		_, r1 := zwaveFlowHTTP(t, base, token, "POST", "flow/"+r0["flow_id"].(string), map[string]any{"url": srv1.wsURL()})
		entryID := r1["result"].(map[string]any)["entry_id"].(string)

		// Start reconfigure -> different_device.
		rec0, err := d.in.ConfigEntries.InitFlow(zwavejs.Domain, pyval.DictOf(
			"source", "reconfigure",
			"entry_id", entryID,
		), nil)
		if err != nil {
			t.Fatal(err)
		}
		checkZWaveFlowStep(t, "reconfigure_init", wantSteps[0].Status, wantSteps[0].Body, 200, flowResultToMap(rec0))

		st, rDiff := zwaveFlowHTTP(t, base, token, "POST", "flow/"+rec0.FlowID, map[string]any{"url": srvOther.wsURL()})
		checkZWaveFlowStep(t, "different_device", wantSteps[1].Status, wantSteps[1].Body, st, rDiff)

		// Start reconfigure -> success.
		rec1, err := d.in.ConfigEntries.InitFlow(zwavejs.Domain, pyval.DictOf(
			"source", "reconfigure",
			"entry_id", entryID,
		), nil)
		if err != nil {
			t.Fatal(err)
		}
		st, rOK := zwaveFlowHTTP(t, base, token, "POST", "flow/"+rec1.FlowID, map[string]any{"url": srv1.wsURL()})
		checkZWaveFlowStep(t, "reconfigure_success", wantSteps[2].Status, wantSteps[2].Body, st, rOK)
	})
}

func flowResultToMap(r *flow.Result) map[string]any {
	m := map[string]any{
		"type":    string(r.Type),
		"handler": r.Handler,
		"flow_id": r.FlowID,
	}
	if r.StepID != "" {
		m["step_id"] = r.StepID
	}
	if r.Reason != "" {
		m["reason"] = r.Reason
	}
	if r.Title != nil && *r.Title != "" {
		m["title"] = *r.Title
	}
	if r.Errors != nil && r.Errors.Len() > 0 {
		errs := make(map[string]any, r.Errors.Len())
		for i := range r.Errors.Len() {
			k, v := r.Errors.At(i)
			if ks, ok := k.(string); ok {
				errs[ks] = v
			}
		}
		m["errors"] = errs
	}
	return m
}

func checkZWaveFlowStep(t *testing.T, name string, wantStatus int, wantBody map[string]any, gotStatus int, gotBody map[string]any) {
	t.Helper()
	if gotStatus != wantStatus {
		t.Fatalf("%s: status = %d, want %d (body=%v)", name, gotStatus, wantStatus, gotBody)
	}
	for _, k := range []string{"type", "handler", "step_id", "reason", "title"} {
		if wantBody[k] != nil && gotBody[k] != wantBody[k] {
			t.Errorf("%s: %s = %v, want %v", name, k, gotBody[k], wantBody[k])
		}
	}
	if wantErrs, ok := wantBody["errors"].(map[string]any); ok && len(wantErrs) > 0 {
		gotErrs, _ := gotBody["errors"].(map[string]any)
		for k, v := range wantErrs {
			if gotErrs[k] != v {
				t.Errorf("%s: errors[%s] = %v, want %v", name, k, gotErrs[k], v)
			}
		}
	}
}

func testGoldenZWaveJSFixture(t *testing.T, homeID uint32, fx zwaveGoldenFixCase) {
	ctrlObj, _ := fx.ControllerState["controller"].(map[string]any)
	srv := newZWaveFakeServer(t, homeID, ctrlObj, fx.ControllerNodeState, fx.NodeState)

	d, base := httpInstance(t, wsStorageKeys, "")
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")

	_, r0 := zwaveFlowHTTP(t, base, token, "POST", "flow", map[string]any{"handler": zwavejs.Domain})
	fid := r0["flow_id"].(string)
	st, r1 := zwaveFlowHTTP(t, base, token, "POST", "flow/"+fid, map[string]any{"url": srv.wsURL()})
	if st != 200 || r1["type"] != "create_entry" {
		t.Fatalf("setup flow failed: status=%d body=%v", st, r1)
	}
	entryID := r1["result"].(map[string]any)["entry_id"].(string)

	// Wait for entry to load and entities to register.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		e := in.ConfigEntries.Entry(entryID)
		if e != nil {
			es, _ := e.State()
			if es == configentries.Loaded && len(in.Registries.Entities.ForConfigEntry(entryID)) >= len(fx.Entities) {
				break
			}
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 1. Device registry parity.
	gotDevs := in.Registries.Devices.ForConfigEntry(entryID)
	gotDevByID := map[string][][]string{}
	gotDevMap := map[string]zwaveGoldenDevice{}
	for _, dev := range gotDevs {
		idents := make([][]string, 0, len(dev.Identifiers))
		for _, id := range dev.Identifiers {
			if len(id) >= 2 {
				idents = append(idents, []string{id[0], id[1]})
			}
		}
		slices.SortFunc(idents, func(a, b []string) int {
			if a[0] != b[0] {
				return strings.Compare(a[0], b[0])
			}
			return strings.Compare(a[1], b[1])
		})
		gotDevByID[dev.ID] = idents
	}
	for _, dev := range gotDevs {
		idents := gotDevByID[dev.ID]
		var via [][]string
		if dev.ViaDeviceID != nil {
			via = gotDevByID[*dev.ViaDeviceID]
		}
		key := fmt.Sprint(idents)
		gotDevMap[key] = zwaveGoldenDevice{
			Identifiers:  idents,
			Manufacturer: dev.Manufacturer,
			Model:        dev.Model,
			SWVersion:    dev.SWVersion,
			HWVersion:    dev.HWVersion,
			Name:         dev.Name,
			ViaDevice:    via,
		}
	}
	for _, want := range fx.Devices {
		key := fmt.Sprint(want.Identifiers)
		got, ok := gotDevMap[key]
		if !ok {
			t.Errorf("missing device %v", want.Identifiers)
			continue
		}
		if strPtr(got.Manufacturer) != strPtr(want.Manufacturer) {
			t.Errorf("device %v manufacturer = %q, want %q", want.Identifiers, strPtr(got.Manufacturer), strPtr(want.Manufacturer))
		}
		if strPtr(got.Model) != strPtr(want.Model) {
			t.Errorf("device %v model = %q, want %q", want.Identifiers, strPtr(got.Model), strPtr(want.Model))
		}
		if strPtr(got.SWVersion) != strPtr(want.SWVersion) {
			t.Errorf("device %v sw_version = %q, want %q", want.Identifiers, strPtr(got.SWVersion), strPtr(want.SWVersion))
		}
		if fmt.Sprint(got.ViaDevice) != fmt.Sprint(want.ViaDevice) {
			t.Errorf("device %v via_device = %v, want %v", want.Identifiers, got.ViaDevice, want.ViaDevice)
		}
	}

	// 2. Entity registry parity (unique_id + domain + disabled_by + entity_category).
	gotEnts := in.Registries.Entities.ForConfigEntry(entryID)
	gotByKey := map[string]string{} // domain|unique_id -> entity_id
	gotDisabled := map[string]bool{}
	gotCat := map[string]string{}
	for _, e := range gotEnts {
		k := e.Domain() + "|" + e.UniqueID
		gotByKey[k] = e.EntityID
		gotDisabled[k] = e.DisabledBy != nil
		if e.EntityCategory != nil {
			gotCat[k] = *e.EntityCategory
		}
	}
	wantKeys := map[string]bool{}
	for _, want := range fx.Entities {
		k := want.Domain + "|" + want.UniqueID
		wantKeys[k] = true
		if _, ok := gotByKey[k]; !ok {
			t.Errorf("missing entity %s (ha entity_id=%s)", k, want.EntityID)
			continue
		}
		wantDis := want.DisabledBy != nil
		if gotDisabled[k] != wantDis {
			t.Errorf("entity %s disabled = %v, want %v", k, gotDisabled[k], wantDis)
		}
		if gotCat[k] != strPtr(want.EntityCategory) {
			t.Errorf("entity %s entity_category = %q, want %q", k, gotCat[k], strPtr(want.EntityCategory))
		}
	}
	for k := range gotByKey {
		if !wantKeys[k] {
			t.Errorf("unexpected extra entity %s", k)
		}
	}

	// 3. Initial states parity for enabled entities.
	for _, ws := range fx.States {
		k := ws.Domain + "|" + ws.UniqueID
		eid, ok := gotByKey[k]
		if !ok {
			continue
		}
		st := in.Hass.States.Get(eid)
		if st == nil {
			t.Errorf("missing state for %s (%s)", eid, ws.UniqueID)
			continue
		}
		if !zwaveStateEqual(st.State, ws.State) {
			t.Errorf("state[%s] (%s) = %q, want %q", ws.UniqueID, eid, st.State, ws.State)
		}
		// Check key platform attributes when present in golden.
		for _, attr := range []string{"device_class", "unit_of_measurement", "hvac_modes", "supported_color_modes"} {
			wantV, hasWant := ws.Attributes[attr]
			if !hasWant {
				continue
			}
			gotV, hasGot := st.Attributes.Get(attr)
			if !hasGot {
				t.Errorf("attr %s[%s] missing, want %v", attr, ws.UniqueID, wantV)
				continue
			}
			if !zwaveAttrEqual(gotV, wantV) {
				t.Errorf("attr %s[%s] = %#v, want %#v", attr, ws.UniqueID, gotV, wantV)
			}
		}
	}

	// 4. Service calls parity (check exact zwave-js-server WS command emitted).
	for _, sc := range fx.ServiceCalls {
		k := sc.Domain + "|" + sc.UniqueID
		eid, ok := gotByKey[k]
		if !ok {
			t.Errorf("service call %s.%s: entity %s not found", sc.Domain, sc.Service, k)
			continue
		}
		srv.takeCommands()
		data := pyval.NewDict()
		_ = data.Set("entity_id", eid)
		for dk, dv := range sc.Data {
			_ = data.Set(dk, pyvalFromJSON(dv))
		}
		if _, err := in.Hass.Services.Call(context.Background(), sc.Domain, sc.Service, data, core.CallOptions{Blocking: true}); err != nil {
			t.Errorf("service call %s.%s(%s) error: %v", sc.Domain, sc.Service, eid, err)
			continue
		}
		var gotCmds []map[string]any
		cmdDeadline := time.Now().Add(500 * time.Millisecond)
		for time.Now().Before(cmdDeadline) {
			gotCmds = append(gotCmds, srv.takeCommands()...)
			if len(gotCmds) >= len(sc.Commands) {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if len(gotCmds) != len(sc.Commands) {
			t.Errorf("service %s.%s(%s): sent %d commands (%v), want %d (%v)", sc.Domain, sc.Service, eid, len(gotCmds), gotCmds, len(sc.Commands), sc.Commands)
			continue
		}
		for i, wantCmd := range sc.Commands {
			gotCmd := gotCmds[i]
			for _, field := range []string{"command", "nodeId", "valueId", "value", "commandClass", "methodName", "args"} {
				if wantCmd[field] == nil {
					continue
				}
				if !zwaveJSONEqual(gotCmd[field], wantCmd[field]) {
					t.Errorf("service %s.%s cmd[%d].%s = %v, want %v", sc.Domain, sc.Service, i, field, gotCmd[field], wantCmd[field])
				}
			}
		}
	}
}

func strPtr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func zwaveStateEqual(got, want string) bool {
	if got == want {
		return true
	}
	gf, gerr := strconv.ParseFloat(got, 64)
	wf, werr := strconv.ParseFloat(want, 64)
	if gerr == nil && werr == nil {
		return math.Abs(gf-wf) < 1e-3
	}
	return false
}

func zwaveAttrEqual(got any, want any) bool {
	switch x := got.(type) {
	case *pyval.List:
		got = x.Items
	case *pyval.Set:
		got = x.Items
	}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if bytes.Equal(gb, wb) {
		return true
	}
	// Compare string slices order-insensitively (e.g. supported_color_modes, hvac_modes).
	var gs, ws []string
	if json.Unmarshal(gb, &gs) == nil && json.Unmarshal(wb, &ws) == nil {
		slices.Sort(gs)
		slices.Sort(ws)
		return slices.Equal(gs, ws)
	}
	return false
}

func zwaveJSONEqual(got, want any) bool {
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	return bytes.Equal(gb, wb)
}

func pyvalFromJSON(v any) any {
	switch x := v.(type) {
	case float64:
		if x == math.Trunc(x) {
			return int64(x)
		}
		return x
	default:
		return x
	}
}
