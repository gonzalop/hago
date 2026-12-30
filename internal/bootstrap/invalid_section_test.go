package bootstrap

import (
	"net/http"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

// An invalid section of an integration that always sets up (http, logger,
// ...) raises the "Invalid config" notification, as HA's recovery mode
// does, and hago still serves with the stored or default config.
func TestInvalidAlwaysOnSectionNotified(t *testing.T) {
	t.Parallel()
	d, base := httpInstance(t, wsStorageKeys, "http:\n  server_port: nope\nlogger:\n  default: loud\n")
	resp, err := http.Get(base + "/api/")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("GET /api/ = %d, want 401", resp.StatusCode)
	}
	v, _ := d.in.Notifications.All().GetStr("invalid_config")
	n, _ := v.(*pyval.Dict)
	if n == nil {
		t.Fatal("no invalid_config notification")
	}
	msg, _ := n.GetStr("message")
	for _, domain := range []string{"http", "logger"} {
		if !strings.Contains(pyval.Str(msg), "filter="+domain+")") {
			t.Errorf("invalid_config does not list %s: %v", domain, msg)
		}
	}
}
