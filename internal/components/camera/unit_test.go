package camera

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

type stillCamera struct {
	Entity
	img []byte
}

func (c *stillCamera) CameraImage(context.Context, *int, *int) ([]byte, error) { return c.img, nil }

func newStill(name string, img string) *stillCamera {
	c := &stillCamera{img: []byte(img)}
	c.Attr.Name = entity.Str(name)
	return c
}

func add(t *testing.T, c *entity.Component, e entity.Entity) {
	t.Helper()
	if err := c.AddEntities(context.Background(), []entity.Entity{e}, false); err != nil {
		t.Fatal(err)
	}
}

// TestTokenRotation rotates the tokens every 5 minutes, writing the
// state; the previous token stays valid for one rotation.
func TestTokenRotation(t *testing.T) {
	counterTokens(t)
	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	cam := newStill("Cam", "x")
	add(t, c, cam)
	tok := func() any {
		v, _ := env.Hass.States.Get("camera.cam").Attributes.GetStr(AttrAccessToken)
		return v
	}
	if tok() != "1000" {
		t.Fatalf("token %v", tok())
	}
	env.Clock.Advance(TokenChangeInterval)
	if tok() != "1001" || !cam.ValidToken("1000") || !cam.ValidToken("1001") {
		t.Fatalf("rotated %v", tok())
	}
	env.Clock.Advance(TokenChangeInterval)
	if tok() != "1002" || cam.ValidToken("1000") || cam.ValidToken("") {
		t.Fatalf("rotated twice %v", tok())
	}
	if p := env.Hass.States.Get("camera.cam").Attributes; !strings.HasSuffix(pyval.Str(must(p.GetStr("entity_picture"))), "?token=1002") {
		t.Fatalf("picture %v", p)
	}
}

func must(v any, _ bool) any { return v }

// TestSnapshot writes the image to an allowed path, creating its
// directory, and refuses other paths.
func TestSnapshot(t *testing.T) {
	env := platformtest.NewEnv(t)
	allowed := t.TempDir()
	m := entity.NewManager(env.Hass, env.Reg, entity.Options{
		Translator:    func(string, string, string) map[string]string { return nil },
		IsAllowedPath: func(p string) bool { return strings.HasPrefix(p, allowed+"/") }})
	c := Setup(m)
	add(t, c, newStill("Cam", "jpeg"))
	add(t, c, newStill("Empty", ""))
	call := func(id, file string) error {
		_, err := env.Hass.Services.Call(context.Background(), Domain, ServiceSnapshot,
			pyval.DictOf("entity_id", id, "filename", file), core.CallOptions{Blocking: true})
		return err
	}
	file := filepath.Join(allowed, "sub", "snap.jpg")
	if err := call("camera.cam", file); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); string(b) != "jpeg" {
		t.Fatalf("snapshot %q", b)
	}
	// An empty image is written too (only None is skipped).
	if err := call("camera.empty", file); err != nil {
		t.Fatal(err)
	}
	var sv *core.ServiceValidationError
	if err := call("camera.cam", "/elsewhere/x.jpg"); !errors.As(err, &sv) || sv.TranslationKey != "path_not_allowed" {
		t.Fatalf("not allowed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(allowed, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var te *core.TranslatedError
	if err := call("camera.cam", filepath.Join(allowed, "file", "x.jpg")); !errors.As(err, &te) || te.Tr.Key != "os_write_error" {
		t.Fatalf("write error: %v", err)
	}
}

// TestPrefsMove moves the preload preference of a renamed camera and
// drops that of a removed one.
func TestPrefsMove(t *testing.T) {
	env := platformtest.NewEnv(t)
	t.Cleanup(func() { env.Hass.Stop(context.Background()) })
	Setup(env.M)
	p, err := loadPrefs(env.M)
	if err != nil {
		t.Fatal(err)
	}
	e, err := env.Reg.Entities.GetOrCreate(Domain, "test", "u1", registry.EntityCreate{})
	if err != nil {
		t.Fatal(err)
	}
	on, o := true, int64(6)
	if _, err := p.update(e.EntityID, &on, &o); err != nil {
		t.Fatal(err)
	}
	if _, err := p.update("camera.unregistered", nil, &o); err == nil || err.Error() != errOrientation.Error() {
		t.Fatalf("orientation without registry entry: %v", err)
	}
	if _, err := env.Reg.Entities.UpdateEntity(e.EntityID, registry.EntityUpdate{NewEntityID: registry.Set("camera.moved")}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return p.settings("camera.moved").preloadStream })
	if s := p.settings("camera.moved"); s.orientation != 6 {
		t.Fatalf("moved %+v", s)
	}
	env.Reg.Entities.Remove("camera.moved")
	waitFor(t, func() bool {
		p.mu.Lock()
		defer p.mu.Unlock()
		_, ok := p.preload.GetStr("camera.moved")
		return !ok
	})
}

func TestPrefsConcurrentSettingsAndUpdate(t *testing.T) {
	env := platformtest.NewEnv(t)
	t.Cleanup(func() { env.Hass.Stop(context.Background()) })
	p, err := loadPrefs(env.M)
	if err != nil {
		t.Fatal(err)
	}
	// Populate cache entry first.
	_ = p.settings("camera.race").asDict()

	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(2)
		v := i%2 == 0
		go func() {
			defer wg.Done()
			_ = p.settings("camera.race").asDict()
		}()
		go func() {
			defer wg.Done()
			s, err := p.update("camera.race", &v, nil)
			if err == nil {
				_ = s.asDict()
			}
		}()
	}
	wg.Wait()
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	for range 100 {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("timed out")
}
