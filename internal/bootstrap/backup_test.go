package bootstrap

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/components/backup"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func httpGetWithAuth(t *testing.T, url, bearer string) (int, http.Header, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, body
}

func httpUploadMultipart(t *testing.T, url, field, filename string, data []byte, bearer string) (int, map[string]any, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	fw, err := mw.CreateFormFile(field, filename)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, &buf)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return resp.StatusCode, out, string(raw)
}

func TestBackupWebSocketHTTPServicesAndEntities(t *testing.T) {
	t.Parallel()
	yamlCfg := "default_config:\n" +
		"homeassistant:\n" +
		"  name: Backup House\n" +
		"  latitude: 40.0\n" +
		"  longitude: -3.0\n" +
		"  elevation: 100\n" +
		"  unit_system: metric\n" +
		"  time_zone: UTC\n"

	d, base := httpInstance(t, append(wsStorageKeys, "person"), yamlCfg)
	in := d.in
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")

	// Create a non-admin user token to verify admin enforcement.
	user, err := in.Auth.CreateUser("guest", []string{auth.GroupIDUser}, nil)
	if err != nil {
		t.Fatal(err)
	}
	guestTokenObj, err := in.Auth.CreateRefreshToken(user, auth.RefreshTokenCreate{ClientID: new("https://hago.test/")})
	if err != nil {
		t.Fatal(err)
	}
	guestToken, err := in.Auth.CreateAccessToken(guestTokenObj, nil)
	if err != nil {
		t.Fatal(err)
	}

	waitBackupEntities(t, in)

	// Verify Backup config entry is loaded + 5 sensor entities + 1 event entity exist.
	if ents := in.ConfigEntries.Entries(backup.Domain, false, false); len(ents) != 1 {
		t.Fatalf("backup config entries = %d, want 1", len(ents))
	}
	for _, eid := range []string{
		"sensor.backup_backup_manager_state",
		"sensor.backup_next_scheduled_automatic_backup",
		"sensor.backup_last_successful_automatic_backup",
		"sensor.backup_last_attempted_automatic_backup",
		"sensor.backup_last_successful_automatic_backup_size",
		"event.backup_automatic_backup",
	} {
		if in.Hass.States.Get(eid) == nil {
			t.Fatalf("missing backup entity %s", eid)
		}
	}
	if st := in.Hass.States.Get("sensor.backup_backup_manager_state"); st.State != "idle" {
		t.Fatalf("initial backup_manager_state = %q, want idle", st.State)
	}

	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(-1)

	readFrame := func() map[string]any {
		t.Helper()
		frame, _, ok := recvFrame(ws, 5*time.Second)
		if !ok {
			t.Fatal("timeout waiting for ws frame")
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(frame), &m); err != nil {
			t.Fatalf("%v: %s", err, frame)
		}
		return m
	}
	send := func(m map[string]any) {
		t.Helper()
		b, _ := json.Marshal(m)
		if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}
	readFrame() // auth_required
	send(map[string]any{"type": "auth", "access_token": token})
	if m := readFrame(); m["type"] != "auth_ok" {
		t.Fatalf("auth: %v", m)
	}

	msgID := 0
	var bufferedEvents []map[string]any
	call := func(typ string, kv ...any) map[string]any {
		t.Helper()
		msgID++
		m := map[string]any{"id": msgID, "type": typ}
		for i := 0; i < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		send(m)
		for {
			f := readFrame()
			if f["type"] == "event" {
				bufferedEvents = append(bufferedEvents, f)
				continue
			}
			if int(f["id"].(float64)) == msgID {
				return f
			}
		}
	}

	// 1. backup/agents/info
	agentsRes := call("backup/agents/info")
	agentsList := agentsRes["result"].(map[string]any)["agents"].([]any)
	if len(agentsList) != 1 || agentsList[0].(map[string]any)["agent_id"] != backup.LocalAgentID {
		t.Fatalf("backup/agents/info = %v", agentsRes)
	}

	// 2. backup/subscribe_events
	subID := msgID + 1
	if res := call("backup/subscribe_events"); res["success"] != true {
		t.Fatalf("subscribe_events: %v", res)
	}
	// Initial idle event arrives on subscription.
	waitEvent := func(pred func(ev map[string]any) bool) map[string]any {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			for len(bufferedEvents) > 0 {
				f := bufferedEvents[0]
				bufferedEvents = bufferedEvents[1:]
				if int(f["id"].(float64)) == subID {
					ev := f["event"].(map[string]any)
					if pred(ev) {
						return ev
					}
				}
			}
			if time.Now().After(deadline) {
				t.Fatal("timed out waiting for matching backup event")
			}
			f := readFrame()
			if f["type"] == "event" {
				bufferedEvents = append(bufferedEvents, f)
			}
		}
	}
	waitEvent(func(ev map[string]any) bool { return ev["manager_state"] == "idle" })

	// 3. backup/generate (encrypted backup) -> check completed event & automatic_backup_event entity.
	genRes := call("backup/generate",
		"agent_ids", []string{backup.LocalAgentID},
		"name", "Test Encrypted",
		"password", "top-secret-pw",
	)
	if genRes["success"] != true {
		t.Fatalf("backup/generate failed: %v", genRes)
	}
	backupID := genRes["result"].(map[string]any)["backup_job_id"].(string)
	waitEvent(func(ev map[string]any) bool {
		return ev["manager_state"] == "create_backup" && ev["state"] == "completed"
	})
	waitEvent(func(ev map[string]any) bool { return ev["manager_state"] == "idle" })

	if evSt := in.Hass.States.Get("event.backup_automatic_backup"); evSt == nil || evSt.State == core.StateUnknown {
		t.Fatalf("expected event.backup_automatic_backup state to update, got %v", evSt)
	}

	// 4. backup/info & backup/details
	infoRes := call("backup/info")
	backups := infoRes["result"].(map[string]any)["backups"].([]any)
	if len(backups) != 1 || backups[0].(map[string]any)["backup_id"] != backupID {
		t.Fatalf("backup/info unexpected: %v", infoRes)
	}
	detRes := call("backup/details", "backup_id", backupID)
	if detRes["result"].(map[string]any)["backup"].(map[string]any)["name"] != "Test Encrypted" {
		t.Fatalf("backup/details: %v", detRes)
	}
	missDet := call("backup/details", "backup_id", "missing-id")
	if missDet["result"].(map[string]any)["backup"] != nil {
		t.Fatalf("missing backup/details should be nil, got %v", missDet)
	}

	// 5. backup/can_decrypt_on_download
	if r := call("backup/can_decrypt_on_download", "backup_id", backupID, "agent_id", backup.LocalAgentID, "password", "top-secret-pw"); r["success"] != true {
		t.Fatalf("can_decrypt good pw: %v", r)
	}
	if r := call("backup/can_decrypt_on_download", "backup_id", backupID, "agent_id", backup.LocalAgentID, "password", "wrong"); r["error"].(map[string]any)["code"] != "password_incorrect" {
		t.Fatalf("can_decrypt bad pw: %v", r)
	}
	if r := call("backup/restore", "backup_id", backupID, "agent_id", backup.LocalAgentID, "password", "wrong"); r["success"] != false || r["error"].(map[string]any)["code"] != "password_incorrect" {
		t.Fatalf("restore bad pw: %v", r)
	}
	if r := call("backup/can_decrypt_on_download", "backup_id", "nope", "agent_id", backup.LocalAgentID, "password", "wrong"); r["error"].(map[string]any)["code"] != "backup_not_found" {
		t.Fatalf("can_decrypt missing: %v", r)
	}

	// 6. backup/config/update & backup/config/info + scheduled next timestamp sensor.
	one := 1
	updRes := call("backup/config/update",
		"automatic_backups_configured", true,
		"create_backup", map[string]any{"agent_ids": []string{backup.LocalAgentID}, "name": "Nightly Auto"},
		"retention", map[string]any{"copies": one, "days": nil},
		"schedule", map[string]any{"recurrence": "daily", "time": "03:30:00"},
	)
	if updRes["success"] != true {
		t.Fatalf("backup/config/update: %v", updRes)
	}
	cfgInfo := call("backup/config/info")
	cfgObj := cfgInfo["result"].(map[string]any)["config"].(map[string]any)
	if cfgObj["automatic_backups_configured"] != true || cfgObj["next_automatic_backup"] == nil {
		t.Fatalf("backup/config/info: %v", cfgInfo)
	}
	if nextSt := in.Hass.States.Get("sensor.backup_next_scheduled_automatic_backup"); nextSt.State == core.StateUnknown {
		t.Fatalf("expected next_scheduled_automatic_backup sensor populated, got unknown")
	}

	// 7. backup/generate_with_automatic_settings twice -> copies=1 retains only 1 automatic backup!
	for range 2 {
		r := call("backup/generate_with_automatic_settings")
		if r["success"] != true {
			t.Fatalf("generate_with_automatic_settings: %v", r)
		}
		waitEvent(func(ev map[string]any) bool {
			return ev["manager_state"] == "create_backup" && ev["state"] == "completed"
		})
		waitEvent(func(ev map[string]any) bool { return ev["manager_state"] == "idle" })
	}
	infoAfterRetention := call("backup/info")["result"].(map[string]any)["backups"].([]any)
	if len(infoAfterRetention) != 2 { // 1 custom manual ("Test Encrypted") + 1 retained auto ("Nightly Auto")
		t.Fatalf("expected 2 backups after copies=1 retention, got %d: %v", len(infoAfterRetention), infoAfterRetention)
	}
	if szSt := in.Hass.States.Get("sensor.backup_last_successful_automatic_backup_size"); szSt.State == core.StateUnknown {
		t.Fatalf("expected last_successful_automatic_backup_size to be populated")
	}

	// 8. HTTP Download (non-admin rejected, encrypted download, decrypted download, bad pw)
	if code, _, _ := httpGetWithAuth(t, base+"/api/backup/download/"+backupID+"?agent_id="+backup.LocalAgentID, guestToken); code != http.StatusUnauthorized {
		t.Fatalf("guest download status = %d, want 401", code)
	}
	code, _, decBytes := httpGetWithAuth(t, base+"/api/backup/download/"+backupID+"?agent_id="+backup.LocalAgentID+"&password=top-secret-pw", token)
	if code != http.StatusOK {
		t.Fatalf("decrypted download status = %d, want 200", code)
	}
	// Verify decrypted archive opens directly as plain tar.
	tr := tar.NewReader(bytes.NewReader(decBytes))
	foundJSON := false
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("decrypted download invalid tar: %v", err)
		}
		if strings.TrimPrefix(hdr.Name, "./") == "backup.json" {
			foundJSON = true
			var meta backup.ArchiveMeta
			b, _ := io.ReadAll(tr)
			_ = json.Unmarshal(b, &meta)
			if meta.Protected {
				t.Fatal("downloaded decrypted backup.json still protected=true")
			}
		}
	}
	if !foundJSON {
		t.Fatal("decrypted download missing backup.json")
	}
	if badCode, _, _ := httpGetWithAuth(t, base+"/api/backup/download/"+backupID+"?agent_id="+backup.LocalAgentID+"&password=wrong", token); badCode != http.StatusBadRequest {
		t.Fatalf("bad password download status = %d, want 400", badCode)
	}

	// 9. HTTP Upload + Delete + Services + non-system rejection on backup/start
	if code, _, _ := httpUploadMultipart(t, base+"/api/backup/upload?agent_id="+backup.LocalAgentID, "file", "reupload.tar", decBytes, guestToken); code != http.StatusUnauthorized {
		t.Fatalf("guest upload status = %d, want 401", code)
	}
	if code, _, _ := httpUploadMultipart(t, base+"/api/backup/upload?agent_id="+backup.LocalAgentID, "file", "../evil.tar", decBytes, token); code != http.StatusBadRequest {
		t.Fatalf("traversal upload status = %d, want 400", code)
	}
	// Delete first so re-upload adds clean ID.
	if delRes := call("backup/delete", "backup_id", backupID); delRes["success"] != true {
		t.Fatalf("backup/delete: %v", delRes)
	}
	upCode, upBody, upRaw := httpUploadMultipart(t, base+"/api/backup/upload?agent_id="+backup.LocalAgentID, "file", "reupload.tar", decBytes, token)
	if upCode != http.StatusCreated || upBody["backup_id"] != backupID {
		t.Fatalf("upload failed: %d %s", upCode, upRaw)
	}

	// Services backup.create and backup.create_automatic.
	if _, err := in.Hass.Services.Call(ctx, backup.Domain, "create", pyval.NewDict(), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("backup.create service failed: %v", err)
	}
	if _, err := in.Hass.Services.Call(ctx, backup.Domain, "create_automatic", pyval.NewDict(), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("backup.create_automatic service failed: %v", err)
	}

	// backup/start rejects normal admin user (OnlySystemUser).
	if r := call("backup/start"); r["success"] != false || r["error"].(map[string]any)["code"] != "only_system_user" {
		t.Fatalf("backup/start by non-system user = %v, want only_system_user", r)
	}

	// 10. backup/restore writes .HA_RESTORE and triggers restart signal, and ApplyPendingRestore restores state.
	markerPath := filepath.Join(d.dir, "post_backup_marker.txt")
	if err := os.WriteFile(markerPath, []byte("should-disappear-after-restore"), 0o644); err != nil {
		t.Fatal(err)
	}
	if r := call("backup/restore", "backup_id", backupID, "agent_id", backup.LocalAgentID); r["success"] != true {
		t.Fatalf("backup/restore: %v", r)
	}
	select {
	case restart := <-in.StopRequested():
		if !restart {
			t.Fatal("expected restart=true from StopRequested after backup/restore")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for StopRequested after backup/restore")
	}
	if err := ws.CloseNow(); err != nil {
		_ = err
	}
	in.Stop(context.Background())

	restored, err := backup.ApplyPendingRestore(d.dir, compat.HAVersion)
	if err != nil || !restored {
		t.Fatalf("ApplyPendingRestore = (%v, %v), want (true, nil)", restored, err)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("expected %s removed after restore, err=%v", markerPath, err)
	}
}

func TestOnboardingBackupEndpoints(t *testing.T) {
	t.Parallel()
	// Create a backup in a source dir, then upload & restore during un-onboarded state.
	srcDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(srcDir, "configuration.yaml"), []byte("homeassistant:\n  name: Restored Home\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srcMgr := backup.NewManager(backup.ManagerOptions{ConfigDir: srcDir, HAVersion: compat.HAVersion})
	mb, err := srcMgr.CreateBackup(context.Background(), backup.CreateBackupParams{
		Name:                 "onboarding-src",
		Password:             "ob-secret",
		IncludeHomeAssistant: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _, _, arcPath, err := srcMgr.OpenBackupDownload(context.Background(), mb.BackupID, backup.LocalAgentID)
	if err != nil {
		t.Fatal(err)
	}
	arcBytes, err := os.ReadFile(arcPath)
	if err != nil {
		t.Fatal(err)
	}

	// Start empty fresh instance (onboarding NOT finished).
	_, base := httpInstance(t, nil, "default_config:\n")
	infoCode, _, infoBody := httpGetWithAuth(t, base+"/api/onboarding/backup/info", "")
	if infoCode != http.StatusOK {
		t.Fatalf("GET /api/onboarding/backup/info = %d %s", infoCode, infoBody)
	}

	upCode, upMap, upRaw := httpUploadMultipart(t, base+"/api/onboarding/backup/upload?agent_id="+backup.LocalAgentID, "file", "ob.tar", arcBytes, "")
	if upCode != http.StatusCreated || upMap["backup_id"] != mb.BackupID {
		t.Fatalf("POST /api/onboarding/backup/upload = %d %s", upCode, upRaw)
	}

	// Bad password -> 400 incorrect_password
	rCode, rMap, rRaw := httpPostJSON(t, base+"/api/onboarding/backup/restore", map[string]any{
		"backup_id": mb.BackupID,
		"agent_id":  backup.LocalAgentID,
		"password":  "wrong-pw",
	}, "")
	if rCode != http.StatusBadRequest || rMap["code"] != "incorrect_password" {
		t.Fatalf("onboarding bad pw restore = %d %s", rCode, rRaw)
	}

	// Valid password -> 200
	rCode, _, rRaw = httpPostJSON(t, base+"/api/onboarding/backup/restore", map[string]any{
		"backup_id": mb.BackupID,
		"agent_id":  backup.LocalAgentID,
		"password":  "ob-secret",
	}, "")
	if rCode != http.StatusOK {
		t.Fatalf("onboarding valid restore = %d %s", rCode, rRaw)
	}

	// Complete onboarding and confirm /api/onboarding/backup/info returns 401.
	browserOnboard(t, base, map[string]any{"name": "Owner", "username": "owner", "password": "secret", "language": "en"})
	afterCode, _, _ := httpGetWithAuth(t, base+"/api/onboarding/backup/info", "")
	if afterCode != http.StatusUnauthorized {
		t.Fatalf("GET /api/onboarding/backup/info after onboarding = %d, want 401", afterCode)
	}
}

func TestOnboardingBackupIntegrationLoadedDefaultConfig(t *testing.T) {
	t.Parallel()
	_, base := httpInstance(t, nil, "default_config:\n")
	code, resp, raw := httpPostJSON(t, base+"/api/onboarding/integration/wait", map[string]any{
		"domain": "backup",
	}, "")
	if code != http.StatusOK {
		t.Fatalf("POST /api/onboarding/integration/wait = %d %s", code, raw)
	}
	if loaded, _ := resp["integration_loaded"].(bool); !loaded {
		t.Fatalf("integration_loaded = %v, want true (body=%s)", resp["integration_loaded"], raw)
	}
}
