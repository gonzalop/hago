package esphome

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
)

func TestCameraWaitersClearCancelAndError(t *testing.T) {
	rd := newRuntimeEntryData("entry-cam", "dev-cam", nil)
	rd.Available = true

	cam := newCamera(nil, rd, &pb.ListEntitiesCameraResponse{Key: 1, ObjectId: "cam", Name: "Cam"}).(*esphomeCamera)

	// sendCommand fails when Conn is nil; waiter must be removed and error returned.
	if _, err := cam.CameraImage(context.Background(), nil, nil); err == nil {
		t.Fatal("expected error when disconnected")
	}
	cam.waitMu.Lock()
	if len(cam.waiters) != 0 {
		cam.waitMu.Unlock()
		t.Fatalf("waiters leaked after sendCommand error: %d", len(cam.waiters))
	}
	cam.waitMu.Unlock()

	// applyState(nil, false) must wake waiting callers instead of stranding them.
	ch := make(chan bool, 1)
	cam.waitMu.Lock()
	cam.waiters = append(cam.waiters, ch)
	cam.waitMu.Unlock()

	cam.applyState(nil, false)
	select {
	case ok := <-ch:
		if ok {
			t.Fatal("expected ok=false when state cleared")
		}
	case <-time.After(time.Second):
		t.Fatal("waiter was stranded on applyState(nil, false)")
	}
}

func TestClimateNaNTargetHumidity(t *testing.T) {
	rd := newRuntimeEntryData("entry-clim", "dev-clim", nil)
	clim := newClimate(nil, rd, &pb.ListEntitiesClimateResponse{
		Key:          1,
		ObjectId:     "hvac",
		Name:         "HVAC",
		FeatureFlags: climateFeatTargetHumidity,
	}).(*esphomeClimate)

	clim.applyState(&pb.ClimateStateResponse{
		Key:            1,
		TargetHumidity: float32(math.NaN()),
	}, true)
	if clim.AttrTargetHumidity != nil {
		t.Fatalf("AttrTargetHumidity on NaN = %v, want nil", clim.AttrTargetHumidity)
	}
}
