package zwavejs

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
)

// newHomeID makes the server report homeID to later version probes, and
// counts the times the entry is loaded from now on.
func newHomeID(a *adminWS, homeID uint32) (loads *atomic.Int32) {
	a.env.z.o.GetServerVersion = func(context.Context, string) (*client.VersionInfo, error) {
		return &client.VersionInfo{HomeID: homeID, MaxSchemaVersion: 40}, nil
	}
	entry := a.env.entries.Entry(a.env.entryID)
	loads = &atomic.Int32{}
	a.t.Cleanup(entry.OnStateChange(func() {
		if st, _ := entry.State(); st == configentries.Loaded {
			loads.Add(1)
		}
	}))
	return loads
}

func (a *adminWS) uniqueID() any { return a.env.entries.Entry(a.env.entryID).UniqueID() }

// TestAdminWSRestoreNVM follows HA's test_restore_nvm.
func TestAdminWSRestoreNVM(t *testing.T) {
	a := newAdminWS(t)
	loads := newHomeID(a, 1234)

	id := a.send("zwave_js/restore_nvm", "entry_id", a.env.entryID, "data", "dGVzdA==")
	cmd := a.env.fs.waitCmd("controller.restore_nvm")
	jsonEq(t, "restore_nvm", map[string]any{"nvmData": cmd.Raw["nvmData"], "migrateOptions": cmd.Raw["migrateOptions"]},
		`{"nvmData":"dGVzdA==","migrateOptions":{"preserveRoutes":false}}`)
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "nvm convert progress", "bytesRead": 100, "total": 200})
	jsonEq(t, "convert", a.recv(id)["event"], `{"event":"nvm convert progress","bytesRead":100,"bytesWritten":null,"total":200}`)
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "nvm restore progress", "bytesWritten": 150, "total": 200})
	jsonEq(t, "restore", a.recv(id)["event"], `{"event":"nvm restore progress","bytesRead":null,"bytesWritten":150,"total":200}`)
	a.env.fs.sendEvent(map[string]any{"source": "driver", "event": "driver ready"})

	jsonEq(t, "finished", a.recv(id)["event"], `{"event":"finished"}`)
	if m := a.recv(id); m["type"] != "result" || m["success"] != true {
		t.Fatalf("restore_nvm result %v", m)
	}
	if uid := a.uniqueID(); uid != "1234" {
		t.Errorf("unique_id = %v", uid)
	}
	// The driver ready reload, then the restore's own.
	if n := loads.Load(); n != 2 {
		t.Errorf("loaded %d times", n)
	}

	a.handle(map[string]any{"controller.restore_nvm": fakeFailure{code: "Restore failed"}})
	if code, _ := a.callErr("zwave_js/restore_nvm", "entry_id", a.env.entryID, "data", "dGVzdA=="); code != "Restore failed" {
		t.Errorf("failed restore: %s", code)
	}
}

// TestAdminWSHardResetController follows HA's test_hard_reset_controller.
func TestAdminWSHardResetController(t *testing.T) {
	a := newAdminWS(t)
	loads := newHomeID(a, 1234)
	ctrlDev := a.env.reg.Devices.GetDeviceByIdentifier(GetDeviceIdentifier(0xdeadbeef, 1), a.env.entryID)

	id := a.send("zwave_js/hard_reset_controller", "entry_id", a.env.entryID)
	a.env.fs.waitCmd("driver.hard_reset")
	a.env.fs.sendEvent(map[string]any{"source": "driver", "event": "driver ready"})
	if m := a.recv(id); m["success"] != true || m["result"] != ctrlDev.ID {
		t.Fatalf("hard_reset_controller result %v, want %s", m, ctrlDev.ID)
	}
	waitFor(t, func() bool { return a.uniqueID() == "1234" && loads.Load() == 2 })

	a.handle(map[string]any{"driver.hard_reset": fakeFailure{code: "Reset failed"}})
	if code, _ := a.callErr("zwave_js/hard_reset_controller", "entry_id", a.env.entryID); code != "Reset failed" {
		t.Errorf("failed reset: %s", code)
	}
}

type fwUser struct{ admin bool }

func (u *fwUser) UserID() string  { return "u1" }
func (u *fwUser) IsActive() bool  { return true }
func (u *fwUser) IsAdmin() bool   { return u.admin }
func (u *fwUser) LocalOnly() bool { return false }

func firmwareRequest(t *testing.T, deviceID string, admin bool, fields map[string]string, file []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	if file != nil {
		fw, _ := mw.CreateFormFile("file", "file")
		_, _ = fw.Write(file)
	}
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	_ = mw.Close()
	r := httptest.NewRequest(http.MethodPost, "/api/zwave_js/firmware/upload/"+deviceID, &body)
	r.Header.Set("Content-Type", mw.FormDataContentType())
	r.SetPathValue("device_id", deviceID)
	return httpapi.WithInfo(r, &httpapi.RequestInfo{User: &fwUser{admin: admin}})
}

// TestFirmwareUploadView follows HA's test_firmware_upload_view*.
func TestFirmwareUploadView(t *testing.T) {
	a := newAdminWS(t)
	z := a.env.z
	ctrlDev := a.env.reg.Devices.GetDeviceByIdentifier(GetDeviceIdentifier(0xdeadbeef, 1), a.env.entryID)
	upload := func(deviceID string, admin bool, fields map[string]string, file []byte) (*httptest.ResponseRecorder, error) {
		rec := httptest.NewRecorder()
		return rec, z.handleFirmwareUpload(rec, firmwareRequest(t, deviceID, admin, fields, file))
	}
	status := func(err error) int {
		if se, ok := errors.AsType[*httpapi.StatusError](err); ok {
			return se.Code
		}
		return 0
	}

	rec, err := upload(a.env.node2ID, true, map[string]string{"target": "15"}, []byte("fw"))
	if err != nil || rec.Code != http.StatusOK || rec.Body.String() != "null" {
		t.Fatalf("node upload: %v %d %q", err, rec.Code, rec.Body.String())
	}
	cmd := a.env.fs.waitCmd("node.update_firmware")
	jsonEq(t, "update_firmware", map[string]any{"nodeId": cmd.Raw["nodeId"], "updates": cmd.Raw["updates"]},
		`{"nodeId":2,"updates":[{"filename":"file","file":"`+base64.StdEncoding.EncodeToString([]byte("fw"))+`","firmwareTarget":15}]}`)

	if _, err := upload(ctrlDev.ID, true, nil, []byte("fw")); err != nil {
		t.Fatalf("controller upload: %v", err)
	}
	cmd = a.env.fs.waitCmd("driver.firmware_update_otw")
	jsonEq(t, "firmware_update_otw", map[string]any{"filename": cmd.Raw["filename"], "file": cmd.Raw["file"], "firmwareTarget": cmd.Raw["firmwareTarget"]},
		`{"filename":"file","file":"Znc=","firmwareTarget":null}`)

	a.handle(map[string]any{"node.update_firmware": fakeFailure{code: "test", message: "Test"}})
	_, err = upload(a.env.node2ID, true, nil, []byte("fw"))
	if se, ok := errors.AsType[*httpapi.StatusError](err); !ok || se.Code != http.StatusBadRequest || se.Text != "400: test: Test" {
		t.Errorf("failed upload: %v", err)
	}

	if _, err := upload(a.env.node2ID, false, nil, []byte("fw")); !errors.As(err, new(*core.Unauthorized)) {
		t.Errorf("non-admin: %v", err)
	}
	if _, err := upload("invalid", true, nil, []byte("fw")); status(err) != http.StatusNotFound {
		t.Errorf("unknown device: %v", err)
	}
	if _, err := upload(a.env.node2ID, true, map[string]string{"file": "not a file"}, nil); status(err) != http.StatusBadRequest {
		t.Errorf("no file: %v", err)
	}
	if _, err := a.env.entries.Unload(context.Background(), a.env.entryID); err != nil {
		t.Fatal(err)
	}
	if _, err := upload(a.env.node2ID, true, nil, []byte("fw")); status(err) != http.StatusBadRequest {
		t.Errorf("not loaded: %v", err)
	}
}
