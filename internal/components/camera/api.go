package camera

// This file is the views and websocket commands of HA's
// components/camera/__init__.py and webrtc.py, and the web_rtc
// integration's ice servers command.

import (
	"bytes"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/wsapi"
)

// WebRTCDomain is the web_rtc integration, a dependency of camera.
const WebRTCDomain = "web_rtc"

// SidecarHTTPFallback handles requests targeting sidecar-proxied entities.
type SidecarHTTPFallback func(http.ResponseWriter, *http.Request) (bool, error)

// api serves the camera views and websocket commands of one component.
type api struct {
	m        *entity.Manager
	c        *entity.Component
	log      *slog.Logger
	prefs    *prefs
	fallback SidecarHTTPFallback
}

// RegisterAPI registers the camera views and websocket commands when the
// camera component is set up (async_setup).
func RegisterAPI(m *entity.Manager, srv *httpapi.Server, ws *wsapi.API, log *slog.Logger, fallback ...SidecarHTTPFallback) {
	var fb SidecarHTTPFallback
	if len(fallback) > 0 {
		fb = fallback[0]
	}
	log = log.With("logger", "homeassistant.components."+Domain)
	m.OnComponent(Domain, func(c *entity.Component) {
		p, err := loadPrefs(m)
		if err != nil {
			log.Error("Error loading camera preferences", "error", err)
			p = &prefs{m: m, store: storage.New(m.Hass(), 1, 1, Domain, storage.Options{}), preload: pyval.NewDict(),
				cache: map[string]*streamSettings{}}
		}
		a := &api{m: m, c: c, log: log, prefs: p, fallback: fb}
		if srv != nil {
			for _, v := range []*httpapi.View{
				a.view("/api/camera_proxy/{entity_id}", "api:camera:image", a.image),
				a.view("/api/camera_proxy_stream/{entity_id}", "api:camera:stream", a.mjpeg),
			} {
				if err := srv.RegisterView(v); err != nil {
					log.Error("Error registering camera view", "error", err)
				}
			}
		}
		if ws != nil {
			a.registerWS(ws)
		}
	})
}

// view is CameraView.get: the camera, authenticated by the session or one
// of its access tokens, and on.
func (a *api) view(url, name string, handle func(http.ResponseWriter, *http.Request, Camera) error) *httpapi.View {
	return &httpapi.View{URL: url, Name: name, NoAuth: true, Methods: map[string]httpapi.HandlerFunc{
		"GET": func(w http.ResponseWriter, r *http.Request) error {
			authed := httpapi.Info(r).Authenticated
			cam, ok := a.c.Entity(r.PathValue("entity_id")).(Camera)
			if !ok {
				if a.fallback != nil {
					if handled, err := a.fallback(w, r); handled || err != nil {
						return err
					}
				}
				if authed {
					return &httpapi.StatusError{Code: http.StatusNotFound}
				}
				return &httpapi.StatusError{Code: http.StatusUnauthorized}
			}
			if !authed && !cam.CameraEntity().ValidToken(r.URL.Query().Get("token")) {
				if r.Header.Get("Authorization") != "" {
					// A real Bearer attempt: the ban middleware counts it.
					return &httpapi.StatusError{Code: http.StatusUnauthorized}
				}
				return &httpapi.StatusError{Code: http.StatusForbidden}
			}
			if !cam.IsOn() {
				a.log.Debug("Camera is off")
				return &httpapi.StatusError{Code: http.StatusServiceUnavailable}
			}
			return handle(w, r, cam)
		}}}
}

// queryInt is int(request.query[name]) when present and not empty.
func queryInt(r *http.Request, name string) (*int, bool) {
	s := r.URL.Query().Get(name)
	if s == "" {
		return nil, true
	}
	n, err := strconv.Atoi(strings.ReplaceAll(strings.TrimSpace(s), "_", ""))
	if err != nil {
		return nil, false
	}
	return &n, true
}

// image is CameraImageView.handle.
func (a *api) image(w http.ResponseWriter, r *http.Request, cam Camera) error {
	width, ok1 := queryInt(r, "width")
	height, ok2 := queryInt(r, "height")
	if !ok1 || !ok2 {
		return &httpapi.StatusError{Code: http.StatusInternalServerError}
	}
	img, err := getImage(r.Context(), cam, imageTimeout, width, height)
	if err != nil {
		return &httpapi.StatusError{Code: http.StatusInternalServerError}
	}
	w.Header().Set("Content-Type", img.ContentType)
	_, _ = w.Write(img.Content)
	return nil
}

// mjpeg is CameraMjpegStream.handle.
func (a *api) mjpeg(w http.ResponseWriter, r *http.Request, cam Camera) error {
	s, ok := r.URL.Query()["interval"]
	if !ok {
		if streamer, ok := cam.(MJPEGStreamer); ok {
			handled, err := streamer.HandleMJPEGStream(w, r)
			if err != nil && a.log != nil {
				a.log.Debug("Error while writing MJPEG stream", "entity_id", cam.EntityBase().EntityID(), "error", err)
			}
			if !handled {
				return &httpapi.StatusError{Code: http.StatusBadGateway}
			}
			return nil
		}
		stillStream(w, r, cam, cam.FrameInterval())
		return nil
	}
	interval, err := pyval.ParseFloat(s[0])
	if err != nil || math.IsNaN(interval) || math.IsInf(interval, 0) || interval < MinStreamInterval || interval > 86400 {
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}
	stillStream(w, r, cam, interval)
	return nil
}

// stillStream is async_get_still_stream: an MJPEG stream of the camera's
// images, the first one sent twice (Chrome shows the frame before last).
func stillStream(w http.ResponseWriter, r *http.Request, cam Camera, interval float64) {
	ctx := r.Context()
	rc := http.NewResponseController(w)
	ct := cam.CameraEntity().contentType()
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary=--frameboundary")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()
	crlf := []byte("\r\n")
	write := func(img []byte) bool {
		_, err := fmt.Fprintf(w, "--frameboundary\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n", ct, len(img))
		if err == nil {
			_, err = w.Write(img)
		}
		if err == nil {
			_, err = w.Write(crlf)
		}
		return err == nil && rc.Flush() == nil
	}
	var last []byte
	step := time.Duration(interval * float64(time.Second))
	for {
		fetched := time.Now()
		img, err := cam.CameraImage(ctx, nil, nil)
		if err != nil || len(img) == 0 {
			return
		}
		if !bytes.Equal(img, last) {
			if !write(img) || last == nil && !write(img) {
				return
			}
			last = img
		}
		if wait := time.Until(fetched.Add(step)); wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
	}
}

func entityIDOf(m *wsapi.Msg) string {
	v, _ := m.Data.GetStr("entity_id")
	return v.(string)
}

// orientations are stream's Orientation values.
var orientations = "expected Orientation or one of 1, 2, 3, 4, 5, 6, 7, 8"

// coerceOrientation is Coerce(Orientation).
func coerceOrientation(v any) (any, error) {
	switch x := v.(type) {
	case bool:
		if x {
			return int64(1), nil
		}
	case int64:
		if x >= 1 && x <= 8 {
			return x, nil
		}
	case float64:
		if x == float64(int64(x)) && x >= 1 && x <= 8 {
			return int64(x), nil
		}
	}
	return nil, schema.Errorf(orientations)
}

func (a *api) registerWS(ws *wsapi.API) {
	F, Req, Opt := schema.F, schema.Required, schema.Optional
	eid := F(Req("entity_id"), entity.ID)
	ws.Register(&wsapi.Command{Type: "camera/capabilities", Async: true, Fields: []schema.Field{eid},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			cam, err := FromEntityID(a.m, entityIDOf(m))
			if err != nil {
				return err
			}
			c.SendResult(m.ID, capabilities(cam))
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "camera/stream", Async: true,
		Fields: []schema.Field{eid, F(schema.Default("format", "hls"), schema.In(outputFormats...))},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			cam, err := FromEntityID(a.m, entityIDOf(m))
			if err == nil {
				// shortcut: no stream (async_stream_endpoint_url).
				err = translated("stream_not_supported", cam.EntityBase().EntityID())
			}
			a.log.Error(fmt.Sprintf("Error requesting stream: %s", err))
			_, tr := wsapi.HAError(err)
			c.SendErrorTr(m.ID, "start_stream_failed", err.Error(), tr)
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "camera/get_prefs", Async: true, Fields: []schema.Field{eid},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			c.SendResult(m.ID, a.prefs.settings(entityIDOf(m)).asDict())
			return nil
		}})
	ws.Register(&wsapi.Command{Type: "camera/update_prefs", Admin: true, Async: true,
		Fields: []schema.Field{eid, F(Opt("preload_stream"), schema.Bool), F(Opt("orientation"), coerceOrientation)},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			var preload *bool
			if v, ok := m.Data.GetStr("preload_stream"); ok {
				b := v.(bool)
				preload = &b
			}
			var orientation *int64
			if v, ok := m.Data.GetStr("orientation"); ok {
				o := v.(int64)
				orientation = &o
			}
			s, err := a.prefs.update(entityIDOf(m), preload, orientation)
			if err != nil {
				a.log.Error(fmt.Sprintf("Error setting camera preferences: %s", err))
				c.SendError(m.ID, "update_failed", err.Error())
				return nil
			}
			c.SendResult(m.ID, s.asDict())
			return nil
		}})
	// No camera has a native WebRTC implementation or a provider, so the
	// WebRTC commands stop at require_webrtc_support.
	webrtc := func(typ, code string, fields ...schema.Field) {
		ws.Register(&wsapi.Command{Type: typ, Async: true, Fields: append([]schema.Field{eid}, fields...),
			Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
				cam, err := FromEntityID(a.m, entityIDOf(m))
				if err != nil {
					return err
				}
				types := "set()"
				if supported(cam, FeatureStream) {
					types = "{<StreamType.HLS: 'hls'>}"
				}
				c.SendError(m.ID, code, "Camera does not support WebRTC, frontend_stream_types="+types)
				return nil
			}})
	}
	webrtc("camera/webrtc/offer", "webrtc_offer_failed", F(Req("offer"), schema.Str))
	webrtc("camera/webrtc/get_client_config", "webrtc_get_client_config_failed")
	// shortcut: the candidate is not parsed as RTCIceCandidateInit.
	webrtc("camera/webrtc/candidate", "webrtc_candidate_failed", F(Req("session_id"), schema.Str),
		F(Req("candidate"), schema.Any(schema.Mapping, schema.Str)))
	// shortcut: web_rtc has no ice_servers YAML and no
	// homeassistant: webrtc config, so the servers are the default.
	ws.Register(&wsapi.Command{Type: "web_rtc/ice_servers", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		c.SendResult(m.ID, pyval.NewList(pyval.DictOf("urls",
			pyval.NewList("stun:stun.home-assistant.io:3478", "stun:stun.home-assistant.io:80"))))
		return nil
	}})
}

func supported(cam Camera, feature int64) bool {
	f := cam.SupportedFeatures()
	return f != nil && *f&feature != 0
}

// capabilities is camera_capabilities: HLS with STREAM (no camera has a
// native WebRTC implementation or a provider), never two way audio.
func capabilities(cam Camera) *pyval.Dict {
	types := pyval.NewList()
	if supported(cam, FeatureStream) {
		types.Items = append(types.Items, "hls")
	}
	return pyval.DictOf("frontend_stream_types", types, "two_way_audio", false)
}
