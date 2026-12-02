package hardware

import (
	"encoding/json"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

func TestProcParsersOnLinux(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux /proc parsers")
	}
	s1, err := parseProcStat(strings.NewReader("cpu  100 0 100 800 0 0 0 0 0 0\ncpu0 50 0 50 400 0 0 0 0 0 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	s2, err := parseProcStat(strings.NewReader("cpu  250 0 150 900 0 0 0 0 0 0\n"))
	if err != nil {
		t.Fatal(err)
	}
	// delta total = 1300 - 1000 = 300, delta idle = 900 - 800 = 100 -> 200/300 = 67%.
	dTotal := s2.total - s1.total
	dIdle := s2.idle - s1.idle
	if dTotal != 300 || dIdle != 100 {
		t.Fatalf("unexpected delta: total=%d idle=%d", dTotal, dIdle)
	}

	tot, avail, err := parseProcMeminfo(strings.NewReader("MemTotal:       4194304 kB\nMemFree:         524288 kB\nMemAvailable:   2097152 kB\n"))
	if err != nil {
		t.Fatal(err)
	}
	if tot != 4194304*1024 || avail != 2097152*1024 {
		t.Fatalf("unexpected meminfo: total=%d avail=%d", tot, avail)
	}

	// Fallback when MemAvailable is absent.
	tot2, avail2, err := parseProcMeminfo(strings.NewReader("MemTotal: 1024 kB\nMemFree: 100 kB\nBuffers: 50 kB\nCached: 50 kB\n"))
	if err != nil {
		t.Fatal(err)
	}
	if tot2 != 1024*1024 || avail2 != 200*1024 {
		t.Fatalf("unexpected fallback meminfo: total=%d avail=%d", tot2, avail2)
	}

	// Live /proc smoke check.
	st, prev, err := sampleSystemStatus(time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if prev == nil || st.MemoryUsedMB+st.MemoryFreeMB <= 0 {
		t.Fatalf("expected non-zero live Linux memory reading: %+v", st)
	}
}

func TestHardwareWebSocketAPI(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	srv := httpapi.NewServer(h, &httpapi.ServerConfig{}, httpapi.Options{})
	ws, err := wsapi.Setup(h, wsapi.Options{HTTP: srv})
	if err != nil {
		t.Fatal(err)
	}
	var tick atomic.Int64
	hw := Setup(Options{
		Hass:           h,
		WS:             ws,
		StatusInterval: 10 * time.Millisecond,
		sampleOverride: func(now time.Time, prev *cpuSample) (SystemStatus, *cpuSample, error) {
			if prev == nil {
				return SystemStatus{}, &cpuSample{total: 100, idle: 80}, nil
			}
			n := tick.Add(1)
			return SystemStatus{
				CPUPercent:        25,
				MemoryUsedPercent: 50.5,
				MemoryUsedMB:      1010.0,
				MemoryFreeMB:      990.0,
				Timestamp:         now.Add(time.Duration(n) * time.Second).UTC(),
			}, &cpuSample{total: prev.total + 100, idle: prev.idle + 75}, nil
		},
	})
	defer hw.Stop()

	msgs := make(chan string, 32)
	c := ws.LocalConn(&auth.User{ID: "u1"}, func(b []byte) {
		msgs <- string(b)
	})
	defer c.CancelSubscriptions()
	readMsg := func() string {
		t.Helper()
		select {
		case m := <-msgs:
			return m
		case <-time.After(time.Second):
			t.Fatal("timeout waiting for ws message")
			return ""
		}
	}

	// Empty hardware/info first.
	c.Handle(pyval.DictOf("id", int64(1), "type", "hardware/info"))
	res := readMsg()
	if !strings.Contains(res, `"hardware":[]`) {
		t.Fatalf("expected empty hardware list, got %s", res)
	}

	// Register a provider.
	hw.Register(func() []Info {
		return []Info{{
			Name:          new("Test Board"),
			Board:         &BoardInfo{Manufacturer: "hago", Model: new("vm")},
			ConfigEntries: []string{"entry1"},
			URL:           new("/config/hardware"),
		}}
	})
	c.Handle(pyval.DictOf("id", int64(2), "type", "hardware/info"))
	res = readMsg()
	var parsed struct {
		Result struct {
			Hardware []map[string]any `json:"hardware"`
		} `json:"result"`
	}
	if err := json.Unmarshal([]byte(res), &parsed); err != nil {
		t.Fatal(err)
	}
	if len(parsed.Result.Hardware) != 1 || parsed.Result.Hardware[0]["name"] != "Test Board" {
		t.Fatalf("unexpected hardware/info payload: %s", res)
	}

	// Subscribe to system status and verify event fields + clean unsubscribe.
	c.Handle(pyval.DictOf("id", int64(3), "type", "hardware/subscribe_system_status"))
	subRes := readMsg()
	if !strings.Contains(subRes, `"success":true`) {
		t.Fatalf("subscribe failed: %s", subRes)
	}
	evMsg := readMsg()
	var ev struct {
		ID    int64          `json:"id"`
		Type  string         `json:"type"`
		Event map[string]any `json:"event"`
	}
	if err := json.Unmarshal([]byte(evMsg), &ev); err != nil {
		t.Fatal(err)
	}
	if ev.Type != "event" || ev.Event["cpu_percent"] != float64(25) || ev.Event["memory_used_percent"] != 50.5 ||
		ev.Event["memory_used_mb"] != 1010.0 || ev.Event["memory_free_mb"] != 990.0 || ev.Event["timestamp"] == "" {
		t.Fatalf("unexpected status event: %s", evMsg)
	}
	c.Handle(pyval.DictOf("id", int64(4), "type", "unsubscribe_events", "subscription", int64(3)))
	var unsub string
	for range 10 {
		unsub = readMsg()
		if strings.Contains(unsub, `"id":4`) {
			break
		}
	}
	if !strings.Contains(unsub, `"id":4`) || !strings.Contains(unsub, `"success":true`) {
		t.Fatalf("unsubscribe failed: %s", unsub)
	}
	hw.mu.Lock()
	subCount := len(hw.subs)
	tickerActive := hw.tickerCh != nil
	hw.mu.Unlock()
	if subCount != 0 || tickerActive {
		t.Fatalf("expected ticker stopped after last unsubscribe: subs=%d active=%v", subCount, tickerActive)
	}
}
