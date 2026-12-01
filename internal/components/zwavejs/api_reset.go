package zwavejs

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// The commands of HA's zwave_js API (api.py) that rewrite the controller:
// NVM restore, hard reset and the firmware upload view.

// driverReadyEventTimeout is DRIVER_READY_EVENT_TIMEOUT.
const driverReadyEventTimeout = 60 * time.Second

// firmwareUploadMaxSize is the upload view's client_max_size.
const firmwareUploadMaxSize = 10 << 20

func (z *ZWaveJS) registerResetWS(reg func(typ string, admin bool, h wsapi.Handler, fields ...schema.Field)) {
	reg("zwave_js/hard_reset_controller", true, z.wsHardResetController, entryIDField)
	reg("zwave_js/restore_nvm", true, z.wsRestoreNVM, entryIDField,
		schema.F(schema.Required("data"), schema.Str))
}

// waitForDriverReady is async_wait_for_driver_ready_event: armed before the
// command, the returned function waits for the driver ready event and for
// the entry to be loaded again, giving up after driverReadyEventTimeout.
func (r *EntryRuntime) waitForDriverReady() (wait func(), cancel func()) {
	ready, loaded := make(chan struct{}), make(chan struct{})
	var readyOnce, loadedOnce, cancelOnce sync.Once
	unReady := r.driver.Once("driver ready", func(client.Event) { readyOnce.Do(func() { close(ready) }) })
	unState := r.entry.OnStateChange(func() {
		if st, _ := r.entry.State(); st == configentries.Loaded {
			loadedOnce.Do(func() { close(loaded) })
		}
	})
	cancel = func() {
		cancelOnce.Do(func() {
			unReady()
			unState()
		})
	}
	wait = func() {
		defer cancel()
		t := time.NewTimer(driverReadyEventTimeout)
		defer t.Stop()
		for _, ch := range []chan struct{}{ready, loaded} {
			select {
			case <-ch:
			case <-t.C:
				return
			}
		}
	}
	return wait, cancel
}

// updateUniqueIDFromServer sets the entry's unique id to the home id the
// server now reports (the controller's state in the client is stale).
func (z *ZWaveJS) updateUniqueIDFromServer(entry *configentries.Entry, after string) {
	ctx, cancel := context.WithTimeout(bg(), serverVersionTimeout)
	defer cancel()
	ver, err := z.getServerVersion(ctx, strFromDict(entry.Data(), ConfURL))
	if err != nil {
		// The stale unique id is left to a repair after the reload.
		z.log.Error("Failed to get server version, cannot update config entry unique id with new home id, after " + after)
		return
	}
	uid := any(strconv.FormatUint(uint64(ver.HomeID), 10))
	_, _ = z.o.ConfigEntries.Update(entry, configentries.Update{UniqueID: &uid})
}

// --- hard_reset_controller ---

// wsHardResetController resets the controller; the result is the id of the
// first device then registered for the entry (the new controller's).
func (z *ZWaveJS) wsHardResetController(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	id, entry := msg.ID, rt.entry
	subs := &unsubs{}
	c.Subscribe(id, subs.cancel)
	var sent sync.Once
	subs.add(z.deviceAdded.connect(func(dev *registry.DeviceEntry) {
		if dev.ConfigEntryID != entry.EntryID {
			return
		}
		sent.Do(func() {
			c.SendResult(id, dev.ID)
			subs.cancel()
		})
	}))
	wait, cancelWait := rt.waitForDriverReady()
	defer cancelWait()
	if err := rt.client.HardReset(bg()); err != nil {
		subs.cancel()
		return failed(c, id, err)
	}
	wait()
	z.updateUniqueIDFromServer(entry, "controller reset")
	_ = z.o.ConfigEntries.ScheduleReload(entry.EntryID)
	return nil
}

// --- restore_nvm ---

func (z *ZWaveJS) wsRestoreNVM(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	id, entry := msg.ID, rt.entry
	ctrl := rt.Driver().Controller
	forward := func(ev client.Event) {
		c.SendEvent(id, pyval.DictOf("event", ev.Type,
			"bytesRead", goToPyval(ev.Raw["bytesRead"]), "bytesWritten", goToPyval(ev.Raw["bytesWritten"]),
			"total", goToPyval(ev.Raw["total"])))
	}
	subs := &unsubs{}
	c.Subscribe(id, subs.cancel)
	defer subs.cancel()
	subs.add(ctrl.On("nvm convert progress", forward), ctrl.On("nvm restore progress", forward))
	wait, cancelWait := rt.waitForDriverReady()
	defer cancelWait()
	if err := rt.client.RestoreNVMBase64(bg(), msg.Str("data"), map[string]any{"preserveRoutes": false}); err != nil {
		return failed(c, id, err)
	}
	wait()
	z.updateUniqueIDFromServer(entry, "controller NVM restore")
	if _, err := z.o.ConfigEntries.Reload(bg(), entry.EntryID); err != nil {
		return err
	}
	c.SendEvent(id, pyval.DictOf("event", "finished"))
	c.SendResult(id, nil)
	return nil
}

// --- Firmware upload (FirmwareUploadView) ---

func (z *ZWaveJS) registerFirmwareUploadView(srv *httpapi.Server) error {
	return srv.RegisterView(&httpapi.View{
		URL:         "/api/zwave_js/firmware/upload/{device_id}",
		Name:        "api:zwave_js:firmware:upload",
		MaxBodySize: firmwareUploadMaxSize,
		Methods:     map[string]httpapi.HandlerFunc{http.MethodPost: z.handleFirmwareUpload},
	})
}

// firmwareUploadError is the 400 for a BaseZwaveJSServerError (its str),
// or nil for any other error.
//
// shortcut: connection errors use the Go error text, not the Python
// exception's str.
func firmwareUploadError(err error) *httpapi.StatusError {
	if fc, ok := errors.AsType[*client.FailedCommandError](err); ok {
		return httpapi.Errorf(http.StatusBadRequest, "400: %s", fc.HAMessage())
	}
	if _, ok := errors.AsType[*client.InvalidServerVersionError](err); ok ||
		errors.Is(err, client.ErrCannotConnect) || errors.Is(err, client.ErrNotConnected) || errors.Is(err, client.ErrConnectionClosed) {
		return httpapi.Errorf(http.StatusBadRequest, "400: %s", err.Error())
	}
	return nil
}

// handleFirmwareUpload updates a node's firmware, or the controller's (OTW)
// when the device is the controller, from the multipart "file" field.
func (z *ZWaveJS) handleFirmwareUpload(w http.ResponseWriter, r *http.Request) error {
	if u := httpapi.Info(r).User; u == nil || !u.IsAdmin() {
		return &core.Unauthorized{}
	}
	rt, node, err := z.runtimeAndNodeForDevice(r.PathValue("device_id"))
	if err != nil {
		if strings.Contains(err.Error(), "not loaded") {
			return &httpapi.StatusError{Code: http.StatusBadRequest}
		}
		return &httpapi.StatusError{Code: http.StatusNotFound}
	}
	if err := r.ParseMultipartForm(firmwareUploadMaxSize); err != nil {
		if _, tooBig := errors.AsType[*http.MaxBytesError](err); tooBig {
			return &httpapi.StatusError{Code: http.StatusRequestEntityTooLarge}
		}
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}
	defer func() { _ = r.MultipartForm.RemoveAll() }()
	files := r.MultipartForm.File["file"]
	if len(files) == 0 {
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}
	fh := files[0]
	f, err := fh.Open()
	if err != nil {
		return err
	}
	data, err := io.ReadAll(f)
	_ = f.Close()
	if err != nil {
		return err
	}
	fw := client.FirmwareFile{Filename: fh.Filename, File: data}
	url := rt.client.URL()
	if own := rt.Driver().Controller.OwnNode(); own != nil && own.NodeID == node.NodeID {
		_, err = client.FirmwareUpdateOTW(r.Context(), url, fw)
	} else {
		if vs := r.MultipartForm.Value["target"]; len(vs) > 0 {
			t, convErr := strconv.Atoi(strings.TrimSpace(vs[0]))
			if convErr != nil {
				return httpapi.Errorf(http.StatusBadRequest, "400: invalid target %q", vs[0])
			}
			fw.Target = &t
		}
		_, err = client.UpdateFirmware(r.Context(), url, node.NodeID, []client.FirmwareFile{fw})
	}
	if err != nil {
		if se := firmwareUploadError(err); se != nil {
			return se
		}
		return err
	}
	return httpapi.JSON(w, r, http.StatusOK, nil)
}
