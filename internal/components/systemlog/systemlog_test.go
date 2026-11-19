package systemlog

import (
	"log/slog"
	"strings"
	"testing"

	"github.com/gonzalop/hago/internal/pyre"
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

// max_entries trims the oldest entries, fire_event hands each new record
// over as event data, and a logger filter drops the record everywhere.
func TestStoreOptions(t *testing.T) {
	store := NewStore()
	var passed []string
	next := slog.NewTextHandler(writerFunc(func(p []byte) (int, error) { passed = append(passed, string(p)); return len(p), nil }), nil)
	log := slog.New(NewHandler(next, store))
	log.Warn("one")
	log.Warn("two")
	log.Warn("three")
	fired := make(chan *pyval.Dict, 1)
	store.configure(2, func(d *pyval.Dict) { fired <- d })
	if n := len(store.list().Items); n != 2 {
		t.Fatalf("entries %d, want 2", n)
	}
	re, err := pyre.Compile("^drop", 0)
	if err != nil {
		t.Fatal(err)
	}
	store.SetFilters(map[string][]*pyre.Regexp{"homeassistant.components.light": {re}})
	passed = nil
	log.With("component", "light").Warn("drop me")
	if len(passed) != 0 || len(store.list().Items) != 2 {
		t.Fatalf("filtered record kept: %q", passed)
	}
	log.Warn("drop me") // another logger
	d := <-fired
	if v, _ := d.GetStr("message"); pyval.Repr(v) != "['drop me']" || len(passed) != 1 || len(store.list().Items) != 2 {
		t.Fatalf("event %v passed %q", pyval.Repr(d), passed)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
