package network

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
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

func TestMDNSInterfaces(t *testing.T) {
	ad := func(name string, deflt bool, ips ...string) *adapter {
		a := &adapter{name: name, deflt: deflt, auto: deflt, ipv4: pyval.NewList(), ipv6: pyval.NewList()}
		for _, s := range ips {
			ip := netip.MustParseAddr(s)
			a.addrs = append(a.addrs, ip)
			if ip.Is4() {
				a.ipv4.Items = append(a.ipv4.Items, s)
			} else {
				a.ipv6.Items = append(a.ipv6.Items, s)
			}
		}
		return a
	}
	n := &Network{adapters: []*adapter{
		ad("lo", false, "127.0.0.1", "::1"),
		ad("eth0", true, "192.168.1.2"),
		ad("eth1", false, "10.0.0.2", "fe80::1", "2a01:4f8::1"),
		ad("docker0", false, "172.17.0.1"),
	}}
	n.once.Do(func() {})
	for _, c := range []struct {
		configured []string
		want       string
	}{
		// Only the default adapter, no IPv6: InterfaceChoice.Default.
		{nil, "[{0 eth0 true false}]"},
		// A non-default adapter with IPv6: IPVersion.All, global IPv6 dropped.
		{[]string{"eth0", "eth1"}, "[{0 eth0 true false} {0 eth1 true true}]"},
		{[]string{"docker0"}, "[{0 docker0 true false}]"},
		// Loopback never qualifies.
		{[]string{"lo"}, "[]"},
	} {
		n.configured = c.configured
		n.configure()
		if got := fmt.Sprint(n.MDNSInterfaces()); got != c.want {
			t.Errorf("%v: %s, want %s", c.configured, got, c.want)
		}
	}
}

func TestNetworkConfigureSaveErrorPreservesMemory(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	n := &Network{
		store:      storage.New(h, 1, 1, "core.network", storage.Options{}),
		adapters:   []*adapter{{name: "eth0", auto: true, enabled: true}, {name: "wlan0"}},
		configured: []string{"eth0"},
	}

	// Make .storage/core.network a non-empty directory so Store.Save fails on rename.
	blocker := filepath.Join(dir, storage.Dir, "core.network", "keep")
	if err := os.MkdirAll(filepath.Dir(blocker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := n.setConfigured([]string{"wlan0"}); err == nil {
		t.Fatal("expected Save error from setConfigured")
	}
	if !slices.Equal(n.configured, []string{"eth0"}) {
		t.Fatalf("configured mutated to %v on save error", n.configured)
	}
	if !n.adapters[0].enabled || n.adapters[1].enabled {
		t.Fatalf("adapter enabled flags mutated on save error: eth0=%v wlan0=%v", n.adapters[0].enabled, n.adapters[1].enabled)
	}
}
