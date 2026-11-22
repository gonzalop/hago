package image

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
)

type stillImage struct {
	Entity
	img []byte
}

func (i *stillImage) Image(context.Context) ([]byte, error) { return i.img, nil }

func newStill(name, img string) *stillImage {
	e := &stillImage{img: []byte(img)}
	e.Attr.Name = entity.Str(name)
	return e
}

func add(t *testing.T, c *entity.Component, e entity.Entity) {
	t.Helper()
	if err := c.AddEntities(context.Background(), []entity.Entity{e}, false); err != nil {
		t.Fatal(err)
	}
}

func must(v any, _ bool) any { return v }

func TestTokenRotation(t *testing.T) {
	counterTokens(t)
	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	img := newStill("Cam", "x")
	add(t, c, img)
	tok := func() any {
		v, _ := env.Hass.States.Get("image.cam").Attributes.GetStr(AttrAccessToken)
		return v
	}
	if tok() != "1000" {
		t.Fatalf("token %v", tok())
	}
	env.Clock.Advance(TokenChangeInterval)
	if tok() != "1001" || !img.ValidToken("1000") || !img.ValidToken("1001") {
		t.Fatalf("rotated %v", tok())
	}
	env.Clock.Advance(TokenChangeInterval)
	if tok() != "1002" || img.ValidToken("1000") || img.ValidToken("") {
		t.Fatalf("rotated twice %v", tok())
	}
	if p := env.Hass.States.Get("image.cam").Attributes; !strings.HasSuffix(pyval.Str(must(p.GetStr("entity_picture"))), "?token=1002") {
		t.Fatalf("picture %v", p)
	}
}

func TestSnapshot(t *testing.T) {
	env := platformtest.NewEnv(t)
	allowed := t.TempDir()
	m := entity.NewManager(env.Hass, env.Reg, entity.Options{
		Translator:    func(string, string, string) map[string]string { return nil },
		IsAllowedPath: func(p string) bool { return strings.HasPrefix(p, allowed+"/") },
	})
	c := Setup(m)
	add(t, c, newStill("Cam", "jpeg"))
	nilEnt := &stillImage{}
	nilEnt.Attr.Name = entity.Str("Empty")
	add(t, c, nilEnt)

	call := func(id, file string) error {
		_, err := env.Hass.Services.Call(context.Background(), Domain, ServiceSnapshot,
			pyval.DictOf("entity_id", id, "filename", file), core.CallOptions{Blocking: true})
		return err
	}
	file := filepath.Join(allowed, "sub", "snap.jpg")
	if err := call("image.cam", file); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(file); string(b) != "jpeg" {
		t.Fatalf("snapshot %q", b)
	}
	// None image does not overwrite/touch target.
	file2 := filepath.Join(allowed, "none.jpg")
	if err := call("image.empty", file2); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file2); !os.IsNotExist(err) {
		t.Fatalf("expected no file for nil image, got %v", err)
	}
	var sv *core.ServiceValidationError
	if err := call("image.cam", "/elsewhere/x.jpg"); !errors.As(err, &sv) || sv.TranslationKey != "path_not_allowed" {
		t.Fatalf("not allowed: %v", err)
	}
	if err := os.WriteFile(filepath.Join(allowed, "file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var te *core.TranslatedError
	if err := call("image.cam", filepath.Join(allowed, "file", "x.jpg")); !errors.As(err, &te) || te.Tr.Key != "os_write_error" {
		t.Fatalf("write error: %v", err)
	}
}

func TestImageURLFetchAndCache(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/png-magic":
			// Deliberately omit Content-Type so InferImageType runs.
			w.Header()["Content-Type"] = nil
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\npayload"))
		case "/bad-ct":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("nope"))
		case "/404":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte("jpg-data"))
		}
	}))
	defer srv.Close()

	env := platformtest.NewEnv(t)
	c := Setup(env.M)
	e := &Entity{}
	e.Attr.Name = entity.Str("Remote")
	u := srv.URL + "/png-magic"
	e.AttrImageURL = entity.Set(&u)
	add(t, c, e)

	b, err := e.AsyncImage(context.Background())
	if err != nil || string(b) != "\x89PNG\r\n\x1a\npayload" || e.ContentType() != "image/png" {
		t.Fatalf("first fetch got %q %s %v", b, e.ContentType(), err)
	}
	// Cached hit should not call server again.
	b, err = e.AsyncImage(context.Background())
	if err != nil || len(b) == 0 || hits.Load() != 1 {
		t.Fatalf("expected cached image (hits=%d, err=%v)", hits.Load(), err)
	}

	e.ClearCachedImage()
	bad := srv.URL + "/bad-ct"
	e.AttrImageURL = entity.Set(&bad)
	if b, err := e.AsyncImage(context.Background()); err != nil || b != nil {
		t.Fatalf("bad content-type got %v %v", b, err)
	}

	notFound := srv.URL + "/404"
	e.AttrImageURL = entity.Set(&notFound)
	if b, err := e.AsyncImage(context.Background()); err != nil || b != nil {
		t.Fatalf("404 got %v %v", b, err)
	}

	e.AttrImageURL = entity.Set[*string](nil)
	if b, err := e.AsyncImage(context.Background()); err != nil || b != nil {
		t.Fatalf("nil url got %v %v", b, err)
	}
}
