package esphome

import "testing"

func TestSubscribeStateUpdateUniqueID(t *testing.T) {
	rd := newRuntimeEntryData("entry1", "dev1", nil)
	slot := stateSlot{kind: stateKindSensor, deviceID: 0, key: 1}
	var calls int
	unsub1 := rd.subscribeStateUpdate(slot, func() {})
	unsub2 := rd.subscribeStateUpdate(slot, func() { calls++ })
	defer unsub2()

	// Unsubscribing the superseded callback must not remove the active one.
	unsub1()
	rd.subMu.Lock()
	fn := rd.stateSubs[slot].fn
	rd.subMu.Unlock()
	if fn == nil {
		t.Fatal("old unsub deleted active state subscriber")
	}
	fn()
	if calls != 1 {
		t.Fatalf("calls = %d, want 1", calls)
	}
}
