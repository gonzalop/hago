package image

// This file implements HA's components/image/__init__.py HTTP views
// (ImageView and ImageStreamView).

import (
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/httpapi"
)

const (
	frameBoundary   = "frame-boundary"
	streamKeepalive = 55 * time.Second
)

// SidecarHTTPFallback handles requests targeting sidecar-proxied entities.
type SidecarHTTPFallback func(http.ResponseWriter, *http.Request) (bool, error)

// RegisterAPI registers the image HTTP proxy views when the image component is
// set up (async_setup).
func RegisterAPI(m *entity.Manager, srv *httpapi.Server, log *slog.Logger, fallback ...SidecarHTTPFallback) {
	var fb SidecarHTTPFallback
	if len(fallback) > 0 {
		fb = fallback[0]
	}
	log = log.With("logger", "homeassistant.components."+Domain)
	m.OnComponent(Domain, func(c *entity.Component) {
		a := &api{m: m, c: c, log: log, fallback: fb}
		if srv == nil {
			return
		}
		for _, v := range []*httpapi.View{
			a.view("/api/image_proxy/{entity_id}", "api:image:image", false),
			a.view("/api/image_proxy_stream/{entity_id}", "api:image:stream", true),
		} {
			if err := srv.RegisterView(v); err != nil {
				log.Error("Error registering image view", "error", err)
			}
		}
	})
}

type api struct {
	m        *entity.Manager
	c        *entity.Component
	log      *slog.Logger
	fallback SidecarHTTPFallback
}

func (a *api) authenticate(r *http.Request) (Provider, error) {
	authed := httpapi.Info(r).Authenticated
	imgEnt, ok := a.c.Entity(r.PathValue("entity_id")).(Provider)
	if !ok {
		if authed {
			return nil, &httpapi.StatusError{Code: http.StatusNotFound}
		}
		return nil, &httpapi.StatusError{Code: http.StatusUnauthorized}
	}
	if !authed && !imgEnt.ImageEntityBase().ValidToken(r.URL.Query().Get("token")) {
		if r.Header.Get("Authorization") != "" {
			return nil, &httpapi.StatusError{Code: http.StatusUnauthorized}
		}
		return nil, &httpapi.StatusError{Code: http.StatusForbidden}
	}
	return imgEnt, nil
}

func (a *api) view(url, name string, stream bool) *httpapi.View {
	handleFallback := func(w http.ResponseWriter, r *http.Request) (bool, error) {
		if _, ok := a.c.Entity(r.PathValue("entity_id")).(Provider); ok || a.fallback == nil {
			return false, nil
		}
		return a.fallback(w, r)
	}
	getHandler := func(w http.ResponseWriter, r *http.Request) error {
		if handled, err := handleFallback(w, r); handled || err != nil {
			return err
		}
		imgEnt, err := a.authenticate(r)
		if err != nil {
			return err
		}
		if stream {
			stillStream(w, r, a.m.Hass(), imgEnt)
			return nil
		}
		return serveImage(w, r, imgEnt)
	}
	headHandler := func(w http.ResponseWriter, r *http.Request) error {
		if handled, err := handleFallback(w, r); handled || err != nil {
			return err
		}
		imgEnt, err := a.authenticate(r)
		if err != nil {
			return err
		}
		img, err := getImage(r.Context(), imgEnt, ImageTimeout)
		if err != nil {
			return &httpapi.StatusError{Code: http.StatusInternalServerError}
		}
		w.Header().Set("Content-Type", img.ContentType)
		w.Header().Set("Content-Length", strconv.Itoa(len(img.Content)))
		w.WriteHeader(http.StatusOK)
		return nil
	}
	return &httpapi.View{
		URL:    url,
		Name:   name,
		NoAuth: true,
		Methods: map[string]httpapi.HandlerFunc{
			"GET":  getHandler,
			"HEAD": headHandler,
		},
	}
}

func serveImage(w http.ResponseWriter, r *http.Request, imgEnt Provider) error {
	img, err := getImage(r.Context(), imgEnt, ImageTimeout)
	if err != nil {
		return &httpapi.StatusError{Code: http.StatusInternalServerError}
	}
	w.Header().Set("Content-Type", img.ContentType)
	w.Header().Set("Content-Length", strconv.Itoa(len(img.Content)))
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(img.Content)
	return nil
}

func stillStream(w http.ResponseWriter, r *http.Request, hass *core.Hass, imgEnt Provider) {
	ctx := r.Context()
	rc := http.NewResponseController(w)
	w.Header().Set("Content-Type", "multipart/x-mixed-replace; boundary="+frameBoundary)
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	changed := make(chan struct{}, 1)
	unsub, _ := hass.Bus.Listen(core.EventStateChanged, func(ev *core.Event) {
		id, _ := ev.Data.GetStr("entity_id")
		if id == imgEnt.EntityBase().EntityID() {
			select {
			case changed <- struct{}{}:
			default:
			}
		}
	}, nil)
	if unsub != nil {
		defer unsub()
	}

	writeFrame := func() bool {
		b, err := imgEnt.AsyncImage(ctx)
		if err != nil || b == nil {
			_, _ = fmt.Fprintf(w, "\r\n--%s--\r\n", frameBoundary)
			_ = rc.Flush()
			return false
		}
		header := fmt.Sprintf("\r\n--%s\r\nContent-Type: %s\r\nContent-Length: %d\r\n\r\n",
			frameBoundary, imgEnt.ContentType(), len(b))
		// HA sends each frame twice so Chromium renders the newest frame immediately.
		frame := make([]byte, 0, (len(header)+len(b))*2)
		frame = append(frame, header...)
		frame = append(frame, b...)
		frame = append(frame, frame...)
		_, werr := w.Write(frame)
		return werr == nil && rc.Flush() == nil
	}

	timer := time.NewTimer(streamKeepalive)
	defer timer.Stop()

	for {
		if !writeFrame() {
			return
		}
		if !timer.Stop() {
			select {
			case <-timer.C:
			default:
			}
		}
		timer.Reset(streamKeepalive)
		select {
		case <-ctx.Done():
			return
		case <-changed:
		case <-timer.C:
		}
	}
}
