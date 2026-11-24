package zwavejs

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"testing"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
)

type discoveryGoldenFile struct {
	HomeID uint32                `json:"home_id"`
	Cases  []discoveryGoldenCase `json:"cases"`
}

type discoveryGoldenCase struct {
	Fixture         string                  `json:"fixture"`
	NodeState       client.NodeState        `json:"node_state"`
	Discoveries     []discoveryGoldenRecord `json:"discoveries"`
	EndpointDevices map[string]string       `json:"endpoint_devices"`
}

type discoveryGoldenRecord struct {
	PrimaryValueID               string            `json:"primary_value_id"`
	UniqueID                     string            `json:"unique_id"`
	Platform                     string            `json:"platform"`
	AssumedState                 bool              `json:"assumed_state"`
	DiscoverySuppressed          bool              `json:"discovery_suppressed"`
	AdditionalValueIDsToWatch    []string          `json:"additional_value_ids_to_watch"`
	IsNew                        bool              `json:"is_new"`
	EntityClass                  string            `json:"entity_class,omitempty"`
	EntityDescriptionKey         string            `json:"entity_description_key,omitempty"`
	PlatformHint                 string            `json:"platform_hint,omitempty"`
	EntityRegistryEnabledDefault bool              `json:"entity_registry_enabled_default"`
	EntityCategory               string            `json:"entity_category"`
	DeviceClass                  string            `json:"device_class,omitempty"`
	NativeUnit                   string            `json:"native_unit,omitempty"`
	States                       []int             `json:"states,omitempty"`
	StateKey                     *int              `json:"state_key,omitempty"`
	NumericSensorKey             string            `json:"numeric_sensor_key,omitempty"`
	NumericSensorUnit            string            `json:"numeric_sensor_unit,omitempty"`
	CoverTiltCurrent             string            `json:"cover_tilt_current,omitempty"`
	CoverTiltTarget              string            `json:"cover_tilt_target,omitempty"`
	DynamicCurrentTemp           string            `json:"dynamic_current_temp,omitempty"`
	FanSpeeds                    [][2]int          `json:"fan_speeds,omitempty"`
	FanPresets                   map[string]string `json:"fan_presets,omitempty"`
}

func serializeDiscoveryInfo(homeID uint32, info *DiscoveryInfo) discoveryGoldenRecord {
	watch := make([]string, 0, len(info.AdditionalValueIDsToWatch))
	for id := range info.AdditionalValueIDsToWatch {
		watch = append(watch, id)
	}
	sort.Strings(watch)

	rec := discoveryGoldenRecord{
		PrimaryValueID:               info.PrimaryValue.ID,
		UniqueID:                     GetUniqueID(homeID, info.PrimaryValue.ID),
		Platform:                     info.Platform,
		AssumedState:                 info.AssumedState,
		DiscoverySuppressed:          info.DiscoverySuppressed,
		AdditionalValueIDsToWatch:    watch,
		IsNew:                        info.IsNew,
		EntityRegistryEnabledDefault: info.EntityRegistryEnabledDefault,
		EntityCategory:               info.EntityCategory,
	}
	if info.IsNew {
		rec.EntityClass = info.EntityClass
		if info.EntityDescription != nil {
			rec.EntityDescriptionKey = info.EntityDescription.Key
			rec.DeviceClass = info.EntityDescription.DeviceClass
			rec.NativeUnit = info.EntityDescription.NativeUnit
			if len(info.EntityDescription.States) > 0 {
				rec.States = slices.Clone(info.EntityDescription.States)
				sort.Ints(rec.States)
			}
			rec.StateKey = info.EntityDescription.StateKey
		}
	} else {
		rec.PlatformHint = info.PlatformHint
	}

	if ns, ok := info.PlatformData.(NumericSensorData); ok {
		rec.NumericSensorKey = ns.EntityDescriptionKey
		rec.NumericSensorUnit = ns.UnitOfMeasurement
	}

	switch tmpl := info.PlatformDataTemplate.(type) {
	case CoverTiltDataTemplate:
		if ct, ok := info.PlatformData.(CoverTiltData); ok {
			if ct.CurrentTiltValue != nil {
				rec.CoverTiltCurrent = ct.CurrentTiltValue.ID
			}
			if ct.TargetTiltValue != nil {
				rec.CoverTiltTarget = ct.TargetTiltValue.ID
			}
		}
	case DynamicCurrentTempClimateDataTemplate:
		if cur := CurrentTemperatureValue(info.PlatformData); cur != nil {
			rec.DynamicCurrentTemp = cur.ID
		}
	case FanValueMappingProvider:
		if fm := tmpl.GetFanValueMapping(info.PlatformData); fm != nil {
			rec.FanSpeeds = fm.Speeds
			if len(fm.Presets) > 0 {
				rec.FanPresets = make(map[string]string, len(fm.Presets))
				for k, v := range fm.Presets {
					rec.FanPresets[strconv.Itoa(k)] = v
				}
			}
		}
	}

	return rec
}

func sortDiscoveryRecords(recs []discoveryGoldenRecord) {
	sort.Slice(recs, func(i, j int) bool {
		a, b := recs[i], recs[j]
		if a.PrimaryValueID != b.PrimaryValueID {
			return a.PrimaryValueID < b.PrimaryValueID
		}
		if a.Platform != b.Platform {
			return a.Platform < b.Platform
		}
		if a.IsNew != b.IsNew {
			return !a.IsNew && b.IsNew
		}
		if a.EntityDescriptionKey != b.EntityDescriptionKey {
			return a.EntityDescriptionKey < b.EntityDescriptionKey
		}
		if a.PlatformHint != b.PlatformHint {
			return a.PlatformHint < b.PlatformHint
		}
		if a.DeviceClass != b.DeviceClass {
			return a.DeviceClass < b.DeviceClass
		}
		return fmt.Sprint(a.States) < fmt.Sprint(b.States)
	})
}

func TestGoldenDiscovery(t *testing.T) {
	goldenPath := os.Getenv("HAGO_ZWAVE_DISCOVERY_GOLDEN")
	if goldenPath == "" {
		goldenPath = filepath.Join("..", "..", "..", "testdata", "golden", "zwave_js", "discovery.json")
	}
	raw, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var gf discoveryGoldenFile
	if err := json.Unmarshal(raw, &gf); err != nil {
		t.Fatalf("unmarshal golden: %v", err)
	}
	if len(gf.Cases) == 0 {
		t.Fatal("no golden cases loaded")
	}

	for _, tc := range gf.Cases {
		t.Run(tc.Fixture, func(t *testing.T) {
			node := client.NewNodeFromState(tc.NodeState)
			discovered := make(map[string]map[string]struct{})
			infos := DiscoverNodeValues(node, "dev-1", discovered)

			got := make([]discoveryGoldenRecord, 0, len(infos))
			var nonSup []*DiscoveryInfo
			for _, info := range infos {
				got = append(got, serializeDiscoveryInfo(gf.HomeID, info))
				if !info.DiscoverySuppressed {
					nonSup = append(nonSup, info)
				}
			}
			sortDiscoveryRecords(got)

			want := slices.Clone(tc.Discoveries)
			for i := range want {
				if want[i].AdditionalValueIDsToWatch == nil {
					want[i].AdditionalValueIDsToWatch = []string{}
				}
			}
			sortDiscoveryRecords(want)

			if len(got) != len(want) {
				t.Errorf("discovery count = %d, want %d", len(got), len(want))
				// Show which value IDs differ.
				gotByID := make(map[string][]discoveryGoldenRecord)
				wantByID := make(map[string][]discoveryGoldenRecord)
				for _, r := range got {
					gotByID[r.PrimaryValueID] = append(gotByID[r.PrimaryValueID], r)
				}
				for _, r := range want {
					wantByID[r.PrimaryValueID] = append(wantByID[r.PrimaryValueID], r)
				}
				for id, w := range wantByID {
					if !reflect.DeepEqual(gotByID[id], w) {
						t.Errorf("value %s:\n  got:  %+v\n  want: %+v", id, gotByID[id], w)
					}
				}
				for id, g := range gotByID {
					if _, ok := wantByID[id]; !ok {
						t.Errorf("extra value %s: %+v", id, g)
					}
				}
				return
			}

			for i := range want {
				if !reflect.DeepEqual(got[i], want[i]) {
					t.Errorf("discovery[%d] (%s):\n  got:  %+v\n  want: %+v", i, want[i].PrimaryValueID, got[i], want[i])
				}
			}

			// Verify endpoint_devices parity.
			epMap := EndpointDevices(node, nonSup)
			gotEP := make(map[string]string, len(epMap))
			for vid, ref := range epMap {
				if ref.Group != nil {
					gotEP[vid] = fmt.Sprintf("group:%d:%s", ref.Group.ID, ref.Group.Label)
				} else if ref.Endpoint != nil {
					gotEP[vid] = fmt.Sprintf("endpoint:%d:%s", ref.Endpoint.Index, ref.Endpoint.EndpointLabel)
				}
			}
			wantEP := tc.EndpointDevices
			if wantEP == nil {
				wantEP = map[string]string{}
			}
			if !reflect.DeepEqual(gotEP, wantEP) {
				t.Errorf("endpoint_devices mismatch:\n  got:  %v\n  want: %v", gotEP, wantEP)
			}
		})
	}
}
