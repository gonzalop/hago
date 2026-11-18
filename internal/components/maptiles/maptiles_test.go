package maptiles

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/httpapi"
)

func TestCache(t *testing.T) {
	c := newCache(2*(entryOverhead+1+1), 4) // room for two 1-byte entries with 1-byte keys
	now := time.Unix(0, 0)
	c.now = func() time.Time { return now }
	var calls atomic.Int32
	release := make(chan struct{})
	slow := func() *asset { calls.Add(1); <-release; return &asset{body: []byte("a")} }

	// Concurrent misses share one fetch.
	var wg sync.WaitGroup
	for range 5 {
		wg.Go(func() { c.get("a", time.Hour, slow) })
	}
	for c.waiters("a") == 0 {
		time.Sleep(time.Millisecond)
	}
	time.Sleep(10 * time.Millisecond)
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("fetches: %d", calls.Load())
	}

	// A stale entry is served at once and refreshed in the background.
	now = now.Add(2 * time.Hour)
	refreshed := make(chan struct{})
	if a := c.get("a", time.Hour, func() *asset { defer close(refreshed); return &asset{body: []byte("b")} }); string(a.body) != "a" {
		t.Fatalf("stale: %q", a.body)
	}
	<-refreshed
	for string(c.get("a", time.Hour, nil).body) != "b" {
		time.Sleep(time.Millisecond)
	}

	// Least recently used goes first.
	one := func(s string) func() *asset { return func() *asset { return &asset{body: []byte(s)} } }
	c.get("b", time.Hour, one("b"))
	c.get("a", time.Hour, nil)
	c.get("c", time.Hour, one("c"))
	if _, ok := c.entries["b"]; ok || c.entries["a"] == nil || c.entries["c"] == nil {
		t.Fatalf("eviction: %v", c.entries)
	}
	// A failed fetch stores nothing.
	if c.get("x", time.Hour, func() *asset { return nil }) != nil || c.entries["x"] != nil {
		t.Fatal("nil fetch stored")
	}
}

// waiters reports whether a fetch for key is in flight.
func (c *cache) waiters(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fetches[key] != nil {
		return 1
	}
	return 0
}

type rewrite struct{ base *url.URL }

func (rw rewrite) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Path = "/" + r.URL.Host + r.URL.Path
	r.URL.Scheme, r.URL.Host, r.Host = rw.base.Scheme, rw.base.Host, ""
	return http.DefaultTransport.RoundTrip(r)
}

func gz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = io.WriteString(w, s)
	_ = w.Close()
	return b.Bytes()
}

func setup(t *testing.T, upstream http.HandlerFunc) (*MapTiles, *http.ServeMux, *[]string) {
	var seen []string
	var mu sync.Mutex
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.URL.Path+" "+r.Header.Get("User-Agent"))
		mu.Unlock()
		upstream(w, r)
	}))
	t.Cleanup(up.Close)
	base, _ := url.Parse(up.URL)
	m := &MapTiles{log: slog.New(slog.DiscardHandler), client: &http.Client{Transport: rewrite{base}},
		cache: newCache(cacheMaxBytes, maxConcurrentFetches), tokens: []string{"tok1"}}
	mux := http.NewServeMux()
	for _, v := range m.views() {
		h := v.Methods["GET"]
		mux.HandleFunc("GET "+v.URL, func(w http.ResponseWriter, r *http.Request) {
			var se *httpapi.StatusError
			if err := h(w, r); errors.As(err, &se) {
				w.WriteHeader(se.Code)
			} else if err != nil {
				t.Fatal(err)
			}
		})
	}
	return m, mux, &seen
}

func do(mux *http.ServeMux, path string, hdr ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	for i := 0; i < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w
}

func TestViews(t *testing.T) {
	m, mux, seen := setup(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "tilejson.json"):
			w.Header().Set("Content-Encoding", "gzip")
			w.Header().Set("Cache-Control", "public, max-age=60")
			_, _ = w.Write(gz(`{"tilejson":"3.0.0","tiles":["https://x/{z}/{x}/{y}.mvt"],"minzoom":-2,"maxzoom":15.0,"name":"s"}`))
		case strings.HasSuffix(r.URL.Path, "/1/0/1.png"):
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.Write([]byte("tile"))
		}
	})
	for path, want := range map[string]int{
		"/api/map_tiles/vector/1/1/1.mvt?token=tok1":                      200,
		"/api/map_tiles/vector/1/1/1.mvt":                                 403,
		"/api/map_tiles/vector/1/1/1.mvt?token=nope":                      403,
		"/api/map_tiles/vector/1/2/1.mvt?token=tok1":                      404, // x >= 2**z
		"/api/map_tiles/vector/15/0/0.mvt?token=tok1":                     404, // above max zoom
		"/api/map_tiles/vector/1/1/1.png?token=tok1":                      404,
		"/api/map_tiles/raster/19/0/0.png?token=tok1":                     200,
		"/api/map_tiles/raster/0/0/1.png?token=tok1":                      404,
		"/api/map_tiles/fonts/Noto%20Sans%20Regular/0-255.pbf?token=tok1": 200,
		"/api/map_tiles/fonts/a%2Fb/0-255.pbf?token=tok1":                 404,
		"/api/map_tiles/sprites/v1/sprites@2x.json?token=tok1":            200,
		"/api/map_tiles/sprites/v1/icons.png?token=tok1":                  404,
	} {
		if got := do(mux, path).Code; got != want {
			t.Errorf("%s: %d, want %d", path, got, want)
		}
	}
	if w := do(mux, "/api/map_tiles/vector/1/1/1.mvt", "Authorization", "Bearer x"); w.Code != 401 {
		t.Errorf("bearer: %d", w.Code)
	}
	if w := do(mux, "/api/map_tiles/vector/1/1/1.mvt", tokenHeader, "tok1"); w.Code != 200 ||
		w.Header().Get("Cache-Control") != "private, max-age=604800" ||
		w.Header().Get("Content-Type") != "application/vnd.mapbox-vector-tile" || w.Body.String() != "tile" {
		t.Errorf("header token: %d %v %q", w.Code, w.Header(), w.Body)
	}
	// An upstream 404 is a 502.
	if w := do(mux, "/api/map_tiles/raster/1/0/1.png?token=tok1"); w.Code != http.StatusBadGateway {
		t.Errorf("upstream 404: %d", w.Code)
	}

	w := do(mux, "/api/map_tiles/tilejson.json?token=tok1")
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Cache-Control") != "private, max-age=300" {
		t.Fatalf("tilejson: %d %v", w.Code, w.Header())
	}
	zr, _ := gzip.NewReader(w.Body)
	body, _ := io.ReadAll(zr)
	want := `{"tilejson":"3.0.0","tiles":["/api/map_tiles/vector/{z}/{x}/{y}.mvt"],"minzoom":0,"maxzoom":14,"name":"s","attribution":"<a href=\"https://www.openstreetmap.org/copyright\">OpenStreetMap</a>"}`
	if string(body) != want {
		t.Fatalf("tilejson body:\n%s\nwant\n%s", body, want)
	}
	if e := m.cache.entries["tilejson.json"].Value.(*entry); !e.asset.hasTTL || e.asset.ttl != time.Minute {
		t.Fatalf("upstream ttl: %+v", e.asset)
	}

	if !slices.Contains(*seen, "/vector.openstreetmap.org/shortbread_v1/1/1/1.mvt "+userAgent) {
		t.Fatalf("upstream requests: %v", *seen)
	}

	// Rotation keeps the previous token alive, not the one before it.
	m.rotate()
	m.rotate()
	if do(mux, "/api/map_tiles/vector/1/1/1.mvt?token=tok1").Code != 403 || len(m.tokens) != 2 ||
		do(mux, "/api/map_tiles/vector/1/1/1.mvt?token="+m.tokens[0]).Code != 200 {
		t.Fatal("rotation")
	}
}

func TestRebuildTileJSONRejects(t *testing.T) {
	m := &MapTiles{log: slog.New(slog.DiscardHandler)}
	for _, body := range []string{`[]`, `{"tiles":[]}`, `{"tiles":["x"],"minzoom":"a"}`, `not json`} {
		if m.rebuildTileJSON(&asset{body: []byte(body)}) != nil {
			t.Errorf("%s accepted", body)
		}
	}
	trailing := append(gz(`{"tiles":["x"]}`), 'x')
	if m.rebuildTileJSON(&asset{body: trailing, encoding: "gzip"}) != nil {
		t.Error("trailing gzip data accepted")
	}
}
