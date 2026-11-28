package number

import (
	"slices"
	"testing"
)

func TestConvertibleUnits(t *testing.T) {
	got := ConvertibleUnits(DeviceClassTemperature)
	if !slices.Contains(got, "°C") || !slices.Contains(got, "°F") || !slices.Contains(got, "K") {
		t.Fatalf("temperature convertible units = %v", got)
	}
	if got := ConvertibleUnits(DeviceClassBattery); len(got) != 0 {
		t.Fatalf("non-convertible battery units = %v, want empty", got)
	}
	if got := ConvertibleUnits("does_not_exist"); len(got) != 0 {
		t.Fatalf("unknown device_class units = %v, want empty", got)
	}
}
