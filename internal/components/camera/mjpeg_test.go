package camera

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/components/platformtest"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
)

type mjpegCam struct {
	Entity
	streamFn func(w http.ResponseWriter, r *http.Request) (bool, error)
	imgCalls int
}

func (c *mjpegCam) CameraImage(_ context.Context, _, _ *int) ([]byte, error) {
	c.imgCalls++
	if c.imgCalls > 1 {
		return nil, nil
	}
	return []byte("JPEGDATA"), nil
}

func (c *mjpegCam) HandleMJPEGStream(w http.ResponseWriter, r *http.Request) (bool, error) {
	return c.streamFn(w, r)
}

func TestMJPEGStreamer(t *testing.T) {
	env := platformtest.NewEnv(t)
	comp := Setup(env.M)
	cam := &mjpegCam{}
	cam.Attr.Name = entity.Str("Native")
	if err := comp.AddEntities(context.Background(), []entity.Entity{cam}, false); err != nil {
		t.Fatal(err)
	}
	a := &api{m: env.M}

	t.Run("native stream handled", func(t *testing.T) {
		cam.streamFn = func(w http.ResponseWriter, _ *http.Request) (bool, error) {
			w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=native")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("--native\r\nhello"))
			return true, nil
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/camera_proxy_stream/camera.native", nil)
		if err := a.mjpeg(rec, req, cam); err != nil {
			t.Fatalf("mjpeg: %v", err)
		}
		if rec.Code != http.StatusOK || rec.Body.String() != "--native\r\nhello" {
			t.Fatalf("got status=%d body=%q", rec.Code, rec.Body.String())
		}
	})

	t.Run("unhandled returns 502", func(t *testing.T) {
		cam.streamFn = func(http.ResponseWriter, *http.Request) (bool, error) {
			return false, nil
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/camera_proxy_stream/camera.native", nil)
		err := a.mjpeg(rec, req, cam)
		var se *httpapi.StatusError
		if !errors.As(err, &se) || se.Code != http.StatusBadGateway {
			t.Fatalf("err = %v, want 502 StatusError", err)
		}
	})

	t.Run("error before headers returns 502", func(t *testing.T) {
		cam.streamFn = func(http.ResponseWriter, *http.Request) (bool, error) {
			return false, errors.New("upstream down")
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/camera_proxy_stream/camera.native", nil)
		err := a.mjpeg(rec, req, cam)
		var se *httpapi.StatusError
		if !errors.As(err, &se) || se.Code != http.StatusBadGateway {
			t.Fatalf("err = %v, want 502 StatusError", err)
		}
	})

	t.Run("interval query bypasses MJPEGStreamer", func(t *testing.T) {
		cam.imgCalls = 0
		cam.streamFn = func(http.ResponseWriter, *http.Request) (bool, error) {
			t.Fatal("HandleMJPEGStream should not be called when interval is set")
			return false, nil
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/camera_proxy_stream/camera.native?interval=0.5", nil)
		if err := a.mjpeg(rec, req, cam); err != nil {
			t.Fatalf("mjpeg: %v", err)
		}
		if !strings.Contains(rec.Body.String(), "JPEGDATA") {
			t.Fatalf("expected still stream body to contain JPEGDATA, got %q", rec.Body.String())
		}
	})
}
