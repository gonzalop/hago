package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
)

// Controller reset, NVM restore and firmware upload commands.

// HardReset is driver.hard_reset: it wipes the controller (new home id).
func (c *Client) HardReset(ctx context.Context) error {
	return c.sendDecode(ctx, "driver.hard_reset", nil, nil)
}

// RestoreNVMBase64 is controller.restore_nvm with base64 data and the
// migrate options.
func (c *Client) RestoreNVMBase64(ctx context.Context, data string, migrateOptions map[string]any) error {
	if migrateOptions == nil {
		migrateOptions = map[string]any{}
	}
	return c.sendDecode(ctx, "controller.restore_nvm", map[string]any{
		"nvmData": data, "migrateOptions": migrateOptions,
	}, nil)
}

// FirmwareFile is FirmwareUpdateData (NodeFirmwareUpdateData when Target
// is set).
type FirmwareFile struct {
	Filename string
	File     []byte
	Target   *int
}

func (f FirmwareFile) toDict() map[string]any {
	d := map[string]any{"filename": f.Filename, "file": base64.StdEncoding.EncodeToString(f.File)}
	if f.Target != nil {
		d["firmwareTarget"] = *f.Target
	}
	return d
}

// oneShot runs command on a new connection to url (zwave_js_server's
// firmware.py helpers), so the upload does not hold the main connection.
func oneShot(ctx context.Context, url string, command string, args map[string]any) (json.RawMessage, error) {
	c := New(url, Options{})
	if err := c.Connect(ctx); err != nil {
		return nil, err
	}
	defer func() { _ = c.Disconnect() }()
	return c.SendCommand(ctx, command, args)
}

// UpdateFirmware is firmware.update_firmware: node.update_firmware on a new
// connection; the result is the raw NodeFirmwareUpdateResult.
func UpdateFirmware(ctx context.Context, url string, nodeID int, files []FirmwareFile) (json.RawMessage, error) {
	updates := make([]map[string]any, len(files))
	for i, f := range files {
		updates[i] = f.toDict()
	}
	return oneShot(ctx, url, "node.update_firmware", map[string]any{"nodeId": nodeID, "updates": updates})
}

// FirmwareUpdateOTW is firmware.driver_firmware_update_otw:
// driver.firmware_update_otw on a new connection. A wrong file can brick
// the controller.
func FirmwareUpdateOTW(ctx context.Context, url string, f FirmwareFile) (json.RawMessage, error) {
	return oneShot(ctx, url, "driver.firmware_update_otw", f.toDict())
}
