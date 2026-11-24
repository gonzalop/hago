package mobileapp

import (
	"testing"

	"github.com/gonzalop/hago/internal/components/logbook"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestNaClCryptoCurrentAndLegacy(t *testing.T) {
	secret, err := generateHexSecret()
	if err != nil {
		t.Fatalf("generateHexSecret: %v", err)
	}
	if len(secret) != 64 {
		t.Fatalf("secret len = %d, want 64", len(secret))
	}

	payload := pyval.DictOf("hello", "world", "n", int64(42))

	// Current hex key format
	enc, err := EncryptPayload(secret, false, payload)
	if err != nil {
		t.Fatalf("EncryptPayload(current): %v", err)
	}
	dec, err := DecryptPayload(secret, enc)
	if err != nil {
		t.Fatalf("DecryptPayload(current): %v", err)
	}
	if d, ok := dec.(*pyval.Dict); !ok || strField(d, "hello") != "world" {
		t.Fatalf("unexpected decrypted payload: %#v", dec)
	}
	if _, err := DecryptPayloadLegacy(secret, enc); err == nil {
		t.Fatal("legacy decrypt unexpectedly succeeded on current ciphertext")
	}

	// Legacy raw ASCII prefix key format
	encLegacy, err := EncryptPayload(secret, true, payload)
	if err != nil {
		t.Fatalf("EncryptPayload(legacy): %v", err)
	}
	decLegacy, err := DecryptPayloadLegacy(secret, encLegacy)
	if err != nil {
		t.Fatalf("DecryptPayloadLegacy: %v", err)
	}
	if d, ok := decLegacy.(*pyval.Dict); !ok || strField(d, "hello") != "world" {
		t.Fatalf("unexpected decrypted legacy payload: %#v", decLegacy)
	}
	if _, err := DecryptPayload(secret, encLegacy); err == nil {
		t.Fatal("current decrypt unexpectedly succeeded on legacy ciphertext")
	}

	// Short key legacy padding
	shortLegacy, err := EncryptPayload("short-secret", true, pyval.DictOf("ok", true))
	if err != nil {
		t.Fatalf("EncryptPayload(short legacy): %v", err)
	}
	if _, err := DecryptPayloadLegacy("short-secret", shortLegacy); err != nil {
		t.Fatalf("DecryptPayloadLegacy(short): %v", err)
	}

	// Bad inputs
	for _, bad := range []string{"", "not-base64!!!", "YWJj"} {
		if _, err := DecryptPayload(secret, bad); err == nil {
			t.Errorf("expected error for ciphertext %q", bad)
		}
	}
}

func TestLogbookDescriber(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	_ = h.States.Set("zone.work", "0", pyval.DictOf("friendly_name", "Work", "icon", "mdi:briefcase"), core.SetOptions{})

	desc := newLogbookDescriber(h)
	entered := desc(&logbook.LazyEvent{
		EventType: iosEventZoneEntered,
		Data:      pyval.DictOf("zone", "zone.work", "sourceDeviceName", "Pixel 9"),
	})
	if got := strField(entered, "name"); got != "Pixel 9" {
		t.Errorf("name = %q, want Pixel 9", got)
	}
	if got := strField(entered, "message"); got != "entered zone Work" {
		t.Errorf("message = %q, want entered zone Work", got)
	}
	if got := strField(entered, "icon"); got != "mdi:briefcase" {
		t.Errorf("icon = %q, want mdi:briefcase", got)
	}
	if got := strField(entered, "entity_id"); got != "zone.work" {
		t.Errorf("entity_id = %q, want zone.work", got)
	}

	exited := desc(&logbook.LazyEvent{
		EventType: iosEventZoneExited,
		Data:      pyval.DictOf("zone", "zone.missing", "sourceDeviceID", "dev_1"),
	})
	if got := strField(exited, "name"); got != "dev_1" {
		t.Errorf("exited name = %q, want dev_1", got)
	}
	if got := strField(exited, "message"); got != "exited zone zone.missing" {
		t.Errorf("exited message = %q, want exited zone zone.missing", got)
	}
	if got := strField(exited, "icon"); got != "mdi:crosshairs-gps" {
		t.Errorf("exited icon = %q, want mdi:crosshairs-gps", got)
	}
}
