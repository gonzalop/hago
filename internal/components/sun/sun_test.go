package sun_test

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/bootstrap"
	"github.com/gonzalop/hago/internal/checkconfig"
	suncomp "github.com/gonzalop/hago/internal/components/sun"
)

func TestSunIntegrationBootstrap(t *testing.T) {
	dir := t.TempDir()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	cfg := fmt.Sprintf("sun:\nhttp:\n  server_host: 127.0.0.1\n  server_port: %d\n", port)
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	res := checkconfig.Check(dir, nil)
	if len(res.Errors) > 0 || len(res.Warnings) > 0 {
		t.Fatalf("checkconfig errors=%v warnings=%v", res.Errors, res.Warnings)
	}

	in, err := bootstrap.Start(bootstrap.Options{
		ConfigDir: dir,
		Log:       slog.New(slog.DiscardHandler),
		HTTP:      true,
		Offline:   true,
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	defer in.Stop(context.Background())

	deadline := time.Now().Add(2 * time.Second)
	for len(in.ConfigEntries.Entries(suncomp.Domain, false, false)) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(in.ConfigEntries.Entries(suncomp.Domain, false, false)) != 1 {
		t.Fatalf("expected 1 sun config entry, got %d", len(in.ConfigEntries.Entries(suncomp.Domain, false, false)))
	}
	st := in.Hass.States.Get(suncomp.EntityID)
	if st == nil || (st.State != suncomp.StateAboveHorizon && st.State != suncomp.StateBelowHorizon) {
		t.Fatalf("sun.sun state = %#v", st)
	}
	for _, attr := range []string{"next_dawn", "next_dusk", "next_midnight", "next_noon", "next_rising", "next_setting", "elevation", "azimuth", "rising"} {
		if _, ok := st.Attributes.GetStr(attr); !ok {
			t.Errorf("sun.sun missing attribute %q", attr)
		}
	}
	if sr := in.Hass.States.Get("sensor.sun_next_rising"); sr == nil || sr.State == "unknown" {
		t.Fatalf("sensor.sun_next_rising = %#v", sr)
	}
	if !in.Config.Components().Has(suncomp.Domain) {
		t.Fatal("sun missing from Config.Components()")
	}
}
