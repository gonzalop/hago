package httpapi

import (
	"net/http/httptest"
	"testing"

	"github.com/gonzalop/hago/internal/coreconfig"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestCurrentRequestURL(t *testing.T) {
	s, _ := testServer(t, &ServerConfig{ServerPort: 8123}, Options{})
	cfg := coreconfig.New(s.hass, coreconfig.Options{})
	if err := cfg.Update(pyval.DictOf("internal_url", "http://ha.lan:8123/", "external_url", "https://ha.example.com:443")); err != nil {
		t.Fatal(err)
	}
	s.coreConf = cfg
	for _, c := range []struct{ host, want string }{
		{"ha.lan:8123", "http://ha.lan:8123"},
		{"HA.lan:8123", "http://ha.lan:8123"},
		{"ha.lan", ""}, // port 80 does not match 8123
		{"ha.example.com", "https://ha.example.com"},
		{"127.0.0.1:9999", "http://127.0.0.1:8123"},
		{"[::1]:8123", "http://[::1]:8123"},
		{"localhost", "http://localhost:8123"},
		{"other.example.com", ""},
		{"ha.lan:bad", ""},
	} {
		r := httptest.NewRequest("GET", "/", nil)
		r.Host = c.host
		r, _ = withInfo(r)
		if c.host == "ha.example.com" {
			Info(r).Scheme = "https"
		} else {
			Info(r).Scheme = "http"
		}
		got, err := s.CurrentRequestURL(r)
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("host %q: %q %v, want %q", c.host, got, err, c.want)
		}
	}
	for in, want := range map[string]string{
		"http://a:80/":       "http://a",
		"https://a:443/x/":   "https://a/x",
		"http://a:8123/":     "http://a:8123",
		"http://a/?q=1":      "http://a/?q=1",
		"https://[::1]:443/": "https://[::1]",
	} {
		if got := NormalizeURL(in); got != want {
			t.Errorf("NormalizeURL(%q) = %q, want %q", in, got, want)
		}
	}
}
