package zwavejs

import (
	"context"
	"fmt"
	"sort"
	"strconv"

	"github.com/gonzalop/hago/internal/components/lock"
	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

const (
	doorLockModeUnsecured = 0
	doorLockModeUnknown   = 254
	doorLockModeSecured   = 255

	userIDStatusAvailable = 0
	userIDStatusEnabled   = 1
)

type zwaveLock struct {
	lock.Entity
	zwaveBase
}

func buildLockEntities(rt *EntryRuntime, info *DiscoveryInfo) []entity.Entity {
	return []entity.Entity{newZWaveLock(rt, info)}
}

func newZWaveLock(rt *EntryRuntime, info *DiscoveryInfo) *zwaveLock {
	e := &zwaveLock{}
	e.initBase(&e.Base, rt, info)
	return e
}

func (e *zwaveLock) Available() bool { return e.available() }

func (e *zwaveLock) AddedToHass(_ context.Context) error {
	e.addedToHass(e)
	return nil
}

func (e *zwaveLock) IsLocked() *bool {
	pv := e.primaryValue()
	if pv == nil || pv.Value == nil {
		return nil
	}
	switch pv.CommandClass {
	case client.CCDoorLock:
		v, ok := toInt(pv.Value)
		if !ok || v == doorLockModeUnknown {
			return nil
		}
		locked := v == doorLockModeSecured
		return &locked
	case client.CCLock:
		b, ok := pv.Value.(bool)
		if !ok {
			return nil
		}
		return &b
	default:
		return nil
	}
}

func (e *zwaveLock) setLockState(ctx context.Context, locked bool) error {
	pv := e.primaryValue()
	if pv == nil {
		return nil
	}
	var prop string
	var target any
	switch pv.CommandClass {
	case client.CCDoorLock:
		prop = "targetMode"
		if locked {
			target = doorLockModeSecured
		} else {
			target = doorLockModeUnsecured
		}
	case client.CCLock:
		prop = "locked"
		target = locked
	default:
		return nil
	}
	targetVal := e.getZWaveValue(client.StringKey(prop), nil, nil, nil, false, false)
	if targetVal == nil {
		return nil
	}
	return e.setValue(ctx, targetVal, target, nil)
}

func (e *zwaveLock) Lock(ctx context.Context, _ *pyval.Dict) error {
	return e.setLockState(ctx, true)
}

func (e *zwaveLock) Unlock(ctx context.Context, _ *pyval.Dict) error {
	return e.setLockState(ctx, false)
}

// LockUsercodeSlot represents a single User Code CC slot on a Z-Wave lock.
type LockUsercodeSlot struct {
	CodeSlot int
	Usercode any
	InUse    *bool
}

// SetLockUsercode sets the usercode at codeSlot via User Code CC.
func (e *zwaveLock) SetLockUsercode(ctx context.Context, codeSlot int, usercode string) error {
	cc := client.CCUserCode
	pk := client.IntKey(codeSlot)
	val := e.getZWaveValue(client.StringKey("userCode"), &cc, nil, &pk, false, false)
	if val == nil {
		return fmt.Errorf("usercode slot %d not found on %s", codeSlot, e.EntityID())
	}
	return e.setValue(ctx, val, usercode, nil)
}

// ClearLockUsercode clears the usercode at codeSlot by setting userIdStatus to Available (0).
func (e *zwaveLock) ClearLockUsercode(ctx context.Context, codeSlot int) error {
	cc := client.CCUserCode
	pk := client.IntKey(codeSlot)
	val := e.getZWaveValue(client.StringKey("userIdStatus"), &cc, nil, &pk, false, false)
	if val == nil {
		return fmt.Errorf("usercode status slot %d not found on %s", codeSlot, e.EntityID())
	}
	return e.setValue(ctx, val, userIDStatusAvailable, nil)
}

// GetLockUsercode returns the usercode slot info for codeSlot.
func (e *zwaveLock) GetLockUsercode(codeSlot int) (*LockUsercodeSlot, error) {
	cc := client.CCUserCode
	pk := client.IntKey(codeSlot)
	codeVal := e.getZWaveValue(client.StringKey("userCode"), &cc, nil, &pk, false, false)
	statusVal := e.getZWaveValue(client.StringKey("userIdStatus"), &cc, nil, &pk, false, false)
	if codeVal == nil && statusVal == nil {
		return nil, fmt.Errorf("usercode slot %d not found on %s", codeSlot, e.EntityID())
	}
	slot := &LockUsercodeSlot{CodeSlot: codeSlot}
	if codeVal != nil {
		slot.Usercode = codeVal.Value
	}
	if statusVal != nil && statusVal.Value != nil {
		if st, ok := toInt(statusVal.Value); ok {
			inUse := st == userIDStatusEnabled
			slot.InUse = &inUse
		}
	}
	return slot, nil
}

// GetAllLockUsercodes returns all User Code CC slots discovered on the lock node.
func (e *zwaveLock) GetAllLockUsercodes() []LockUsercodeSlot {
	slotSet := make(map[int]struct{})
	for _, v := range e.info.Node.AllValues() {
		if v.CommandClass != client.CCUserCode {
			continue
		}
		if v.Property.Str != "userCode" && v.Property.Str != "userIdStatus" {
			continue
		}
		if v.PropertyKey != nil && v.PropertyKey.IsInt && v.PropertyKey.Int > 0 {
			slotSet[v.PropertyKey.Int] = struct{}{}
		} else if v.PropertyKey != nil {
			if slotNum, err := strconv.Atoi(v.PropertyKey.String()); err == nil && slotNum > 0 {
				slotSet[slotNum] = struct{}{}
			}
		}
	}
	nums := make([]int, 0, len(slotSet))
	for n := range slotSet {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	out := make([]LockUsercodeSlot, 0, len(nums))
	for _, n := range nums {
		if slot, err := e.GetLockUsercode(n); err == nil {
			out = append(out, *slot)
		}
	}
	return out
}

// SetLockConfiguration invokes Door Lock CC setConfiguration on the lock's endpoint.
func (e *zwaveLock) SetLockConfiguration(ctx context.Context, config map[string]any) error {
	pv := e.primaryValue()
	if pv == nil {
		return nil
	}
	_, err := e.rt.client.InvokeCCAPI(
		ctx,
		e.info.Node.NodeID,
		pv.Endpoint,
		client.CCDoorLock,
		"setConfiguration",
		[]any{config},
	)
	return err
}
