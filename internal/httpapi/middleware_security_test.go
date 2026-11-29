package httpapi

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityFilterCapsRecursiveUnquote(t *testing.T) {
	// Nested "%25" repeated many times previously caused O(N^2) CPU & RAM usage.
	evil := "/?%" + strings.Repeat("25", 5000) + "2e"
	req := httptest.NewRequest(http.MethodGet, evil, nil)
	rec := httptest.NewRecorder()

	called := false
	h := securityFilter(slog.New(slog.NewTextHandler(io.Discard, nil)), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusOK)
	}))
	h.ServeHTTP(rec, req)

	if called {
		t.Fatal("next handler should not be called for excessively percent-encoded URI")
	}
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}
