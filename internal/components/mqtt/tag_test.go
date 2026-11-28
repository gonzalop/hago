package mqtt

import (
	"context"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/tag"
	"github.com/gonzalop/hago/internal/core"
)

func TestMQTTTagDiscoveryLifecycle(t *testing.T) {
	h, mq, fake, reg, entries, _ := setupDeviceTriggerTest(t)

	evCh := make(chan *core.Event, 8)
	unsub, _ := h.Bus.Listen(tag.EventTagScanned, func(ev *core.Event) {
		evCh <- ev
	}, nil)
	defer unsub()

	// 1. Discover an MQTT tag scanner with device and value_template.
	discTopic := "homeassistant/tag/reader1/scanner/config"
	discPayload := `{
		"topic": "rfid/reader1/tag",
		"value_template": "{{ value_json.uid }}",
		"device": {
			"identifiers": ["rfid_reader_1"],
			"name": "Front Door Reader"
		}
	}`
	fake.Fire(discTopic, []byte(discPayload), 0, true)
	mq.Settle()

	dev := reg.Devices.GetDeviceByIdentifier([2]string{Domain, "rfid_reader_1"}, "mqtt_entry_1")
	if dev == nil {
		t.Fatal("expected device registered for MQTT tag scanner")
	}

	// 2. Publish a tag scan payload -> fires tag_scanned event with tag_id and device_id.
	fake.Fire("rfid/reader1/tag", []byte(`{"uid":"  TAG-123  "}`), 0, false)
	select {
	case ev := <-evCh:
		gotTag, _ := ev.Data.GetStr("tag_id")
		gotDev, _ := ev.Data.GetStr("device_id")
		if gotTag != "TAG-123" || gotDev != dev.ID {
			t.Fatalf("tag_scanned = (tag=%v, dev=%v), want (TAG-123, %s)", gotTag, gotDev, dev.ID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for tag_scanned")
	}

	// 3. Empty template result is ignored.
	fake.Fire("rfid/reader1/tag", []byte(`{"uid":"   "}`), 0, false)
	select {
	case ev := <-evCh:
		t.Fatalf("unexpected tag_scanned for empty template output: %+v", ev.Data)
	case <-time.After(100 * time.Millisecond):
	}

	// 4. Discovery update changes topic and removes value_template.
	fake.Fire(discTopic, []byte(`{"topic":"rfid/reader1/raw","device":{"identifiers":["rfid_reader_1"],"name":"Front Door Reader"}}`), 0, false)
	mq.Settle()

	fake.Fire("rfid/reader1/raw", []byte("RAW-999"), 0, false)
	select {
	case ev := <-evCh:
		gotTag, _ := ev.Data.GetStr("tag_id")
		if gotTag != "RAW-999" {
			t.Fatalf("tag_id = %v, want RAW-999", gotTag)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for updated tag_scanned")
	}

	// 5. Removing device tears down tag scanner subscription.
	if err := entries.RemoveConfigEntryDevice(context.Background(), "mqtt_entry_1", dev.ID); err != nil {
		t.Fatalf("RemoveConfigEntryDevice: %v", err)
	}
	fake.Fire("rfid/reader1/raw", []byte("AFTER-REMOVE"), 0, false)
	select {
	case ev := <-evCh:
		t.Fatalf("unexpected tag_scanned after RemoveDevice: %+v", ev.Data)
	case <-time.After(100 * time.Millisecond):
	}

	// 6. Discovery without device works and empty discovery payload removes it.
	noDevTopic := "homeassistant/tag/standalone/config"
	fake.Fire(noDevTopic, []byte(`{"topic":"rfid/standalone"}`), 0, true)
	mq.Settle()

	fake.Fire("rfid/standalone", []byte("SOLO-1"), 0, false)
	select {
	case ev := <-evCh:
		gotTag, _ := ev.Data.GetStr("tag_id")
		gotDev, _ := ev.Data.GetStr("device_id")
		if gotTag != "SOLO-1" || gotDev != nil {
			t.Fatalf("standalone tag_scanned = (tag=%v, dev=%v), want (SOLO-1, nil)", gotTag, gotDev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for standalone tag_scanned")
	}

	fake.Fire(noDevTopic, nil, 0, false)
	mq.Settle()
	fake.Fire("rfid/standalone", []byte("SOLO-2"), 0, false)
	select {
	case ev := <-evCh:
		t.Fatalf("unexpected tag_scanned after empty discovery removal: %+v", ev.Data)
	case <-time.After(100 * time.Millisecond):
	}
}
