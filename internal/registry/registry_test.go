package registry

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

// recorder collects registry events as orjson strings.
type recorder struct {
	mu  sync.Mutex
	evs []string
}

func record(t *testing.T, r *Registries, types ...string) *recorder {
	t.Helper()
	rec := &recorder{}
	for _, typ := range types {
		_, err := r.Hass.Bus.Listen(typ, func(e *core.Event) {
			b, _ := pyval.Orjson(e.Data)
			rec.mu.Lock()
			rec.evs = append(rec.evs, e.Type+" "+string(b))
			rec.mu.Unlock()
		}, nil)
		if err != nil {
			t.Fatal(err)
		}
	}
	return rec
}

func (rec *recorder) take() []string {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	out := rec.evs
	rec.evs = nil
	return out
}

func expectEvents(t *testing.T, rec *recorder, want ...string) {
	t.Helper()
	got := rec.take()
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("events:\n got: %s\nwant: %s", strings.Join(got, "\n      "), strings.Join(want, "\n      "))
	}
}

func must[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

var testEntries = fakeEntries{
	"entry1": {EntryID: "entry1", Domain: "hue", Title: "Hue Bridge"},
	"entry2": {EntryID: "entry2", Domain: "mqtt", Title: "MQTT"},
}

func TestEntityIDGeneration(t *testing.T) {
	r, _ := newTestRegistries(t, t.TempDir(), testEntries)
	er := r.Entities
	mk := must[*EntityEntry](t)

	e1 := mk(er.GetOrCreate("light", "demo", "u1", EntityCreate{ObjectIDBase: Str("Living Room Lamp")}))
	if e1.EntityID != "light.living_room_lamp" || len(e1.ID) != 32 {
		t.Fatalf("got %+v", e1)
	}
	// Same unique id returns the same entry.
	if again := mk(er.GetOrCreate("light", "demo", "u1", EntityCreate{ObjectIDBase: Str("Other")})); again.EntityID != e1.EntityID || again.ID != e1.ID {
		t.Fatalf("not the same entry: %+v", again)
	}
	// Collision with a registered entity.
	if e := mk(er.GetOrCreate("light", "demo", "u2", EntityCreate{ObjectIDBase: Str("Living room lamp")})); e.EntityID != "light.living_room_lamp_2" {
		t.Fatalf("got %s", e.EntityID)
	}
	// Collision with the state machine and a reservation.
	if err := r.Hass.States.Set("light.living_room_lamp_3", "on", nil, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := r.Hass.States.Reserve("light.living_room_lamp_4"); err != nil {
		t.Fatal(err)
	}
	if e := mk(er.GetOrCreate("light", "demo", "u3", EntityCreate{ObjectIDBase: Str("Living Room Lamp")})); e.EntityID != "light.living_room_lamp_5" {
		t.Fatalf("got %s", e.EntityID)
	}
	// suggested_object_id wins over object_id_base; no name falls back to
	// platform_uniqueid; transliteration.
	if e := mk(er.GetOrCreate("sensor", "demo", "u4", EntityCreate{ObjectIDBase: Str("x"), SuggestedObjectID: Str("Küche Temp")})); e.EntityID != "sensor.kuche_temp" {
		t.Fatalf("got %s", e.EntityID)
	}
	if e := mk(er.GetOrCreate("sensor", "demo", "ABC-1", EntityCreate{})); e.EntityID != "sensor.demo_abc_1" {
		t.Fatalf("got %s", e.EntityID)
	}
	// reserved ids passed by the caller and current_entity_id.
	if id := must[string](t)(er.GetAvailableEntityID("light", "living room lamp", "", []string{"light.living_room_lamp_6"})); id != "light.living_room_lamp_6" {
		// _6 is free in the registry, so reserved must push it further.
		if id != "light.living_room_lamp_7" {
			t.Fatalf("got %s", id)
		}
	} else {
		t.Fatal("reserved id returned")
	}
	if id := must[string](t)(er.GetAvailableEntityID("light", "living room lamp", "light.living_room_lamp", nil)); id != "light.living_room_lamp" {
		t.Fatalf("current id not kept: %s", id)
	}
	// Truncation keeps 255 characters and strips a trailing underscore.
	long := strings.Repeat("a", 260)
	id := must[string](t)(er.GetAvailableEntityID("sensor", long, "", nil))
	if len(id) != 255 {
		t.Fatalf("len %d", len(id))
	}
	mk(er.GetOrCreate("sensor", "demo", "long1", EntityCreate{SuggestedObjectID: Str(long)}))
	id = must[string](t)(er.GetAvailableEntityID("sensor", long, "", nil))
	if len(id) != 255 || !strings.HasSuffix(id, "a_2") {
		t.Fatalf("got %s (%d)", id, len(id))
	}
	if _, err := er.GetAvailableEntityID(strings.Repeat("d", 65), "x", "", nil); err == nil {
		t.Fatal("long domain accepted")
	}
}

func TestEntityTombstoneRestore(t *testing.T) {
	r, clk := newTestRegistries(t, t.TempDir(), testEntries)
	er := r.Entities
	rec := record(t, r, EventEntityRegistryUpdated)
	mk := must[*EntityEntry](t)

	e := mk(er.GetOrCreate("switch", "demo", "s1", EntityCreate{ObjectIDBase: Str("Pump")}))
	area := must[*AreaEntry](t)(r.Areas.Create("Garden", AreaCreate{}))
	e = mk(er.UpdateEntity(e.EntityID, EntityUpdate{Name: Str("Water pump"), AreaID: Str(area.ID), Labels: Set([]string{"x"})}))
	e = mk(er.UpdateEntity(e.EntityID, EntityUpdate{NewEntityID: Set("switch.garden_pump")}))
	clk.Advance(time.Minute)
	er.Remove(e.EntityID)
	if er.Get("switch.garden_pump") != nil || len(er.ListDeleted()) != 1 {
		t.Fatal("not removed")
	}
	if d := er.ListDeleted()[0]; d.OrphanedTimestamp == nil {
		t.Fatal("entity without config entry not orphaned")
	}
	// Another entity takes the old id meanwhile? No: re-adding restores the
	// id, registry id, name, area, labels and created_at.
	again := mk(er.GetOrCreate("switch", "demo", "s1", EntityCreate{ObjectIDBase: Str("Pump")}))
	if again.EntityID != "switch.garden_pump" || again.ID != e.ID || *again.Name != "Water pump" ||
		*again.AreaID != area.ID || again.Labels[0] != "x" || !again.CreatedAt.Equal(e.CreatedAt) {
		t.Fatalf("not restored: %+v", again)
	}
	if len(er.ListDeleted()) != 0 {
		t.Fatal("tombstone kept")
	}
	// A tombstoned id taken by a state meanwhile gets a fresh id.
	er.Remove(again.EntityID)
	if err := r.Hass.States.Set("switch.garden_pump", "on", nil, core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	third := mk(er.GetOrCreate("switch", "demo", "s1", EntityCreate{ObjectIDBase: Str("Pump")}))
	if third.EntityID != "switch.garden_water_pump" || third.ID != e.ID {
		t.Fatalf("got %s", third.EntityID)
	}
	evs := rec.take()
	if evs[0] != `entity_registry_updated {"action":"create","entity_id":"switch.pump"}` ||
		evs[1] != `entity_registry_updated {"action":"update","entity_id":"switch.pump","changes":{"area_id":null,"labels":[],"name":null}}` ||
		evs[2] != `entity_registry_updated {"action":"update","entity_id":"switch.garden_pump","changes":{"entity_id":"switch.pump"},"old_entity_id":"switch.pump"}` ||
		evs[3] != `entity_registry_updated {"action":"remove","entity_id":"switch.garden_pump"}` {
		t.Errorf("events: %s", strings.Join(evs, "\n"))
	}
}

func TestEntityUpdateValidation(t *testing.T) {
	r, _ := newTestRegistries(t, t.TempDir(), testEntries)
	er := r.Entities
	a := must[*EntityEntry](t)(er.GetOrCreate("light", "demo", "a", EntityCreate{ObjectIDBase: Str("A")}))
	must[*EntityEntry](t)(er.GetOrCreate("light", "demo", "b", EntityCreate{ObjectIDBase: Str("B")}))
	for _, c := range []struct {
		u    EntityUpdate
		want string
	}{
		{EntityUpdate{NewEntityID: Set("light.b")}, "Entity with this ID is already registered"},
		{EntityUpdate{NewEntityID: Set("light.B c")}, "Invalid entity ID"},
		{EntityUpdate{NewEntityID: Set("switch.a")}, "New entity ID should be same domain"},
		{EntityUpdate{NewUniqueID: Set("b")}, "Unique id 'b' is already in use by 'light.b'"},
		{EntityUpdate{DeviceID: Str("nope")}, "Device nope does not exist"},
		{EntityUpdate{ConfigEntryID: Str("nope")}, "Can't link entity to unknown config entry nope"},
		{EntityUpdate{HiddenBy: Str("bogus")}, "hidden_by must be a RegistryEntryHider value, got bogus"},
	} {
		_, err := er.UpdateEntity(a.EntityID, c.u)
		var re *Error
		if !errors.As(err, &re) || re.Msg != c.want || re.Kind != "ValueError" {
			t.Errorf("%+v: got %v", c.u, err)
		}
	}
	u := must[*EntityEntry](t)(er.UpdateEntity(a.EntityID, EntityUpdate{NewUniqueID: Set("a2")}))
	if *u.PreviousUniqueID != "a" || er.GetEntityID("light", "demo", "a2") != "light.a" || er.GetEntityID("light", "demo", "a") != "" {
		t.Fatalf("unique id index: %+v", u)
	}
	if _, err := er.UpdateEntity("light.zzz", EntityUpdate{}); err == nil {
		t.Fatal("unknown entity updated")
	}
}

func TestDeviceAndEntityNaming(t *testing.T) {
	r, _ := newTestRegistries(t, t.TempDir(), testEntries)
	rec := record(t, r, EventDeviceRegistryUpdated, EventAreaRegistryUpdated)
	dev := must[*DeviceEntry](t)(r.Devices.GetOrCreate("entry1", DeviceInfo{
		Identifiers:   [][2]string{{"hue", "abc"}},
		Connections:   [][2]string{{ConnectionNetworkMAC, "AA-BB-CC-DD-EE-FF"}},
		Name:          Str("Ceiling Light"),
		Manufacturer:  Str("Signify"),
		SuggestedArea: Str("Living Room"),
	}))
	if dev.AreaID == nil || *dev.AreaID != "living_room" || dev.Connections[0][1] != "aa:bb:cc:dd:ee:ff" || dev.ConfigSubentryID != nil {
		t.Fatalf("device %+v", dev)
	}
	expectEvents(t, rec,
		`area_registry_updated {"action":"create","area_id":"living_room"}`,
		`device_registry_updated {"action":"create","device_id":"`+dev.ID+`"}`)
	// Same identifiers: same device, updated.
	again := must[*DeviceEntry](t)(r.Devices.GetOrCreate("entry1", DeviceInfo{Identifiers: [][2]string{{"hue", "abc"}}, SWVersion: Str("1.2")}))
	if again.ID != dev.ID || *again.SWVersion != "1.2" || *again.Name != "Ceiling Light" {
		t.Fatalf("again %+v", again)
	}
	expectEvents(t, rec, `device_registry_updated {"action":"update","device_id":"`+dev.ID+`","changes":{"sw_version":null}}`)
	// The connection matches too; another config entry gets its own device.
	if d := r.Devices.GetDeviceByConnection([2]string{ConnectionNetworkMAC, "aabbccddeeff"}, "entry1"); d == nil || d.ID != dev.ID {
		t.Fatal("connection lookup")
	}
	other := must[*DeviceEntry](t)(r.Devices.GetOrCreate("entry2", DeviceInfo{Identifiers: [][2]string{{"hue", "abc"}}}))
	if other.ID == dev.ID || *other.Name != "MQTT" {
		t.Fatalf("other %+v", other)
	}
	rec.take()

	// has_entity_name entity on a device in an area: area + device + entity.
	e := must[*EntityEntry](t)(r.Entities.GetOrCreate("light", "hue", "l1", EntityCreate{
		DeviceID: Str(dev.ID), HasEntityName: Set(true), ObjectIDBase: Str("Spot"), ConfigEntryID: Str("entry1"),
	}))
	if e.EntityID != "light.living_room_ceiling_light_spot" {
		t.Fatalf("got %s", e.EntityID)
	}
	// Main entity (no own name) is named after the device.
	m := must[*EntityEntry](t)(r.Entities.GetOrCreate("light", "hue", "l2", EntityCreate{DeviceID: Str(dev.ID), HasEntityName: Set(true), ConfigEntryID: Str("entry1")}))
	if m.EntityID != "light.living_room_ceiling_light" || r.Entities.FullEntityName(m) != "Ceiling Light" {
		t.Fatalf("got %s %q", m.EntityID, r.Entities.FullEntityName(m))
	}
	// Legacy entity names have the device name prefix stripped.
	l := must[*EntityEntry](t)(r.Entities.GetOrCreate("sensor", "hue", "l3", EntityCreate{DeviceID: Str(dev.ID), OriginalName: Str("Ceiling Light: power"), ConfigEntryID: Str("entry1")}))
	if l.OriginalNameUnprefixed == nil || *l.OriginalNameUnprefixed != "Power" || r.Entities.FullEntityName(l) != "Ceiling Light Power" {
		t.Fatalf("unprefixed %v %q", l.OriginalNameUnprefixed, r.Entities.FullEntityName(l))
	}
	// Own area without own name is refused for user edits.
	if _, err := r.Entities.UpdateEntity(m.EntityID, EntityUpdate{AreaID: Str("living_room")}); err == nil ||
		err.Error() != "An entity without a name of its own cannot have an area of its own, set the area on its device instead" {
		t.Fatalf("got %v", err)
	}
	// Disabling the device disables its entities (derived disabled_by).
	must[*DeviceEntry](t)(r.Devices.UpdateDevice(dev.ID, DeviceUpdate{DisabledBy: Str(DeviceDisabledUser)}))
	if got := r.Entities.Get(e.EntityID); got.DisabledBy == nil || *got.DisabledBy != EntityDisabledDevice {
		t.Fatalf("entity not disabled: %v", got.DisabledBy)
	}
	must[*DeviceEntry](t)(r.Devices.UpdateDevice(dev.ID, DeviceUpdate{DisabledBy: Null()}))
	if got := r.Entities.Get(e.EntityID); got.DisabledBy != nil {
		t.Fatalf("entity still disabled: %v", *got.DisabledBy)
	}
	// Errors.
	if _, err := r.Devices.GetOrCreate("nope", DeviceInfo{Identifiers: [][2]string{{"a", "b"}}}); err == nil || err.Error() != "Can't link device to unknown config entry nope" {
		t.Fatalf("got %v", err)
	}
	if _, err := r.Devices.UpdateDevice(dev.ID, DeviceUpdate{ViaDeviceID: Str(dev.ID)}); err == nil || err.Error() != "A device can not be its own via device" {
		t.Fatalf("got %v", err)
	}
	if _, err := r.Devices.UpdateDevice(dev.ID, DeviceUpdate{ConfigurationURL: Str("ftp://x")}); err == nil || err.Error() != "invalid configuration_url 'ftp://x'" {
		t.Fatalf("got %v", err)
	}
}

func TestRemoveDeviceReactions(t *testing.T) {
	r, _ := newTestRegistries(t, t.TempDir(), testEntries)
	hub := must[*DeviceEntry](t)(r.Devices.GetOrCreate("entry1", DeviceInfo{Identifiers: [][2]string{{"hue", "hub"}}, Name: Str("Hub")}))
	dev := must[*DeviceEntry](t)(r.Devices.GetOrCreate("entry1", DeviceInfo{Identifiers: [][2]string{{"hue", "bulb"}}, Name: Str("Bulb"), ViaDeviceID: Str(hub.ID)}))
	own := must[*EntityEntry](t)(r.Entities.GetOrCreate("light", "hue", "b1", EntityCreate{DeviceID: Str(dev.ID), ConfigEntryID: Str("entry1"), ObjectIDBase: Str("Bulb")}))
	foreign := must[*EntityEntry](t)(r.Entities.GetOrCreate("sensor", "template", "t1", EntityCreate{DeviceID: Str(dev.ID), ObjectIDBase: Str("Bulb temp")}))
	rec := record(t, r, EventDeviceRegistryUpdated, EventEntityRegistryUpdated)

	if err := r.Devices.RemoveDevice(hub.ID); err != nil {
		t.Fatal(err)
	}
	if got := r.Devices.Get(dev.ID); got.ViaDeviceID != nil {
		t.Fatal("via device kept")
	}
	evs := rec.take()
	if len(evs) != 2 || evs[0] != `device_registry_updated {"action":"update","device_id":"`+dev.ID+`","changes":{"via_device_id":"`+hub.ID+`"}}` ||
		!strings.HasPrefix(evs[1], `device_registry_updated {"action":"remove","device_id":"`+hub.ID+`","device":{"area_id":null,"configuration_url":null,"config_entries":["entry1"],"config_entries_subentries":{"entry1":[null]},"config_entry_id":"entry1"`) {
		t.Fatalf("events: %s", strings.Join(evs, "\n"))
	}

	if err := r.Devices.RemoveDevice(dev.ID); err != nil {
		t.Fatal(err)
	}
	// The entity of the device's config entry is removed, the other one
	// detached.
	if r.Entities.Get(own.EntityID) != nil {
		t.Fatal("own entity kept")
	}
	if got := r.Entities.Get(foreign.EntityID); got == nil || got.DeviceID != nil {
		t.Fatalf("foreign entity: %+v", got)
	}
	evs = rec.take()
	if len(evs) != 3 || !strings.HasPrefix(evs[0], `device_registry_updated {"action":"remove"`) ||
		evs[1] != `entity_registry_updated {"action":"remove","entity_id":"`+own.EntityID+`"}` ||
		evs[2] != `entity_registry_updated {"action":"update","entity_id":"`+foreign.EntityID+`","changes":{"device_id":"`+dev.ID+`"}}` {
		t.Fatalf("events: %s", strings.Join(evs, "\n"))
	}
	// Re-registering restores the deleted device id.
	back := must[*DeviceEntry](t)(r.Devices.GetOrCreate("entry1", DeviceInfo{Identifiers: [][2]string{{"hue", "bulb"}}}))
	if back.ID != dev.ID || *back.Name != "Hue Bridge" {
		t.Fatalf("restored %+v", back)
	}
	if len(r.Devices.ListDeleted()) != 1 {
		t.Fatalf("deleted: %d", len(r.Devices.ListDeleted()))
	}
}

func TestAreaFloorLabelCategoryReactions(t *testing.T) {
	r, _ := newTestRegistries(t, t.TempDir(), testEntries)
	floor := must[*FloorEntry](t)(r.Floors.Create("Ground floor", FloorCreate{Level: new(int64(0))}))
	label := must[*LabelEntry](t)(r.Labels.Create("Energy", LabelCreate{}))
	area := must[*AreaEntry](t)(r.Areas.Create("Kitchen", AreaCreate{FloorID: &floor.FloorID, Labels: []string{label.LabelID}}))
	dev := must[*DeviceEntry](t)(r.Devices.GetOrCreate("entry1", DeviceInfo{Identifiers: [][2]string{{"hue", "x"}}, Name: Str("Fridge")}))
	must[*DeviceEntry](t)(r.Devices.UpdateDevice(dev.ID, DeviceUpdate{AreaID: Str(area.ID), Labels: Set([]string{label.LabelID})}))
	ent := must[*EntityEntry](t)(r.Entities.GetOrCreate("sensor", "demo", "p", EntityCreate{ObjectIDBase: Str("Power")}))
	cat := must[*CategoryEntry](t)(r.Categories.Create("automation", "Lights", nil))
	must[*EntityEntry](t)(r.Entities.UpdateEntity(ent.EntityID, EntityUpdate{AreaID: Str(area.ID), Labels: Set([]string{label.LabelID}), Categories: Set(pyval.DictOf("automation", cat.CategoryID))}))
	r.Entities.Remove(ent.EntityID)
	ent2 := must[*EntityEntry](t)(r.Entities.GetOrCreate("sensor", "demo", "q", EntityCreate{ObjectIDBase: Str("Energy")}))
	must[*EntityEntry](t)(r.Entities.UpdateEntity(ent2.EntityID, EntityUpdate{AreaID: Str(area.ID), Labels: Set([]string{label.LabelID}), Categories: Set(pyval.DictOf("automation", cat.CategoryID, "script", "zzz"))}))

	rec := record(t, r, EventAreaRegistryUpdated, EventFloorRegistryUpdated, EventLabelRegistryUpdated, EventCategoryRegistryUpdated, EventDeviceRegistryUpdated, EventEntityRegistryUpdated)

	// Category removal strips it from entities and tombstones.
	if err := r.Categories.Delete("automation", cat.CategoryID); err != nil {
		t.Fatal(err)
	}
	if b, _ := pyval.Orjson(r.Entities.Get(ent2.EntityID).Categories); string(b) != `{"script":"zzz"}` {
		t.Fatalf("categories %s", b)
	}
	if r.Entities.ListDeleted()[0].Categories.Len() != 0 {
		t.Fatal("tombstone category kept")
	}
	expectEvents(t, rec,
		`category_registry_updated {"action":"remove","scope":"automation","category_id":"`+cat.CategoryID+`"}`,
		`entity_registry_updated {"action":"update","entity_id":"sensor.energy","changes":{"categories":{"automation":"`+cat.CategoryID+`","script":"zzz"}}}`)

	// Label removal strips it from areas, devices, entities, tombstones.
	if err := r.Labels.Delete(label.LabelID); err != nil {
		t.Fatal(err)
	}
	if len(r.Areas.Get(area.ID).Labels) != 0 || len(r.Devices.Get(dev.ID).Labels) != 0 || len(r.Entities.Get(ent2.EntityID).Labels) != 0 || len(r.Entities.ListDeleted()[0].Labels) != 0 {
		t.Fatal("label kept")
	}
	expectEvents(t, rec,
		`label_registry_updated {"action":"remove","label_id":"energy"}`,
		`area_registry_updated {"action":"update","area_id":"kitchen"}`,
		`device_registry_updated {"action":"update","device_id":"`+dev.ID+`","changes":{"labels":["energy"]}}`,
		`entity_registry_updated {"action":"update","entity_id":"sensor.energy","changes":{"labels":["energy"]}}`)

	// Floor removal clears area.floor_id.
	if err := r.Floors.Delete(floor.FloorID); err != nil {
		t.Fatal(err)
	}
	if r.Areas.Get(area.ID).FloorID != nil {
		t.Fatal("floor kept")
	}
	expectEvents(t, rec,
		`floor_registry_updated {"action":"remove","floor_id":"ground_floor"}`,
		`area_registry_updated {"action":"update","area_id":"kitchen"}`)

	// Area removal clears devices, entities and tombstones first.
	if err := r.Areas.Delete(area.ID); err != nil {
		t.Fatal(err)
	}
	if r.Devices.Get(dev.ID).AreaID != nil || r.Entities.Get(ent2.EntityID).AreaID != nil || r.Entities.ListDeleted()[0].AreaID != nil {
		t.Fatal("area kept")
	}
	expectEvents(t, rec,
		`device_registry_updated {"action":"update","device_id":"`+dev.ID+`","changes":{"area_id":"kitchen"}}`,
		`entity_registry_updated {"action":"update","entity_id":"sensor.energy","changes":{"area_id":"kitchen"}}`,
		`area_registry_updated {"action":"remove","area_id":"kitchen"}`)
}

func TestNormalizedNamesAndIDs(t *testing.T) {
	r, _ := newTestRegistries(t, t.TempDir(), testEntries)
	a := must[*AreaEntry](t)(r.Areas.Create("Living Room", AreaCreate{Aliases: []string{"Lounge"}}))
	if _, err := r.Areas.Create("living room", AreaCreate{}); err == nil || err.Error() != "The name living room (livingroom) is already in use" {
		t.Fatalf("got %v", err)
	}
	// Same slug, different normalized name: suffixed id.
	b := must[*AreaEntry](t)(r.Areas.Create("Living-Room", AreaCreate{}))
	if b.ID != "living_room_2" {
		t.Fatalf("got %s", b.ID)
	}
	if got := r.Areas.GetByAlias("LOUNGE"); len(got) != 1 || got[0].ID != a.ID {
		t.Fatal("alias lookup")
	}
	if _, err := r.Areas.Update(b.ID, AreaUpdate{Name: Set("LIVING ROOM")}); err == nil {
		t.Fatal("rename to used name accepted")
	}
	if g := r.Areas.GetByName("STRASSE"); g != nil {
		t.Fatal("unexpected")
	}
	must[*AreaEntry](t)(r.Areas.Create("Straße", AreaCreate{}))
	if g := r.Areas.GetByName("STRASSE"); g == nil {
		t.Fatal("casefold lookup failed")
	}
	if err := r.Areas.Reorder([]string{"living_room"}); err == nil {
		t.Fatal("partial reorder accepted")
	}
	if _, err := r.Categories.Create("s", "Lights", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Categories.Create("s", "LIGHTS", nil); err == nil || err.Error() != "The name 'LIGHTS' is already in use" {
		t.Fatalf("got %v", err)
	}
	if err := r.Hass.States.Set("sensor.t", "20", pyval.DictOf("device_class", "humidity"), core.SetOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Areas.Update(a.ID, AreaUpdate{TemperatureEntityID: Str("sensor.t")}); err == nil || err.Error() != "Entity sensor.t is not a temperature sensor" {
		t.Fatalf("got %v", err)
	}
}

func TestIssueRegistry(t *testing.T) {
	r, clk := newTestRegistries(t, t.TempDir(), testEntries)
	rec := record(t, r, EventIssueRegistryUpdated)
	o := IssueCreate{IsFixable: false, IsPersistent: true, Severity: SeverityError, TranslationKey: "k"}
	must[*IssueEntry](t)(r.Issues.GetOrCreate("demo", "i1", o))
	clk.Advance(time.Second)
	must[*IssueEntry](t)(r.Issues.GetOrCreate("demo", "i1", o)) // unchanged: no event
	o.Severity = SeverityWarning
	must[*IssueEntry](t)(r.Issues.GetOrCreate("demo", "i1", o))
	i := must[*IssueEntry](t)(r.Issues.Ignore("demo", "i1", true))
	if *i.DismissedVersion != compat.PinnedVersion {
		t.Fatal(i.DismissedVersion)
	}
	r.Issues.Delete("demo", "i1")
	r.Issues.Delete("demo", "i1")
	expectEvents(t, rec,
		`repairs_issue_registry_updated {"action":"create","domain":"demo","issue_id":"i1"}`,
		`repairs_issue_registry_updated {"action":"update","domain":"demo","issue_id":"i1"}`,
		`repairs_issue_registry_updated {"action":"update","domain":"demo","issue_id":"i1"}`,
		`repairs_issue_registry_updated {"action":"remove","domain":"demo","issue_id":"i1"}`)
	if _, err := r.Issues.GetOrCreate("demo", "i2", IssueCreate{ConfigEntryID: new("nope")}); err == nil || err.Error() != "Can't link issue to unknown config entry nope" {
		t.Fatalf("got %v", err)
	}
}

// TestSaveAndReload writes every registry and loads it into a fresh
// instance.
func TestSaveAndReload(t *testing.T) {
	dir := t.TempDir()
	r, _ := newTestRegistries(t, dir, testEntries)
	r.Hass.Start()
	must[*FloorEntry](t)(r.Floors.Create("Attic", FloorCreate{Aliases: []string{"Loft"}}))
	must[*LabelEntry](t)(r.Labels.Create("Critical", LabelCreate{Color: new("red")}))
	must[*CategoryEntry](t)(r.Categories.Create("script", "Morning", new("mdi:sun")))
	dev := must[*DeviceEntry](t)(r.Devices.GetOrCreate("entry1", DeviceInfo{Identifiers: [][2]string{{"hue", "1"}}, Name: Str("Lamp"), SuggestedArea: Str("Attic room")}))
	must[*EntityEntry](t)(r.Entities.GetOrCreate("light", "hue", "1", EntityCreate{DeviceID: Str(dev.ID), ConfigEntryID: Str("entry1"), HasEntityName: Set(true), Capabilities: Set(pyval.DictOf("min", 1.0))}))
	r.Entities.UpdateSettings([]string{NamePartDevice, NamePartEntity})
	must[*IssueEntry](t)(r.Issues.GetOrCreate("demo", "i", IssueCreate{Severity: SeverityError, TranslationKey: "x"}))
	// The running instance saves on final write.
	r.Hass.Stop(t.Context())

	files, _ := os.ReadDir(filepath.Join(dir, storage.Dir))
	if len(files) != 7 {
		t.Fatalf("files: %v", files)
	}
	r2, _ := newTestRegistries(t, dir, testEntries)
	if len(r2.Floors.List()) != 1 || len(r2.Labels.List()) != 1 || len(r2.Categories.List("script")) != 1 ||
		len(r2.Devices.List()) != 1 || len(r2.Entities.List()) != 1 || len(r2.Issues.List()) != 1 || len(r2.Areas.List()) != 1 {
		t.Fatal("not reloaded")
	}
	e := r2.Entities.List()[0]
	if e.EntityID != "light.attic_room_lamp" || r2.Entities.EntityIDParts()[0] != NamePartDevice {
		t.Fatalf("reloaded %+v", e)
	}
	for _, f := range files {
		b1, _ := os.ReadFile(filepath.Join(dir, storage.Dir, f.Name()))
		if err := r2.Flush(); err != nil {
			t.Fatal(err)
		}
		// Nothing pending after load: files untouched.
		b2, _ := os.ReadFile(filepath.Join(dir, storage.Dir, f.Name()))
		if string(b1) != string(b2) {
			t.Errorf("%s rewritten on load", f.Name())
		}
	}
}

func TestDeviceClearConfigSubentryWithOrphan(t *testing.T) {
	entries := fakeEntries{
		"entry1": {EntryID: "entry1", Domain: "hue", Title: "Hue Bridge", Subentries: []string{"sub1"}},
	}
	r, _ := newTestRegistries(t, t.TempDir(), entries)
	dr := r.Devices
	sub := "sub1"
	dom := "hue"

	// Create and remove an orphan device with the same identifier, plus two subentry devices.
	dOrphan, err := dr.GetOrCreate("entry1", DeviceInfo{Identifiers: [][2]string{{"hue", "dup"}}})
	if err != nil {
		t.Fatal(err)
	}
	_ = dr.RemoveDevice(dOrphan.ID)
	dr.ClearConfigEntry("entry1", &dom) // orphans dOrphan

	d1, err := dr.GetOrCreate("entry1", DeviceInfo{ConfigSubentryID: Set(&sub), Identifiers: [][2]string{{"hue", "dup"}}})
	if err != nil {
		t.Fatal(err)
	}
	d2, err := dr.GetOrCreate("entry1", DeviceInfo{ConfigSubentryID: Set(&sub), Identifiers: [][2]string{{"hue", "second"}}})
	if err != nil {
		t.Fatal(err)
	}
	_ = dr.RemoveDevice(d1.ID)
	_ = dr.RemoveDevice(d2.ID)

	dr.ClearConfigSubentry("entry1", sub, &dom)

	for _, del := range dr.ListDeleted() {
		if del.ConfigSubentryID != nil && *del.ConfigSubentryID == sub {
			t.Fatalf("deleted device %s still bound to subentry %s after ClearConfigSubentry", del.ID, sub)
		}
	}
}

func TestFloorAndAreaReorderRejectsDuplicates(t *testing.T) {
	r, _ := newTestRegistries(t, t.TempDir(), testEntries)
	f1, err := r.Floors.Create("First", FloorCreate{})
	if err != nil {
		t.Fatal(err)
	}
	f2, err := r.Floors.Create("Second", FloorCreate{})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Floors.Reorder([]string{f1.FloorID, f2.FloorID, f1.FloorID}); err == nil {
		t.Fatal("FloorRegistry.Reorder accepted duplicate IDs")
	}

	a1, err := r.Areas.Create("Kitchen", AreaCreate{})
	if err != nil {
		t.Fatal(err)
	}
	a2, err := r.Areas.Create("Hall", AreaCreate{})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Areas.Reorder([]string{a1.ID, a2.ID, a1.ID}); err == nil {
		t.Fatal("AreaRegistry.Reorder accepted duplicate IDs")
	}
}

func TestIssueCleanupUnknownEntries(t *testing.T) {
	entries := fakeEntries{
		"entry1": {EntryID: "entry1", Domain: "hue", Title: "Hue", Subentries: []string{"sub1", "sub2"}},
		"entry2": {EntryID: "entry2", Domain: "mqtt", Title: "MQTT"},
	}
	r, _ := newTestRegistries(t, t.TempDir(), entries)
	ir := r.Issues
	e1, e2, sub1, sub2 := "entry1", "entry2", "sub1", "sub2"
	mk := must[*IssueEntry](t)
	mk(ir.GetOrCreate("hue", "keep_entry", IssueCreate{IsPersistent: true, Severity: SeverityWarning, TranslationKey: "k", ConfigEntryID: &e1}))
	mk(ir.GetOrCreate("hue", "drop_entry", IssueCreate{IsPersistent: true, Severity: SeverityWarning, TranslationKey: "k", ConfigEntryID: &e2}))
	mk(ir.GetOrCreate("hue", "keep_sub", IssueCreate{IsPersistent: true, Severity: SeverityWarning, TranslationKey: "k", ConfigEntryID: &e1, ConfigSubentryID: &sub1}))
	mk(ir.GetOrCreate("hue", "drop_sub", IssueCreate{IsPersistent: true, Severity: SeverityWarning, TranslationKey: "k", ConfigEntryID: &e1, ConfigSubentryID: &sub2}))
	mk(ir.GetOrCreate("hue", "no_entry", IssueCreate{IsPersistent: true, Severity: SeverityWarning, TranslationKey: "k"}))

	ir.CleanupUnknownEntries(
		func(entryID string) bool { return entryID == e1 },
		func(entryID, subentryID string) bool { return entryID == e1 && subentryID == sub1 },
	)

	if ir.Get("hue", "keep_entry") == nil || ir.Get("hue", "keep_sub") == nil || ir.Get("hue", "no_entry") == nil {
		t.Fatal("CleanupUnknownEntries deleted a valid issue")
	}
	if ir.Get("hue", "drop_entry") != nil || ir.Get("hue", "drop_sub") != nil {
		t.Fatal("CleanupUnknownEntries left an unknown entry/subentry issue")
	}
}
