package brands

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestBrandsProxyAndCache(t *testing.T) {
	var hits atomic.Int32
	fakePNG := []byte("\x89PNG\r\n\x1a\nbackup")
	placeholderPNG := []byte("\x89PNG\r\n\x1a\nplaceholder")
	hwPNG := []byte("\x89PNG\r\n\x1a\nhardware")

	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		switch r.URL.Path {
		case "/brands/backup/icon.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(fakePNG)
		case "/_/_placeholder/icon.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(placeholderPNG)
		case "/hardware/usb/skyconnect.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(hwPNG)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer cdn.Close()

	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir, Log: slog.New(slog.DiscardHandler)})
	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{Log: slog.New(slog.DiscardHandler)})
	ws, err := wsapi.Setup(h, wsapi.Options{HTTP: srv, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	svc := setup(h, ws, Options{
		HTTP:       srv,
		ConfigDir:  dir,
		CDNURL:     cdn.URL,
		HTTPClient: cdn.Client(),
	})

	token := svc.currentToken()
	if token == "" {
		t.Fatal("empty access token")
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Missing token -> 403; bad Authorization header -> 401.
	resp, err := http.Get(ts.URL + "/api/brands/integration/backup/icon.png")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("missing token status = %d, want 403", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/brands/integration/backup/icon.png", nil)
	req.Header.Set("Authorization", "Bearer bogus")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad bearer status = %d, want 401", resp.StatusCode)
	}

	// Valid token -> 200 PNG from CDN, then cached on second request.
	for i := range 2 {
		resp, err := http.Get(ts.URL + "/api/brands/integration/backup/icon.png?token=" + token)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || string(body) != string(fakePNG) {
			t.Fatalf("attempt %d: status=%d body=%q", i, resp.StatusCode, body)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("CDN hits for cached icon = %d, want 1", hits.Load())
	}

	// Missing integration falls back to placeholder unless placeholder=no.
	resp, err = http.Get(ts.URL + "/api/brands/integration/unknown_dom/icon.png?token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != string(placeholderPNG) {
		t.Fatalf("placeholder fallback: status=%d body=%q", resp.StatusCode, body)
	}

	resp, err = http.Get(ts.URL + "/api/brands/integration/unknown_dom/icon.png?placeholder=no&token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("placeholder=no status = %d, want 404", resp.StatusCode)
	}

	// Hardware icon.
	resp, err = http.Get(ts.URL + "/api/brands/hardware/usb/skyconnect.png?token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	body, _ = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != string(hwPNG) {
		t.Fatalf("hardware icon: status=%d body=%q", resp.StatusCode, body)
	}

	// Invalid image name -> 404.
	resp, err = http.Get(ts.URL + "/api/brands/integration/backup/evil.svg?token=" + token)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("invalid image status = %d, want 404", resp.StatusCode)
	}
}

func TestBrandsCacheBoundedOn404Flood(t *testing.T) {
	dir := t.TempDir()
	svc := &service{
		cacheDir: dir,
		mem:      map[string]cacheEntry{},
	}

	total := maxMemEntries + 50
	for i := range total {
		key := filepath.ToSlash(filepath.Join("hardware", "usb", "missing_"+strconv.Itoa(i)+".png"))
		svc.writeCache(key, nil)
	}

	svc.mu.RLock()
	gotMem := len(svc.mem)
	svc.mu.RUnlock()
	if gotMem > maxMemEntries {
		t.Fatalf("mem cache len = %d, want <= %d", gotMem, maxMemEntries)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("expected no disk files written for 404 entries, got %d", len(entries))
	}
}

func TestBrandsStaleRefreshDeduplicated(t *testing.T) {
	var hits atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	var startOnce sync.Once

	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		startOnce.Do(func() { close(started) })
		<-release
		_, _ = w.Write([]byte("\x89PNG\r\n\x1a\nfresh"))
	}))
	defer cdn.Close()

	svc := &service{
		cdnURL:     cdn.URL,
		client:     cdn.Client(),
		mem:        map[string]cacheEntry{"integrations/demo/icon.png": {data: []byte("stale"), fetchedAt: time.Now().Add(-cacheTTL - time.Hour)}},
		refreshing: map[string]struct{}{},
	}

	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			got := svc.getImageData(nil, "demo/icon.png", "integrations/demo/icon.png")
			if string(got) != "stale" {
				t.Errorf("got %q, want stale", got)
			}
		})
	}
	wg.Wait()
	<-started
	close(release)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		svc.mu.RLock()
		_, busy := svc.refreshing["integrations/demo/icon.png"]
		svc.mu.RUnlock()
		if !busy {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if got := hits.Load(); got != 1 {
		t.Fatalf("CDN hits = %d, want 1", got)
	}
}

func TestOversizedCDNImageRejected(t *testing.T) {
	oversized := bytes.Repeat([]byte("A"), maxImageBytes+1)
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(oversized)
	}))
	defer cdn.Close()

	svc := &service{
		cdnURL:     cdn.URL,
		client:     cdn.Client(),
		cacheDir:   t.TempDir(),
		mem:        map[string]cacheEntry{},
		refreshing: map[string]struct{}{},
	}
	if got := svc.fetchAndCacheCtx(nil, "big/icon.png", "integrations/big/icon.png"); got != nil {
		t.Fatalf("expected nil for oversized image, got %d bytes", len(got))
	}
	if _, ok := svc.mem["integrations/big/icon.png"]; ok {
		t.Fatal("oversized image should not be cached")
	}
}

func TestConcurrentDiskCacheWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	svc := &service{
		cacheDir:   dir,
		mem:        map[string]cacheEntry{},
		refreshing: map[string]struct{}{},
	}
	payloadA := bytes.Repeat([]byte("A"), 8192)
	payloadB := bytes.Repeat([]byte("B"), 8192)

	var wg sync.WaitGroup
	for i := range 16 {
		p := payloadA
		if i%2 == 1 {
			p = payloadB
		}
		wg.Go(func() {
			svc.writeCache("integrations/demo/icon.png", p)
		})
	}
	wg.Wait()

	got, err := os.ReadFile(filepath.Join(dir, "integrations", "demo", "icon.png"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, payloadA) && !bytes.Equal(got, payloadB) {
		t.Fatalf("disk cache file corrupted/interleaved (len=%d)", len(got))
	}
}

func TestMarketplaceEndpoint(t *testing.T) {
	directPNG := []byte("\x89PNG\r\n\x1a\ndirect")
	marketPNG := []byte("\x89PNG\r\n\x1a\nmarket")
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/direct_dom/icon.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(directPNG)
		case "/marketplace/market_dom/icon.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(marketPNG)
		default:
			http.NotFound(w, r)
		}
	}))
	defer cdn.Close()

	svc := &service{
		cdnURL:     cdn.URL,
		client:     cdn.Client(),
		cacheDir:   t.TempDir(),
		mem:        map[string]cacheEntry{},
		refreshing: map[string]struct{}{},
	}

	// Direct brands repo image wins over marketplace.
	req1 := httptest.NewRequest(http.MethodGet, "/api/brands/marketplace/direct_dom/icon.png?placeholder=no", nil)
	req1.SetPathValue("domain", "direct_dom")
	req1.SetPathValue("image", "icon.png")
	req1 = httpapi.WithInfo(req1, &httpapi.RequestInfo{Authenticated: true})
	rec1 := httptest.NewRecorder()
	if err := svc.handleMarketplace(rec1, req1); err != nil {
		t.Fatal(err)
	}
	if rec1.Code != http.StatusOK || !bytes.Equal(rec1.Body.Bytes(), directPNG) {
		t.Fatalf("direct marketplace = %d %q, want 200 %q", rec1.Code, rec1.Body.Bytes(), directPNG)
	}

	// Falls back to marketplace/<domain>/<image> when not in brands repo.
	req2 := httptest.NewRequest(http.MethodGet, "/api/brands/marketplace/market_dom/icon.png?placeholder=no", nil)
	req2.SetPathValue("domain", "market_dom")
	req2.SetPathValue("image", "icon.png")
	req2 = httpapi.WithInfo(req2, &httpapi.RequestInfo{Authenticated: true})
	rec2 := httptest.NewRecorder()
	if err := svc.handleMarketplace(rec2, req2); err != nil {
		t.Fatal(err)
	}
	if rec2.Code != http.StatusOK || !bytes.Equal(rec2.Body.Bytes(), marketPNG) {
		t.Fatalf("fallback marketplace = %d %q, want 200 %q", rec2.Code, rec2.Body.Bytes(), marketPNG)
	}
}
