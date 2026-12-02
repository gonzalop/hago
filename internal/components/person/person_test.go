package person

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestUserRemovedPreservesDeviceTrackers(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	h.Start()
	defer h.Stop(context.Background())

	reg := registry.New(h, registry.Options{})
	em := entity.NewManager(h, reg, entity.Options{})
	am, err := auth.New(h, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	u, err := am.CreateUser("Alice", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{})
	ws, err := wsapi.Setup(h, wsapi.Options{HTTP: srv, Auth: am})
	if err != nil {
		t.Fatal(err)
	}
	coll, err := Setup(Options{
		Entities: em,
		Auth:     am,
		WS:       ws,
		YAML:     &config.Config{Data: pyval.NewDict()},
	})
	if err != nil {
		t.Fatal(err)
	}
	item, err := coll.Create(pyval.DictOf(
		"name", "Alice",
		"user_id", u.ID,
		"device_trackers", pyval.NewList("device_tracker.phone", "device_tracker.watch"),
	))
	if err != nil {
		t.Fatal(err)
	}
	pid := pyval.Str(item.Value("id"))

	_ = h.Bus.Fire(auth.EventUserRemoved, pyval.DictOf("user_id", u.ID), core.OriginLocal, nil)

	var updated *pyval.Dict
	for _, it := range coll.Items() {
		if pyval.Str(it.Value("id")) == pid {
			updated = it
			break
		}
	}
	if updated == nil {
		t.Fatal("person missing after user removal")
	}
	if updated.Value("user_id") != nil {
		t.Fatalf("user_id = %v, want nil", updated.Value("user_id"))
	}
	dt, _ := updated.Value("device_trackers").(*pyval.List)
	if dt == nil || len(dt.Items) != 2 || dt.Items[0] != "device_tracker.phone" || dt.Items[1] != "device_tracker.watch" {
		t.Fatalf("device_trackers wiped or altered: %v", updated.Value("device_trackers"))
	}
}

func TestPersonRemoveCancelsSubscriptions(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	reg := registry.New(h, registry.Options{})
	em := entity.NewManager(h, reg, entity.Options{})
	comp := em.NewComponent(Domain, 0)

	p := newPerson(pyval.DictOf(
		"id", "p1",
		"name", "Bob",
		"device_trackers", pyval.NewList("device_tracker.bob"),
	), true)
	if err := comp.AddEntities(context.Background(), []entity.Entity{p}, false); err != nil {
		t.Fatal(err)
	}
	// Remove before Start: should cancel the EventHomeAssistantStart ListenOnce.
	comp.RemoveEntity(context.Background(), p.EntityID())

	// Firing Start after removal must not re-subscribe or panic.
	h.Start()
	defer h.Stop(context.Background())

	p.mu.Lock()
	leaked := p.unsub != nil || p.unsubStart != nil || !p.removed
	p.mu.Unlock()
	if leaked {
		t.Fatal("expected subscriptions cleared and removed=true after RemoveEntity")
	}
}
