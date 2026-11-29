package image

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gonzalop/hago/internal/entity"
)

func TestImageEntityDefaultVerifiesTLS(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(png)
	}))
	defer srv.Close()

	// Default zero-value Entity must verify TLS and reject self-signed cert.
	e := &Entity{}
	u := srv.URL
	e.SetImageURL(entity.Set(&u))
	if img := e.loadImageFromURL(context.Background(), u); img != nil {
		t.Fatal("expected zero-value Entity to reject self-signed TLS certificate")
	}

	// Explicit VerifySSL=false allows self-signed cert.
	f := false
	e.VerifySSL = &f
	img := e.loadImageFromURL(context.Background(), u)
	if img == nil || len(img.Content) != len(png) {
		t.Fatalf("expected VerifySSL=false to fetch image, got %+v", img)
	}
}

func TestImageEntityReusesHTTPClient(t *testing.T) {
	e := &Entity{}
	c1, c2 := e.httpClient(), e.httpClient()
	if c1 != c2 {
		t.Fatal("expected default httpClient to be reused across calls")
	}
	f := false
	e.VerifySSL = &f
	c3, c4 := e.httpClient(), e.httpClient()
	if c3 != c4 {
		t.Fatal("expected insecure httpClient to be reused across calls")
	}
}

func TestImageEntitySSRFAndSchemeGuards(t *testing.T) {
	blocked := []string{
		"169.254.169.254",
		"169.254.0.1",
		"fe80::1",
		"::ffff:169.254.169.254",
		"0.0.0.0",
		"::",
		"224.0.0.1",
		"ff02::1",
	}
	for _, s := range blocked {
		if isAllowedImageIP(net.ParseIP(s)) {
			t.Errorf("isAllowedImageIP(%s) = true, want false", s)
		}
	}
	allowed := []string{
		"192.168.1.50",
		"10.0.0.5",
		"127.0.0.1",
		"::1",
		"1.1.1.1",
	}
	for _, s := range allowed {
		if !isAllowedImageIP(net.ParseIP(s)) {
			t.Errorf("isAllowedImageIP(%s) = false, want true", s)
		}
	}

	e := &Entity{}
	if img := e.loadImageFromURL(context.Background(), "file:///etc/passwd"); img != nil {
		t.Fatal("expected file:// URL to be rejected")
	}
}

func TestImageEntityRejectsOversizedResponse(t *testing.T) {
	chunk := make([]byte, 64*1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		for written := 0; written <= MaxImageBytes; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	e := &Entity{Client: srv.Client()}
	if img := e.loadImageFromURL(context.Background(), srv.URL); img != nil {
		t.Fatalf("expected oversized image (>%d bytes) to be rejected", MaxImageBytes)
	}
}
