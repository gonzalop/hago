package search

import (
	"log/slog"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type fakeEntries map[string]*registry.ConfigEntry

func (f fakeEntries) Get(id string) *registry.ConfigEntry { return f[id] }

func TestSearchRelatedDeviceAndEntity(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	reg := registry.New(h, registry.Options{
		ConfigEntries: fakeEntries{"entry-1": {EntryID: "entry-1", Domain: "sun"}},
	})

	floor, err := reg.Floors.Create("First Floor", registry.FloorCreate{})
	if err != nil {
		t.Fatal(err)
	}
	area, err := reg.Areas.Create("Living Room", registry.AreaCreate{FloorID: &floor.FloorID})
	if err != nil {
		t.Fatal(err)
	}
	dev, err := reg.Devices.GetOrCreate("entry-1", registry.DeviceInfo{
		Identifiers: [][2]string{{"sun", "entry-1"}},
		Name:        registry.Set(new("Sun")),
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Devices.UpdateDevice(dev.ID, registry.DeviceUpdate{AreaID: registry.Set(&area.ID)}); err != nil {
		t.Fatal(err)
	}
	ent, err := reg.Entities.GetOrCreate("sensor", "sun", "entry-1-next_rising", registry.EntityCreate{
		DeviceID:      registry.Set(&dev.ID),
		ConfigEntryID: registry.Set(new("entry-1")),
	})
	if err != nil {
		t.Fatal(err)
	}

	s := &searcher{reg: reg, results: map[string]map[string]struct{}{}}
	res := s.search("device", dev.ID)

	if _, ok := res.GetStr("device"); ok {
		t.Errorf("queried device should not appear in results: %v", res)
	}
	for _, want := range []struct{ key, val string }{
		{"area", area.ID},
		{"floor", floor.FloorID},
		{"config_entry", "entry-1"},
		{"entity", ent.EntityID},
	} {
		v, ok := res.GetStr(want.key)
		if !ok {
			t.Errorf("missing %q in %v", want.key, res)
			continue
		}
		l := v.(*pyval.List)
		if len(l.Items) != 1 || pyval.Str(l.Items[0]) != want.val {
			t.Errorf("%s = %v, want [%q]", want.key, l, want.val)
		}
	}
}
