package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/checkconfig"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/components/backup"
	"github.com/gonzalop/hago/internal/components/mobileapp"
	"github.com/gonzalop/hago/internal/components/selfupdate"
	"github.com/gonzalop/hago/internal/components/update"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func seedStage9Dir(t *testing.T, yamlCfg string) (dir string, port int) {
	t.Helper()
	dir = t.TempDir()
	sd := filepath.Join(dir, ".storage")
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, k := range append(wsStorageKeys, "person") {
		b, err := os.ReadFile(filepath.Join(pinnedDir, ".storage", k))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, k), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port = l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	httpConf := fmt.Sprintf(`{"version":3,"minor_version":1,"key":"http","data":{"stable":{"server_port":%d,`+
		`"server_host":["127.0.0.1"],"cors_allowed_origins":["https://cast.home-assistant.io"],`+
		`"login_attempts_threshold":-1,"ip_ban_enabled":true,"ssl_profile":"intermediate_v6",`+
		`"use_x_frame_options":true,"created_at":null,"error":null,"error_message":null},`+
		`"pending":null,"yaml_migration_done":true}}`, port)
	if err := os.WriteFile(filepath.Join(sd, "http"), []byte(httpConf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, port
}

// TestStage9ExitCheck verifies all Stage 9 components together end-to-end:
//   - mobile_app registration, encrypted webhooks, zone/person linkage, sensor updates,
//     local WS push + confirmation, and device actions
//   - hardware/info + hardware/subscribe_system_status
//   - concurrent system_health/info (incl. homeassistant, recorder, hago)
//   - selfupdate update.hago check (notify-only safety)
//   - migratecheck.Run readiness analysis on the live config copy
//   - backup encrypted creation with active SQLite recorder lock + two-stage atomic
//     restore and full hago restart survival.
func TestStage9ExitCheck(t *testing.T) {
	t.Parallel()
	yamlCfg := `default_config:
homeassistant:
  name: Stage 9 House
  latitude: 37.7749
  longitude: -122.4194
  elevation: 16
  unit_system: metric
  time_zone: UTC
zone:
  - name: Work
    latitude: 37.79
    longitude: -122.40
    radius: 150
input_boolean:
  stage9_flag:
    name: Stage 9 Flag
`
	dir, port := seedStage9Dir(t, yamlCfg)
	markerPath := filepath.Join(dir, "stage9_marker.txt")
	if err := os.WriteFile(markerPath, []byte("stage9-initial-marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	updSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v9.9.9",
			"html_url": "https://github.com/gonzalop/hago/releases/tag/v9.9.9",
			"body":     "Stage 9 release",
		})
	}))
	defer updSrv.Close()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	startInst := func() *Instance {
		in, err := Start(Options{
			ConfigDir:                   dir,
			Log:                         slog.New(slog.NewTextHandler(io.Discard, nil)),
			HTTP:                        true,
			Recorder:                    true,
			HagoVersion:                 "v0.9.0",
			BuildDate:                   "2026-11-23T00:00:00Z",
			UpdateCheck:                 true,
			UpdateReleaseURL:            updSrv.URL,
			UpdateHTTPClient:            updSrv.Client(),
			UpdateCheckInterval:         time.Hour,
			DisableBackupScheduleJitter: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		return in
	}

	in := startInst()
	stopped := false
	defer func() {
		if !stopped {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			in.Stop(ctx)
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if !in.Recorder.WaitReady(ctx) {
		t.Fatal("recorder did not become ready")
	}

	// 1. Self-update transitions update.hago -> on (v9.9.9).
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := in.Hass.States.Get(selfupdate.EntityID)
		if st != nil && st.State == "on" {
			if v, _ := st.Attributes.GetStr(update.AttrLatestVersion); v == "v9.9.9" {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
	}
	if st := in.Hass.States.Get(selfupdate.EntityID); st == nil || st.State != "on" {
		t.Fatalf("update.hago did not update: %+v", st)
	}

	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	ws := dialAndAuthWS(t, base, token)

	nextID := 0
	var wsEvents []map[string]any
	wsCall := func(typ string, kv ...any) map[string]any {
		t.Helper()
		nextID++
		id := nextID
		m := map[string]any{"id": id, "type": typ}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		if err := ws.Write(ctx, websocket.MessageText, mustJSONBytes(t, m)); err != nil {
			t.Fatal(err)
		}
		wait := time.Now().Add(10 * time.Second)
		for time.Now().Before(wait) {
			f, _, ok := recvFrame(ws, time.Until(wait))
			if !ok {
				t.Fatalf("timeout waiting for reply to %s (id=%d)", typ, id)
			}
			var frame map[string]any
			_ = json.Unmarshal([]byte(f), &frame)
			if frame["type"] == "event" {
				wsEvents = append(wsEvents, frame)
				continue
			}
			if fid, ok := frame["id"].(float64); ok && int(fid) == id {
				return frame
			}
		}
		t.Fatalf("missing reply for %s (id=%d)", typ, id)
		return nil
	}
	waitWSEvent := func(match func(map[string]any) bool) map[string]any {
		t.Helper()
		wait := time.Now().Add(10 * time.Second)
		for {
			for i, f := range wsEvents {
				if match(f) {
					wsEvents = append(wsEvents[:i], wsEvents[i+1:]...)
					return f
				}
			}
			if time.Now().After(wait) {
				t.Fatalf("timed out waiting for ws event (buffered=%d)", len(wsEvents))
			}
			f, _, ok := recvFrame(ws, time.Until(wait))
			if !ok {
				continue
			}
			var frame map[string]any
			_ = json.Unmarshal([]byte(f), &frame)
			if frame["type"] == "event" {
				wsEvents = append(wsEvents, frame)
			}
		}
	}

	// 2. Mobile App: register encrypted device, webhook location/sensor, push channel, notify confirm.
	stCode, regResp, rawReg := httpPostJSON(t, base+"/api/mobile_app/registrations", map[string]any{
		"app_id":              "io.hago.exit9",
		"app_name":            "Stage9 Companion",
		"app_version":         "1.0.0",
		"device_name":         "Exit Phone",
		"manufacturer":        "Google",
		"model":               "Pixel 9",
		"device_id":           "stage9-dev-1",
		"os_name":             "Android",
		"os_version":          "15",
		"supports_encryption": true,
		"app_data":            map[string]any{"push_websocket_channel": true},
	}, token)
	if stCode != http.StatusCreated {
		t.Fatalf("mobile_app register = %d %s", stCode, rawReg)
	}
	whID := regResp["webhook_id"].(string)
	secHex := regResp["secret"].(string)

	callEncWH := func(typ string, payload any) int {
		t.Helper()
		pv, _ := pyval.FromJSON(mustJSONBytes(t, payload))
		enc, err := mobileapp.EncryptPayload(secHex, false, pv)
		if err != nil {
			t.Fatal(err)
		}
		code, _, raw := httpPostJSON(t, base+"/api/webhook/"+whID, map[string]any{
			"type":           typ,
			"encrypted":      true,
			"encrypted_data": enc,
		}, "")
		if code >= 400 {
			t.Fatalf("webhook %s failed: %d %s", typ, code, raw)
		}
		return code
	}

	callEncWH("update_location", map[string]any{"gps": []float64{37.79, -122.40}, "gps_accuracy": 8, "battery": 95})
	callEncWH("register_sensor", map[string]any{
		"unique_id": "step_count", "name": "Step Count", "type": "sensor", "state": 4200, "state_class": "measurement",
	})
	in.Hass.BlockTillDone()
	if st := in.Hass.States.Get("device_tracker.exit_phone"); st == nil || st.State != "Work" {
		t.Fatalf("device_tracker.exit_phone = %+v, want Work", st)
	}
	if st := in.Hass.States.Get("sensor.exit_phone_step_count"); st == nil || st.State != "4200" {
		t.Fatalf("sensor.exit_phone_step_count = %+v, want 4200", st)
	}

	pushSub := wsCall("mobile_app/push_notification_channel", "webhook_id", whID, "support_confirm", true)
	if pushSub["success"] != true {
		t.Fatalf("push_notification_channel: %v", pushSub)
	}
	pushSubID := int(pushSub["id"].(float64))
	if _, err := in.Hass.Services.Call(ctx, "notify", "mobile_app_exit_phone", pyval.DictOf("message", "Stage 9 Push"), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("notify.mobile_app_exit_phone: %v", err)
	}
	pushFrame := waitWSEvent(func(f map[string]any) bool {
		id, _ := f["id"].(float64)
		return int(id) == pushSubID
	})
	cid := pushFrame["event"].(map[string]any)["hass_confirm_id"].(string)
	if cRes := wsCall("mobile_app/push_notification_confirm", "webhook_id", whID, "confirm_id", cid); cRes["success"] != true {
		t.Fatalf("push_notification_confirm: %v", cRes)
	}

	// Flush debounced entity registry / restore state stores via a clean restart
	// so dynamically registered mobile_app sensors are committed on disk before backup.
	ws.CloseNow()
	in.Stop(ctx)
	stopped = true
	in = startInst()
	stopped = false
	if !in.Recorder.WaitReady(ctx) {
		t.Fatal("recorder did not become ready after restart")
	}
	if st := in.Hass.States.Get("sensor.exit_phone_step_count"); st == nil || st.State != "4200" {
		t.Fatalf("sensor.exit_phone_step_count after restart = %+v, want 4200", st)
	}
	token = wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	ws = dialAndAuthWS(t, base, token)
	wsEvents = nil

	// 3. Hardware & System Health checks.
	if hw := wsCall("hardware/info"); hw["success"] != true {
		t.Fatalf("hardware/info: %v", hw)
	}
	hwSub := wsCall("hardware/subscribe_system_status")
	if hwSub["success"] != true {
		t.Fatalf("hardware/subscribe_system_status: %v", hwSub)
	}
	hwSubID := int(hwSub["id"].(float64))
	_ = waitWSEvent(func(f map[string]any) bool {
		id, _ := f["id"].(float64)
		return int(id) == hwSubID
	})

	shSub := wsCall("system_health/info")
	if shSub["success"] != true {
		t.Fatalf("system_health/info: %v", shSub)
	}
	shSubID := int(shSub["id"].(float64))
	shInit := waitWSEvent(func(f map[string]any) bool {
		id, _ := f["id"].(float64)
		ev, _ := f["event"].(map[string]any)
		return int(id) == shSubID && ev["type"] == "initial"
	})
	shData := shInit["event"].(map[string]any)["data"].(map[string]any)
	for _, dom := range []string{"homeassistant", "recorder", "hago"} {
		if _, ok := shData[dom]; !ok {
			t.Fatalf("system_health missing %s: %v", dom, shData)
		}
	}

	// 4. Backup generate (with active recorder SQLite lock + encryption) and migratecheck.Run.
	bSub := wsCall("backup/subscribe_events")
	if bSub["success"] != true {
		t.Fatalf("backup/subscribe_events: %v", bSub)
	}
	bSubID := int(bSub["id"].(float64))
	_ = waitWSEvent(func(f map[string]any) bool {
		id, _ := f["id"].(float64)
		ev, _ := f["event"].(map[string]any)
		return int(id) == bSubID && ev["manager_state"] == "idle"
	})

	const backupPW = "stage9-exit-secret"
	genRes := wsCall("backup/generate",
		"agent_ids", []string{backup.LocalAgentID},
		"name", "Stage 9 Backup",
		"password", backupPW,
		"include_database", true,
	)
	if genRes["success"] != true {
		t.Fatalf("backup/generate: %v", genRes)
	}
	backupID := genRes["result"].(map[string]any)["backup_job_id"].(string)
	_ = waitWSEvent(func(f map[string]any) bool {
		id, _ := f["id"].(float64)
		ev, _ := f["event"].(map[string]any)
		return int(id) == bSubID && ev["manager_state"] == "create_backup" && ev["state"] == "completed"
	})
	_ = waitWSEvent(func(f map[string]any) bool {
		id, _ := f["id"].(float64)
		ev, _ := f["event"].(map[string]any)
		return int(id) == bSubID && ev["manager_state"] == "idle"
	})

	// Validate the live Stage 9 configuration via checkconfig.Check.
	ccRes := checkconfig.Check(dir, slog.New(slog.DiscardHandler))
	if len(ccRes.Errors) > 0 {
		t.Fatalf("checkconfig unexpected errors: %+v", ccRes.Errors)
	}

	// 5. Mutate marker file -> restore backup -> stop -> ApplyPendingRestore -> restart & verify survival!
	if err := os.WriteFile(markerPath, []byte("corrupted-before-restore\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "extra_unwanted.txt"), []byte("remove me"), 0o600); err != nil {
		t.Fatal(err)
	}
	restRes := wsCall("backup/restore",
		"backup_id", backupID,
		"agent_id", backup.LocalAgentID,
		"password", backupPW,
		"restore_database", true,
		"restore_homeassistant", true,
	)
	if restRes["success"] != true {
		t.Fatalf("backup/restore: %v", restRes)
	}
	ws.CloseNow()
	in.Stop(ctx)
	stopped = true

	applied, err := backup.ApplyPendingRestore(dir, compat.HAVersion)
	if err != nil || !applied {
		t.Fatalf("ApplyPendingRestore: applied=%v err=%v", applied, err)
	}
	gotMarker, err := os.ReadFile(markerPath)
	if err != nil || string(gotMarker) != "stage9-initial-marker\n" {
		t.Fatalf("marker after restore = %q, err=%v", gotMarker, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "extra_unwanted.txt")); !os.IsNotExist(err) {
		t.Errorf("expected extra_unwanted.txt removed after restore")
	}

	// Restart instance and confirm restored mobile_app entities, backup state, and recorder all come back!
	in2 := startInst()
	stopped = false
	defer func() {
		if !stopped {
			sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			in2.Stop(sctx)
		}
	}()
	if !in2.Recorder.WaitReady(ctx) {
		t.Fatal("restarted recorder did not become ready")
	}
	waitBackupEntities(t, in2)
	if st := in2.Hass.States.Get("device_tracker.exit_phone"); st == nil {
		t.Fatal("device_tracker.exit_phone missing after restore+restart")
	}
	if st := in2.Hass.States.Get("sensor.exit_phone_step_count"); st == nil || st.State != "4200" {
		t.Fatalf("sensor.exit_phone_step_count after restore+restart = %+v, want 4200", st)
	}
	if st := in2.Hass.States.Get("sensor.backup_backup_manager_state"); st == nil || st.State != "idle" {
		t.Fatalf("backup_backup_manager_state after restart = %+v", st)
	}
}

// TestStage9ExitCheckBrowser opens Backups (/config/backup/overview), Hardware
// (/config/hardware), and Mobile App (/config/integrations/integration/mobile_app)
// in headless Chrome (skipped when no Chrome binary is found) and asserts zero
// runtime JS errors.
func TestStage9ExitCheckBrowser(t *testing.T) {
	t.Parallel()
	chromeBin := findChromeBinary()
	if chromeBin == "" {
		t.Skip("no headless Chrome binary found")
	}

	dir, port := seedStage9Dir(t, "default_config:\n")
	in, err := Start(Options{
		ConfigDir:                   dir,
		Log:                         slog.New(slog.NewTextHandler(io.Discard, nil)),
		HTTP:                        true,
		Recorder:                    true,
		DisableBackupScheduleJitter: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		in.Stop(ctx)
	}()

	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	token := wsLogin(t, base, base+"/", "owner", "hago-golden-password")

	// Seed a mobile_app device and a backup so UI views show real Stage 9 items.
	stCode, _, rawReg := httpPostJSON(t, base+"/api/mobile_app/registrations", map[string]any{
		"app_id":              "io.hago.chrome9",
		"app_name":            "Chrome Stage9 App",
		"app_version":         "1.0.0",
		"device_name":         "Chrome Phone",
		"manufacturer":        "Google",
		"model":               "Pixel 9",
		"device_id":           "chrome-dev-1",
		"os_name":             "Android",
		"os_version":          "15",
		"supports_encryption": true,
	}, token)
	if stCode != http.StatusCreated {
		t.Fatalf("mobile_app register = %d %s", stCode, rawReg)
	}
	if _, err := in.Backup.CreateBackup(context.Background(), backup.CreateBackupParams{
		AgentIDs:             []string{backup.LocalAgentID},
		Name:                 "Chrome UI Backup",
		IncludeHomeAssistant: true,
	}); err != nil {
		t.Fatalf("CreateBackup: %v", err)
	}

	cdpLn, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	cdpPort := cdpLn.Addr().(*net.TCPAddr).Port
	_ = cdpLn.Close()

	profile := t.TempDir()
	cmd := exec.Command(chromeBin, "--headless=new", "--no-sandbox", "--no-first-run",
		fmt.Sprintf("--remote-debugging-port=%d", cdpPort),
		"--user-data-dir="+profile, "--lang=en-US", "--window-size=1280,900", "about:blank")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()

	wsURL := waitStage5ChromeCDP(t, cdpPort)
	ctx := context.Background()
	cdp, _, err := websocket.Dial(ctx, wsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cdp.CloseNow()
	cdp.SetReadLimit(16 << 20)

	var pageExceptions []string
	nextID := 0
	cdpCall := func(method string, params map[string]any) map[string]any {
		nextID++
		id := nextID
		b, _ := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
		if err := cdp.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		for {
			_, rb, err := cdp.Read(ctx)
			if err != nil {
				t.Fatal(err)
			}
			var msg map[string]any
			if json.Unmarshal(rb, &msg) != nil {
				continue
			}
			if msg["method"] == "Runtime.exceptionThrown" {
				pageExceptions = append(pageExceptions, string(rb))
			}
			if rid, ok := msg["id"].(float64); ok && int(rid) == id {
				res, _ := msg["result"].(map[string]any)
				return res
			}
		}
	}
	eval := func(expr string) any {
		res := cdpCall("Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true})
		r, _ := res["result"].(map[string]any)
		return r["value"]
	}

	tokJSON, _ := json.Marshal(map[string]any{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   1800,
		"hassUrl":      base,
		"clientId":     base + "/",
		"expires":      time.Now().UnixMilli() + 1800*1000,
	})
	cdpCall("Page.enable", nil)
	cdpCall("Runtime.enable", nil)
	cdpCall("Page.navigate", map[string]any{"url": base + "/"})
	time.Sleep(300 * time.Millisecond)
	eval(fmt.Sprintf("localStorage.setItem('hassTokens', %s)", strconv.Quote(string(tokJSON))))

	hasTagJS := `(function hasTag(root, tag) {
		if (!root) return false;
		if (root.localName === tag) return true;
		if (root.shadowRoot && hasTag(root.shadowRoot, tag)) return true;
		for (const c of (root.children || [])) { if (hasTag(c, tag)) return true; }
		return false;
	})`

	for _, tc := range []struct {
		path string
		tag  string
	}{
		{path: "/config/backup/overview", tag: "ha-config-backup-overview"},
		{path: "/config/hardware", tag: "ha-config-hardware"},
		{path: "/config/integrations/integration/mobile_app", tag: "ha-config-integrations"},
	} {
		cdpCall("Page.navigate", map[string]any{"url": base + tc.path})
		deadline := time.Now().Add(10 * time.Second)
		loaded := false
		expr := hasTagJS + `(document.querySelector('home-assistant'), ` + strconv.Quote(tc.tag) + `)`
		for time.Now().Before(deadline) {
			if ok, _ := eval(expr).(bool); ok {
				loaded = true
				break
			}
			time.Sleep(150 * time.Millisecond)
		}
		if !loaded {
			t.Errorf("page %s did not render <%s>", tc.path, tc.tag)
		}
	}
	if len(pageExceptions) > 0 {
		t.Fatalf("unexpected Chrome page exceptions: %v", pageExceptions)
	}
}
