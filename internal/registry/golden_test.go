package registry

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

const goldenStorage = "../../testdata/golden/storage/pinned/.storage"

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// noTimers keeps delayed saves pending until Flush.
func noTimers(time.Duration, func()) func() bool { return func() bool { return true } }

type fakeEntries map[string]*ConfigEntry

func (f fakeEntries) Get(id string) *ConfigEntry { return f[id] }

func newTestRegistries(t *testing.T, configDir string, entries fakeEntries) (*Registries, *fakeClock) {
	t.Helper()
	clk := &fakeClock{t: time.Date(2026, 6, 15, 12, 34, 56, 789012000, time.UTC)}
	h := core.New(core.Options{ConfigDir: configDir, Clock: clk})
	r := New(h, Options{ConfigEntries: entries, HAVersion: compat.PinnedVersion, Store: storage.Options{AfterFunc: noTimers}})
	if err := r.Load(); err != nil {
		t.Fatal(err)
	}
	return r, clk
}

func copyGoldens(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sd := filepath.Join(dir, storage.Dir)
	if err := os.MkdirAll(sd, 0o755); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(goldenStorage)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(goldenStorage, f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sd, f.Name()), b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestGoldenRoundTrip loads every pinned golden registry file and writes it
// back through the store; the output must be byte-identical.
func TestGoldenRoundTrip(t *testing.T) {
	dir := copyGoldens(t)
	r, _ := newTestRegistries(t, dir, nil)
	stores := map[string]struct {
		s  *storage.Store
		fn func() any
	}{
		AreaStorageKey:     {r.Areas.store, r.Areas.dataToSave},
		FloorStorageKey:    {r.Floors.store, r.Floors.dataToSave},
		LabelStorageKey:    {r.Labels.store, r.Labels.dataToSave},
		CategoryStorageKey: {r.Categories.store, r.Categories.dataToSave},
		DeviceStorageKey:   {r.Devices.store, r.Devices.dataToSave},
		EntityStorageKey:   {r.Entities.store, r.Entities.dataToSave},
		IssueStorageKey:    {r.Issues.store, r.Issues.dataToSave},
	}
	tested := 0
	for key, st := range stores {
		want, err := os.ReadFile(filepath.Join(goldenStorage, key))
		if os.IsNotExist(err) {
			continue // no golden (the seed creates no categories)
		}
		if err != nil {
			t.Fatal(err)
		}
		tested++
		st.s.DelaySave(st.fn, time.Hour)
		if err := st.s.Flush(); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(st.s.Path())
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: round trip differs\n got: %s\nwant: %s", key, firstDiff(got, want), firstDiff(want, got))
		}
		fi, _ := os.Stat(st.s.Path())
		if fi.Mode().Perm() != 0o644 {
			t.Errorf("%s: mode %v", key, fi.Mode().Perm())
		}
	}
	if tested != 6 {
		t.Errorf("tested %d golden files, want 6", tested)
	}
	if n := len(r.Entities.List()); n != 15 {
		t.Errorf("loaded %d entities", n)
	}
}

func firstDiff(a, b []byte) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	lo, hi := max(0, i-60), min(len(a), i+60)
	return string(a[lo:hi])
}

// activeMarker is the recorder's runtime-only "$active" issue field.
var activeMarker = regexp.MustCompile(`,\s*"\$active":\s*(true|false)`)

// TestFixtureRegistries decodes every registry payload recorded in the
// template goldens and checks that encoding it again reproduces it
// (compared as order-preserving JSON values).
func TestFixtureRegistries(t *testing.T) {
	files, err := filepath.Glob("../../testdata/golden/template/*.json")
	if err != nil || len(files) == 0 {
		t.Fatalf("no template goldens: %v", err)
	}
	counts := map[string]int{}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Fixtures map[string]struct {
				Registries map[string]json.RawMessage `json:"registries"`
			} `json:"fixtures"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		names := make([]string, 0, len(doc.Fixtures))
		for n := range doc.Fixtures {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, fx := range names {
			for kind, payload := range doc.Fixtures[fx].Registries {
				if kind == "config_entries" {
					continue
				}
				counts[kind]++
				payload = activeMarker.ReplaceAll(payload, nil)
				checkFixture(t, filepath.Base(file)+"/"+fx+"/"+kind, kind, payload)
			}
		}
	}
	for _, kind := range []string{"area", "device", "entity", "floor", "label", "issue"} {
		if counts[kind] == 0 {
			t.Errorf("no %s fixtures decoded", kind)
		}
	}
	t.Logf("decoded fixture registries: %v", counts)
}

func checkFixture(t *testing.T, name, kind string, payload []byte) {
	t.Helper()
	data, err := pyval.FromJSON(payload)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	r := New(core.New(core.Options{ConfigDir: t.TempDir()}), Options{Store: storage.Options{AfterFunc: noTimers}})
	var encode func() any
	switch kind {
	case "area":
		err, encode = r.Areas.decode(data), r.Areas.dataToSave
	case "floor":
		err, encode = r.Floors.decode(data), r.Floors.dataToSave
	case "label":
		err, encode = r.Labels.decode(data), r.Labels.dataToSave
	case "category":
		err, encode = r.Categories.decode(data), r.Categories.dataToSave
	case "issue":
		err, encode = r.Issues.decode(data), r.Issues.dataToSave
	case "device":
		var dropped bool
		dropped, err = r.Devices.decode(data)
		encode = r.Devices.dataToSave
		if dropped {
			t.Logf("%s: HA drops entries of this payload on load", name)
			return
		}
	case "entity":
		err, encode = r.Entities.decode(data), r.Entities.dataToSave
	default:
		t.Fatalf("%s: unknown registry kind", name)
	}
	if err != nil {
		t.Fatalf("%s: decode: %v", name, err)
	}
	want, _ := pyval.Orjson(data)
	encoded, err := storage.Encode("k", 1, 1, encode())
	if err != nil {
		t.Fatalf("%s: encode: %v", name, err)
	}
	reparsed, _, err := storage.Decode(encoded, "k", 1, 1)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := pyval.Orjson(reparsed)
	if !bytes.Equal(got, want) {
		t.Errorf("%s: re-encoded payload differs\n got: %s\nwant: %s", name, firstDiff(got, want), firstDiff(want, got))
	}
}
