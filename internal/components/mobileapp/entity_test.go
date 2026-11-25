package mobileapp

import (
	"testing"

	"github.com/gonzalop/hago/internal/registry"
)

func TestConfigFromRegistryEntryOriginalName(t *testing.T) {
	orig := "Battery level"
	cfg := configFromRegistryEntry(&registry.EntityEntry{
		EntityID:     "sensor.pixel_10_battery_level",
		UniqueID:     "wh-battery_level",
		OriginalName: &orig,
	})
	got := optStrField(cfg, attrSensorName)
	if got == nil || *got != orig {
		t.Fatalf("sensor name = %v, want %q", got, orig)
	}

	cfgNil := configFromRegistryEntry(&registry.EntityEntry{
		EntityID: "sensor.pixel_10_unnamed",
		UniqueID: "wh-unnamed",
	})
	if got := optStrField(cfgNil, attrSensorName); got != nil {
		t.Fatalf("nil OriginalName -> %q, want nil", *got)
	}
}
