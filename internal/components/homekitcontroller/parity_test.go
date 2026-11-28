package homekitcontroller

import (
	"testing"
)

func TestEnsurePinFormat(t *testing.T) {
	cases := []struct {
		in      string
		want    string
		wantErr string
	}{
		{"123-45-678", "", "insecure_setup_code"},
		{"12345678", "", "insecure_setup_code"},
		{"111-11-111", "", "insecure_setup_code"},
		{"031-45-154", "031-45-154", ""},
		{"03145154", "031-45-154", ""},
		{" 031-45-154 ", "031-45-154", ""},
		{"1234", "", "invalid_pairing_code"},
		{"abc-de-fgh", "", "invalid_pairing_code"},
	}
	for _, tc := range cases {
		got, errKey := ensurePinFormat(tc.in)
		if got != tc.want || errKey != tc.wantErr {
			t.Fatalf("ensurePinFormat(%q) = (%q, %q), want (%q, %q)", tc.in, got, errKey, tc.want, tc.wantErr)
		}
	}
}

func TestBatteryDiagnosticAndLowBatteryDedup(t *testing.T) {
	dev := &hkDevice{uniqueID: "aa:bb:cc:dd:ee:ff"}
	accs := []Accessory{
		{
			AID: 1,
			Services: []Service{
				{
					IID:  10,
					Type: SvcBatteryService,
					Characteristics: []Characteristic{
						{IID: 11, Type: CharBatteryLevel, Value: float64(80), Perms: []string{"pr"}},
						{IID: 12, Type: CharStatusLowBattery, Value: float64(0), Perms: []string{"pr"}},
					},
				},
				{
					IID:  20,
					Type: SvcTemperatureSensor,
					Characteristics: []Characteristic{
						{IID: 21, Type: CharCurrentTemperature, Value: float64(21.5), Perms: []string{"pr"}},
						{IID: 22, Type: CharStatusLowBattery, Value: float64(0), Perms: []string{"pr"}},
					},
				},
				{
					IID:  30,
					Type: SvcHumiditySensor,
					Characteristics: []Characteristic{
						{IID: 31, Type: CharCurrentRelativeHumidity, Value: float64(45), Perms: []string{"pr"}},
						{IID: 32, Type: CharStatusLowBattery, Value: float64(0), Perms: []string{"pr"}},
					},
				},
			},
		},
	}

	ents := buildEntities(dev, accs)
	lowBattCount := 0
	foundDiagBattery := false
	for _, e := range ents {
		switch x := e.(type) {
		case *hkSensor:
			if dc := x.DeviceClass(); dc != nil && *dc == "battery" {
				if cat := x.EntityCategory(); cat != nil && *cat == categoryDiagnostic {
					foundDiagBattery = true
				}
			}
		case *hkBinarySensor:
			if dc := x.DeviceClass(); dc != nil && *dc == "battery" {
				lowBattCount++
			}
		}
	}
	if !foundDiagBattery {
		t.Fatal("expected battery sensor to have entity_category=diagnostic")
	}
	if lowBattCount != 1 {
		t.Fatalf("expected 1 deduplicated low-battery binary_sensor (skipping BATTERY_SERVICE), got %d", lowBattCount)
	}
}
