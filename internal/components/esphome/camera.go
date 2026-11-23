package esphome

import (
	"context"
	"slices"
	"sync"

	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/entity"
	"google.golang.org/protobuf/proto"
)

// shortcut: camera MJPEG stream reuses camera proxy's stillStream polling CameraImage (no dedicated Stream=true MJPEG interface in camera package).

type esphomeCamera struct {
	camera.Entity
	esp *esphomeEntity

	waitMu  sync.Mutex
	waiters []chan bool
	lastImg []byte
}

func newCamera(esp *ESPHome, rd *RuntimeEntryData, info proto.Message) entity.Entity {
	e := &esphomeCamera{}
	e.ContentType = camera.DefaultContentType
	initEsphomeEntity(e, &e.esp, esp, rd, camera.Domain, info)
	return e
}

func (e *esphomeCamera) applyStaticInfo(proto.Message) {}

func (e *esphomeCamera) applyState(msg proto.Message, hasState bool) {
	e.waitMu.Lock()
	if hasState {
		st := msg.(*pb.CameraImageResponse)
		e.lastImg = append([]byte(nil), st.Data...)
	} else {
		e.lastImg = nil
	}
	waiters := e.waiters
	e.waiters = nil
	e.waitMu.Unlock()

	if hasState {
		notifyWaiters(waiters, true)
	}
}

func (e *esphomeCamera) setWaiters(ok bool) {
	e.waitMu.Lock()
	waiters := e.waiters
	e.waiters = nil
	e.waitMu.Unlock()
	notifyWaiters(waiters, ok)
}

func notifyWaiters(waiters []chan bool, ok bool) {
	for _, ch := range waiters {
		select {
		case ch <- ok:
		default:
		}
	}
}

func (e *esphomeCamera) removeWaiter(target chan bool) {
	e.waitMu.Lock()
	defer e.waitMu.Unlock()
	e.waiters = slices.DeleteFunc(e.waiters, func(ch chan bool) bool { return ch == target })
}

func (e *esphomeCamera) onDeviceUpdated(avail bool) {
	if !avail {
		e.setWaiters(false)
	}
}

func (e *esphomeCamera) writeOnDeviceUpdate() bool { return false }

func (e *esphomeCamera) AddedToHass(context.Context) error {
	e.OnRemove(func() { e.setWaiters(false) })
	e.esp.addedToHass()
	return nil
}

func (e *esphomeCamera) CameraImage(ctx context.Context, _, _ *int) ([]byte, error) {
	if !e.esp.rd.isAvailable() {
		return nil, nil
	}
	ch := make(chan bool, 1)
	e.waitMu.Lock()
	e.waiters = append(e.waiters, ch)
	e.waitMu.Unlock()

	if err := e.esp.sendCommand(&pb.CameraImageRequest{Single: true}); err != nil {
		e.removeWaiter(ch)
		return nil, err
	}

	select {
	case ok := <-ch:
		if !ok {
			return nil, nil
		}
		e.waitMu.Lock()
		img := append([]byte(nil), e.lastImg...)
		e.waitMu.Unlock()
		return img, nil
	case <-ctx.Done():
		e.removeWaiter(ch)
		return nil, ctx.Err()
	}
}
