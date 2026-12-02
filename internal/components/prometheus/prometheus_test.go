package prometheus_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/components/prometheus"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestHTTPViewAuthAndExposition(t *testing.T) {
	for _, tc := range []struct {
		name         string
		requiresAuth bool
		wantNoToken  int
	}{
		{"requires_auth_default", true, http.StatusUnauthorized},
		{"no_auth", false, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := core.New(core.Options{ConfigDir: t.TempDir()})
			srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{})
			root := pyval.DictOf(prometheus.Domain, pyval.DictOf("requires_auth", tc.requiresAuth))

			in, err := prometheus.Setup(prometheus.Options{
				Hass:   h,
				HTTP:   srv,
				Config: &config.Config{Data: root},
			})
			if err != nil {
				t.Fatalf("Setup: %v", err)
			}
			defer in.Stop()

			if err := h.States.Set("sensor.power", "123.4", pyval.DictOf("friendly_name", "Power", "unit_of_measurement", "W"), core.SetOptions{}); err != nil {
				t.Fatalf("set state: %v", err)
			}

			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodGet, prometheus.APIEndpoint, nil)
			srv.Handler().ServeHTTP(rec, req)

			if rec.Code != tc.wantNoToken {
				t.Fatalf("GET %s status = %d, want %d", prometheus.APIEndpoint, rec.Code, tc.wantNoToken)
			}
			if tc.wantNoToken == http.StatusOK {
				if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
					t.Errorf("Content-Type = %q, want text/plain", ct)
				}
				body := rec.Body.String()
				if !strings.Contains(body, `homeassistant_sensor_unit_w{domain="sensor",entity="sensor.power",friendly_name="Power"} 123.4`) {
					t.Errorf("expected sensor metric in body, got:\n%s", body)
				}
			}
		})
	}
}

func TestCheckConfigValidation(t *testing.T) {
	// Empty prometheus: section (nil value) is valid.
	sec, err := prometheus.Check(&config.Config{Data: pyval.DictOf(prometheus.Domain, nil)})
	if err != nil {
		t.Fatalf("empty prometheus section failed: %v", err)
	}
	if sec == nil {
		t.Fatal("expected validated section dict, got nil")
	}

	// Invalid extra key is rejected.
	_, err = prometheus.Check(&config.Config{
		Data: pyval.DictOf(prometheus.Domain, pyval.DictOf("bogus_key", true)),
	})
	if err == nil {
		t.Fatal("expected error for unknown key, got nil")
	}

	// Invalid entity_id in component_config is rejected.
	_, err = prometheus.Check(&config.Config{
		Data: pyval.DictOf(prometheus.Domain, pyval.DictOf(
			"component_config", pyval.DictOf("not_an_entity_id", pyval.DictOf("override_metric", "m")),
		)),
	})
	if err == nil {
		t.Fatal("expected error for invalid entity_id in component_config, got nil")
	}
}

func TestStopUnsubscribesAndConcurrentScrape(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	in, err := prometheus.Setup(prometheus.Options{
		Hass:   h,
		Config: &config.Config{Data: pyval.DictOf(prometheus.Domain, nil)},
	})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range 50 {
			_ = h.States.Set("sensor.load", fmt.Sprintf("%d", i), pyval.DictOf("friendly_name", "Load"), core.SetOptions{})
		}
	}()
	go func() {
		defer wg.Done()
		for range 50 {
			_ = in.Metrics().Exposition()
		}
	}()
	wg.Wait()

	in.Stop()
	before := string(in.Metrics().Exposition())
	_ = h.States.Set("sensor.after_stop", "1", pyval.DictOf("friendly_name", "After"), core.SetOptions{})
	after := string(in.Metrics().Exposition())
	if before != after {
		t.Errorf("metrics changed after Stop()")
	}
}

func TestNilConfigUsesDefaults(t *testing.T) {
	cfg, err := prometheus.ParseConfig(nil)
	if err != nil {
		t.Fatalf("ParseConfig(nil): %v", err)
	}
	if cfg.Namespace != prometheus.DefaultNamespace || !cfg.RequiresAuth {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if sec, err := prometheus.Check(nil); err != nil || sec != nil {
		t.Fatalf("Check(nil) = (%v, %v), want (nil, nil)", sec, err)
	}
	if sec, err := prometheus.Check(&config.Config{}); err != nil || sec != nil {
		t.Fatalf("Check(empty) = (%v, %v), want (nil, nil)", sec, err)
	}

	h := core.New(core.Options{ConfigDir: t.TempDir()})
	in, err := prometheus.Setup(prometheus.Options{Hass: h})
	if err != nil {
		t.Fatalf("Setup(nil Config): %v", err)
	}
	in.Stop()
}

func TestLabelMismatchDoesNotPanic(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	// cover_state has 4 labels (entity, domain, friendly_name, state);
	// overriding a sensor to cover_state passes only 3 labels.
	root := pyval.DictOf(prometheus.Domain, pyval.DictOf(
		"component_config", pyval.DictOf(
			"sensor.bad_override", pyval.DictOf("override_metric", "cover_state"),
		),
	))
	in, err := prometheus.Setup(prometheus.Options{
		Hass:   h,
		Config: &config.Config{Data: root},
	})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer in.Stop()

	if err := h.States.Set("cover.gate", "open", pyval.DictOf("friendly_name", "Gate"), core.SetOptions{}); err != nil {
		t.Fatalf("set cover: %v", err)
	}
	if err := h.States.Set("sensor.bad_override", "5", pyval.DictOf("friendly_name", "Bad"), core.SetOptions{}); err != nil {
		t.Fatalf("set sensor: %v", err)
	}

	body := string(in.Metrics().Exposition())
	if !strings.Contains(body, `homeassistant_cover_state{domain="cover",entity="cover.gate",friendly_name="Gate",state="open"} 1.0`) {
		t.Fatalf("expected cover_state metric, got:\n%s", body)
	}
}
