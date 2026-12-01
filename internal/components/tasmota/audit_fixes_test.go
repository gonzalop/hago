package tasmota

import (
	"context"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/components/mqtt"
)

func TestTasmotaLightAndCoverConcurrentStateAndConfig(_ *testing.T) {
	cfg := &tasmotaConfig{
		MAC:         "AABBCCDDEEFF",
		Topic:       "tasmota_race",
		FullTopic:   "%prefix%/%topic%/",
		Relays:      []int{rlLight},
		ShutterTilt: [][]int{{0, 180, 1}},
	}
	l := newTasmotaLight(nil, cfg, 0, true, lightTypeRGBCW)
	c := newTasmotaCover(nil, cfg, 0)

	var wg sync.WaitGroup
	wg.Add(4)
	go func() {
		defer wg.Done()
		for range 50 {
			l.configureCapabilities(cfg, lightTypeRGBCW)
			l.handleState(mqtt.Message{Payload: []byte(`{"POWER":"ON","Dimmer":75,"CT":300,"HSBColor":"120,80,75","White":10,"Scheme":1}`)})
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			_ = l.Brightness()
			_ = l.ColorMode()
			_ = l.HSColor()
			_ = l.ColorTempKelvin()
			_ = l.MinColorTempKelvin()
			_ = l.MaxColorTempKelvin()
			_ = l.EffectList()
			_ = l.Effect()
			_ = l.SupportedColorModes()
			_ = l.SupportedFeatures()
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			c.configureFromConfig(cfg)
			c.handleMessage(mqtt.Message{Payload: []byte(`{"Shutter1":{"Position":50,"Direction":1,"Tilt":90}}`)})
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			_ = c.CurrentCoverPosition()
			_ = c.CurrentCoverTiltPosition()
			_ = c.IsClosed()
			_ = c.IsOpening()
			_ = c.IsClosing()
			_ = c.SupportedFeatures()
		}
	}()
	wg.Wait()
}

func TestTasmotaBinarySensorRemovedSkipsOffTimer(t *testing.T) {
	cfg := &tasmotaConfig{
		MAC:       "AABBCCDDEEFF",
		Topic:     "tasmota_bin",
		FullTopic: "%prefix%/%topic%/",
		Switches:  []int{5}, // push-on with off_delay > 0
	}
	b := newTasmotaBinarySensor(nil, cfg, 0)
	_ = b.WillRemoveFromHass(context.Background())
	// In-flight message arriving after removal must not arm offTimer.
	b.handleMessage(mqtt.Message{Payload: []byte(`{"Switch1":{"Action":"ON"}}`)})
	b.stateMu.Lock()
	timer := b.offTimer
	b.stateMu.Unlock()
	if timer != nil {
		timer.Stop()
		t.Fatal("offTimer was armed after WillRemoveFromHass")
	}
}
