package bootstrap

import (
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
)

var freePortMu sync.Mutex

// freePort returns a local TCP port nothing listens on, for a server or
// Chrome to bind later. Ports come from a range just below the kernel's
// ephemeral range, so the kernel never hands them to ":0" listeners or
// outgoing connections in the meantime. A counter file shared under flock
// hands each port out once (until the range wraps), so parallel tests and
// concurrent test binaries never share one.
func freePort(t *testing.T) int {
	t.Helper()
	freePortMu.Lock()
	defer freePortMu.Unlock()
	hi := 32768
	if b, err := os.ReadFile("/proc/sys/net/ipv4/ip_local_port_range"); err == nil {
		if f := strings.Fields(string(b)); len(f) == 2 {
			if n, err := strconv.Atoi(f[0]); err == nil {
				hi = n
			}
		}
	}
	lo := max(1024, hi-10000)
	f, err := os.OpenFile(filepath.Join(os.TempDir(), "hago-test-ports"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 16)
	n, _ := f.ReadAt(b, 0)
	next, err := strconv.Atoi(strings.TrimSpace(string(b[:n])))
	if err != nil || next < lo || next >= hi {
		next = lo
	}
	defer func() {
		_ = f.Truncate(0)
		_, _ = f.WriteAt([]byte(strconv.Itoa(next)), 0)
	}()
	for range hi - lo {
		p := next
		if next++; next >= hi {
			next = lo
		}
		if l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", p)); err == nil {
			_ = l.Close()
			return p
		}
	}
	t.Fatal("no free port")
	return 0
}
