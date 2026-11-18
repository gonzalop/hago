package lovelace

import (
	"log/slog"
	"sync"
	"testing"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// Reading a dashboard while it is saved must not race (go test -race).
func TestDashboardConcurrentSave(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	d := newDashboard(h, nil)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(2)
		go func() { defer wg.Done(); _ = d.save(pyval.DictOf("views", pyval.NewList(int64(i)))) }()
		go func() { defer wg.Done(); _, _ = d.config() }()
	}
	wg.Wait()
	if c, err := d.config(); err != nil || c == nil {
		t.Fatalf("config %v %v", c, err)
	}
}
