package mqtt

import (
	"log/slog"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type fakeDebugEntries map[string]*registry.ConfigEntry

func (f fakeDebugEntries) Get(id string) *registry.ConfigEntry { return f[id] }

func TestDebugInfoCollectionAndDeviceQuery(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{
		ConfigEntries: fakeDebugEntries{"entry-1": {EntryID: "entry-1", Domain: Domain}},
	})
	dev, err := reg.Devices.GetOrCreate("entry-1", registry.DeviceInfo{
		Identifiers: [][2]string{{Domain, "lamp-1"}},
		Name:        registry.Set(new("Desk Lamp")),
	})
	if err != nil {
		t.Fatal(err)
	}
	ent, err := reg.Entities.GetOrCreate("light", Domain, "lamp-1-light", registry.EntityCreate{
		DeviceID: registry.Set(&dev.ID),
	})
	if err != nil {
		t.Fatal(err)
	}

	d := newDebugInfo()
	t0 := time.Date(2026, 2, 1, 12, 0, 0, 0, time.UTC)

	d.setEntityDiscovery(ent.EntityID, "homeassistant/light/lamp1/config", pyval.DictOf("name", "Desk Lamp"))
	d.addSubscription(ent.EntityID, "lamp/state")
	for i := range 12 {
		d.logReceived(ent.EntityID, "lamp/state", Message{
			Topic:   "lamp/state",
			Payload: []byte("msg-" + string(rune('a'+i))),
			QoS:     1,
			Retain:  true,
		}, t0.Add(time.Duration(i)*time.Second))
	}
	d.logTransmitted(ent.EntityID, "lamp/set", []byte("ON"), 0, false, t0.Add(20*time.Second))

	trHash := discoveryHash{component: "device_automation", id: "lamp1_press"}
	d.setTriggerDiscovery(trHash, dev.ID, "homeassistant/device_automation/lamp1/press/config", pyval.DictOf("type", "button_short_press"))

	res := d.infoForDevice(reg.Entities, dev.ID)
	entsV, _ := res.GetStr("entities")
	ents := entsV.(*pyval.List)
	if len(ents.Items) != 1 {
		t.Fatalf("entities len = %d, want 1", len(ents.Items))
	}
	ed := ents.Items[0].(*pyval.Dict)
	if got, _ := ed.GetStr("entity_id"); got != ent.EntityID {
		t.Errorf("entity_id = %v, want %q", got, ent.EntityID)
	}
	subsV, _ := ed.GetStr("subscriptions")
	subs := subsV.(*pyval.List)
	if len(subs.Items) != 1 {
		t.Fatalf("subscriptions len = %d, want 1", len(subs.Items))
	}
	subD := subs.Items[0].(*pyval.Dict)
	msgsV, _ := subD.GetStr("messages")
	msgs := msgsV.(*pyval.List)
	if len(msgs.Items) != debugStoredMessages {
		t.Fatalf("stored received messages = %d, want %d (capped)", len(msgs.Items), debugStoredMessages)
	}
	firstMsg := msgs.Items[0].(*pyval.Dict)
	if got, _ := firstMsg.GetStr("payload"); got != "msg-c" {
		t.Errorf("oldest kept message payload = %v, want msg-c", got)
	}
	txV, _ := ed.GetStr("transmitted")
	tx := txV.(*pyval.List)
	if len(tx.Items) != 1 {
		t.Fatalf("transmitted len = %d, want 1", len(tx.Items))
	}

	trigsV, _ := res.GetStr("triggers")
	trigs := trigsV.(*pyval.List)
	if len(trigs.Items) != 1 {
		t.Fatalf("triggers len = %d, want 1", len(trigs.Items))
	}

	// Rename entity preserves debug info under the new ID.
	d.renameEntity(ent.EntityID, "light.desk_renamed")
	if _, ok := d.entities[ent.EntityID]; ok {
		t.Error("old entity_id still present after rename")
	}
	if _, ok := d.entities["light.desk_renamed"]; !ok {
		t.Error("new entity_id missing after rename")
	}

	// Removing trigger and entity clears them.
	d.removeTrigger(trHash)
	d.removeEntity("light.desk_renamed")
	if len(d.triggers) != 0 || len(d.entities) != 0 {
		t.Errorf("expected empty debugInfo after removals, got %d entities / %d triggers", len(d.entities), len(d.triggers))
	}
}
