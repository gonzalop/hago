package sensor

import (
	"slices"
	"testing"
)

func TestConvertibleUnitsAndNumericDeviceClasses(t *testing.T) {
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

	numeric := NumericDeviceClasses()
	if !slices.Contains(numeric, DeviceClassTemperature) {
		t.Fatalf("expected temperature in numeric device classes: %v", numeric)
	}
	for non := range NonNumericDeviceClasses {
		if slices.Contains(numeric, non) {
			t.Fatalf("non-numeric class %q found in NumericDeviceClasses", non)
		}
	}
}
