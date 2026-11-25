package httpapi

import (
	"context"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
)

func TestParseListenAddr(t *testing.T) {
	tests := []struct {
		in          string
		wantNet     string
		wantTarget  string
		wantErrPart string
	}{
		{"unix:///run/hago/hago.sock", "unix", "/run/hago/hago.sock", ""},
		{"unix:/run/hago/hago.sock", "unix", "/run/hago/hago.sock", ""},
		{"tcp://127.0.0.1:8123", "tcp", "127.0.0.1:8123", ""},
		{"tcp://[::1]:8123", "tcp", "[::1]:8123", ""},
		{"127.0.0.1:8123", "tcp", "127.0.0.1:8123", ""},
		{":8123", "tcp", ":8123", ""},
		{"unix://", "", "", "empty unix socket path"},
		{"unix:", "", "", "empty unix socket path"},
		{"http://127.0.0.1:8123", "", "", "unsupported scheme"},
		{"localhost", "", "", "missing port"},
	}
	for _, tc := range tests {
		gotNet, gotTarget, err := ParseListenAddr(tc.in)
		if tc.wantErrPart != "" {
			if err == nil || !strings.Contains(err.Error(), tc.wantErrPart) {
				t.Errorf("ParseListenAddr(%q) err = %v, want containing %q", tc.in, err, tc.wantErrPart)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseListenAddr(%q) unexpected err: %v", tc.in, err)
			continue
		}
		if gotNet != tc.wantNet || gotTarget != tc.wantTarget {
			t.Errorf("ParseListenAddr(%q) = (%q, %q), want (%q, %q)", tc.in, gotNet, gotTarget, tc.wantNet, tc.wantTarget)
		}
	}
}

func unixHTTPClient(sockPath string) *http.Client {
	return &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sockPath)
			},
		},
	}
}

func TestServerUnixSocketListenAndForwarded(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "hago.sock")

	h := core.New(core.Options{ConfigDir: dir})
	s := NewServer(h, &ServerConfig{
		ServerPort:       8123,
		UseXForwardedFor: true,
	}, Options{
		Listen:     "unix://" + sock,
		ListenMode: 0o660,
	})
	if err := s.RegisterView(&View{
		URL:    "/ping",
		NoAuth: true,
		Methods: map[string]HandlerFunc{
			http.MethodGet: func(w http.ResponseWriter, r *http.Request) error {
				ri := Info(r)
				_, _ = w.Write([]byte(ri.Remote.String() + "|" + ri.Scheme + "|" + ri.Host))
				return nil
			},
		},
	}); err != nil {
		t.Fatalf("RegisterView: %v", err)
	}
	if err := s.Bind(); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	fi, err := os.Lstat(sock)
	if err != nil {
		t.Fatalf("Lstat socket: %v", err)
	}
	if fi.Mode().Type() != fs.ModeSocket {
		t.Fatalf("socket mode type = %v, want ModeSocket", fi.Mode().Type())
	}
	if fi.Mode().Perm() != 0o660 {
		t.Fatalf("socket perm = %o, want 0660", fi.Mode().Perm())
	}
	s.Start()

	client := unixHTTPClient(sock)
	req, err := http.NewRequest(http.MethodGet, "http://unix/ping", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Forwarded-For", "203.0.113.42")
	req.Header.Set("X-Forwarded-Proto", "https")
	req.Header.Set("X-Forwarded-Host", "ha.example.com")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("GET over unix socket: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, body = %q", resp.StatusCode, body)
	}
	if got, want := string(body), "203.0.113.42|https|ha.example.com"; got != want {
		t.Fatalf("body = %q, want %q", got, want)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if _, err := os.Lstat(sock); !os.IsNotExist(err) {
		t.Fatalf("socket file still exists after Stop: err=%v", err)
	}
}

func TestServerUnixSocketRejectsForwardedWhenDisabled(t *testing.T) {
	dir := t.TempDir()
	sock := filepath.Join(dir, "hago.sock")

	h := core.New(core.Options{ConfigDir: dir})
	s := NewServer(h, &ServerConfig{
		ServerPort:       8123,
		UseXForwardedFor: false,
	}, Options{Listen: "unix://" + sock})
	if err := s.RegisterView(&View{
		URL:    "/ping",
		NoAuth: true,
		Methods: map[string]HandlerFunc{
			http.MethodGet: func(w http.ResponseWriter, _ *http.Request) error {
				w.WriteHeader(http.StatusOK)
				return nil
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Bind(); err != nil {
		t.Fatal(err)
	}
	s.Start()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = s.Stop(ctx)
	}()

	req, _ := http.NewRequest(http.MethodGet, "http://unix/ping", nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.42")
	resp, err := unixHTTPClient(sock).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 when use_x_forwarded_for is false", resp.StatusCode)
	}
}

func TestServerUnixSocketStaleAndNonSocketSafety(t *testing.T) {
	dir := t.TempDir()

	// Regular file must NOT be removed.
	regular := filepath.Join(dir, "not-a-socket")
	if err := os.WriteFile(regular, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	h := core.New(core.Options{ConfigDir: dir})
	s := NewServer(h, &ServerConfig{ServerPort: 8123}, Options{Listen: "unix://" + regular})
	if err := s.Bind(); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("Bind on regular file = %v, want 'not a socket' error", err)
	}
	if data, err := os.ReadFile(regular); err != nil || string(data) != "keep" {
		t.Fatalf("regular file was modified or deleted: data=%q err=%v", data, err)
	}

	// Stale socket file is cleaned up and rebound.
	stale := filepath.Join(dir, "stale.sock")
	l, err := net.Listen("unix", stale)
	if err != nil {
		t.Fatal(err)
	}
	l.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = l.Close()

	s2 := NewServer(h, &ServerConfig{ServerPort: 8123}, Options{Listen: "unix://" + stale})
	if err := s2.Bind(); err != nil {
		t.Fatalf("Bind over stale socket: %v", err)
	}
	_ = s2.Stop(context.Background())
}

func TestServerTCPListenOverride(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	s := NewServer(h, &ServerConfig{ServerPort: 1}, Options{Listen: "tcp://127.0.0.1:0"})
	if err := s.Bind(); err != nil {
		t.Fatalf("Bind tcp override: %v", err)
	}
	defer func() { _ = s.Stop(context.Background()) }()
	addrs := s.Addrs()
	if len(addrs) != 1 || addrs[0].Network() != "tcp" {
		t.Fatalf("Addrs = %v, want 1 tcp addr", addrs)
	}
}
