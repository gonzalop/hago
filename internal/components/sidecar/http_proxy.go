package sidecar

import (
	"crypto/subtle"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/gonzalop/hago/internal/components/sidecar/client"
	"github.com/gonzalop/hago/internal/httpapi"
)

var proxyHTTPPrefixes = []struct {
	prefix string
}{
	{prefix: "/api/camera_proxy/"},
	{prefix: "/api/camera_proxy_stream/"},
	{prefix: "/api/image_proxy/"},
	{prefix: "/api/media_player_proxy/"},
}

// RegisterHTTP registers sidecar HTTP proxy routes for domains without native
// HTTP view handlers (currently media_player_proxy).
func (s *Sidecar) RegisterHTTP(srv *httpapi.Server) {
	if srv == nil {
		return
	}
	handler := func(w http.ResponseWriter, r *http.Request) error {
		handled, err := s.ServeHTTPProxy(w, r)
		if err != nil {
			return err
		}
		if handled {
			return nil
		}
		if httpapi.Info(r).Authenticated {
			return &httpapi.StatusError{Code: http.StatusNotFound}
		}
		return &httpapi.StatusError{Code: http.StatusUnauthorized}
	}
	for _, view := range []*httpapi.View{
		{
			URL:    "/api/media_player_proxy/{entity_id}",
			Name:   "api:media_player:image",
			NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{
				http.MethodGet:  handler,
				http.MethodHead: handler,
			},
		},
		{
			URL:    "/api/media_player_proxy/{entity_id}/browse_media/{rest...}",
			Name:   "api:media_player:browse_image",
			NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{
				http.MethodGet: handler,
			},
		},
	} {
		if err := srv.RegisterView(view); err != nil {
			s.log.Error("sidecar: failed to register HTTP proxy view", "url", view.URL, "error", err)
		}
	}
}

func (s *Sidecar) runtimeForEntity(hagoEntityID string) (*EntryRuntime, string, bool) {
	if hagoEntityID == "" {
		return nil, "", false
	}
	for _, rt := range s.activeRuntimes() {
		if sidecarID, ok := rt.SidecarEntityID(hagoEntityID); ok {
			return rt, sidecarID, true
		}
	}
	return nil, "", false
}

// ServeHTTPProxy proxies /api/{camera,camera_proxy_stream,image,media_player}_proxy/{entity_id}
// requests when entity_id refers to a sidecar-mirrored entity.
func (s *Sidecar) ServeHTTPProxy(w http.ResponseWriter, r *http.Request) (bool, error) {
	hagoID := r.PathValue("entity_id")
	if hagoID == "" {
		return false, nil
	}
	rt, sidecarID, ok := s.runtimeForEntity(hagoID)
	if !ok {
		return false, nil
	}

	if err := s.authorizeEntityHTTPRequest(r, hagoID); err != nil {
		return true, err
	}

	upstreamPath, ok := rewriteProxyPath(r.URL.EscapedPath(), hagoID, sidecarID)
	if !ok {
		return false, nil
	}
	if q := sanitizedProxyQuery(r.URL.Query()); q != "" {
		upstreamPath += "?" + q
	}

	hdrs := make(http.Header)
	for _, name := range []string{"Accept", "If-None-Match", "If-Modified-Since"} {
		if v := r.Header.Get(name); v != "" {
			hdrs.Set(name, v)
		}
	}

	resp, err := rt.client.DoRaw(r.Context(), r.Method, upstreamPath, hdrs, nil)
	if err != nil {
		if statusErr, ok := errors.AsType[*client.HTTPStatusError](err); ok {
			return true, &httpapi.StatusError{Code: statusErr.StatusCode}
		}
		if errors.Is(err, client.ErrAuthFailed) {
			return true, &httpapi.StatusError{Code: http.StatusBadGateway}
		}
		return true, &httpapi.StatusError{Code: http.StatusBadGateway}
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	for _, name := range []string{"Content-Type", "Content-Length", "Cache-Control", "ETag", "Last-Modified"} {
		if v := resp.Header.Get(name); v != "" {
			w.Header().Set(name, v)
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead || resp.StatusCode == http.StatusNotModified {
		return true, nil
	}

	dst := io.Writer(w)
	if strings.HasPrefix(strings.ToLower(resp.Header.Get("Content-Type")), "multipart/") {
		if rc := http.NewResponseController(w); rc != nil {
			_ = rc.Flush()
			dst = flushWriter{w: w, rc: rc}
		}
	}
	_, _ = io.Copy(dst, resp.Body)
	return true, nil
}

func (s *Sidecar) authorizeEntityHTTPRequest(r *http.Request, hagoID string) error {
	if httpapi.Info(r).Authenticated {
		return nil
	}
	qToken := r.URL.Query().Get("token")
	if qToken != "" && s.o.Hass != nil && s.o.Hass.States != nil {
		if st := s.o.Hass.States.Get(hagoID); st != nil && st.Attributes != nil {
			if rawTok, ok := st.Attributes.GetStr("access_token"); ok {
				if wantTok, ok := rawTok.(string); ok && wantTok != "" {
					if subtle.ConstantTimeCompare([]byte(qToken), []byte(wantTok)) == 1 {
						return nil
					}
				}
			}
		}
	}
	if r.Header.Get("Authorization") != "" {
		return &httpapi.StatusError{Code: http.StatusUnauthorized}
	}
	return &httpapi.StatusError{Code: http.StatusForbidden}
}

func rewriteProxyPath(escapedPath, hagoID, sidecarID string) (string, bool) {
	escapedHagoID := url.PathEscape(hagoID)
	for _, p := range proxyHTTPPrefixes {
		if rest, ok := strings.CutPrefix(escapedPath, p.prefix+escapedHagoID); ok {
			if rest == "" {
				return p.prefix + url.PathEscape(sidecarID), true
			}
			if rest[0] != '/' || strings.ContainsAny(rest, "?#\\") {
				return "", false
			}
			for seg := range strings.SplitSeq(rest[1:], "/") {
				decoded, err := url.PathUnescape(seg)
				if err != nil || decoded == ".." || decoded == "." || strings.ContainsAny(decoded, "/\\?#\x00") {
					return "", false
				}
			}
			return p.prefix + url.PathEscape(sidecarID) + rest, true
		}
	}
	return "", false
}

func sanitizedProxyQuery(vals url.Values) string {
	if len(vals) == 0 {
		return ""
	}
	cp := url.Values{}
	for k, v := range vals {
		if k == "authSig" || k == "token" {
			continue
		}
		cp[k] = v
	}
	return cp.Encode()
}

type flushWriter struct {
	w  io.Writer
	rc *http.ResponseController
}

func (fw flushWriter) Write(p []byte) (int, error) {
	n, err := fw.w.Write(p)
	if n > 0 {
		_ = fw.rc.Flush()
	}
	return n, err
}
