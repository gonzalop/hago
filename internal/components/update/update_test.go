package update

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

// goldenUpdate implements Installer; without the method in the spec it
// raises NotImplementedError, as UpdateEntity's.
type goldenUpdate struct {
	Entity
	spec platformtest.Spec
	rec  *platformtest.Recorder
}

func (g *goldenUpdate) SetAttr(name string, v any) bool {
	switch name {
	case "auto_update":
		g.AttrAutoUpdate = pyval.Truthy(v)
	case "installed_version":
		g.AttrInstalledVersion = platformtest.OptStr(v)
	case "latest_version":
		g.AttrLatestVersion = platformtest.OptStr(v)
	case "in_progress":
		g.AttrInProgress = entity.Set(platformtest.OptBool(v))
	case "release_summary":
		g.AttrReleaseSummary = platformtest.OptStr(v)
	case "release_url":
		g.AttrReleaseURL = platformtest.OptStr(v)
	case "title":
		g.AttrTitle = platformtest.OptStr(v)
	case "update_percentage":
		g.AttrUpdatePercentage = v
	case "display_precision":
		n := platformtest.Int(v)
		g.AttrDisplayPrecision = &n
	default:
		return false
	}
	return true
}

func (g *goldenUpdate) Install(_ context.Context, version *string, backup bool) error {
	const m = "async_install"
	_, ok := g.spec.Methods[m]
	_, r := g.spec.Raise[m]
	if !ok && !r {
		return entity.ErrNotImplemented
	}
	var ver any
	if version != nil {
		ver = *version
	}
	return g.rec.Invoke(m, pyval.DictOf("version", ver, "backup", backup))
}

func TestGolden(t *testing.T) {
	platformtest.Replay(t, Domain, Setup, func(t *testing.T, spec platformtest.Spec, rec *platformtest.Recorder) platformtest.Settable {
		g := &goldenUpdate{spec: spec, rec: rec}
		if spec.Description != nil {
			d := NewDescription("")
			cat := d.EntityCategory
			base := platformtest.BaseDescription(t, spec.Description, func(k string, v any) bool {
				switch k {
				case "display_precision":
					d.DisplayPrecision = platformtest.Int(v)
				case "restart_required":
					d.RestartRequired = pyval.Truthy(v)
				default:
					return false
				}
				return true
			})
			if _, ok := spec.Description.GetStr("entity_category"); !ok {
				base.EntityCategory = cat
			}
			d.Description = *base
			g.SetDescription(d)
		}
		return g
	})
}

func newUpdate(name, installed, latest string, features int64) *Entity {
	u := &Entity{AttrInstalledVersion: &installed, AttrLatestVersion: &latest}
	u.Attr.Name = entity.Str(name)
	u.Attr.ShouldPoll = entity.Set(false)
	u.Attr.SupportedFeatures = &features
	return u
}

// TestRestoreSkipped restores the skipped version of the previous run
// (async_internal_added_to_hass).
func TestRestoreSkipped(t *testing.T) {
	env := platformtest.RestoreEnv(t, "update.fw", "off", `{"skipped_version":"2.0"}`, "null")
	c := Setup(env.M)
	if err := c.AddEntities(context.Background(), []entity.Entity{newUpdate("Fw", "1.0", "2.0", 0)}, false); err != nil {
		t.Fatal(err)
	}
	s := env.Hass.States.Get("update.fw")
	if v, _ := s.Attributes.GetStr(AttrSkippedVersion); s.State != entity.StateOff || v != "2.0" {
		t.Fatalf("state %v", s)
	}
}

// TestEntityCategory is config for an entity that installs, diagnostic
// otherwise, and the description's (config by default) when it has one.
func TestEntityCategory(t *testing.T) {
	cat := func(e *Entity) string {
		c := e.EntityCategory()
		if c == nil {
			return "<nil>"
		}
		return *c
	}
	withDesc := newUpdate("D", "1", "1", 0)
	withDesc.SetDescription(NewDescription("d"))
	set := newUpdate("S", "1", "1", FeatureInstall)
	set.Attr.EntityCategory = entity.None()
	for i, tc := range []struct {
		e    *Entity
		want string
	}{
		{newUpdate("I", "1", "1", FeatureInstall), categoryConfig},
		{newUpdate("N", "1", "1", 0), categoryDiagnostic},
		{withDesc, categoryConfig},
		{set, "<nil>"},
	} {
		if got := cat(tc.e); got != tc.want {
			t.Errorf("%d: %s, want %s", i, got, tc.want)
		}
	}
}

type blockingUpdate struct {
	Entity
	started chan struct{}
	release chan struct{}
	calls   atomic.Int32
}

func (b *blockingUpdate) Install(_ context.Context, _ *string, _ bool) error {
	if b.calls.Add(1) == 1 {
		close(b.started)
		<-b.release
	}
	return nil
}

func TestConcurrentInstallWithoutFeatureProgress(t *testing.T) {
	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	b := &blockingUpdate{
		Entity:  *newUpdate("Fw", "1.0", "2.0", FeatureInstall),
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	if err := c.AddEntities(context.Background(), []entity.Entity{b}, false); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := env.Hass.Services.Call(context.Background(), Domain, ServiceInstall,
			pyval.DictOf("entity_id", "update.fw"), core.CallOptions{Blocking: true})
		done <- err
	}()
	<-b.started

	_, err := env.Hass.Services.Call(context.Background(), Domain, ServiceInstall,
		pyval.DictOf("entity_id", "update.fw"), core.CallOptions{Blocking: true})
	if err == nil || !strings.Contains(err.Error(), "already in progress") {
		t.Fatalf("second concurrent install = %v, want already in progress error", err)
	}

	close(b.release)
	if err := <-done; err != nil {
		t.Fatalf("first install = %v, want nil", err)
	}
	if got := b.calls.Load(); got != 1 {
		t.Fatalf("Install called %d times, want 1", got)
	}
	s := env.Hass.States.Get("update.fw")
	if v, _ := s.Attributes.GetStr(AttrInProgress); v != false {
		t.Fatalf("in_progress after install = %v, want false", v)
	}
}
