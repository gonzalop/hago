// Package maptiles is the map_tiles component: the frontend's base map
// (OpenStreetMap vector tiles, TileJSON, glyphs, sprites and raster tiles)
// proxied and cached, so the browser needs no direct access to OSM and
// upstream gets an identifying User-Agent.
package maptiles

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the component's domain.
const Domain = "map_tiles"

const (
	vectorURL   = "https://vector.openstreetmap.org"
	rasterURL   = "https://tile.openstreetmap.org"
	tileJSONURL = vectorURL + "/shortbread_v1/tilejson.json"

	upstreamTimeout = 10 * time.Second

	tileTTL     = 7 * 24 * time.Hour
	assetTTL    = 30 * 24 * time.Hour
	tileJSONTTL = time.Hour

	tileMaxAge     = 7 * 24 * 60 * 60
	assetMaxAge    = 30 * 24 * 60 * 60
	tileJSONMaxAge = 5 * 60

	cacheMaxBytes        = 32 << 20
	maxFetchBytes        = 8 << 20
	maxDecompressedBytes = 32 << 20
	maxConcurrentFetches = 16

	vectorMaxZoom       = 14
	rasterMaxZoom       = 19
	maxCoordinateDigits = 8

	attribution     = `<a href="https://www.openstreetmap.org/copyright">OpenStreetMap</a>`
	vectorTilePath  = "/api/map_tiles/vector/{z}/{x}/{y}.mvt"
	tokenSize       = 32
	tokenHeader     = "X-Map-Tiles-Token"
	tokenChangeTime = 30 * time.Minute
)

// userAgent identifies hago to the OSM servers, as their tile usage
// policy asks.
var userAgent = "hago/" + compat.HAVersion

var (
	fontstackRE  = regexp.MustCompile(`^[A-Za-z0-9 _-]{1,64}(?:,[A-Za-z0-9 _-]{1,64}){0,7}$`)
	glyphRangeRE = regexp.MustCompile(`^\d{1,5}-\d{1,5}\.pbf$`)
	spriteSetRE  = regexp.MustCompile(`^[a-z0-9_-]{1,32}$`)
	spriteNameRE = regexp.MustCompile(`^sprites(?:@2x)?$`)
	digitsRE     = regexp.MustCompile(`^[0-9]+$`)
)

// MapTiles is the set-up component.
type MapTiles struct {
	log    *slog.Logger
	client *http.Client
	cache  *cache

	mu     sync.Mutex
	tokens []string // the live access tokens, newest last
}

func newToken() string {
	b := make([]byte, tokenSize)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (t *MapTiles) token() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.tokens[len(t.tokens)-1]
}

// rotate adds a token; two are live, so a URL minted just before a
// rotation still loads.
func (t *MapTiles) rotate() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.tokens = append(t.tokens, newToken())
	if len(t.tokens) > 2 {
		t.tokens = t.tokens[len(t.tokens)-2:]
	}
}

// authenticate is _authenticate: the standard auth or a live token, in
// the header or the query.
func (t *MapTiles) authenticate(r *http.Request) error {
	if httpapi.Info(r).Authenticated {
		return nil
	}
	t.mu.Lock()
	live := slices.Clone(t.tokens)
	t.mu.Unlock()
	for _, tok := range []string{r.Header.Get(tokenHeader), r.URL.Query().Get("token")} {
		if tok == "" {
			continue
		}
		for _, want := range live {
			if subtle.ConstantTimeCompare([]byte(tok), []byte(want)) == 1 {
				return nil
			}
		}
	}
	if r.Header.Get("Authorization") != "" {
		// A real Bearer attempt: the ban middleware counts it.
		return &httpapi.StatusError{Code: http.StatusUnauthorized}
	}
	// Most likely a query token that expired while a dashboard sat open.
	return &httpapi.StatusError{Code: http.StatusForbidden}
}

// upstreamTTL is _upstream_ttl: Cache-Control's max-age.
func upstreamTTL(cc string) (time.Duration, bool) {
	for d := range strings.SplitSeq(cc, ",") {
		name, value, _ := strings.Cut(strings.TrimSpace(d), "=")
		if strings.EqualFold(name, "max-age") && digitsRE.MatchString(value) {
			n, err := strconv.ParseFloat(value, 64)
			if err == nil {
				return time.Duration(n * float64(time.Second)), true
			}
		}
	}
	return 0, false
}

// fetchUpstream is _async_fetch: nil on any upstream failure. The body
// stays in the encoding upstream sent.
func (t *MapTiles) fetchUpstream(url string) *asset {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.log.Debug("Upstream failed", "url", url, "err", err)
		return nil
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := t.client.Do(req)
	if err != nil {
		t.log.Debug("Upstream failed", "url", url, "err", err)
		return nil
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= http.StatusBadRequest {
		t.log.Debug("Upstream returned an error", "url", url, "status", resp.StatusCode)
		return nil
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxFetchBytes+1))
	if err != nil {
		t.log.Debug("Upstream failed", "url", url, "err", err)
		return nil
	}
	if len(body) > maxFetchBytes {
		t.log.Warn("Upstream body is too large, refusing it", "url", url, "limit", maxFetchBytes)
		return nil
	}
	ttl, has := upstreamTTL(resp.Header.Get("Cache-Control"))
	return &asset{body: body, encoding: resp.Header.Get("Content-Encoding"), ttl: ttl, hasTTL: has}
}

// serve is _async_serve.
func (t *MapTiles) serve(w http.ResponseWriter, key, url, contentType string, ttl time.Duration, maxAge int,
	fetch func(string) *asset) {
	a := t.cache.get(key, ttl, func() *asset { return fetch(url) })
	if a == nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	h := w.Header()
	h.Set("Cache-Control", "private, max-age="+strconv.Itoa(maxAge))
	if a.encoding != "" {
		h.Set("Content-Encoding", a.encoding)
	}
	h.Set("Content-Type", contentType)
	_, _ = w.Write(a.body)
}

// gunzip is _gzip_decompress, refusing pathological expansion.
func gunzip(b []byte) ([]byte, error) {
	br := bytes.NewReader(b)
	r, err := gzip.NewReader(br)
	if err != nil {
		return nil, err
	}
	r.Multistream(false)
	out, err := io.ReadAll(io.LimitReader(r, maxDecompressedBytes+1))
	if err != nil {
		return nil, err
	}
	if len(out) > maxDecompressedBytes {
		return nil, errors.New("decompressed body too large")
	}
	if br.Len() > 0 {
		return nil, errors.New("malformed gzip body")
	}
	return out, nil
}

// pyInt is int(v) for a JSON value.
func pyInt(v any) (int64, bool) {
	switch x := v.(type) {
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	case int64:
		return x, true
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return 0, false
		}
		return int64(x), true
	case string:
		n, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return n, err == nil
	}
	return 0, false
}

// rebuildTileJSON is MapTilesTileJsonView._rebuild: upstream's TileJSON
// pointing back at this instance, gzipped.
func (t *MapTiles) rebuildTileJSON(a *asset) *asset {
	body := a.body
	if a.encoding != "" {
		var err error
		if body, err = gunzip(body); err != nil {
			t.log.Error("Upstream TileJSON is not valid JSON")
			return nil
		}
	}
	v, err := pyval.FromJSON(body)
	if err != nil {
		t.log.Error("Upstream TileJSON is not valid JSON")
		return nil
	}
	d, ok := v.(*pyval.Dict)
	if !ok || !pyval.Truthy(get(d, "tiles", nil)) {
		t.log.Error("Upstream TileJSON does not list any tiles")
		return nil
	}
	minz, ok1 := pyInt(get(d, "minzoom", int64(0)))
	maxz, ok2 := pyInt(get(d, "maxzoom", int64(vectorMaxZoom)))
	if !ok1 || !ok2 {
		t.log.Error("Upstream TileJSON zoom range is not a finite number")
		return nil
	}
	out := d.Copy()
	_ = out.Set("tiles", pyval.NewList(vectorTilePath))
	_ = out.Set("minzoom", max(minz, 0))
	_ = out.Set("maxzoom", min(maxz, vectorMaxZoom))
	_ = out.Set("attribution", attribution)
	js, err := pyval.Orjson(out)
	if err != nil {
		t.log.Error("Upstream TileJSON is not valid JSON")
		return nil
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	_, _ = zw.Write(js)
	_ = zw.Close()
	return &asset{body: buf.Bytes(), encoding: "gzip", ttl: a.ttl, hasTTL: a.hasTTL}
}

func get(d *pyval.Dict, k string, def any) any {
	if v, ok := d.GetStr(k); ok {
		return v
	}
	return def
}

// tile serves a vector or raster tile; file is "{y}.<ext>".
func (t *MapTiles) tile(w http.ResponseWriter, r *http.Request, kind, ext, upstream, contentType string,
	maxZoom int64) error {
	z, x := r.PathValue("z"), r.PathValue("x")
	y, ok := strings.CutSuffix(r.PathValue("file"), ext)
	if !ok || !digitsRE.MatchString(z) || !digitsRE.MatchString(x) || !digitsRE.MatchString(y) {
		return &httpapi.StatusError{Code: http.StatusNotFound}
	}
	if err := t.authenticate(r); err != nil {
		return err
	}
	if len(z) > maxCoordinateDigits || len(x) > maxCoordinateDigits || len(y) > maxCoordinateDigits {
		w.WriteHeader(http.StatusNotFound)
		return nil
	}
	zoom, _ := strconv.ParseInt(z, 10, 64)
	col, _ := strconv.ParseInt(x, 10, 64)
	row, _ := strconv.ParseInt(y, 10, 64)
	if zoom > maxZoom || col >= 1<<zoom || row >= 1<<zoom {
		w.WriteHeader(http.StatusNotFound)
		return nil
	}
	zxy := strconv.FormatInt(zoom, 10) + "/" + strconv.FormatInt(col, 10) + "/" + strconv.FormatInt(row, 10)
	t.serve(w, kind+"/"+zxy+ext, upstream+"/"+zxy+ext, contentType, tileTTL, tileMaxAge, t.fetchUpstream)
	return nil
}

// Setup registers the views and map_tiles/access_token, and rotates the
// access token every 30 minutes.
func Setup(h *core.Hass, srv *httpapi.Server, ws *wsapi.API) (*MapTiles, error) {
	t := &MapTiles{log: h.Log.With("component", Domain), client: &http.Client{Timeout: upstreamTimeout,
		Transport: &http.Transport{Proxy: http.ProxyFromEnvironment, DisableCompression: true}},
		cache: newCache(cacheMaxBytes, maxConcurrentFetches), tokens: []string{newToken()}}
	cancel := h.TrackTimeInterval(tokenChangeTime, func(time.Time) { t.rotate() })
	h.Bus.ListenOnce(core.EventHomeAssistantStop, func(*core.Event) { cancel() })
	for _, v := range t.views() {
		if err := srv.RegisterView(v); err != nil {
			return nil, err
		}
	}
	ws.Register(&wsapi.Command{Type: "map_tiles/access_token", Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
		c.SendResult(m.ID, pyval.DictOf("token", t.token()))
		return nil
	}})
	return t, nil
}

func (t *MapTiles) views() []*httpapi.View {
	return []*httpapi.View{
		{URL: "/api/map_tiles/tilejson.json", Name: "api:map_tiles:tilejson", NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{"GET": func(w http.ResponseWriter, r *http.Request) error {
				if err := t.authenticate(r); err != nil {
					return err
				}
				t.serve(w, "tilejson.json", tileJSONURL, "application/json", tileJSONTTL, tileJSONMaxAge,
					func(url string) *asset {
						if a := t.fetchUpstream(url); a != nil {
							return t.rebuildTileJSON(a)
						}
						return nil
					})
				return nil
			}}},
		{URL: "/api/map_tiles/vector/{z}/{x}/{file}", Name: "api:map_tiles:vector", NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{"GET": func(w http.ResponseWriter, r *http.Request) error {
				return t.tile(w, r, "vector", ".mvt", vectorURL+"/shortbread_v1", "application/vnd.mapbox-vector-tile",
					vectorMaxZoom)
			}}},
		{URL: "/api/map_tiles/raster/{z}/{x}/{file}", Name: "api:map_tiles:raster", NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{"GET": func(w http.ResponseWriter, r *http.Request) error {
				return t.tile(w, r, "raster", ".png", rasterURL, "image/png", rasterMaxZoom)
			}}},
		{URL: "/api/map_tiles/fonts/{fontstack}/{glyph_range}", Name: "api:map_tiles:glyphs", NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{"GET": func(w http.ResponseWriter, r *http.Request) error {
				if err := t.authenticate(r); err != nil {
					return err
				}
				fs, gr := r.PathValue("fontstack"), r.PathValue("glyph_range")
				if !fontstackRE.MatchString(fs) || !glyphRangeRE.MatchString(gr) {
					w.WriteHeader(http.StatusNotFound)
					return nil
				}
				t.serve(w, "fonts/"+fs+"/"+gr, vectorURL+"/styles/shortbread/fonts/"+fs+"/"+gr,
					"application/x-protobuf", assetTTL, assetMaxAge, t.fetchUpstream)
				return nil
			}}},
		// The sprite index (.json) and sheet (.png) views share a route.
		{URL: "/api/map_tiles/sprites/{sprite_set}/{file}", Name: "api:map_tiles:sprites", NoAuth: true,
			Methods: map[string]httpapi.HandlerFunc{"GET": func(w http.ResponseWriter, r *http.Request) error {
				set, file := r.PathValue("sprite_set"), r.PathValue("file")
				ext, contentType := ".json", "application/json"
				name, ok := strings.CutSuffix(file, ext)
				if !ok {
					ext, contentType = ".png", "image/png"
					if name, ok = strings.CutSuffix(file, ext); !ok || name == "" {
						return &httpapi.StatusError{Code: http.StatusNotFound}
					}
				} else if name == "" {
					return &httpapi.StatusError{Code: http.StatusNotFound}
				}
				if err := t.authenticate(r); err != nil {
					return err
				}
				if !spriteSetRE.MatchString(set) || !spriteNameRE.MatchString(name) {
					w.WriteHeader(http.StatusNotFound)
					return nil
				}
				path := "sprites/" + set + "/" + name + ext
				t.serve(w, path, vectorURL+"/styles/shortbread/"+path, contentType, assetTTL, assetMaxAge,
					t.fetchUpstream)
				return nil
			}}},
	}
}
