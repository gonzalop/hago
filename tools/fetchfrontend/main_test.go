package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadManifestFrontendVersion(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "homeassistant", "components", "frontend", "manifest.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(`{"requirements":["home-assistant-frontend==20261201.0"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := readManifestFrontendVersion(dir)
	if err != nil {
		t.Fatalf("readManifestFrontendVersion: %v", err)
	}
	if got != "20261201.0" {
		t.Fatalf("got %q, want 20261201.0", got)
	}

	if err := os.WriteFile(p, []byte(`{"requirements":["other==1.0"]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := readManifestFrontendVersion(dir); err == nil {
		t.Fatal("expected error when requirement is missing")
	}
}

func TestLookupPyPIWheel(t *testing.T) {
	goodSHA := strings.Repeat("a", 64)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/home-assistant-frontend/20261201.0/json":
			_, _ = w.Write([]byte(`{"urls":[` +
				`{"filename":"home_assistant_frontend-20261201.0.tar.gz","url":"https://example.test/sdist.tar.gz","digests":{"sha256":"` + goodSHA + `"}},` +
				`{"filename":"home_assistant_frontend-20261201.0-py3-none-any.whl","url":"https://example.test/f.whl","digests":{"sha256":"` + goodSHA + `"}}` +
				`]}`))
		case "/home-assistant-frontend/short-sha/json":
			_, _ = w.Write([]byte(`{"urls":[{"filename":"f.whl","url":"https://example.test/f.whl","digests":{"sha256":"abc"}}]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	prev := pypiBaseURL
	pypiBaseURL = srv.URL
	t.Cleanup(func() { pypiBaseURL = prev })

	url, sha, err := lookupPyPIWheel("20261201.0")
	if err != nil {
		t.Fatalf("lookupPyPIWheel: %v", err)
	}
	if url != "https://example.test/f.whl" || sha != goodSHA {
		t.Fatalf("got (%q, %q)", url, sha)
	}
	if _, _, err := lookupPyPIWheel("short-sha"); err == nil {
		t.Fatal("expected error for short sha256")
	}
	if _, _, err := lookupPyPIWheel("missing"); err == nil {
		t.Fatal("expected error for 404")
	}
}

func TestReplaceConst(t *testing.T) {
	p := filepath.Join(t.TempDir(), "sample.go")
	src := "package p\n\nconst Version = \"1.0\"\n\nconst (\n\twheelURL    = \"old\"\n\twheelSHA256 = \"oldsha\"\n)\n"
	if err := os.WriteFile(p, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := replaceConst(p, "Version", "20261201.0"); err != nil {
		t.Fatal(err)
	}
	if err := replaceConst(p, "wheelURL", "https://example.test/$1/f.whl"); err != nil {
		t.Fatal(err)
	}
	if err := replaceConst(p, "missing", "x"); err == nil {
		t.Fatal("expected error for missing const")
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	want := "package p\n\nconst Version = \"20261201.0\"\n\nconst (\n\twheelURL    = \"https://example.test/$1/f.whl\"\n\twheelSHA256 = \"oldsha\"\n)\n"
	if string(got) != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
}
