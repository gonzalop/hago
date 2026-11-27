package zwavejs

import (
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// TestAdminWSBackupNVM follows HA's test_backup_nvm.
func TestAdminWSBackupNVM(t *testing.T) {
	a := newAdminWS(t)
	entry := a.env.entryID
	a.handle(map[string]any{"controller.backup_nvm_raw": map[string]any{"nvmData": "test"}})

	id := a.send("zwave_js/backup_nvm", "entry_id", entry)
	jsonEq(t, "finished", a.recv(id)["event"], `{"event":"finished","data":"test"}`)
	if m := a.recv(id); m["type"] != "result" || m["success"] != true {
		t.Fatalf("backup_nvm result %v", m)
	}
	a.env.fs.sendEvent(map[string]any{"source": "controller", "event": "nvm backup progress", "bytesRead": 25, "total": 100})
	jsonEq(t, "progress", a.recv(id)["event"], `{"event":"nvm backup progress","bytesRead":25,"total":100}`)

	a.handle(map[string]any{"controller.backup_nvm_raw": fakeFailure{code: "Backup failed"}})
	if code, _ := a.callErr("zwave_js/backup_nvm", "entry_id", entry); code != "Backup failed" {
		t.Errorf("failed backup: %s", code)
	}
}

// TestAdminWSInvokeCCAPI follows HA's test_invoke_cc_api.
func TestAdminWSInvokeCCAPI(t *testing.T) {
	a := newAdminWS(t)
	reqs := make(chan map[string]any, 4)
	a.handle(map[string]any{"endpoint.invoke_cc_api": func(req map[string]any) any { reqs <- req; return map[string]any{"response": true} }})
	next := func() map[string]any {
		t.Helper()
		select {
		case r := <-reqs:
			delete(r, "messageId")
			return r
		case <-time.After(3 * time.Second):
			t.Fatal("no invoke_cc_api request")
			return nil
		}
	}
	params := func() *pyval.List { return pyval.NewList(int64(1), int64(2)) }
	want := `{"command":"endpoint.invoke_cc_api","nodeId":3,"endpoint":0,"commandClass":37,"methodName":"someMethod","args":[1,2]}`

	// wait_for_result=False (the default): sent, result None.
	if res := a.call("zwave_js/invoke_cc_api", "device_id", a.env.node3ID, "command_class", 37,
		"method_name", "someMethod", "parameters", params()); res != nil {
		t.Errorf("no-wait result %v", res)
	}
	jsonEq(t, "no-wait request", next(), want)

	if res := a.call("zwave_js/invoke_cc_api", "device_id", a.env.node3ID, "command_class", 37, "endpoint", 0,
		"method_name", "someMethod", "parameters", params(), "wait_for_result", true); res != true {
		t.Errorf("wait result %v", res)
	}
	jsonEq(t, "wait request", next(), want)

	// A command class the endpoint lacks, an unknown one, a server error.
	if code, msg := a.callErr("zwave_js/invoke_cc_api", "device_id", a.env.node3ID, "command_class", 67,
		"method_name", "m", "parameters", params()); code != "NotFoundError" || msg != "Command class 67 not found on endpoint Endpoint(node_id=3, index=0)" {
		t.Errorf("missing CC: %s %q", code, msg)
	}
	if code, _ := a.callErr("zwave_js/invoke_cc_api", "device_id", a.env.node3ID, "command_class", 9999,
		"method_name", "m", "parameters", params()); code != "invalid_format" {
		t.Errorf("unknown CC: %s", code)
	}
	zcode := 5
	a.handle(map[string]any{"endpoint.invoke_cc_api": fakeFailure{code: "zwave_error", message: "boom", zwaveCode: &zcode}})
	if code, msg := a.callErr("zwave_js/invoke_cc_api", "device_id", a.env.node3ID, "command_class", 37,
		"method_name", "m", "parameters", params(), "wait_for_result", true); code != "FailedZWaveCommand" || msg != "zwave_error: Z-Wave error 5 - boom" {
		t.Errorf("server error: %s %q", code, msg)
	}
}
