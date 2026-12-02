package vacuum

import (
	"context"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

type segVacuum struct {
	Entity
	segs []Segment
}

func (s *segVacuum) Segments(context.Context) ([]Segment, error) { return s.segs, nil }

func TestSegmentsIssueAndOptions(t *testing.T) {
	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	reg := env.Reg
	v := &segVacuum{
		segs: []Segment{{ID: "1", Name: "Kitchen"}, {ID: "2", Name: "Hall"}},
	}
	v.Attr.UniqueID = new("v_uid")
	sf := FeatureState | FeatureCleanArea
	v.Attr.SupportedFeatures = &sf
	if err := c.AddEntities(context.Background(), []entity.Entity{v}, false); err != nil {
		t.Fatal(err)
	}

	got, err := v.LastSeenSegments()
	if err != nil {
		t.Fatal(err)
	}
	if got != nil {
		t.Fatalf("expected nil last_seen_segments, got %v", got)
	}

	lastSeen := pyval.NewList(
		pyval.DictOf("id", "1", "name", "Kitchen", "group", nil),
	)
	if _, err := reg.Entities.UpdateEntityOptions(v.EntityID(), Domain, pyval.DictOf("last_seen_segments", lastSeen)); err != nil {
		t.Fatal(err)
	}
	got, err = v.LastSeenSegments()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "1" || got[0].Name != "Kitchen" || got[0].Group != nil {
		t.Fatalf("unexpected LastSeenSegments: %+v", got)
	}

	if err := v.CreateSegmentsIssue(); err != nil {
		t.Fatal(err)
	}
	entry := v.RegistryEntry()
	if reg.Issues.Get(Domain, issueSegmentsChanged+"_"+entry.ID) == nil {
		t.Fatal("expected segments_changed repair issue")
	}

	// Updating last_seen_segments clears the repair issue via RegistryEntryUpdated.
	nextSeen := pyval.NewList(
		pyval.DictOf("id", "1", "name", "Kitchen", "group", nil),
		pyval.DictOf("id", "2", "name", "Hall", "group", nil),
	)
	if _, err := reg.Entities.UpdateEntityOptions(v.EntityID(), Domain, pyval.DictOf("last_seen_segments", nextSeen)); err != nil {
		t.Fatal(err)
	}
	if reg.Issues.Get(Domain, issueSegmentsChanged+"_"+entry.ID) != nil {
		t.Fatal("expected segments_changed repair issue to be cleared")
	}
}

func TestGetSegmentsConcurrentSupportedFeatures(t *testing.T) {
	env := platformtest.NewEnv(t)
	am, err := auth.New(env.Hass, auth.Options{})
	if err != nil {
		t.Fatal(err)
	}
	user, err := am.CreateUser("Admin", []string{auth.GroupIDAdmin}, nil)
	if err != nil {
		t.Fatal(err)
	}
	srv := httpapi.NewServer(env.Hass, &httpapi.ServerConfig{}, httpapi.Options{})
	ws, err := wsapi.Setup(env.Hass, wsapi.Options{HTTP: srv, Auth: am})
	if err != nil {
		t.Fatal(err)
	}
	RegisterAPI(env.M, ws)
	c := Setup(env.M)

	v := &segVacuum{segs: []Segment{{ID: "1", Name: "Kitchen"}}}
	v.Attr.UniqueID = new("v_race_uid")
	sf := FeatureState | FeatureCleanArea
	v.Attr.SupportedFeatures = &sf
	if err := c.AddEntities(context.Background(), []entity.Entity{v}, false); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 40 {
			f := FeatureState
			if i%2 == 0 {
				f |= FeatureCleanArea
			}
			v.Mutate(func() { v.Attr.SupportedFeatures = &f })
		}
	})
	wg.Go(func() {
		for range 20 {
			done := make(chan struct{}, 1)
			conn := ws.LocalConn(user, func([]byte) {
				select {
				case done <- struct{}{}:
				default:
				}
			})
			conn.Handle(pyval.DictOf("id", int64(1), "type", "vacuum/get_segments", "entity_id", v.EntityID()))
			<-done
			conn.CancelSubscriptions()
		}
	})
	wg.Wait()
}
