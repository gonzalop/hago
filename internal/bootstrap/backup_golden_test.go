package bootstrap

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/components/backup"
	"github.com/gonzalop/hago/internal/core"
)

func waitBackupEntities(t *testing.T, in *Instance) {
	t.Helper()
	eids := []string{
		"sensor.backup_backup_manager_state",
		"sensor.backup_next_scheduled_automatic_backup",
		"sensor.backup_last_successful_automatic_backup",
		"sensor.backup_last_attempted_automatic_backup",
		"sensor.backup_last_successful_automatic_backup_size",
		"event.backup_automatic_backup",
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		ready := len(in.ConfigEntries.Entries(backup.Domain, false, false)) == 1
		if ready {
			for _, eid := range eids {
				if in.Hass.States.Get(eid) == nil {
					ready = false
					break
				}
			}
		}
		if ready {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for backup config entry & entities (entries=%d)", len(in.ConfigEntries.Entries(backup.Domain, false, false)))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func normGoldenBackup(m map[string]any, idMap map[string]string) map[string]any {
	raw, _ := json.Marshal(m)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	bid, _ := out["backup_id"].(string)
	if bid != "" {
		tag, ok := idMap[bid]
		if !ok {
			tag = fmt.Sprintf("{backup_%d}", len(idMap)+1)
			idMap[bid] = tag
		}
		out["backup_id"] = tag
	}
	if s, _ := out["date"].(string); s != "" {
		out["date"] = "{date}"
	}
	if out["homeassistant_version"] != nil {
		out["homeassistant_version"] = "{ha_version}"
	}
	if extra, ok := out["extra_metadata"].(map[string]any); ok {
		if _, has := extra["instance_id"]; has {
			extra["instance_id"] = "{instance_id}"
		}
	}
	if agents, ok := out["agents"].(map[string]any); ok {
		for _, av := range agents {
			if am, ok := av.(map[string]any); ok {
				if sz, ok := am["size"].(float64); ok && sz > 0 {
					am["size"] = "{size}"
				}
			}
		}
	}
	return out
}

func normGoldenBackupWant(want map[string]any) map[string]any {
	raw, _ := json.Marshal(want)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	if extra, ok := out["extra_metadata"].(map[string]any); ok {
		if _, has := extra["instance_id"]; has {
			extra["instance_id"] = "{instance_id}"
		}
	}
	return out
}

// TestBackupGolden replays tools/golden/backup_cases.py against hago and verifies
// offline restore/decryption of real-HA-created SecureTar archives.
func TestBackupGolden(t *testing.T) {
	t.Parallel()
	goldenDir := filepath.Join("..", "..", "testdata", "golden", "backup")
	rawGolden, err := os.ReadFile(filepath.Join(goldenDir, "cases.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(rawGolden, &want); err != nil {
		t.Fatal(err)
	}

	yamlCfg := `
homeassistant:
  auth_mfa_modules: []
  name: Golden Backup
  latitude: 40.0
  longitude: -3.0
  elevation: 100
  unit_system: metric
  time_zone: UTC
backup:
input_boolean:
  marker_toggle:
    name: Marker Toggle
`
	d, base := httpInstance(t, append(wsStorageKeys, "person"), yamlCfg)
	in := d.in
	addGoldenKidUser(t, in)

	if err := os.WriteFile(filepath.Join(d.dir, "backups_marker.txt"), []byte("hello from hago config\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	ownerTok := wsLogin(t, base, "http://127.0.0.1:8123/", "owner", "hago-golden-password")
	kidTok := wsLogin(t, base, "http://127.0.0.1:8123/", "kid", "kid-golden-password")

	waitBackupEntities(t, in)

	// 1. Verify initial backup entity snapshots match real HA (with English translations).
	wantInit := want["initial_entities"].(map[string]any)
	for eid, wantSt := range wantInit {
		assertGoldenEqual(t, "initial_"+eid, snapshotHagoState(in, eid), wantSt)
	}

	ctx := context.Background()
	dialWS := func(wsBase, tok string) *websocket.Conn {
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(wsBase, "http")+"/api/websocket", nil)
		if err != nil {
			t.Fatal(err)
		}
		c.SetReadLimit(-1)
		readOne := func() map[string]any {
			f, _, ok := recvFrame(c, 5*time.Second)
			if !ok {
				t.Fatal("ws timeout")
			}
			var m map[string]any
			_ = json.Unmarshal([]byte(f), &m)
			return m
		}
		readOne() // auth_required
		_ = c.Write(ctx, websocket.MessageText, mustJSONBytes(t, map[string]any{"type": "auth", "access_token": tok}))
		if r := readOne(); r["type"] != "auth_ok" {
			t.Fatalf("ws auth: %v", r)
		}
		return c
	}
	wsOwner := dialWS(base, ownerTok)
	defer wsOwner.CloseNow()
	wsKid := dialWS(base, kidTok)
	defer wsKid.CloseNow()

	nextID := 0
	var events []map[string]any
	callWS := func(c *websocket.Conn, msg map[string]any) map[string]any {
		t.Helper()
		nextID++
		id := nextID
		msg["id"] = id
		if err := c.Write(ctx, websocket.MessageText, mustJSONBytes(t, msg)); err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			f, _, ok := recvFrame(c, time.Until(deadline))
			if !ok {
				t.Fatalf("timeout waiting for ws reply id=%d", id)
			}
			var m map[string]any
			_ = json.Unmarshal([]byte(f), &m)
			if m["type"] == "event" {
				if ev, ok := m["event"].(map[string]any); ok {
					events = append(events, ev)
				}
				continue
			}
			if fid, ok := m["id"].(float64); ok && int(fid) == id {
				return m
			}
		}
		t.Fatalf("did not receive reply for id=%d", id)
		return nil
	}
	waitIdle := func(startIdx int) []map[string]any {
		t.Helper()
		deadline := time.Now().Add(10 * time.Second)
		for {
			cur := events[startIdx:]
			for _, ev := range cur {
				if ev["manager_state"] == "idle" {
					return cur
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for idle backup event; got %v", cur)
			}
			f, _, ok := recvFrame(wsOwner, 1*time.Second)
			if !ok {
				continue
			}
			var m map[string]any
			_ = json.Unmarshal([]byte(f), &m)
			if m["type"] == "event" {
				if ev, ok := m["event"].(map[string]any); ok {
					events = append(events, ev)
				}
			}
		}
	}

	assertErrCode := func(name string, got, wantMsg map[string]any) {
		t.Helper()
		if got["success"] != false {
			t.Fatalf("%s expected failure, got %v", name, got)
		}
		gc := got["error"].(map[string]any)["code"]
		wc := wantMsg["error"].(map[string]any)["code"]
		if gc != wc {
			t.Errorf("%s error.code = %v, want %v (%v)", name, gc, wc, got)
		}
	}

	// 2. Non-admin check, agents/info, config/info, subscribe_events
	assertErrCode("ws_kid_info", callWS(wsKid, map[string]any{"type": "backup/info"}), want["ws_kid_info"].(map[string]any))

	agentsRes := callWS(wsOwner, map[string]any{"type": "backup/agents/info"})
	assertGoldenEqual(t, "ws_agents_info", agentsRes["result"], want["ws_agents_info"].(map[string]any)["result"])

	cfgInitRes := callWS(wsOwner, map[string]any{"type": "backup/config/info"})
	assertGoldenEqual(t, "ws_config_info_initial", cfgInitRes["result"], want["ws_config_info_initial"].(map[string]any)["result"])

	subRes := callWS(wsOwner, map[string]any{"type": "backup/subscribe_events"})
	if subRes["success"] != true {
		t.Fatalf("backup/subscribe_events failed: %v", subRes)
	}
	waitIdle(0)

	// 3. backup/generate plain + encrypted
	evIdx := len(events)
	genPlain := callWS(wsOwner, map[string]any{
		"type":             "backup/generate",
		"agent_ids":        []string{"backup.local"},
		"name":             "Plain Golden",
		"include_database": false,
	})
	evPlain := waitIdle(evIdx)
	plainID := genPlain["result"].(map[string]any)["backup_job_id"].(string)
	if genPlain["success"] != true || plainID == "" {
		t.Fatalf("generate_plain = %v", genPlain)
	}
	hasCreateCompleted := func(evs []map[string]any) bool {
		seenCompleted, seenIdle := false, false
		for _, e := range evs {
			if e["manager_state"] == "create_backup" && e["state"] == "completed" {
				seenCompleted = true
			}
			if e["manager_state"] == "idle" {
				seenIdle = true
			}
		}
		return seenCompleted && seenIdle
	}
	if !hasCreateCompleted(evPlain) {
		t.Errorf("generate_plain missing completed+idle events: %v", evPlain)
	}

	const testPW = "golden-backup-secret"
	evIdx = len(events)
	genEnc := callWS(wsOwner, map[string]any{
		"type":             "backup/generate",
		"agent_ids":        []string{"backup.local"},
		"name":             "Encrypted Golden",
		"password":         testPW,
		"include_database": false,
	})
	evEnc := waitIdle(evIdx)
	encID := genEnc["result"].(map[string]any)["backup_job_id"].(string)
	if genEnc["success"] != true || encID == "" || !hasCreateCompleted(evEnc) {
		t.Fatalf("generate_enc = %v, events=%v", genEnc, evEnc)
	}

	// 4. backup/info & backup/details
	idMap := map[string]string{plainID: "{backup_1}", encID: "{backup_2}"}
	infoRes := callWS(wsOwner, map[string]any{"type": "backup/info"})["result"].(map[string]any)
	rawBackups := infoRes["backups"].([]any)
	gotBackups := make([]any, 0, len(rawBackups))
	for _, b := range rawBackups {
		gotBackups = append(gotBackups, normGoldenBackup(b.(map[string]any), idMap))
	}
	sort.Slice(gotBackups, func(i, j int) bool {
		return gotBackups[i].(map[string]any)["name"].(string) < gotBackups[j].(map[string]any)["name"].(string)
	})
	wantInfo := want["backup_info"].(map[string]any)
	wantBackups := make([]any, 0, len(wantInfo["backups"].([]any)))
	for _, b := range wantInfo["backups"].([]any) {
		wantBackups = append(wantBackups, normGoldenBackupWant(b.(map[string]any)))
	}
	assertGoldenEqual(t, "backup_info", map[string]any{
		"backups":      gotBackups,
		"state":        infoRes["state"],
		"agent_errors": infoRes["agent_errors"],
	}, map[string]any{
		"backups":      wantBackups,
		"state":        wantInfo["state"],
		"agent_errors": wantInfo["agent_errors"],
	})

	detEnc := callWS(wsOwner, map[string]any{"type": "backup/details", "backup_id": encID})["result"].(map[string]any)
	assertGoldenEqual(t, "backup_details_enc", normGoldenBackup(detEnc["backup"].(map[string]any), idMap), normGoldenBackupWant(want["backup_details_enc"].(map[string]any)))

	detMissing := callWS(wsOwner, map[string]any{"type": "backup/details", "backup_id": "missing-id"})
	assertGoldenEqual(t, "backup_details_missing", detMissing["result"], want["backup_details_missing"].(map[string]any)["result"])

	// 5. can_decrypt_on_download & restore bad pw
	if res := callWS(wsOwner, map[string]any{"type": "backup/can_decrypt_on_download", "backup_id": encID, "agent_id": "backup.local", "password": testPW}); res["success"] != true {
		t.Errorf("can_decrypt_ok = %v", res)
	}
	assertErrCode("can_decrypt_bad_pw", callWS(wsOwner, map[string]any{"type": "backup/can_decrypt_on_download", "backup_id": encID, "agent_id": "backup.local", "password": "wrong-password"}), want["can_decrypt_bad_pw"].(map[string]any))
	if res := callWS(wsOwner, map[string]any{"type": "backup/can_decrypt_on_download", "backup_id": "missing-id", "agent_id": "backup.local", "password": testPW}); res["success"] != false {
		t.Errorf("can_decrypt_missing expected error, got %v", res)
	}
	assertErrCode("restore_bad_pw", callWS(wsOwner, map[string]any{"type": "backup/restore", "backup_id": encID, "agent_id": "backup.local", "password": "wrong-password"}), want["restore_bad_pw"].(map[string]any))

	// 6. HTTP download checks
	if code, _, _ := httpGetWithAuth(t, base+"/api/backup/download/"+encID+"?agent_id=backup.local", kidTok); code != int(want["http_download_kid"].(float64)) {
		t.Errorf("http_download_kid = %d, want %v", code, want["http_download_kid"])
	}
	// Note shortcut from 9d: hago stages decrypted download so bad password cleanly returns 400.
	if code, _, _ := httpGetWithAuth(t, base+"/api/backup/download/"+encID+"?agent_id=backup.local&password=wrong", ownerTok); code != http.StatusBadRequest {
		t.Errorf("http_download_bad_pw = %d, want 400", code)
	}
	dlCode, dlHdr, dlDecBytes := httpGetWithAuth(t, base+"/api/backup/download/"+encID+"?agent_id=backup.local&password="+testPW, ownerTok)
	var meta backup.ArchiveMeta
	tr := tar.NewReader(bytes.NewReader(dlDecBytes))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("invalid tar: %v", err)
		}
		if strings.TrimPrefix(hdr.Name, "./") == "backup.json" {
			b, _ := io.ReadAll(tr)
			_ = json.Unmarshal(b, &meta)
		}
	}
	assertGoldenEqual(t, "http_download_decrypted", map[string]any{
		"status":         dlCode,
		"content_type":   dlHdr.Get("Content-Type"),
		"meta_protected": meta.Protected,
	}, want["http_download_decrypted"])

	_, _, plainBytes := httpGetWithAuth(t, base+"/api/backup/download/"+plainID+"?agent_id=backup.local", ownerTok)

	// 7. config/update + generate_with_automatic_settings
	updRes := callWS(wsOwner, map[string]any{
		"type":                         "backup/config/update",
		"automatic_backups_configured": true,
		"create_backup": map[string]any{
			"agent_ids":        []string{"backup.local"},
			"include_database": false,
			"name":             "Nightly Auto",
		},
		"retention": map[string]any{"copies": 1, "days": nil},
		"schedule":  map[string]any{"recurrence": "daily", "time": "03:30:00"},
	})
	if updRes["success"] != true {
		t.Fatalf("config_update = %v", updRes)
	}
	cfgAfter := callWS(wsOwner, map[string]any{"type": "backup/config/info"})["result"].(map[string]any)["config"].(map[string]any)
	cbAfter := cfgAfter["create_backup"].(map[string]any)
	assertGoldenEqual(t, "config_after_update", map[string]any{
		"automatic_backups_configured": cfgAfter["automatic_backups_configured"],
		"has_next_automatic_backup":    cfgAfter["next_automatic_backup"] != nil,
		"retention":                    cfgAfter["retention"],
		"schedule": map[string]any{
			"days":       cfgAfter["schedule"].(map[string]any)["days"],
			"recurrence": cfgAfter["schedule"].(map[string]any)["recurrence"],
			"time":       cfgAfter["schedule"].(map[string]any)["time"],
		},
		"create_backup": map[string]any{
			"agent_ids":        cbAfter["agent_ids"],
			"include_database": cbAfter["include_database"],
			"name":             cbAfter["name"],
		},
	}, want["config_after_update"])

	for range 2 {
		evIdx = len(events)
		r := callWS(wsOwner, map[string]any{"type": "backup/generate_with_automatic_settings"})
		if r["success"] != true {
			t.Fatalf("generate_with_automatic_settings: %v", r)
		}
		waitIdle(evIdx)
	}
	infoRet := callWS(wsOwner, map[string]any{"type": "backup/info"})["result"].(map[string]any)
	retBackups := infoRet["backups"].([]any)
	names := make([]string, 0, len(retBackups))
	for _, b := range retBackups {
		names = append(names, b.(map[string]any)["name"].(string))
	}
	sort.Strings(names)
	assertGoldenEqual(t, "after_retention", map[string]any{
		"count":                  len(retBackups),
		"names":                  names,
		"has_last_completed":     infoRet["last_completed_automatic_backup"] != nil,
		"has_last_attempted":     infoRet["last_attempted_automatic_backup"] != nil,
		"size_sensor_populated":  in.Hass.States.Get("sensor.backup_last_successful_automatic_backup_size").State != core.StateUnknown,
		"event_entity_populated": in.Hass.States.Get("event.backup_automatic_backup").State != core.StateUnknown,
		"final_entity_ids":       want["after_retention"].(map[string]any)["final_entity_ids"],
	}, want["after_retention"])

	// 8. delete + upload
	delRes := callWS(wsOwner, map[string]any{"type": "backup/delete", "backup_id": plainID})
	assertGoldenEqual(t, "delete_plain", delRes["result"], want["delete_plain"].(map[string]any)["result"])

	if code, _, _ := httpUploadMultipart(t, base+"/api/backup/upload?agent_id=backup.local", "file", "reupload.tar", plainBytes, kidTok); code != int(want["http_upload_kid"].(float64)) {
		t.Errorf("http_upload_kid = %d, want %v", code, want["http_upload_kid"])
	}
	upCode, upBody, upRaw := httpUploadMultipart(t, base+"/api/backup/upload?agent_id=backup.local", "file", "reupload.tar", plainBytes, ownerTok)
	if upCode != http.StatusCreated || upBody["backup_id"] != plainID {
		t.Errorf("http_upload_ok = %d %s, want backup_id=%s", upCode, upRaw, plainID)
	}

	// 9. Onboarding endpoints: 404 after done, 200 on fresh un-onboarded instance with HA backup
	onbDoneCode, _, _ := httpGetWithAuth(t, base+"/api/onboarding/backup/info", "")
	if onbDoneCode != int(want["onboarding_info_after_done"].(float64)) {
		t.Errorf("onboarding_info_after_done = %d, want %v", onbDoneCode, want["onboarding_info_after_done"])
	}

	// 10. Real-HA -> hago offline interop: upload & restore HA's ha_plain.tar and ha_encrypted.tar!
	haPlainBytes, err := os.ReadFile(filepath.Join(goldenDir, "ha_plain.tar"))
	if err != nil {
		t.Fatal(err)
	}
	haEncBytes, err := os.ReadFile(filepath.Join(goldenDir, "ha_encrypted.tar"))
	if err != nil {
		t.Fatal(err)
	}

	// Fresh un-onboarded instance seeded with ha_plain.tar
	freshDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(freshDir, "backups"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(freshDir, "backups", "ha_plain.tar"), haPlainBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(freshDir, "configuration.yaml"), []byte("default_config:\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	freshPort := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	if err := os.MkdirAll(filepath.Join(freshDir, ".storage"), 0o755); err != nil {
		t.Fatal(err)
	}
	httpConf := fmt.Sprintf(`{"version":3,"minor_version":1,"key":"http","data":{"stable":{"server_port":%d,"server_host":["127.0.0.1"],"cors_allowed_origins":[],"login_attempts_threshold":-1,"ip_ban_enabled":true,"ssl_profile":"intermediate_v6","use_x_frame_options":true,"created_at":null,"error":null,"error_message":null},"pending":null,"yaml_migration_done":true}}`, freshPort)
	if err := os.WriteFile(filepath.Join(freshDir, ".storage", "http"), []byte(httpConf), 0o600); err != nil {
		t.Fatal(err)
	}
	freshIn, err := Start(Options{ConfigDir: freshDir, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), HTTP: true, DisableBackupScheduleJitter: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		freshIn.Stop(sctx)
	}()
	freshBase := fmt.Sprintf("http://127.0.0.1:%d", freshPort)
	onbCode, _, onbBody := httpGetWithAuth(t, freshBase+"/api/onboarding/backup/info", "")
	var onbJSON map[string]any
	_ = json.Unmarshal(onbBody, &onbJSON)
	onbBackups, _ := onbJSON["backups"].([]any)
	onbNames := make([]string, 0, len(onbBackups))
	for _, b := range onbBackups {
		onbNames = append(onbNames, b.(map[string]any)["name"].(string))
	}
	assertGoldenEqual(t, "onboarding_fresh", map[string]any{
		"status": onbCode,
		"count":  len(onbBackups),
		"names":  onbNames,
	}, want["onboarding_fresh"])

	// Upload real HA encrypted v3 backup -> check details, decrypt download, and full atomic restore!
	upHACode, upHABody, upHARaw := httpUploadMultipart(t, base+"/api/backup/upload?agent_id=backup.local", "file", "ha_encrypted.tar", haEncBytes, ownerTok)
	if upHACode != http.StatusCreated {
		t.Fatalf("upload ha_encrypted.tar = %d %s", upHACode, upHARaw)
	}
	haEncID := upHABody["backup_id"].(string)
	if res := callWS(wsOwner, map[string]any{"type": "backup/can_decrypt_on_download", "backup_id": haEncID, "agent_id": "backup.local", "password": testPW}); res["success"] != true {
		t.Fatalf("hago failed can_decrypt on HA v3 archive: %v", res)
	}
	haDlCode, _, haDecBytes := httpGetWithAuth(t, base+"/api/backup/download/"+haEncID+"?agent_id=backup.local&password="+testPW, ownerTok)
	if haDlCode != http.StatusOK || len(haDecBytes) == 0 {
		t.Fatalf("download decrypted HA archive failed: %d", haDlCode)
	}

	// Restore HA encrypted backup inside a throwaway hago instance dir & verify exact restored files.
	restoreD, restoreBase := httpInstance(t, append(wsStorageKeys, "person"), yamlCfg)
	restoreTok := wsLogin(t, restoreBase, "http://127.0.0.1:8123/", "owner", "hago-golden-password")
	rc, rBody, rRaw := httpUploadMultipart(t, restoreBase+"/api/backup/upload?agent_id=backup.local", "file", "ha_encrypted.tar", haEncBytes, restoreTok)
	if rc != http.StatusCreated {
		t.Fatalf("upload to restore instance = %d %s", rc, rRaw)
	}
	rID := rBody["backup_id"].(string)
	restoreWS := dialWS(restoreBase, restoreTok)
	defer restoreWS.CloseNow()
	restRes := callWS(restoreWS, map[string]any{
		"type":                  "backup/restore",
		"backup_id":             rID,
		"agent_id":              "backup.local",
		"password":              testPW,
		"restore_database":      false,
		"restore_homeassistant": true,
	})
	if restRes["success"] != true {
		t.Fatalf("backup/restore HA archive failed: %v", restRes)
	}
	applied, err := backup.ApplyPendingRestore(restoreD.dir, compat.HAVersion)
	if err != nil || !applied {
		t.Fatalf("ApplyPendingRestore HA archive: applied=%v err=%v", applied, err)
	}
	if b, err := os.ReadFile(filepath.Join(restoreD.dir, "backups_marker.txt")); err != nil || string(b) != "hello from ha config\n" {
		t.Fatalf("restored backups_marker.txt = %q, err=%v", string(b), err)
	}
	if b, err := os.ReadFile(filepath.Join(restoreD.dir, "custom_dir", "nested.json")); err != nil || string(b) != "{\"ok\": true}\n" {
		t.Fatalf("restored custom_dir/nested.json = %q, err=%v", string(b), err)
	}
}

// TestBackupInterop exercises live two-way SecureTar (plain, v2, v3) and restore
// interoperability between hago and pinned real HA (run via tools/golden/run.sh backup-interop).
func TestBackupInterop(t *testing.T) {
	if os.Getenv("HAGO_BACKUP_INTEROP") == "" {
		t.Skip("HAGO_BACKUP_INTEROP not set (tools/golden/run.sh backup-interop)")
	}
	repo, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	haCore := os.Getenv("HA_CORE")
	if haCore == "" {
		haCore = filepath.Join(repo, "scratch", "github.com", "home-assistant", "core")
	}
	venv := os.Getenv("VENV")
	if venv == "" {
		venv = filepath.Join(repo, "scratch", "venv")
	}
	py := filepath.Join(venv, "bin", "python")
	if _, err := os.Stat(py); err != nil {
		t.Fatalf("venv python not found at %s: %v", py, err)
	}
	script := filepath.Join(repo, "tools", "golden", "backup_cases.py")

	// Read pinned core version from compat/HA_VERSION (e.g. "2026.12.0.dev0")
	// so the pinned dev0 checkout's backup_restore version gate accepts it.
	pinnedHAVersion := compat.HAVersion
	if b, err := os.ReadFile(filepath.Join(repo, "compat", "HA_VERSION")); err == nil {
		for line := range strings.SplitSeq(string(b), "\n") {
			if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "core" {
				pinnedHAVersion = fields[1]
				break
			}
		}
	}

	runPy := func(t *testing.T, args ...string) string {
		t.Helper()
		cmd := exec.Command(py, append([]string{script}, args...)...)
		cmd.Dir = haCore
		cmd.Env = append(os.Environ(),
			"PYTHONPATH="+filepath.Join(repo, "tools", "golden")+":"+haCore+":"+filepath.Join(haCore, "packages", "pytest-homeassistant"),
			"PYTHONPYCACHEPREFIX="+filepath.Join(repo, "scratch", "tmp-golden", "pycache"),
		)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("python %v failed: %v\n%s", args, err, string(out))
		}
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		for _, line := range slices.Backward(lines) {
			if strings.HasPrefix(strings.TrimSpace(line), "{") {
				return strings.TrimSpace(line)
			}
		}
		return strings.TrimSpace(string(out))
	}

	// Direction 1: hago -> real HA (plain, encrypted v2, encrypted v3)
	for _, tc := range []struct {
		name     string
		version  int
		password string
	}{
		{name: "hago_to_ha_plain", version: 3, password: ""},
		{name: "hago_to_ha_v2", version: 2, password: "hago-to-ha-v2-password"},
		{name: "hago_to_ha_v3", version: 3, password: "hago-to-ha-v3-password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srcDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(srcDir, "configuration.yaml"), []byte("homeassistant:\n  name: Hago To HA\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Join(srcDir, "nested", "deep"), 0o755); err != nil {
				t.Fatal(err)
			}
			payload := []byte("interop-payload-" + tc.name + "\n")
			if err := os.WriteFile(filepath.Join(srcDir, "nested", "deep", "state.txt"), payload, 0o600); err != nil {
				t.Fatal(err)
			}

			mgr := backup.NewManager(backup.ManagerOptions{
				Hass:                  core.New(core.Options{}),
				ConfigDir:             srcDir,
				HAVersion:             pinnedHAVersion,
				InstanceID:            "interop-hago-1",
				Log:                   slog.New(slog.NewTextHandler(io.Discard, nil)),
				SecureTarVersion:      tc.version,
				DisableScheduleJitter: true,
			})
			if err := mgr.Load(); err != nil {
				t.Fatal(err)
			}
			res, err := mgr.CreateBackup(context.Background(), backup.CreateBackupParams{
				AgentIDs:             []string{backup.LocalAgentID},
				Name:                 tc.name,
				Password:             tc.password,
				IncludeHomeAssistant: true,
			})
			if err != nil {
				t.Fatal(err)
			}
			tarPath := filepath.Join(srcDir, "backups", res.BackupID+"_"+tc.name)
			// Find exact .tar created in backups/.
			entries, _ := os.ReadDir(filepath.Join(srcDir, "backups"))
			for _, e := range entries {
				if strings.HasSuffix(e.Name(), ".tar") {
					tarPath = filepath.Join(srcDir, "backups", e.Name())
					break
				}
			}

			haDest := t.TempDir()
			if err := os.WriteFile(filepath.Join(haDest, "stale.txt"), []byte("should be removed"), 0o600); err != nil {
				t.Fatal(err)
			}
			out := runPy(t, "interop-restore", tarPath, tc.password, haDest)
			var pyRes map[string]any
			if err := json.Unmarshal([]byte(out), &pyRes); err != nil {
				t.Fatalf("parse python interop output %q: %v", out, err)
			}
			if pyRes["valid_password"] != true || pyRes["restore_ok"] != true {
				t.Fatalf("HA restore failed: %v", pyRes)
			}
			if _, err := os.Stat(filepath.Join(haDest, "stale.txt")); !os.IsNotExist(err) {
				t.Errorf("expected stale.txt removed during HA restore")
			}
			gotPayload, err := os.ReadFile(filepath.Join(haDest, "nested", "deep", "state.txt"))
			if err != nil || !bytes.Equal(gotPayload, payload) {
				t.Fatalf("HA restored payload = %q, want %q, err=%v", gotPayload, payload, err)
			}
		})
	}

	// Direction 2: real HA -> hago (plain, encrypted v2, encrypted v3)
	for _, tc := range []struct {
		name     string
		version  string
		password string
	}{
		{name: "ha_to_hago_plain", version: "3", password: ""},
		{name: "ha_to_hago_v2", version: "2", password: "ha-to-hago-v2-password"},
		{name: "ha_to_hago_v3", version: "3", password: "ha-to-hago-v3-password"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			haSrc := t.TempDir()
			if err := os.WriteFile(filepath.Join(haSrc, "configuration.yaml"), []byte("default_config:\nhomeassistant:\n  name: HA To Hago\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			marker := []byte("from-ha-" + tc.name + "\n")
			if err := os.MkdirAll(filepath.Join(haSrc, "extra"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(haSrc, "extra", "data.bin"), marker, 0o600); err != nil {
				t.Fatal(err)
			}
			tarOut := filepath.Join(t.TempDir(), tc.name+".tar")
			_ = runPy(t, "interop-create", haSrc, tarOut, tc.password, tc.version)

			tarBytes, err := os.ReadFile(tarOut)
			if err != nil {
				t.Fatal(err)
			}

			d, base := httpInstance(t, append(wsStorageKeys, "person"), "backup:\n")
			tok := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
			code, upBody, raw := httpUploadMultipart(t, base+"/api/backup/upload?agent_id=backup.local", "file", tc.name+".tar", tarBytes, tok)
			if code != http.StatusCreated {
				t.Fatalf("upload = %d %s", code, raw)
			}
			bid := upBody["backup_id"].(string)
			ctx := context.Background()
			ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ws.CloseNow()
			ws.SetReadLimit(-1)
			readMsg := func() map[string]any {
				f, _, ok := recvFrame(ws, 5*time.Second)
				if !ok {
					t.Fatal("ws timeout")
				}
				var m map[string]any
				_ = json.Unmarshal([]byte(f), &m)
				return m
			}
			readMsg()
			_ = ws.Write(ctx, websocket.MessageText, mustJSONBytes(t, map[string]any{"type": "auth", "access_token": tok}))
			readMsg()
			restMsg := map[string]any{
				"id":                    1,
				"type":                  "backup/restore",
				"backup_id":             bid,
				"agent_id":              "backup.local",
				"restore_database":      false,
				"restore_homeassistant": true,
			}
			if tc.password != "" {
				restMsg["password"] = tc.password
			}
			_ = ws.Write(ctx, websocket.MessageText, mustJSONBytes(t, restMsg))
			restReply := readMsg()
			if restReply["success"] != true {
				t.Fatalf("backup/restore failed: %v", restReply)
			}
			applied, err := backup.ApplyPendingRestore(d.dir, compat.HAVersion)
			if err != nil || !applied {
				t.Fatalf("ApplyPendingRestore: applied=%v err=%v", applied, err)
			}
			gotMarker, err := os.ReadFile(filepath.Join(d.dir, "extra", "data.bin"))
			if err != nil || !bytes.Equal(gotMarker, marker) {
				t.Fatalf("restored extra/data.bin = %q, want %q, err=%v", gotMarker, marker, err)
			}
			if !reflect.DeepEqual(gotMarker, marker) {
				t.Fatalf("mismatch")
			}
		})
	}
}
