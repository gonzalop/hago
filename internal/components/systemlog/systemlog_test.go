package systemlog

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyval"
)

func TestHandlerDedup(t *testing.T) {
	store := NewStore()
	log := slog.New(NewHandler(slog.DiscardHandler, store)).With("component", "light")
	for range 3 {
		log.Warn("same place", "err", "boom") // one call site: one entry
	}
	log.Warn("same file, other line")
	log.Info("not recorded")
	slog.New(NewHandler(slog.DiscardHandler, store)).Error("other")
	l := store.list()
	if len(l.Items) != 3 {
		t.Fatalf("entries: %v", pyval.Repr(l))
	}
	newest, oldest := l.Items[0].(*pyval.Dict), l.Items[2].(*pyval.Dict)
	get := func(d *pyval.Dict, k string) any { v, _ := d.GetStr(k); return v }
	if get(newest, "name") != "hago" || get(newest, "level") != "ERROR" {
		t.Fatalf("newest: %v", pyval.Repr(newest))
	}
	if get(oldest, "name") != "homeassistant.components.light" || get(oldest, "count") != int64(3) ||
		get(oldest, "level") != "WARNING" || pyval.Repr(get(oldest, "message")) != "['same place err=boom']" {
		t.Fatalf("oldest: %v", pyval.Repr(oldest))
	}
	src := get(oldest, "source").(*pyval.List)
	if !strings.HasSuffix(src.Items[0].(string), "systemlog_test.go") {
		t.Fatalf("source: %v", pyval.Repr(src))
	}
}
