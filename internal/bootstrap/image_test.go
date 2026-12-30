package bootstrap

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/components/image"
	"github.com/gonzalop/hago/internal/entity"
)

type testImage struct {
	image.Entity
	mu  sync.Mutex
	img []byte
}

func (e *testImage) Image(context.Context) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.img, nil
}

func TestImageNotSetUp(t *testing.T) {
	t.Parallel()
	cc := newCameraClient(t, "")
	if code, _, _ := cc.get("/api/image_proxy/image.pic", cc.bearer...); code != 404 {
		t.Errorf("view: %d", code)
	}
}

func TestImageAPI(t *testing.T) {
	t.Parallel()
	d, base := httpInstance(t, wsStorageKeys, "image:\n")
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	bearer := []string{"Authorization", "Bearer " + token}
	in := d.in
	ctx := context.Background()

	reqDo := func(method, path string, hdr ...string) (int, http.Header, string) {
		t.Helper()
		req, _ := http.NewRequest(method, base+path, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header, string(b)
	}

	c := in.Entities.Component(image.Domain)
	picEnt := &testImage{img: []byte("jpeg")}
	picEnt.Attr.Name = entity.Str("Pic")
	noneEnt := &testImage{}
	noneEnt.Attr.Name = entity.Str("None")
	if err := c.AddEntities(ctx, []entity.Entity{picEnt, noneEnt}, false); err != nil {
		t.Fatal(err)
	}
	if !in.Config.Components().Has(image.Domain) {
		t.Errorf("components %v", in.Config.Components().List())
	}
	picURL, _ := in.Hass.States.Get("image.pic").Attributes.GetStr("entity_picture")

	for _, tc := range []struct {
		method, path string
		hdr          []string
		code         int
		ctype, body  string
	}{
		{"GET", picURL.(string), nil, 200, "image/jpeg", "jpeg"},
		{"GET", "/api/image_proxy/image.pic", bearer, 200, "image/jpeg", "jpeg"},
		{"HEAD", "/api/image_proxy/image.pic", bearer, 200, "image/jpeg", ""},
		{"HEAD", "/api/image_proxy_stream/image.pic", bearer, 200, "image/jpeg", ""},
		{"GET", "/api/image_proxy/image.pic?token=bad", nil, 403, "", ""},
		{"GET", "/api/image_proxy/image.pic?token=bad", []string{"Authorization", "Bearer bad"}, 401, "", ""},
		{"GET", "/api/image_proxy/image.nope", nil, 401, "", ""},
		{"GET", "/api/image_proxy/image.nope", bearer, 404, "", ""},
		{"GET", "/api/image_proxy/image.none", bearer, 500, "", ""},
		{"HEAD", "/api/image_proxy/image.none", bearer, 500, "", ""},
	} {
		code, hdr, body := reqDo(tc.method, tc.path, tc.hdr...)
		if code != tc.code || tc.ctype != "" && (hdr.Get("Content-Type") != tc.ctype || body != tc.body) {
			t.Errorf("%s %s: %d %q %q", tc.method, tc.path, code, hdr.Get("Content-Type"), body)
		}
	}

	sctx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, _ := http.NewRequestWithContext(sctx, "GET", base+"/api/image_proxy_stream/image.pic", nil)
	req.Header.Set(bearer[0], bearer[1])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "multipart/x-mixed-replace; boundary=frame-boundary" {
		t.Errorf("stream content type %q", ct)
	}
	frame := "\r\n--frame-boundary\r\nContent-Type: image/jpeg\r\nContent-Length: 4\r\n\r\njpeg"
	buf := make([]byte, 2*len(frame))
	rd := bufio.NewReader(resp.Body)
	if _, err := io.ReadFull(rd, buf); err != nil || string(buf) != frame+frame {
		t.Errorf("stream %q %v", buf, err)
	}
}
