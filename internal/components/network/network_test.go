package network

import (
	"fmt"
	"testing"
)

func TestConfigure(t *testing.T) {
	n := &Network{adapters: []*adapter{{name: "lo"}, {name: "eth0", auto: true}, {name: "wlan0"}}}
	enabled := func() (out []string) {
		for _, a := range n.adapters {
			if a.enabled {
				out = append(out, a.name)
			}
		}
		return out
	}
	for _, c := range []struct {
		configured []string
		want       string
	}{
		{nil, "[eth0]"},              // nothing configured: auto-detected
		{[]string{"gone"}, "[eth0]"}, // none of the configured exists
		{[]string{"wlan0", "gone"}, "[wlan0]"},
	} {
		n.configured = c.configured
		n.configure()
		if got := fmt.Sprint(enabled()); got != c.want {
			t.Errorf("%v: %s, want %s", c.configured, got, c.want)
		}
	}
}
