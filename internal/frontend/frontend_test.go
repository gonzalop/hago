package frontend

import (
	"bytes"
	"compress/gzip"
	"io/fs"
	"log/slog"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func gz(s string) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

func TestGzFS(t *testing.T) {
	g := gzFS{fstest.MapFS{
		"a.js.gz": {Data: gz("hello")},
		"b.png":   {Data: []byte("png")},
	}}
	for name, want := range map[string]string{"a.js": "hello", "b.png": "png"} {
		b, err := readFile(g, name)
		if err != nil || string(b) != want {
			t.Errorf("%s: %q %v", name, b, err)
		}
	}
	if st, err := fs.Stat(g, "a.js"); err != nil || st.Name() != "a.js" || st.IsDir() {
		t.Errorf("stat a.js: %v %v", st, err)
	}
	if _, err := fs.Stat(g, "a.js.gz"); err != nil {
		t.Errorf("the .gz sibling must stay visible: %v", err)
	}
	if _, err := g.Open("missing.js"); err == nil {
		t.Error("missing file opened")
	}
}

func TestManifestSorted(t *testing.T) {
	v, err := pyval.FromJSON(manifestJSON(defaultThemeColor))
	if err != nil {
		t.Fatal(err)
	}
	d := v.(*pyval.Dict)
	var prev string
	for _, k := range d.Keys() {
		if k.(string) < prev {
			t.Fatalf("keys not sorted: %q after %q", k, prev)
		}
		prev = k.(string)
	}
	if !strings.Contains(string(manifestJSON(defaultThemeColor)), `{"purpose":"maskable","sizes":"48x48","src":"/static/icons/maskable_icon-48x48.png","type":"image/png"}`) {
		t.Fatal("maskable icon")
	}
}

func TestTranslations(t *testing.T) {
	got := map[string]any{}
	for _, kv := range translations("light", "title") {
		got[kv[0].(string)] = kv[1]
	}
	if got["component.light.title"] != "Light" {
		t.Fatalf("title: %v", got)
	}
	n := 0
	for _, kv := range translations("light", "entity_component") {
		if !strings.HasPrefix(kv[0].(string), "component.light.entity_component.") {
			t.Fatalf("key %s", kv[0])
		}
		n++
	}
	if n == 0 {
		t.Fatal("no entity_component strings")
	}
}

func TestDataStore(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	s := newDataStore(h, "frontend.user_data_x", 0)
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	var all, one, other int
	s.subscribe(nil, func() { all++ })
	unsub := s.subscribe("a", func() { one++ })
	s.subscribe("b", func() { other++ })
	_ = s.set("a", int64(1))
	unsub()
	_ = s.set("a", int64(2))
	if all != 2 || one != 1 || other != 0 || s.get("a") != int64(2) {
		t.Fatalf("all %d one %d other %d value %v", all, one, other, s.get("a"))
	}
	s2 := newDataStore(h, "frontend.user_data_x", 0)
	if err := s2.load(); err != nil || s2.get("a") != int64(2) {
		t.Fatalf("not persisted: %v %v", s2.get("a"), err)
	}
}

func TestPanels(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	f, err := New(h)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.RegisterPanel(Panel{ComponentName: "config"}, false); err != nil {
		t.Fatal(err)
	}
	if err := f.RegisterPanel(Panel{ComponentName: "other", URLPath: "config"}, false); err == nil ||
		err.Error() != "Overwriting panel config owned by config" {
		t.Fatalf("duplicate: %v", err)
	}
	if !f.HasPanel("config") || f.HasPanel("x") {
		t.Fatal("HasPanel")
	}
	f.RemovePanel("config")
	if f.HasPanel("config") {
		t.Fatal("not removed")
	}
}

// The YAML options reach the index page and the manifest: extra URLs (in
// config order, once) and the default theme's color.
func TestYAMLOptions(t *testing.T) {
	h := core.New(core.Options{ConfigDir: t.TempDir(), Log: slog.New(slog.DiscardHandler)})
	f, err := New(h)
	if err != nil {
		t.Fatal(err)
	}
	conf := pyval.DictOf("extra_module_url", pyval.NewList("/a.js", "/b.js", "/a.js"),
		"extra_js_url_es5", pyval.NewList("/c.js"), "development_repo", "/repo")
	if dir := f.applyYAML(conf, ""); dir != "/repo/hass_frontend" {
		t.Fatalf("dir %q", dir)
	}
	if err := f.setupThemes(pyval.DictOf(
		"plain", pyval.DictOf("primary-color", "#111111"),
		"header", pyval.DictOf("primary-color", "#111111", "app-header-background-color", "#222222"))); err != nil {
		t.Fatal(err)
	}
	f.fsys = fstest.MapFS{"index.html": {Data: []byte(
		"{{ theme_color }}|{% for u in extra_modules %}{{ u }},{% endfor %}|{% for u in extra_js_es5 %}{{ u }},{% endfor %}")}}
	index := func() string {
		b, err := f.renderIndex()
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := index(); got != "#2980b9|/a.js,/b.js,|/c.js," {
		t.Fatalf("index %q", got)
	}
	for name, color := range map[string]string{"plain": "#111111", "header": "#222222", DefaultTheme: defaultThemeColor} {
		f.setTheme(pyval.DictOf("name", name))
		if got := index(); !strings.HasPrefix(got, color+"|") {
			t.Errorf("%s: index %q", name, got)
		}
		if !strings.Contains(string(f.manifest()), `"theme_color":"`+color+`"`) {
			t.Errorf("%s: manifest %s", name, f.manifest())
		}
	}
}
