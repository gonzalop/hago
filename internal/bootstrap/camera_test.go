package bootstrap

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/components/camera"
	"github.com/gonzalop/hago/internal/entity"
)

type testCamera struct {
	camera.Entity
	img []byte
}

func (c *testCamera) CameraImage(context.Context, *int, *int) ([]byte, error) { return c.img, nil }

type cameraClient struct {
	in  *Instance
	get func(path string, hdr ...string) (int, string, string)
	cmd func(m map[string]any) map[string]any
	// bearer is the Authorization header of the owner's token.
	bearer []string
	base   string
}

func newCameraClient(t *testing.T, yaml string) *cameraClient {
	t.Helper()
	d, base := httpInstance(t, wsStorageKeys, yaml)
	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	cc := &cameraClient{in: d.in, bearer: []string{"Authorization", "Bearer " + token}, base: base}
	cc.get = func(path string, hdr ...string) (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest("GET", base+path, nil)
		for i := 0; i+1 < len(hdr); i += 2 {
			req.Header.Set(hdr[i], hdr[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Content-Type"), string(b)
	}
	ctx := context.Background()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(base, "http")+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	id := 0
	cc.cmd = func(m map[string]any) map[string]any {
		t.Helper()
		if m != nil {
			id++
			m["id"] = id
			b, _ := json.Marshal(m)
			if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
				t.Fatal(err)
			}
		}
		f, _, ok := recvFrame(ws, 5*time.Second)
		if !ok {
			t.Fatal("no frame")
		}
		var out map[string]any
		_ = json.Unmarshal([]byte(f), &out)
		return out
	}
	cc.cmd(nil) // auth_required
	b, _ := json.Marshal(map[string]any{"type": "auth", "access_token": token})
	_ = ws.Write(ctx, websocket.MessageText, b)
	if m := cc.cmd(nil); m["type"] != "auth_ok" {
		t.Fatalf("auth: %v", m)
	}
	return cc
}

func wsErr(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	c, _ := e["code"].(string)
	msg, _ := e["message"].(string)
	return c + ": " + msg
}

// TestCameraNotSetUp: without the camera component the views and
// commands do not exist.
func TestCameraNotSetUp(t *testing.T) {
	t.Parallel()
	cc := newCameraClient(t, "")
	if code, _, _ := cc.get("/api/camera_proxy/camera.cam", cc.bearer...); code != 404 {
		t.Errorf("view: %d", code)
	}
	for _, typ := range []string{"camera/capabilities", "web_rtc/ice_servers"} {
		if got := wsErr(cc.cmd(map[string]any{"type": typ})); got != "unknown_command: Unknown command." {
			t.Errorf("%s: %s", typ, got)
		}
	}
}

// TestCameraAPI covers the camera views (access tokens, auth, errors, the
// MJPEG stream) and websocket commands.
func TestCameraAPI(t *testing.T) {
	t.Parallel()
	cc := newCameraClient(t, "camera:\n")
	in, get, cmd, bearer, base := cc.in, cc.get, cc.cmd, cc.bearer, cc.base
	ctx := context.Background()
	errCode := wsErr

	c := in.Entities.Component(camera.Domain)
	cam := &testCamera{img: []byte("jpeg")}
	cam.Attr.Name = entity.Str("Cam")
	off := &testCamera{}
	off.Attr.Name = entity.Str("Off")
	off.AttrIsOn = entity.Set(false)
	none := &testCamera{}
	none.Attr.Name = entity.Str("None")
	if err := c.AddEntities(ctx, []entity.Entity{cam, off, none}, false); err != nil {
		t.Fatal(err)
	}
	if !in.Config.Components().Has("web_rtc") || !in.Config.Components().Has(camera.Domain) {
		t.Errorf("components %v", in.Config.Components().List())
	}
	pic, _ := in.Hass.States.Get("camera.cam").Attributes.GetStr("entity_picture")

	for _, tc := range []struct {
		path        string
		hdr         []string
		code        int
		ctype, body string
	}{
		{pic.(string), nil, 200, "image/jpeg", "jpeg"},
		{"/api/camera_proxy/camera.cam", bearer, 200, "image/jpeg", "jpeg"},
		{"/api/camera_proxy/camera.cam?token=bad", nil, 403, "", ""},
		{"/api/camera_proxy/camera.cam?token=bad", []string{"Authorization", "Bearer bad"}, 401, "", ""},
		{"/api/camera_proxy/camera.nope", nil, 401, "", ""},
		{"/api/camera_proxy/camera.nope", bearer, 404, "", ""},
		{"/api/camera_proxy/camera.off", bearer, 503, "", ""},
		{"/api/camera_proxy/camera.none", bearer, 500, "", ""},
		{"/api/camera_proxy/camera.cam?width=x", bearer, 500, "", ""},
		{"/api/camera_proxy/camera.cam?width=10&height=10", bearer, 200, "image/jpeg", "jpeg"},
		{"/api/camera_proxy_stream/camera.cam?interval=0.1", bearer, 400, "", ""},
		{"/api/camera_proxy_stream/camera.cam?interval=x", bearer, 400, "", ""},
	} {
		code, ctype, body := get(tc.path, tc.hdr...)
		if code != tc.code || tc.ctype != "" && (ctype != tc.ctype || body != tc.body) {
			t.Errorf("%s: %d %q %q", tc.path, code, ctype, body)
		}
	}

	// The MJPEG stream sends the first frame twice.
	sctx, cancel := context.WithCancel(ctx)
	req, _ := http.NewRequestWithContext(sctx, "GET", base+"/api/camera_proxy_stream/camera.cam?interval=0.5", nil)
	req.Header.Set(bearer[0], bearer[1])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "multipart/x-mixed-replace; boundary=--frameboundary" {
		t.Errorf("stream content type %q", ct)
	}
	frame := "--frameboundary\r\nContent-Type: image/jpeg\r\nContent-Length: 4\r\n\r\njpeg\r\n"
	buf := make([]byte, 2*len(frame))
	if _, err := io.ReadFull(bufio.NewReader(resp.Body), buf); err != nil || string(buf) != frame+frame {
		t.Errorf("stream %q %v", buf, err)
	}
	cancel()
	resp.Body.Close()

	for _, tc := range []struct {
		msg  map[string]any
		want string // result JSON, or "code: message"
	}{
		{map[string]any{"type": "camera/capabilities", "entity_id": "camera.cam"},
			`{"frontend_stream_types":[],"two_way_audio":false}`},
		{map[string]any{"type": "camera/capabilities", "entity_id": "camera.nope"},
			"home_assistant_error: Camera camera.nope not found"},
		{map[string]any{"type": "camera/capabilities", "entity_id": "camera.off"},
			"home_assistant_error: Camera camera.off is off"},
		{map[string]any{"type": "camera/stream", "entity_id": "camera.cam"},
			"start_stream_failed: Camera camera.cam does not support streaming"},
		{map[string]any{"type": "camera/stream", "entity_id": "camera.cam", "format": "mp4"},
			"invalid_format: value must be one of ['hls'] at 'format'. Got 'mp4'"},
		{map[string]any{"type": "camera/get_prefs", "entity_id": "camera.cam"},
			`{"orientation":1,"preload_stream":false}`},
		{map[string]any{"type": "camera/update_prefs", "entity_id": "camera.cam", "preload_stream": true},
			`{"orientation":1,"preload_stream":true}`},
		{map[string]any{"type": "camera/update_prefs", "entity_id": "camera.cam", "orientation": 3},
			"update_failed: Orientation is only supported on entities set up through config flows"},
		{map[string]any{"type": "camera/update_prefs", "entity_id": "camera.cam", "orientation": 9},
			"invalid_format: expected Orientation or one of 1, 2, 3, 4, 5, 6, 7, 8 at 'orientation'. Got 9"},
		{map[string]any{"type": "camera/webrtc/offer", "entity_id": "camera.cam", "offer": "sdp"},
			"webrtc_offer_failed: Camera does not support WebRTC, frontend_stream_types=set()"},
		{map[string]any{"type": "camera/webrtc/get_client_config", "entity_id": "camera.cam"},
			"webrtc_get_client_config_failed: Camera does not support WebRTC, frontend_stream_types=set()"},
		{map[string]any{"type": "web_rtc/ice_servers"},
			`[{"urls":["stun:stun.home-assistant.io:3478","stun:stun.home-assistant.io:80"]}]`},
	} {
		m := cmd(tc.msg)
		got := errCode(m)
		if m["success"] == true {
			b, _ := json.Marshal(m["result"])
			got = string(b)
		}
		if got != tc.want {
			t.Errorf("%v:\n got %s\nwant %s", tc.msg, got, tc.want)
		}
	}
}
