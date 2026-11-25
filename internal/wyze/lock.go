package wyze

import (
	"context"
)

// Lock represents a Wyze Lock or Wyze Lock Bolt.
type Lock struct {
	Device
	Unlocked  bool
	Locking   bool
	Unlocking bool
	DoorOpen  bool
	TrashMode bool
	BLEID     string
	BLEToken  string
}

// NewLock creates a Lock from a base Device.
func NewLock(dev Device) Lock {
	return Lock{Device: dev}
}

// GetLocks returns all Wyze Locks on the account.
func (c *Client) GetLocks(ctx context.Context) ([]Lock, error) {
	devs, err := c.GetCachedDevices(ctx)
	if err != nil {
		return nil, err
	}
	var out []Lock
	for _, dev := range devs {
		if dev.Type() == DeviceTypeLock {
			out = append(out, NewLock(dev))
		}
	}
	return out, nil
}

// UpdateLock fetches lock status (and BLE token for YD_BT1) from the Ford API.
func (c *Client) UpdateLock(ctx context.Context, l Lock) (Lock, error) {
	info, err := c.GetLockInfo(ctx, l.Device)
	if err != nil {
		return l, err
	}
	devMap, _ := info["device"].(map[string]any)
	if devMap != nil {
		l.Raw = devMap
	}
	if l.ProductModel == "YD_BT1" {
		bleInfo, err := c.GetLockBLEToken(ctx, l.Device)
		if err != nil {
			return l, err
		}
		if tokMap, ok := bleInfo["token"].(map[string]any); ok {
			if l.Raw == nil {
				l.Raw = map[string]any{}
			}
			l.Raw["token"] = tokMap
			l.BLEID = strVal(tokMap["id"])
			if enc := strVal(tokMap["token"]); enc != "" {
				if dec, err := DecryptCBC(FordAppSecret[:16], enc); err == nil {
					l.BLEToken = dec
				}
			}
		}
	}

	if v, ok := intVal(l.Raw["onoff_line"]); ok {
		l.Available = v == 1
	} else {
		l.Available = false
	}
	if v, ok := intVal(l.Raw["door_open_status"]); ok {
		l.DoorOpen = v == 1
	} else {
		l.DoorOpen = false
	}
	if v, ok := intVal(l.Raw["trash_mode"]); ok {
		l.TrashMode = v == 1
	} else {
		l.TrashMode = false
	}

	if status, ok := l.Raw["locker_status"].(map[string]any); ok {
		if v, ok := intVal(status["hardlock"]); ok {
			l.Unlocked = v == 2
		} else {
			l.Unlocked = false
		}
	}

	if l.Unlocked && l.Unlocking {
		l.Unlocking = false
	}
	if !l.Unlocked && l.Locking {
		l.Locking = false
	}
	return l, nil
}

// LockDoor remotely locks a Wyze Lock.
func (c *Client) LockDoor(ctx context.Context, l Lock) error {
	return c.LockControl(ctx, l.Device, "remoteLock")
}

// UnlockDoor remotely unlocks a Wyze Lock.
func (c *Client) UnlockDoor(ctx context.Context, l Lock) error {
	return c.LockControl(ctx, l.Device, "remoteUnlock")
}
