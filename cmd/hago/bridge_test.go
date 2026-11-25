package main

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"

	zwaveclient "github.com/gonzalop/hago/internal/components/zwavejs/client"
)

func TestBridgeAndZWaveUnixSocket(t *testing.T) {
	srv := zwaveclient.NewFakeServer(zwaveclient.VersionInfo{
		DriverVersion:    "13.0.0",
		ServerVersion:    "1.38.0",
		HomeID:           0x12345678,
		MinSchemaVersion: 37,
		MaxSchemaVersion: 40,
	}, zwaveclient.ServerState{})
	defer srv.Close()

	u, err := url.Parse(srv.URL())
	if err != nil {
		t.Fatalf("parse fake server url: %v", err)
	}

	sockPath := filepath.Join(t.TempDir(), "zwave.sock")
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	errCh := make(chan error, 1)
	go func() {
		errCh <- serveBridge(ctx, sockPath, 0o600, u.Host, ready)
	}()

	select {
	case <-ready:
	case err := <-errCh:
		t.Fatalf("serveBridge exited early: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bridge ready")
	}

	fi, err := os.Stat(sockPath)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if got := fi.Mode().Perm(); got != 0o600 {
		t.Fatalf("socket mode = %04o, want 0600", got)
	}

	wsURL := "ws+unix://" + sockPath
	if !zwaveclient.IsValidURL(wsURL) {
		t.Fatalf("IsValidURL(%q) = false, want true", wsURL)
	}

	ver, err := zwaveclient.GetServerVersion(ctx, wsURL)
	if err != nil {
		t.Fatalf("GetServerVersion over ws+unix: %v", err)
	}
	if ver.HomeID != 0x12345678 || ver.ServerVersion != "1.38.0" {
		t.Fatalf("unexpected version: %+v", ver)
	}

	cli := zwaveclient.New(wsURL, zwaveclient.Options{})
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("Client.Connect over ws+unix: %v", err)
	}
	if err := cli.Disconnect(); err != nil {
		t.Fatalf("Client.Disconnect: %v", err)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("serveBridge shutdown error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for bridge shutdown")
	}
	if _, err := os.Stat(sockPath); !os.IsNotExist(err) {
		t.Fatalf("socket was not removed on shutdown (err=%v)", err)
	}
}

func TestBridgeRefusesNonSocketFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "regular.txt")
	if err := os.WriteFile(p, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := serveBridge(context.Background(), p, 0o600, "127.0.0.1:3000", nil); err == nil {
		t.Fatal("expected error when path is a regular file")
	}
	data, err := os.ReadFile(p)
	if err != nil || string(data) != "keep" {
		t.Fatalf("regular file was modified or removed: data=%q err=%v", data, err)
	}
}

func TestZWaveIsValidURL(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"ws://localhost:3000", true},
		{"wss://zwave.example.com:3000", true},
		{"ws+unix:///run/zwave/zwave.sock", true},
		{"ws+unix:/run/zwave/zwave.sock", true},
		{"ws+unix://relative.sock", false},
		{"ws+unix://", false},
		{"http://localhost:3000", false},
		{"", false},
	}
	for _, tc := range cases {
		if got := zwaveclient.IsValidURL(tc.url); got != tc.want {
			t.Errorf("IsValidURL(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}
