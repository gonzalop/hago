package bootstrap

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/gonzalop/hago/internal/components/hardware"
	"github.com/gonzalop/hago/internal/components/selfupdate"
	"github.com/gonzalop/hago/internal/components/update"
)

func startStage9eInstance(t *testing.T, yamlCfg string, modifyOpts func(*Options)) (*Instance, string) {
	t.Helper()
	dir := t.TempDir()
	sd := filepath.Join(dir, ".storage")
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, k := range append(wsStorageKeys, "person") {
		b, err := os.ReadFile(filepath.Join(pinnedDir, ".storage", k))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, k), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	httpConf := fmt.Sprintf(`{"version":3,"minor_version":1,"key":"http","data":{"stable":{"server_port":%d,`+
		`"server_host":["127.0.0.1"],"cors_allowed_origins":["https://cast.home-assistant.io"],`+
		`"login_attempts_threshold":-1,"ip_ban_enabled":true,"ssl_profile":"intermediate_v6",`+
		`"use_x_frame_options":true,"created_at":null,"error":null,"error_message":null},`+
		`"pending":null,"yaml_migration_done":true}}`, port)
	if err := os.WriteFile(filepath.Join(sd, "http"), []byte(httpConf), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	opts := Options{
		ConfigDir:                   dir,
		Log:                         slog.New(slog.NewTextHandler(io.Discard, nil)),
		HTTP:                        true,
		DisableBackupScheduleJitter: true,
	}
	if modifyOpts != nil {
		modifyOpts(&opts)
	}
	in, err := Start(opts)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		in.Stop(ctx)
	})
	return in, fmt.Sprintf("http://127.0.0.1:%d", port)
}

func dialAndAuthWS(t *testing.T, baseURL, token string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+baseURL[4:]+"/api/websocket", nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(websocket.StatusNormalClosure, "") })

	_, msg, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(msg, &m)
	if m["type"] != "auth_required" {
		t.Fatalf("expected auth_required, got %s", msg)
	}
	authPayload, _ := json.Marshal(map[string]any{"type": "auth", "access_token": token})
	if err := conn.Write(ctx, websocket.MessageText, authPayload); err != nil {
		t.Fatal(err)
	}
	_, msg, err = conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_ = json.Unmarshal(msg, &m)
	if m["type"] != "auth_ok" {
		t.Fatalf("expected auth_ok, got %s", msg)
	}
	return conn
}

func TestStage9eHardwareAndSystemHealth(t *testing.T) {
	in, base := startStage9eInstance(t, "default_config:\n", func(o *Options) {
		o.Recorder = true
		o.HagoVersion = "v0.9.0"
		o.BuildDate = "2026-11-23T00:00:00Z"
	})

	if !in.Config.Components().Has(hardware.Domain) {
		t.Fatal("expected hardware component loaded with default_config")
	}
	if in.Config.Components().Has(update.Domain) || in.SelfUpdate != nil {
		t.Fatal("expected self-update disabled by default")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if !in.Recorder.WaitReady(ctx) {
		t.Fatal("recorder did not become ready")
	}

	token := wsLogin(t, base, "https://hago.test/", "owner", "hago-golden-password")
	conn := dialAndAuthWS(t, base, token)

	// hardware/info
	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"id":1,"type":"hardware/info"}`))
	_, msg, err := conn.Read(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var hwRes struct {
		Success bool `json:"success"`
		Result  struct {
			Hardware []any `json:"hardware"`
		} `json:"result"`
	}
	if err := json.Unmarshal(msg, &hwRes); err != nil || !hwRes.Success || hwRes.Result.Hardware == nil {
		t.Fatalf("unexpected hardware/info response: %s (%v)", msg, err)
	}

	// system_health/info (expect homeassistant, lovelace, network, recorder, hago)
	_ = conn.Write(ctx, websocket.MessageText, []byte(`{"id":2,"type":"system_health/info"}`))
	var initialData map[string]struct {
		Info map[string]any `json:"info"`
	}
	for range 3 {
		_, msg, err = conn.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var frame struct {
			Type  string `json:"type"`
			Event struct {
				Type string `json:"type"`
				Data map[string]struct {
					Info map[string]any `json:"info"`
				} `json:"data"`
			} `json:"event"`
		}
		if err := json.Unmarshal(msg, &frame); err != nil {
			t.Fatal(err)
		}
		if frame.Type == "event" && frame.Event.Type == "initial" {
			initialData = frame.Event.Data
		}
	}
	for _, domain := range []string{"homeassistant", "lovelace", "network", "recorder", "hago"} {
		if _, ok := initialData[domain]; !ok {
			t.Fatalf("missing %s in system_health/info: %+v", domain, initialData)
		}
	}
	rec := initialData["recorder"].Info
	if rec["database_engine"] != "sqlite" || rec["database_version"] == "" || rec["estimated_db_size"] == "" {
		t.Fatalf("unexpected recorder system_health info: %+v", rec)
	}
	hagoInfo := initialData["hago"].Info
	if hagoInfo["version"] != "v0.9.0" || hagoInfo["build_date"] != "2026-11-23T00:00:00Z" || hagoInfo["update_check"] != false {
		t.Fatalf("unexpected hago system_health info: %+v", hagoInfo)
	}
}

func TestStage9eSelfUpdateOptIn(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v0.2.0",
			"html_url": "https://github.com/gonzalop/hago/releases/tag/v0.2.0",
			"body":     "New release notes",
		})
	}))
	defer srv.Close()

	in, _ := startStage9eInstance(t, "default_config:\n", func(o *Options) {
		o.HagoVersion = "v0.1.0"
		o.UpdateCheck = true
		o.UpdateReleaseURL = srv.URL
		o.UpdateHTTPClient = srv.Client()
		o.UpdateCheckInterval = time.Hour
	})
	if !in.Config.Components().Has(update.Domain) || in.SelfUpdate == nil {
		t.Fatal("expected opt-in update.hago to be set up")
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		st := in.Hass.States.Get(selfupdate.EntityID)
		if st != nil && st.State == "on" {
			if v, _ := st.Attributes.GetStr(update.AttrLatestVersion); v == "v0.2.0" {
				return
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("update.hago did not transition to on / v0.2.0: %+v", in.Hass.States.Get(selfupdate.EntityID))
}
