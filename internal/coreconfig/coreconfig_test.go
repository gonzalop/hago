package coreconfig

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
	"github.com/gonzalop/hago/internal/units"
)

type goldenStep struct {
	Name   string          `json:"name"`
	Kwargs json.RawMessage `json:"kwargs"`
	Error  *string         `json:"error"`
	Events json.RawMessage `json:"events"`
	Stored *string         `json:"stored"`
	Issues json.RawMessage `json:"issues"`
	AsDict json.RawMessage `json:"as_dict"`
	// YAML and Customize are set on the async_process_ha_core_config
	// steps.
	YAML      json.RawMessage            `json:"yaml"`
	Customize map[string]json.RawMessage `json:"customize"`
}

// norm decodes JSON keeping numbers as written, so 0 and 0.0 differ.
func norm(t *testing.T, b []byte) any {
	t.Helper()
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		t.Fatalf("decoding %s: %v", b, err)
	}
	return v
}

func pyJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := pyval.Orjson(v)
	if err != nil {
		t.Fatal(err)
	}
	return norm(t, b)
}

func newHass(t *testing.T) (*core.Hass, *registry.Registries) {
	t.Helper()
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	reg := registry.New(h, registry.Options{HAVersion: compat.HAVersion})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	return h, reg
}

// TestGolden replays testdata/golden/core/config.json (tools/golden/run.sh
// core): the pinned core.config is loaded and updated step by step.
func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/core/config.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct{ Steps []goldenStep }
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	pinned, err := os.ReadFile("../../testdata/golden/storage/pinned/.storage/core.config")
	if err != nil {
		t.Fatal(err)
	}
	h, reg := newHass(t)
	h.Start()
	c := New(h, Options{Issues: reg.Issues})
	var events []*pyval.Dict
	if _, err := h.Bus.Listen(core.EventCoreConfigUpdate, func(e *core.Event) { events = append(events, e.Data) }, nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(h.ConfigDir, storage.Dir, StorageKey)
	for _, s := range g.Steps {
		events = nil
		var gotErr error
		switch {
		case s.Name == "load":
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, pinned, 0o600); err != nil {
				t.Fatal(err)
			}
			gotErr = c.Load()
		case s.YAML != nil:
			conf, err := pyval.FromJSON(s.YAML)
			if err != nil {
				t.Fatal(err)
			}
			gotErr = c.ProcessYAML(conf)
		case s.Kwargs != nil:
			kw, err := pyval.FromJSON(s.Kwargs)
			if err != nil {
				t.Fatal(err)
			}
			gotErr = c.Update(kw.(*pyval.Dict))
		}
		switch {
		case s.Error == nil && gotErr != nil:
			t.Errorf("%s: unexpected error %v", s.Name, gotErr)
		case s.Error != nil && (gotErr == nil || gotErr.Error() != *s.Error):
			t.Errorf("%s: error %v, want %q", s.Name, gotErr, *s.Error)
		}

		gotEvents := make([]any, len(events))
		for i, e := range events {
			gotEvents[i] = pyJSON(t, e)
		}
		if want := norm(t, s.Events); !reflect.DeepEqual(any(gotEvents), want) {
			t.Errorf("%s: events %v, want %v", s.Name, gotEvents, want)
		}

		stored, err := os.ReadFile(path)
		switch {
		case s.Stored == nil && err == nil:
			t.Errorf("%s: stored %s, want no file", s.Name, stored)
		case s.Stored != nil && string(stored) != *s.Stored:
			t.Errorf("%s: stored\n%s\nwant\n%s", s.Name, stored, *s.Stored)
		}

		var issues []any
		list := reg.Issues.List()
		sort.Slice(list, func(i, j int) bool { return list[i].IssueID < list[j].IssueID })
		for _, i := range list {
			if i.Domain != issueDomain {
				continue
			}
			var ph any
			if i.TranslationPlaceholders != nil {
				ph = i.TranslationPlaceholders
			}
			issues = append(issues, pyJSON(t, pyval.DictOf(
				"issue_id", i.IssueID, "is_fixable", *i.IsFixable, "learn_more_url", pyval.Ptr(i.LearnMoreURL),
				"severity", pyval.Ptr(i.Severity), "translation_key", pyval.Ptr(i.TranslationKey),
				"translation_placeholders", ph)))
		}
		if issues == nil {
			issues = []any{}
		}
		if want := norm(t, s.Issues); !reflect.DeepEqual(any(issues), want) {
			t.Errorf("%s: issues %v, want %v", s.Name, issues, want)
		}

		// The golden comes from the pinned dev checkout (2026.12.0.dev0);
		// hago reports the release it pins, compat.HAVersion.
		d := c.AsDict()
		if v, _ := d.GetStr("version"); v != compat.HAVersion {
			t.Errorf("%s: version %v", s.Name, v)
		}
		wantDict := norm(t, s.AsDict).(map[string]any)
		delete(wantDict, "version")
		for _, k := range []string{"version", "allowlist_external_dirs", "allowlist_external_urls", "whitelist_external_dirs",
			"components", "config_dir", "logging"} {
			d.Delete(k)
		}
		if got, want := pyJSON(t, d), any(wantDict); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: as_dict\n%v\nwant\n%v", s.Name, got, want)
		}
		for id, raw := range s.Customize {
			got := c.Customize(id)
			if got == nil {
				got = pyval.NewDict()
			}
			// Compare as Python would print them, so the key order counts.
			want, err := pyval.FromJSON(raw)
			if err != nil {
				t.Fatal(err)
			}
			if pyval.Repr(got) != pyval.Repr(want) {
				t.Errorf("%s: customize %s %s, want %s", s.Name, id, pyval.Repr(got), pyval.Repr(want))
			}
		}
	}
	if h.TimeZone().String() != c.TimeZone() || units.For(h) != c.Units() {
		t.Errorf("instance zone/units not synced: %v %v", h.TimeZone(), units.For(h).Name)
	}
}

func TestLoadOlderMinorMigrated(t *testing.T) {
	h, _ := newHass(t)
	path := filepath.Join(h.ConfigDir, storage.Dir, StorageKey)
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	_ = os.WriteFile(path, []byte(`{"version":1,"minor_version":1,"key":"core.config","data":{"latitude":1,"longitude":2,"elevation":3,"unit_system":"imperial","location_name":"Old","time_zone":"UTC","external_url":null,"internal_url":null,"currency":"USD","country":"US"}}`), 0o600)
	c := New(h, Options{})
	if err := c.Load(); err != nil {
		t.Fatalf("Load: %v", err)
	}
	if c.Units().Name != "us_customary" {
		t.Errorf("units = %q, want us_customary", c.Units().Name)
	}
	if c.Language() != "en" {
		t.Errorf("language = %q, want en", c.Language())
	}
	if c.radius != int64(DefaultRadius) {
		t.Errorf("radius = %v, want %d", c.radius, DefaultRadius)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := storage.Decode(raw, StorageKey, StorageVersion, StorageMinorVersion); err != nil {
		t.Fatalf("rewritten store should be at %d.%d: %v", StorageVersion, StorageMinorVersion, err)
	}
}

func TestInstanceIDLegacyMigration(t *testing.T) {
	h, _ := newHass(t)
	legacy := filepath.Join(h.ConfigDir, ".uuid")
	want := "0123456789abcdef0123456789abcdef"
	_ = os.WriteFile(legacy, []byte(`{"uuid":"`+want+`"}`), 0o600)
	got, err := InstanceID(h)
	if err != nil || got != want {
		t.Fatalf("InstanceID = %q, %v; want %q", got, err, want)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy .uuid should be removed, stat err = %v", err)
	}
}

func TestUnknownKeyword(t *testing.T) {
	h, _ := newHass(t)
	err := New(h, Options{}).Update(pyval.DictOf("bogus", int64(1)))
	if err == nil || err.Error() != "_async_update() got an unexpected keyword argument 'bogus'" {
		t.Fatal(err)
	}
}

func TestInstanceID(t *testing.T) {
	h, _ := newHass(t)
	id, err := InstanceID(h)
	if err != nil || len(id) != 32 || id[12] != '4' {
		t.Fatalf("%q %v", id, err)
	}
	again, err := InstanceID(h)
	if err != nil || again != id {
		t.Fatalf("second call %q %v, want %q", again, err, id)
	}
	b, _ := os.ReadFile(filepath.Join(h.ConfigDir, storage.Dir, InstanceIDKey))
	want := "{\n  \"version\": 1,\n  \"minor_version\": 1,\n  \"key\": \"core.uuid\",\n  \"data\": {\n    \"uuid\": \"" + id + "\"\n  }\n}"
	if string(b) != want {
		t.Fatalf("stored %s", b)
	}
}

func TestComponents(t *testing.T) {
	h, _ := newHass(t)
	c := New(h, Options{}).Components()
	c.Add("light")
	c.Add("hue.light")
	c.Add("hue.notabaseplatform")
	c.Add("mqtt")
	if got := c.List(); !reflect.DeepEqual(got, []string{"hue.light", "hue.notabaseplatform", "light", "mqtt"}) {
		t.Error(got)
	}
	if got := c.All(); !reflect.DeepEqual(got, []string{"hue", "light", "mqtt"}) {
		t.Error(got)
	}
	if err := c.Remove("hue.light"); err == nil {
		t.Error("removed a platform")
	}
	if err := c.Remove("mqtt"); err != nil || c.Has("mqtt") {
		t.Error(err)
	}
	if got := c.TopLevel(); !reflect.DeepEqual(got, []string{"light"}) {
		t.Error(got)
	}
}

// TestProcessYAMLAllowlists covers what the golden drops as machine
// dependent: allowlist_external_dirs (with media_dirs) and
// allowlist_external_urls, which reloads add to.
func TestProcessYAMLAllowlists(t *testing.T) {
	h, _ := newHass(t)
	c := New(h, Options{})
	extra, media := t.TempDir(), t.TempDir()
	conf := pyval.DictOf("allowlist_external_dirs", pyval.NewList(extra, extra), "media_dirs", pyval.DictOf("local", media),
		"allowlist_external_urls", "http://a.example.com")
	if err := c.ProcessYAML(conf); err != nil {
		t.Fatal(err)
	}
	if err := c.ProcessYAML(pyval.DictOf("whitelist_external_dirs", extra, "allowlist_external_urls", "http://b.example.com/")); err != nil {
		t.Fatal(err)
	}
	d := c.AsDict()
	dirs, _ := d.GetStr("allowlist_external_dirs")
	urls, _ := d.GetStr("allowlist_external_urls")
	media = c.Path("media")
	if isDockerEnv() {
		media = "/media"
	}
	if got, want := pyval.Repr(dirs), pyval.Repr(pyval.NewList(c.Path("www"), media, extra)); got != want {
		t.Errorf("dirs %s, want %s", got, want)
	}
	if got, want := pyval.Repr(urls), pyval.Repr(pyval.NewList("http://a.example.com/", "http://b.example.com/")); got != want {
		t.Errorf("urls %s, want %s", got, want)
	}
	if c.Source() != SourceDefault {
		t.Errorf("source %s", c.Source())
	}
}

func TestUpdateInvalidTimeZoneAtomic(t *testing.T) {
	h, _ := newHass(t)
	c := New(h, Options{})
	origName, _ := c.AsDict().GetStr("location_name")
	origTZ, _ := c.AsDict().GetStr("time_zone")

	err := c.Update(pyval.DictOf("location_name", "ShouldNotApply", "time_zone", "Not/A_Zone"))
	if err == nil {
		t.Fatal("expected error for invalid time_zone")
	}
	if got, _ := c.AsDict().GetStr("location_name"); got != origName {
		t.Fatalf("location_name mutated to %v on failed Update, want %v", got, origName)
	}
	if got, _ := c.AsDict().GetStr("time_zone"); got != origTZ {
		t.Fatalf("time_zone mutated to %v on failed Update, want %v", got, origTZ)
	}
}
