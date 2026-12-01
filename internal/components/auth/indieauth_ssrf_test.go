package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestFetchRedirectURIsBlocksLoopbackByDefault(t *testing.T) {
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`<link rel="redirect_uri" href="https://example.com/cb">`))
	}))
	defer srv.Close()

	v := &Verifier{}
	if uris := v.FetchRedirectURIs(context.Background(), srv.URL); len(uris) != 0 {
		t.Fatalf("expected nil/empty URIs for loopback target, got %v", uris)
	}
	if hits.Load() != 0 {
		t.Fatalf("expected loopback server not to be contacted, got %d hits", hits.Load())
	}
}
