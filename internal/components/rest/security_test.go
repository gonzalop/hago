package rest

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRestDataRejectsOversizedResponse(t *testing.T) {
	chunk := make([]byte, 64*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		for written := 0; written <= maxRestResponseBytes; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	d := NewData(DataConfig{
		Method:   http.MethodGet,
		Resource: srv.URL,
	})
	err := d.Update(context.Background(), nil, nil)
	if err == nil || !strings.Contains(err.Error(), "exceeds") {
		t.Fatalf("expected oversized response error, got %v", err)
	}
}

func TestRestSanitizeURLRedactsCredentialsAndQuery(t *testing.T) {
	if got := sanitizeURL("https://user:s3cr3t@example.com/api?token=abc#frag"); got != "https://example.com/api" {
		t.Fatalf("sanitizeURL = %q, want %q", got, "https://example.com/api")
	}

	var logBuf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logBuf, nil))
	d := NewData(DataConfig{
		Method:   http.MethodGet,
		Resource: "http://user:s3cr3t@127.0.0.1:1/endpoint?api_key=topsecret",
	})
	err := d.Update(context.Background(), nil, log)
	if err == nil {
		t.Fatal("expected error connecting to closed port")
	}
	for _, secret := range []string{"s3cr3t", "topsecret", "api_key"} {
		if strings.Contains(err.Error(), secret) {
			t.Errorf("error leaked %q: %v", secret, err)
		}
		if strings.Contains(logBuf.String(), secret) {
			t.Errorf("log leaked %q: %s", secret, logBuf.String())
		}
	}
}

func TestRestDataConfigZeroValueVerifiesSSL(t *testing.T) {
	d := NewData(DataConfig{Resource: "https://example.com"})
	if !d.verifySSL {
		t.Fatal("expected zero-value DataConfig to verify SSL by default")
	}
}
