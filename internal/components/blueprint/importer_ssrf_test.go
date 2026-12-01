package blueprint

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFetchFromURLBlocksNonPublicIP(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("blueprint:\n  name: test\n  domain: automation\n"))
	}))
	defer srv.Close()

	_, err := FetchFromURL(context.Background(), nil, srv.URL+"/bp.yaml")
	if err == nil || !strings.Contains(err.Error(), "blocked non-public address") {
		t.Fatalf("expected non-public address error, got %v", err)
	}
}
