package selfupdate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSelfUpdateDownloadURLAndRedirectGuards(t *testing.T) {
	_, _, _, s := setupTestEnv(t, Options{
		InstalledVersion: "0.1.0",
		AllowApply:       false,
	})

	valid := []string{
		"https://github.com/gonzalop/hago/releases/download/v0.2.0/hago.tar.gz",
		"https://objects.githubusercontent.com/github-production-release-asset/hago.tar.gz",
		"https://release-assets.githubusercontent.com/hago.tar.gz",
	}
	for _, u := range valid {
		if err := s.validateDownloadURL(u); err != nil {
			t.Errorf("validateDownloadURL(%q) = %v, want nil", u, err)
		}
	}

	invalid := []string{
		"http://github.com/gonzalop/hago/releases/download/v0.2.0/hago.tar.gz",
		"https://evil.example/hago.tar.gz",
		"https://169.254.169.254/latest/meta-data/",
		"https://user:pass@github.com/gonzalop/hago/releases/download/v0.2.0/hago.tar.gz",
		"file:///etc/passwd",
	}
	for _, u := range invalid {
		if err := s.validateDownloadURL(u); err == nil {
			t.Errorf("validateDownloadURL(%q) = nil, want error", u)
		}
	}

	// Verify redirects to disallowed hosts are blocked by CheckRedirect.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example/payload.tar.gz", http.StatusFound)
	}))
	defer srv.Close()

	_, _, _, s2 := setupTestEnv(t, Options{
		InstalledVersion: "0.1.0",
		ReleaseURL:       srv.URL + "/release",
		HTTPClient:       srv.Client(),
	})

	_, err := s2.downloadWithProgress(context.Background(), srv.URL+"/asset", 0)
	if err == nil || !strings.Contains(err.Error(), "disallowed release download host") {
		t.Fatalf("expected redirect to evil.example to be blocked, got err = %v", err)
	}
}
