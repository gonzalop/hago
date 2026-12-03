package homekitcontroller

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	selectent "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type hkPlatformGolden struct {
	HKID        string                      `json:"hkid"`
	Accessories []Accessory                 `json:"accessories"`
	Initial     map[string]hkGoldenState    `json:"initial"`
	Calls       []hkGoldenServiceCallRecord `json:"calls"`
}

type hkGoldenState struct {
	EntityID   string         `json:"entity_id"`
	State      string         `json:"state"`
	Attributes map[string]any `json:"attributes"`
}

type hkGoldenServiceCallRecord struct {
	Domain   string         `json:"domain"`
	Service  string         `json:"service"`
	UniqueID string         `json:"unique_id"`
	Data     map[string]any `json:"data"`
	Writes   []CharValue    `json:"writes"`
}

func TestPlatformsDifferentialGolden(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "golden", "homekit_controller", "platforms.json"))
	if err != nil {
		t.Fatalf("read golden: %v", err)
	}
	var golden hkPlatformGolden
	if err := json.Unmarshal(raw, &golden); err != nil {
		t.Fatalf("unmarshal golden: %v", err)
	}

	srv := newFakeHAPServer(t, "031-45-154", golden.Accessories)
	srv.accessoryID = golden.HKID

	hass := core.New(core.Options{ConfigDir: t.TempDir()})
	ce := configentries.New(hass, configentries.Options{})
	if err := ce.Load(); err != nil {
		t.Fatalf("ce.Load: %v", err)
	}
	reg := registry.New(hass, registry.Options{ConfigEntries: ce})
	if err := reg.Load(); err != nil {
		t.Fatalf("reg.Load: %v", err)
	}
	em := entity.NewManager(hass, reg, entity.Options{})
	climate.Setup(em)
	light.Setup(em)
	switchcomp.Setup(em)
	lock.Setup(em)
	cover.Setup(em)
	fan.Setup(em)
	sensor.Setup(em)
	binarysensor.Setup(em)
	selectent.Setup(em)
	button.Setup(em)

	ce.Attach(configentries.Env{
		Registries: reg,
		Component:  em.Component,
	})
	Setup(Options{
		Hass:             hass,
		Entries:          ce,
		Entities:         em,
		Reg:              reg,
		PollInterval:     5 * time.Second,
		ReconnectBackoff: 50 * time.Millisecond,
	})
	hass.Start()
	t.Cleanup(func() { hass.Stop(context.Background()) })

	res, err := ce.Flows().Init(Domain, pyval.DictOf("source", configentries.SourceUser), nil)
	if err != nil {
		t.Fatalf("flow init: %v", err)
	}
	res, err = ce.Flows().Configure(res.FlowID, pyval.DictOf(
		"host", srv.host,
		"port", strconv.Itoa(srv.port),
		"pairing_code", "031-45-154",
	))
	if err != nil {
		t.Fatalf("flow configure: %v", err)
	}
	if res.Type != "create_entry" {
		t.Fatalf("flow result type = %q, want create_entry (errors=%v)", res.Type, res.Errors)
	}

	// Build unique_id -> entity_id lookup from entity registry.
	uidToEID := make(map[string]string, len(golden.Initial))
	for uid, want := range golden.Initial {
		dom, _, _ := strings.Cut(want.EntityID, ".")
		if eid := reg.Entities.GetEntityID(dom, Domain, uid); eid != "" {
			uidToEID[uid] = eid
		}
	}

	// 1. Verify initial state and attributes against real HA Core golden.
	for uid, want := range golden.Initial {
		eid, ok := uidToEID[uid]
		if !ok {
			t.Errorf("missing entity for unique_id %q (want %s)", uid, want.EntityID)
			continue
		}
		if eid != want.EntityID {
			t.Errorf("%s: entity_id = %q, want %q", uid, eid, want.EntityID)
		}
		st := hass.States.Get(eid)
		if st == nil {
			t.Errorf("%s (%s): state is nil", uid, eid)
			continue
		}
		if st.State != want.State {
			t.Errorf("%s (%s): state = %q, want %q", uid, eid, st.State, want.State)
		}
		gotAttrs := normalizeDict(st.Attributes)
		for k, wantVal := range want.Attributes {
			gotVal, exists := gotAttrs[k]
			if !exists {
				t.Errorf("%s (%s): missing attr %q (want %#v)", uid, eid, k, wantVal)
				continue
			}
			if !goldenAttrEqual(k, gotVal, wantVal) {
				t.Errorf("%s (%s): attr %q = %#v, want %#v", uid, eid, k, gotVal, wantVal)
			}
		}
		for k, gotVal := range gotAttrs {
			if _, exists := want.Attributes[k]; !exists {
				t.Errorf("%s (%s): unexpected extra attr %q = %#v", uid, eid, k, gotVal)
			}
		}
	}

	// 2. Replay every service call from the golden and verify exact HAP writes.
	ctx := context.Background()
	for i, c := range golden.Calls {
		eid := uidToEID[c.UniqueID]
		if eid == "" {
			t.Fatalf("call[%d]: unknown unique_id %q", i, c.UniqueID)
		}
		srv.mu.Lock()
		srv.puts = nil
		srv.mu.Unlock()

		data := pyval.DictOf("entity_id", eid)
		for k, v := range c.Data {
			_ = data.Set(k, goToPyval(v))
		}
		if _, err := hass.Services.Call(ctx, c.Domain, c.Service, data, core.CallOptions{Blocking: true}); err != nil {
			t.Fatalf("call[%d] %s.%s(%s): %v", i, c.Domain, c.Service, eid, err)
		}

		srv.mu.Lock()
		gotWrites := slices.Clone(srv.puts)
		srv.mu.Unlock()

		if len(gotWrites) != len(c.Writes) {
			t.Errorf("call[%d] %s.%s(%s): got %d writes %+v, want %d %+v", i, c.Domain, c.Service, eid, len(gotWrites), gotWrites, len(c.Writes), c.Writes)
			continue
		}
		// Order of characteristics within a single PUT may differ between Go and Python dict iteration;
		// match by (aid, iid) and compare converted values.
		byID := make(map[CharID]any, len(gotWrites))
		for _, w := range gotWrites {
			byID[CharID{AID: w.AID, IID: w.IID}] = w.Value
		}
		for _, wantW := range c.Writes {
			gotV, ok := byID[CharID{AID: wantW.AID, IID: wantW.IID}]
			if !ok {
				t.Errorf("call[%d] %s.%s(%s): missing write for (%d,%d), got %+v", i, c.Domain, c.Service, eid, wantW.AID, wantW.IID, gotWrites)
				continue
			}
			if !hapWriteValueEqual(gotV, wantW.Value) {
				t.Errorf("call[%d] %s.%s(%s): write (%d,%d) = %#v (%T), want %#v (%T)", i, c.Domain, c.Service, eid, wantW.AID, wantW.IID, gotV, gotV, wantW.Value, wantW.Value)
			}
		}
	}
}

func goToPyval(v any) any {
	switch x := v.(type) {
	case float64:
		if math.Trunc(x) == x {
			return int64(x)
		}
		return x
	case []any:
		l := pyval.NewList()
		for _, item := range x {
			l.Items = append(l.Items, goToPyval(item))
		}
		return l
	default:
		return x
	}
}

func normalizeDict(d *pyval.Dict) map[string]any {
	out := make(map[string]any)
	if d == nil {
		return out
	}
	for i := range d.Len() {
		k, v := d.At(i)
		ks, ok := k.(string)
		if !ok {
			continue
		}
		out[ks] = normalizeVal(v)
	}
	return out
}

func normalizeVal(v any) any {
	switch x := v.(type) {
	case int64:
		return float64(x)
	case int:
		return float64(x)
	case *pyval.List:
		out := make([]any, len(x.Items))
		for i, item := range x.Items {
			out[i] = normalizeVal(item)
		}
		return out
	case pyval.Tuple:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeVal(item)
		}
		return out
	case *pyval.Dict:
		return normalizeDict(x)
	default:
		return x
	}
}

func goldenAttrEqual(key string, got, want any) bool {
	if reflect.DeepEqual(got, want) {
		return true
	}
	// HA's HomeKitLight.brightness returns `brightness * 255 / 100` as a float
	// (e.g. 127.5), while hago stores int64 (128). Allow <= 0.5 rounding delta.
	if key == "brightness" {
		gf, ok1 := got.(float64)
		wf, ok2 := want.(float64)
		if ok1 && ok2 && math.Abs(gf-wf) <= 0.5 {
			return true
		}
	}
	return false
}

func hapWriteValueEqual(got, want any) bool {
	if reflect.DeepEqual(got, want) {
		return true
	}
	// JSON unmarshal decodes numbers as float64; also accept bool <-> 0/1 equivalence
	// when HAP characteristic format is uint8 vs bool.
	gf, ok1 := toFloat64(got)
	wf, ok2 := toFloat64(want)
	if ok1 && ok2 {
		return math.Abs(gf-wf) <= 1e-6
	}
	return false
}

func TestExtraEntitiesEdgeCases(t *testing.T) {
	dev := &hkDevice{uniqueID: "aa:bb:cc:dd:ee:02"}

	// 1. Lock states: unlocked, locked, jammed, unknown, locking, unlocking, and battery=0 clearing.
	lockSvc := Service{
		IID:  10,
		Type: SvcLockMechanism,
		Characteristics: []Characteristic{
			{IID: 11, Type: CharLockCurrentState, Value: 0, Perms: []string{"pr", "ev"}},
			{IID: 12, Type: CharLockTargetState, Value: 1, Perms: []string{"pr", "pw", "ev"}},
			{IID: 13, Type: CharBatteryLevel, Value: 15, Perms: []string{"pr", "ev"}},
		},
	}
	lk := newHKLock(dev, Accessory{AID: 1, Services: []Service{lockSvc}}, lockSvc, nil)
	if lk.AttrIsLocked == nil || *lk.AttrIsLocked || lk.AttrIsLocking == nil || !*lk.AttrIsLocking {
		t.Fatalf("expected unlocked + locking, got locked=%v locking=%v", lk.AttrIsLocked, lk.AttrIsLocking)
	}
	if d, ok := lk.Attr.ExtraStateAttributes.Get(); !ok || d == nil {
		t.Fatal("expected battery_level extra attr when non-zero")
	}
	lk.applyValues(map[CharID]any{{AID: 1, IID: 13}: 0})
	if _, ok := lk.Attr.ExtraStateAttributes.Get(); ok {
		t.Fatal("expected battery_level extra attr cleared when battery drops to 0")
	}
	lk.applyValues(map[CharID]any{{AID: 1, IID: 11}: 1, {AID: 1, IID: 12}: 0})
	if lk.AttrIsLocked == nil || !*lk.AttrIsLocked || lk.AttrIsUnlocking == nil || !*lk.AttrIsUnlocking {
		t.Fatalf("expected locked + unlocking, got locked=%v unlocking=%v", lk.AttrIsLocked, lk.AttrIsUnlocking)
	}
	lk.applyValues(map[CharID]any{{AID: 1, IID: 11}: 2})
	if lk.AttrIsJammed == nil || !*lk.AttrIsJammed {
		t.Fatalf("expected jammed, got %v", lk.AttrIsJammed)
	}
	lk.applyValues(map[CharID]any{{AID: 1, IID: 11}: 3})
	if lk.AttrIsLocked != nil {
		t.Fatalf("expected unknown (nil is_locked), got %v", *lk.AttrIsLocked)
	}

	// 2. Window cover with inverted tilt [-90, 0] and obstruction toggling.
	winSvc := Service{
		IID:  20,
		Type: SvcWindow,
		Characteristics: []Characteristic{
			{IID: 21, Type: CharCurrentPosition, Value: 0, Perms: []string{"pr", "ev"}},
			{IID: 22, Type: CharTargetPosition, Value: 0, Perms: []string{"pr", "pw", "ev"}},
			{IID: 23, Type: CharPositionState, Value: 1, Perms: []string{"pr", "ev"}},
			{IID: 24, Type: CharCurrentHorizontalTilt, Value: -45, MinValue: new(-90.0), MaxValue: new(0.0), Perms: []string{"pr", "ev"}},
			{IID: 25, Type: CharTargetHorizontalTilt, Value: -45, MinValue: new(-90.0), MaxValue: new(0.0), Perms: []string{"pr", "pw", "ev"}},
			{IID: 26, Type: CharObstructionDetected, Value: true, Perms: []string{"pr", "ev"}},
		},
	}
	wc := newHKWindowCover(dev, Accessory{AID: 2, Services: []Service{winSvc}}, winSvc, nil, "window")
	if dc, ok := wc.Attr.DeviceClass.Get(); !ok || dc == nil || *dc != "window" {
		t.Fatalf("expected window device_class, got %v", dc)
	}
	if wc.AttrCurrentCoverTiltPosition != int64(50) {
		t.Fatalf("inverted tilt -45 in [-90,0] = %v, want 50", wc.AttrCurrentCoverTiltPosition)
	}
	if wc.AttrIsOpening == nil || !*wc.AttrIsOpening || wc.AttrIsClosed == nil || !*wc.AttrIsClosed {
		t.Fatalf("expected opening+closed, got opening=%v closed=%v", wc.AttrIsOpening, wc.AttrIsClosed)
	}
	if d, ok := wc.Attr.ExtraStateAttributes.Get(); !ok || d == nil {
		t.Fatal("expected obstruction-detected extra attr when true")
	}
	wc.applyValues(map[CharID]any{{AID: 2, IID: 26}: false})
	if _, ok := wc.Attr.ExtraStateAttributes.Get(); ok {
		t.Fatal("expected obstruction-detected extra attr cleared when false")
	}
	if val, err := hkPercentToTilt(25, new(-90.0), new(0.0)); err != nil || val != -22 {
		t.Fatalf("hkPercentToTilt(25, -90, 0) = %d, %v; want -22, nil", val, err)
	}

	// 3. Fan v1 (CharOn bool) reporting percentage=0 when off.
	fanSvc := Service{
		IID:  30,
		Type: SvcFan,
		Characteristics: []Characteristic{
			{IID: 31, Type: CharOn, Value: false, Perms: []string{"pr", "pw", "ev"}},
			{IID: 32, Type: CharRotationSpeed, Value: 60.0, MinValue: new(0.0), MaxValue: new(100.0), Perms: []string{"pr", "pw", "ev"}},
		},
	}
	f := newHKFan(dev, Accessory{AID: 3, Services: []Service{fanSvc}}, fanSvc, nil, SvcFan)
	if f.AttrPercentage == nil || *f.AttrPercentage != 0 {
		t.Fatalf("off fan percentage = %v, want 0", f.AttrPercentage)
	}
	f.applyValues(map[CharID]any{{AID: 3, IID: 31}: true})
	if f.AttrPercentage == nil || *f.AttrPercentage != 60 {
		t.Fatalf("on fan percentage = %v, want 60", f.AttrPercentage)
	}
}
