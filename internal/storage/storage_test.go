package storage

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// fakeTimers is a manual AfterFunc/Now pair.
type fakeTimers struct {
	mu     sync.Mutex
	now    time.Time
	timers []*fakeTimer
}

type fakeTimer struct {
	when    time.Time
	f       func()
	stopped bool
}

func (ft *fakeTimers) Now() time.Time {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	return ft.now
}

func (ft *fakeTimers) AfterFunc(d time.Duration, f func()) func() bool {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	t := &fakeTimer{when: ft.now.Add(d), f: f}
	ft.timers = append(ft.timers, t)
	return func() bool {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		was := !t.stopped
		t.stopped = true
		return was
	}
}

// Advance moves time forward and runs due timers.
func (ft *fakeTimers) Advance(d time.Duration) {
	ft.mu.Lock()
	ft.now = ft.now.Add(d)
	var due []*fakeTimer
	for _, t := range ft.timers {
		if !t.stopped && !t.when.After(ft.now) {
			t.stopped = true
			due = append(due, t)
		}
	}
	ft.mu.Unlock()
	for _, t := range due {
		t.f()
	}
}

func newStore(t *testing.T, o Options) (*core.Hass, *Store, *fakeTimers) {
	t.Helper()
	ft := &fakeTimers{now: time.Unix(1000, 0)}
	o.AfterFunc, o.Now = ft.AfterFunc, ft.Now
	h := core.New(core.Options{ConfigDir: t.TempDir()})
	return h, New(h, 1, 2, "test.key", o), ft
}

func TestEncodeFormat(t *testing.T) {
	data := pyval.DictOf("items", pyval.NewList(pyval.DictOf("a", int64(1), "b", 2.5, "c", nil), pyval.RawJSON(`{"x":[]}`)), "empty", pyval.NewList(), "e", pyval.NewDict(), "u", "°C")
	b, err := Encode("k", 1, 3, data)
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "version": 1,
  "minor_version": 3,
  "key": "k",
  "data": {
    "items": [
      {
        "a": 1,
        "b": 2.5,
        "c": null
      },
      {"x":[]}
    ],
    "empty": [],
    "e": {},
    "u": "°C"
  }
}`
	if string(b) != want {
		t.Fatalf("got\n%s\nwant\n%s", b, want)
	}
}

func TestSaveLoadAndMode(t *testing.T) {
	for _, private := range []bool{false, true} {
		_, s, _ := newStore(t, Options{Private: private})
		if d, err := s.Load(); err != nil || d != nil {
			t.Fatalf("missing file: %v %v", d, err)
		}
		if err := s.Save(pyval.DictOf("a", int64(1))); err != nil {
			t.Fatal(err)
		}
		fi, err := os.Stat(s.Path())
		if err != nil {
			t.Fatal(err)
		}
		want := os.FileMode(0o644)
		if private {
			want = 0o600
		}
		if fi.Mode().Perm() != want {
			t.Errorf("private=%v: mode %v", private, fi.Mode().Perm())
		}
		d, err := s.Load()
		if err != nil {
			t.Fatal(err)
		}
		if b, _ := pyval.Orjson(d); string(b) != `{"a":1}` {
			t.Errorf("loaded %s", b)
		}
		entries, _ := os.ReadDir(filepath.Dir(s.Path()))
		if len(entries) != 1 {
			t.Errorf("temp files left behind: %v", entries)
		}
	}
}

func TestVersionChecks(t *testing.T) {
	cases := []struct {
		file     string
		wantErr  any
		newerMin bool
	}{
		{`{"version":1,"minor_version":2,"key":"k","data":{}}`, nil, false},
		{`{"version":1,"minor_version":3,"key":"k","data":{}}`, nil, true},
		{`{"version":2,"minor_version":1,"key":"k","data":{}}`, &UnsupportedVersionError{}, false},
		{`{"version":1,"minor_version":1,"key":"k","data":{}}`, &MigrationUnsupportedError{}, false},
		{`{"version":1,"key":"k","data":{}}`, &MigrationUnsupportedError{}, false},
		{`{"version":0,"minor_version":5,"key":"k","data":{}}`, &MigrationUnsupportedError{}, false},
		{`{"version":1`, &CorruptError{}, false},
	}
	for _, c := range cases {
		_, newer, err := Decode([]byte(c.file), "k", 1, 2)
		switch want := c.wantErr.(type) {
		case nil:
			if err != nil || newer != c.newerMin {
				t.Errorf("%s: err=%v newer=%v", c.file, err, newer)
			}
		case *UnsupportedVersionError:
			if !errors.As(err, &want) {
				t.Errorf("%s: got %v", c.file, err)
			}
		case *MigrationUnsupportedError:
			if !errors.As(err, &want) {
				t.Errorf("%s: got %v", c.file, err)
			}
		case *CorruptError:
			if !errors.As(err, &want) {
				t.Errorf("%s: got %v", c.file, err)
			}
		}
	}
	_, _, err := Decode([]byte(`{"version":4,"minor_version":1,"key":"core.device_registry","data":{}}`), "core.device_registry", 3, 4)
	if err == nil || err.Error() != "Storage file core.device_registry has version 4 which is newer than the max supported version 3; upgrade Home Assistant or restore from a backup" {
		t.Errorf("message: %v", err)
	}
}

func TestDelaySaveCoalesces(t *testing.T) {
	_, s, ft := newStore(t, Options{})
	calls := 0
	data := func() any { calls++; return pyval.DictOf("n", int64(calls)) }
	s.DelaySave(data, 10*time.Second)
	ft.Advance(5 * time.Second)
	// A later deadline postpones the pending write.
	s.DelaySave(data, 10*time.Second)
	ft.Advance(5 * time.Second)
	if s.Writes() != 0 {
		t.Fatalf("written early")
	}
	ft.Advance(5 * time.Second)
	if s.Writes() != 1 || calls != 1 {
		t.Fatalf("writes=%d calls=%d", s.Writes(), calls)
	}
	// A shorter delay than the pending one moves the write earlier.
	s.DelaySave(data, 180*time.Second)
	s.DelaySave(data, 10*time.Second)
	ft.Advance(10 * time.Second)
	if s.Writes() != 2 {
		t.Fatalf("writes=%d", s.Writes())
	}
	ft.Advance(200 * time.Second)
	if s.Writes() != 2 || s.Pending() {
		t.Fatalf("extra write: %d", s.Writes())
	}
}

func TestFinalWriteFlushes(t *testing.T) {
	h, s, _ := newStore(t, Options{})
	h.Start()
	s.DelaySave(func() any { return pyval.DictOf("x", true) }, time.Hour)
	h.Stop(context.Background())
	if s.Writes() != 1 {
		t.Fatalf("final write did not flush")
	}
	b, err := os.ReadFile(s.Path())
	if err != nil {
		t.Fatal(err)
	}
	if want := "{\n  \"version\": 1,\n  \"minor_version\": 2,\n  \"key\": \"test.key\",\n  \"data\": {\n    \"x\": true\n  }\n}"; string(b) != want {
		t.Fatalf("got %q", b)
	}
}

func TestReadOnly(t *testing.T) {
	_, s, _ := newStore(t, Options{ReadOnly: true})
	if err := s.Save(pyval.NewDict()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(s.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read-only store wrote: %v", err)
	}
	_, s2, _ := newStore(t, Options{})
	s2.MakeReadOnly()
	s2.DelaySave(func() any { return pyval.NewDict() }, 0)
	if err := s2.Flush(); err != nil {
		t.Fatal(err)
	}
	if s2.Writes() != 0 {
		t.Fatal("made read-only store wrote")
	}
}

func TestPendingDataIsLoaded(t *testing.T) {
	_, s, _ := newStore(t, Options{})
	s.DelaySave(func() any { return pyval.DictOf("p", int64(7)) }, time.Hour)
	d, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := pyval.Orjson(d); string(b) != `{"p":7}` {
		t.Fatalf("got %s", b)
	}
}

func TestCorruptFileMovedAside(t *testing.T) {
	h, s, _ := newStore(t, Options{})
	if err := os.MkdirAll(filepath.Dir(s.Path()), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(), []byte(`{"version": 1, "broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	var got []CorruptEvent
	// Load before handler is registered — should queue and flush once registered.
	data, err := s.Load()
	if err != nil {
		t.Fatalf("Load corrupt: %v", err)
	}
	if data != nil {
		t.Fatalf("expected nil data for corrupt file, got %v", data)
	}
	if _, err := os.Stat(s.Path()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("original corrupt file still exists: %v", err)
	}
	SetCorruptHandler(h, func(ev CorruptEvent) { got = append(got, ev) })
	if len(got) != 1 || got[0].Key != "test.key" {
		t.Fatalf("corrupt events = %+v", got)
	}
	if _, err := os.Stat(got[0].CorruptPath); err != nil {
		t.Fatalf("corrupt backup missing at %s: %v", got[0].CorruptPath, err)
	}
}
