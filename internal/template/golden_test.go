package template

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"maps"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/dtutil"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/units"
)

var goldenFilter = flag.String("golden-show", "", "print failures of golden files whose name contains this")

var updateGolden = flag.Bool("update-golden", false, "record newly passing Home Assistant golden cases in the baseline")

const (
	goldenDir    = "../../testdata/golden/template"
	baselineFile = "../../testdata/golden/template/_hago_pass.txt"
)

type goldenFile struct {
	Source   string                     `json:"source"`
	Fixtures map[string]json.RawMessage `json:"fixtures"`
	Cases    []goldenCase               `json:"cases"`
}

type goldenCase struct {
	ID         string          `json:"id"`
	Op         string          `json:"op"`
	Template   string          `json:"template"`
	Variables  json.RawMessage `json:"variables"`
	Args       map[string]any  `json:"args"`
	Fixture    string          `json:"fixture"`
	Value      json.RawMessage `json:"value"`
	ErrorValue json.RawMessage `json:"error_value"`
	ValueJSON  json.RawMessage `json:"value_json"`
	Hints      []string        `json:"hints"`
	RenderInfo *goldenInfo     `json:"render_info"`
	Outcome    struct {
		Result     json.RawMessage `json:"result"`
		ResultType string          `json:"result_type"`
		Rendered   *string         `json:"rendered"`
		Valid      bool            `json:"valid"`
		Error      *struct {
			Class   string `json:"class"`
			Message string `json:"message"`
		} `json:"error"`
	} `json:"outcome"`
}

// goldenInfo is a recorded RenderInfo.
type goldenInfo struct {
	AllStates          bool     `json:"all_states"`
	AllStatesLifecycle bool     `json:"all_states_lifecycle"`
	Domains            []string `json:"domains"`
	DomainsLifecycle   []string `json:"domains_lifecycle"`
	Entities           []string `json:"entities"`
	RateLimit          *struct {
		V float64 `json:"v"`
	} `json:"rate_limit"`
	HasTime  bool `json:"has_time"`
	IsStatic bool `json:"is_static"`
}

// diff describes how info differs from the recording, "" when it matches.
func (g *goldenInfo) diff(info *RenderInfo) string {
	set := func(m map[string]bool) []string {
		out := slices.Sorted(maps.Keys(m))
		if out == nil {
			out = []string{}
		}
		return out
	}
	sorted := func(l []string) []string {
		out := slices.Sorted(slices.Values(l))
		if out == nil {
			out = []string{}
		}
		return out
	}
	var rate *float64
	if info.RateLimit != 0 {
		v := info.RateLimit.Seconds()
		rate = &v
	}
	var wantRate *float64
	if g.RateLimit != nil {
		wantRate = &g.RateLimit.V
	}
	got := fmt.Sprint(info.AllStates, info.AllStatesLifecycle, set(info.Domains), set(info.DomainsLifecycle),
		set(info.Entities), fmtRate(rate), info.HasTime, info.IsStatic)
	want := fmt.Sprint(g.AllStates, g.AllStatesLifecycle, sorted(g.Domains), sorted(g.DomainsLifecycle),
		sorted(g.Entities), fmtRate(wantRate), g.HasTime, g.IsStatic)
	if got != want {
		return "render info (all, all_lifecycle, domains, domains_lifecycle, entities, rate, time, static)\n   want " + want + "\n   got  " + got
	}
	return ""
}

func fmtRate(r *float64) string {
	if r == nil {
		return "None"
	}
	return strconv.FormatFloat(*r, 'g', -1, 64)
}

// errUnsupportedValue marks golden values the Go side cannot represent yet.
type errUnsupportedValue struct{ tag string }

func (e errUnsupportedValue) Error() string { return "unsupported value tag " + e.tag }

// decodeGoldenValue decodes the tagged value encoding of tools/golden.
func decodeGoldenValue(raw json.RawMessage) (any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	return decodeGoldenToken(dec)
}

func decodeGoldenToken(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Number:
		b, ok := new(big.Int).SetString(string(t), 10)
		if !ok {
			return nil, fmt.Errorf("untagged non-integer number %s", t)
		}
		if b.IsInt64() {
			return b.Int64(), nil
		}
		return b, nil
	case string, bool, nil:
		return t, nil
	case json.Delim:
		if t == '[' {
			l := &pyval.List{}
			for dec.More() {
				v, err := decodeGoldenToken(dec)
				if err != nil {
					return nil, err
				}
				l.Items = append(l.Items, v)
			}
			_, err := dec.Token()
			return l, err
		}
		// Object: collect raw members in order, then interpret.
		var keys []string
		var vals []json.RawMessage
		for dec.More() {
			kt, err := dec.Token()
			if err != nil {
				return nil, err
			}
			var v json.RawMessage
			if err := dec.Decode(&v); err != nil {
				return nil, err
			}
			keys = append(keys, kt.(string))
			vals = append(vals, v)
		}
		if _, err := dec.Token(); err != nil {
			return nil, err
		}
		if i := slices.Index(keys, "$t"); i >= 0 {
			return decodeTagged(keys, vals)
		}
		d := pyval.NewDict()
		for i, k := range keys {
			v, err := decodeGoldenValue(vals[i])
			if err != nil {
				return nil, err
			}
			_ = d.Set(k, v)
		}
		return d, nil
	}
	return nil, fmt.Errorf("unexpected token %v", tok)
}

func decodeTagged(keys []string, vals []json.RawMessage) (any, error) {
	field := func(name string) json.RawMessage {
		if i := slices.Index(keys, name); i >= 0 {
			return vals[i]
		}
		return nil
	}
	var tag string
	_ = json.Unmarshal(field("$t"), &tag)
	items := func() ([]any, error) {
		v, err := decodeGoldenValue(field("v"))
		if err != nil {
			return nil, err
		}
		l, ok := v.(*pyval.List)
		if !ok {
			return nil, fmt.Errorf("%s: v is not a list", tag)
		}
		return l.Items, nil
	}
	switch tag {
	case "float":
		var s string
		if json.Unmarshal(field("v"), &s) == nil {
			switch s {
			case "nan":
				return math.NaN(), nil
			case "inf":
				return math.Inf(1), nil
			case "-inf":
				return math.Inf(-1), nil
			}
		}
		return strconv.ParseFloat(string(field("v")), 64)
	case "int":
		var s string
		_ = json.Unmarshal(field("v"), &s)
		b, _ := new(big.Int).SetString(s, 10)
		return b, nil
	case "tuple":
		if field("class") != nil {
			return nil, errUnsupportedValue{"namedtuple"}
		}
		it, err := items()
		return pyval.Tuple(it), err
	case "set", "frozenset":
		it, err := items()
		if err != nil {
			return nil, err
		}
		return pyval.NewSet(it...)
	case "dict":
		it, err := items()
		if err != nil {
			return nil, err
		}
		d := pyval.NewDict()
		for _, pair := range it {
			p := pair.(*pyval.List).Items
			if err := d.Set(p[0], p[1]); err != nil {
				return nil, err
			}
		}
		return d, nil
	case "bytes":
		var s string
		_ = json.Unmarshal(field("v"), &s)
		b, err := base64.StdEncoding.DecodeString(s)
		return pyval.Bytes(b), err
	case "range":
		var start, stop, step int64
		_ = json.Unmarshal(field("start"), &start)
		_ = json.Unmarshal(field("stop"), &stop)
		_ = json.Unmarshal(field("step"), &step)
		return Range{start, stop, step}, nil
	case "enum":
		var kind string
		_ = json.Unmarshal(field("kind"), &kind)
		if kind != "StrEnum" && kind != "IntEnum" && kind != "IntFlag" {
			return nil, errUnsupportedValue{"enum " + kind}
		}
		// A StrEnum, IntEnum or IntFlag member equals its value; attributes keyed
		// by them are plain keys.
		return decodeGoldenValue(field("v"))
	case "str":
		var s string
		_ = json.Unmarshal(field("v"), &s)
		return s, nil
	case "datetime":
		var s string
		var tz *string
		_ = json.Unmarshal(field("v"), &s)
		_ = json.Unmarshal(field("tz"), &tz)
		dt, ok := dtutil.ParseDatetime(s)
		if !ok {
			return nil, fmt.Errorf("datetime %q", s)
		}
		z, err := goldenTZ(tz)
		if err != nil {
			return nil, err
		}
		return pyval.NewDateTime(dt.Wall(), z), nil
	case "date":
		var s string
		_ = json.Unmarshal(field("v"), &s)
		if d, ok := dtutil.ParseDate(s); ok {
			return d, nil
		}
		return nil, fmt.Errorf("date %q", s)
	case "timedelta":
		var d, sec, us int64
		_ = json.Unmarshal(field("days"), &d)
		_ = json.Unmarshal(field("seconds"), &sec)
		_ = json.Unmarshal(field("microseconds"), &us)
		return pyval.NewTimeDelta(d, sec, us), nil
	}
	return nil, errUnsupportedValue{tag}
}

// goldenTZ is the tzinfo named by tools/golden's tz_name: nil (naive),
// "UTC", "+HH:MM" or an IANA key.
func goldenTZ(name *string) (*pyval.TZInfo, error) {
	switch {
	case name == nil:
		return nil, nil
	case *name == "UTC":
		return pyval.UTC, nil
	case strings.HasPrefix(*name, "+") || strings.HasPrefix(*name, "-"):
		h, _ := strconv.Atoi((*name)[1:3])
		m, _ := strconv.Atoi((*name)[4:6])
		off := h*3600 + m*60
		if (*name)[0] == '-' {
			off = -off
		}
		return pyval.FixedTZ(off), nil
	}
	return pyval.ZoneInfo(*name)
}

// goldenFixture is the part of a recorded fixture the datetime functions
// see: the frozen clock and the default time zone.
type goldenFixture struct {
	Now             *string           `json:"now"`
	TimeFrozen      bool              `json:"time_frozen"`
	DefaultTimeZone string            `json:"default_time_zone"`
	Hass            bool              `json:"hass"`
	States          []json.RawMessage `json:"states"`
	Config          struct {
		Latitude       json.RawMessage   `json:"latitude"`
		Longitude      json.RawMessage   `json:"longitude"`
		UnitSystemName string            `json:"unit_system_name"`
		UnitSystem     map[string]string `json:"unit_system"`
	} `json:"config"`
	Registries    map[string]json.RawMessage `json:"registries"`
	EntitySources map[string]string          `json:"entity_sources"`
	// CustomTemplates are the HassLoader sources (custom_templates).
	CustomTemplates map[string]string `json:"custom_templates"`
}

// fixtureEntries are a fixture's config entries.
type fixtureEntries []ConfigEntry

func (f fixtureEntries) Get(id string) *registry.ConfigEntry {
	for _, c := range f {
		if c.EntryID == id {
			return &registry.ConfigEntry{EntryID: c.EntryID, Domain: c.Domain, Title: c.Title, DisabledBy: c.DisabledBy,
				PrefDisablePolling: c.PrefDisablePolling}
		}
	}
	return nil
}

// fixtureRegistries loads a fixture's registries from .storage files in a
// temporary directory, activating the issues the fixture marks active.
func fixtureRegistries(f *goldenFixture, entries fixtureEntries) (*registry.Registries, error) {
	dir, err := os.MkdirTemp("", "hago-golden-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	if err := os.Mkdir(filepath.Join(dir, ".storage"), 0o755); err != nil {
		return nil, err
	}
	keys := map[string]string{"area": registry.AreaStorageKey, "category": registry.CategoryStorageKey,
		"device": registry.DeviceStorageKey, "entity": registry.EntityStorageKey, "floor": registry.FloorStorageKey,
		"issue": registry.IssueStorageKey, "label": registry.LabelStorageKey}
	type issue struct {
		Domain        string  `json:"domain"`
		IssueID       string  `json:"issue_id"`
		ConfigEntryID *string `json:"config_entry_id"`
		Persistent    bool    `json:"is_persistent"`
		Active        bool    `json:"$active"`
	}
	var issues struct {
		Issues []issue `json:"issues"`
	}
	for name, data := range f.Registries {
		key, ok := keys[name]
		if !ok {
			continue
		}
		if name == "issue" {
			if err := json.Unmarshal(data, &issues); err != nil {
				return nil, err
			}
		}
		v := registry.StorageVersions[key]
		b, err := json.Marshal(map[string]any{"version": v[0], "minor_version": v[1], "key": key, "data": data})
		if err != nil {
			return nil, err
		}
		if err := os.WriteFile(filepath.Join(dir, ".storage", key), b, 0o600); err != nil {
			return nil, err
		}
	}
	h := core.New(core.Options{ConfigDir: dir})
	regs := registry.New(h, registry.Options{ReadOnly: true, ConfigEntries: entries})
	if err := regs.Load(); err != nil {
		return nil, err
	}
	for _, is := range issues.Issues {
		if is.Active && !is.Persistent {
			if _, err := regs.Issues.GetOrCreate(is.Domain, is.IssueID, registry.IssueCreate{ConfigEntryID: is.ConfigEntryID}); err != nil {
				return nil, err
			}
		}
	}
	return regs, nil
}

// fixtureStates is a state machine holding a fixture's states in order.
type fixtureStates []*core.State

func (f fixtureStates) Get(id string) *core.State {
	for _, s := range f {
		if s.EntityID == id || s.EntityID == strings.ToLower(id) {
			return s
		}
	}
	return nil
}

func (f fixtureStates) All(domains ...string) []*core.State {
	if len(domains) == 0 {
		return f
	}
	var out []*core.State
	for _, d := range domains {
		for _, s := range f {
			if s.Domain == strings.ToLower(d) {
				out = append(out, s)
			}
		}
	}
	return out
}

func (f fixtureStates) Count(domains ...string) int { return len(f.All(domains...)) }

// fixtureHass is the hass a fixture describes.
func fixtureHass(f *goldenFixture) (*Hass, error) {
	var states fixtureStates
	for _, raw := range f.States {
		v, err := decodeGoldenValue(raw)
		if err != nil {
			return nil, err
		}
		st, err := core.StateFromDict(v.(*pyval.Dict), time.Now())
		if err != nil {
			return nil, err
		}
		states = append(states, st)
	}
	num := func(raw json.RawMessage) float64 {
		v, _ := decodeGoldenValue(raw)
		x, _ := pyval.PyFloat(v)
		return x
	}
	lat, lon := num(f.Config.Latitude), num(f.Config.Longitude)
	u := f.Config.UnitSystem
	sys, err := units.NewSystem(f.Config.UnitSystemName, units.System{Length: u["length"],
		AccumulatedPrecipitation: u["accumulated_precipitation"], Area: u["area"], Mass: u["mass"],
		Pressure: u["pressure"], Temperature: u["temperature"], Volume: u["volume"], WindSpeed: u["wind_speed"]}, nil)
	if err != nil {
		return nil, err
	}
	var entries fixtureEntries
	if raw := f.Registries["config_entries"]; raw != nil {
		var list []struct {
			EntryID            string  `json:"entry_id"`
			Domain             string  `json:"domain"`
			Title              string  `json:"title"`
			State              string  `json:"$state"`
			Source             string  `json:"source"`
			DisabledBy         *string `json:"disabled_by"`
			PrefDisablePolling bool    `json:"pref_disable_polling"`
		}
		if err := json.Unmarshal(raw, &list); err != nil {
			return nil, err
		}
		for _, c := range list {
			entries = append(entries, ConfigEntry(c))
		}
	}
	regs, err := fixtureRegistries(f, entries)
	if err != nil {
		return nil, err
	}
	sources := slices.Sorted(maps.Keys(f.EntitySources))
	return &Hass{
		States:   states,
		Location: func() (float64, float64) { return lat, lon },
		Units:    func() *units.System { return sys },
		EntityOptions: func(id string) *pyval.Dict {
			if e := regs.Entities.Get(id); e != nil && e.EntityID == id {
				return e.Options
			}
			return nil
		},
		EntityDomain: func(id string) string { return f.EntitySources[id] },
		IntegrationEntities: func(domain string) []string {
			var out []string
			for _, id := range sources {
				if f.EntitySources[id] == domain {
					out = append(out, id)
				}
			}
			return out
		},
		Registries:    regs,
		ConfigEntries: func() []ConfigEntry { return entries },
	}, nil
}

// fixtureEnv returns a HA environment with the fixture's clock and zone.
func fixtureEnv(raw json.RawMessage) (*Env, error) {
	if raw == nil {
		return NewHAEnv(), nil
	}
	var f goldenFixture
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, err
	}
	env := NewHAEnv()
	if f.Hass {
		h, err := fixtureHass(&f)
		if err != nil {
			return nil, err
		}
		env = NewHassEnv(h)
		ct := &CustomTemplates{}
		ct.Set(f.CustomTemplates)
		env.Loader = ct.Get
	}
	if f.DefaultTimeZone != "" {
		z, err := pyval.ZoneInfo(f.DefaultTimeZone)
		if err != nil {
			return nil, err
		}
		env.Zone = func() *pyval.TZInfo { return z }
	}
	if f.TimeFrozen && f.Now != nil {
		now, ok := dtutil.ParseDatetime(*f.Now)
		if !ok {
			return nil, fmt.Errorf("fixture now %q", *f.Now)
		}
		t := now.Instant()
		env.Now = func() time.Time { return t }
	}
	return env, nil
}

// goldenOutcome runs one case and returns "" when it matches, else a
// description of the difference.
func runGoldenCase(env *Env, c *goldenCase) string {
	if c.Op == "ensure_valid" {
		_, err := env.Compile(c.Template)
		switch {
		case c.Outcome.Valid && err != nil:
			return fmt.Sprintf("want valid, got %v", AsError(err))
		case !c.Outcome.Valid && err == nil:
			return "want compile error " + c.Outcome.Error.Message + ", got valid"
		case err != nil && AsError(err).Error() != c.Outcome.Error.Message:
			return fmt.Sprintf("want %s\n   got %s", c.Outcome.Error.Message, AsError(err))
		}
		return ""
	}
	varsV, err := decodeGoldenValue(c.Variables)
	if err != nil {
		return "decode variables: " + err.Error()
	}
	vars := map[string]any{}
	if d, ok := varsV.(*pyval.Dict); ok {
		for i := range d.Len() {
			k, v := d.At(i)
			vars[k.(string)] = v
		}
	}
	parse, _ := c.Args["parse_result"].(bool)
	strict, _ := c.Args["strict"].(bool)
	limited, _ := c.Args["limited"].(bool)
	var result any
	var rendered string
	switch c.Op {
	case "render":
		result, rendered, err = env.RenderHA(c.Template, vars, RenderOptions{ParseResult: parse, Strict: strict, Limited: limited})
	case "render_to_info":
		var info *RenderInfo
		info, rendered = env.RenderToInfo(c.Template, vars, RenderOptions{ParseResult: true, Strict: strict})
		result, err = info.Result, info.Err
		if c.RenderInfo != nil {
			if d := c.RenderInfo.diff(info); d != "" {
				return d
			}
		}
	case "render_with_possible_json_value":
		result, rendered, err = renderWithPossibleJSON(env, c, parse)
	default:
		return "unsupported op " + c.Op
	}
	if e := c.Outcome.Error; e != nil {
		if err == nil {
			return fmt.Sprintf("want error %s\n   got %q", e.Message, rendered)
		}
		if got := AsError(err).Error(); got != e.Message {
			return fmt.Sprintf("want error %s\n   got error %s", e.Message, got)
		}
		return ""
	}
	if err != nil {
		want := ""
		if c.Outcome.Rendered != nil {
			want = *c.Outcome.Rendered
		}
		return fmt.Sprintf("want %q\n   got error %v", want, err)
	}
	if c.Outcome.Rendered != nil && c.Outcome.ResultType != "set" && rendered != *c.Outcome.Rendered {
		return fmt.Sprintf("want rendered %q\n   got rendered %q", *c.Outcome.Rendered, rendered)
	}
	want, err := decodeGoldenValue(c.Outcome.Result)
	if err != nil {
		return "decode result: " + err.Error()
	}
	if pyval.TypeName(result) != c.Outcome.ResultType || !pyval.Equal(result, want) {
		return fmt.Sprintf("want result %s (%s)\n   got result %s (%s)", pyval.Repr(want), c.Outcome.ResultType, pyval.Repr(result), pyval.TypeName(result))
	}
	return ""
}

func renderWithPossibleJSON(env *Env, c *goldenCase, parse bool) (any, string, error) {
	value, err := decodeGoldenValue(c.Value)
	if err != nil {
		return nil, "", err
	}
	vars := map[string]any{"value": value}
	if c.ValueJSON != nil {
		// The caller passed value_json; a sentinel means "not JSON".
		var probe struct {
			T string `json:"$t"`
		}
		_ = json.Unmarshal(c.ValueJSON, &probe)
		if probe.T != "sentinel" {
			if vars["value_json"], err = decodeGoldenValue(c.ValueJSON); err != nil {
				return nil, "", err
			}
		}
	} else if s, ok := value.(string); ok {
		if v, err := pyval.FromJSON([]byte(s)); err == nil {
			vars["value_json"] = v
		}
	}
	result, rendered, err := env.RenderHA(c.Template, vars, RenderOptions{ParseResult: parse})
	if err != nil {
		if c.ErrorValue != nil {
			ev, derr := decodeGoldenValue(c.ErrorValue)
			return ev, pyval.Str(ev), derr
		}
		return value, pyval.Str(value), nil
	}
	return result, rendered, nil
}

// TestHAGoldens replays templates recorded from Home Assistant's own test
// suite (tools/golden). It is a ratchet: every case listed in the baseline
// must keep passing; run with -update-golden to record new passes.
func TestHAGoldens(t *testing.T) {
	files, err := filepath.Glob(filepath.Join(goldenDir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Skip("no golden files")
	}
	baseline := map[string]bool{}
	if b, err := os.ReadFile(baselineFile); err == nil {
		for line := range strings.SplitSeq(string(b), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				baseline[line] = true
			}
		}
	}
	var passing []string
	perFile := map[string][2]int{}
	reasons := map[string]int{}
	for _, f := range files {
		if strings.HasPrefix(filepath.Base(f), "_") {
			continue
		}
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var gf goldenFile
		if err := json.Unmarshal(raw, &gf); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		name := strings.TrimSuffix(filepath.Base(f), ".json")
		envs := map[string]*Env{}
		for i := range gf.Cases {
			c := &gf.Cases[i]
			env := envs[c.Fixture]
			if env == nil {
				if env, err = fixtureEnv(gf.Fixtures[c.Fixture]); err != nil {
					t.Fatalf("%s fixture %s: %v", name, c.Fixture, err)
				}
				envs[c.Fixture] = env
			}
			key := name + ":" + c.ID
			diff := runGoldenCase(env, c)
			counts := perFile[name]
			counts[1]++
			if diff == "" {
				counts[0]++
				passing = append(passing, key)
			} else {
				reasons[firstLine(diff)]++
				if *goldenFilter != "" && strings.Contains(name, *goldenFilter) {
					t.Logf("%s\n  template: %s\n  %s", key, c.Template, diff)
				}
				if baseline[key] {
					t.Errorf("%s regressed: %s\n  template: %s\n  %s", key, c.Template, c.Template, diff)
				}
			}
			perFile[name] = counts
		}
	}
	names := make([]string, 0, len(perFile))
	total := [2]int{}
	for n, c := range perFile {
		names = append(names, n)
		total[0] += c[0]
		total[1] += c[1]
	}
	sort.Strings(names)
	for _, n := range names {
		t.Logf("%-32s %4d/%4d", n, perFile[n][0], perFile[n][1])
	}
	t.Logf("%-32s %4d/%4d", "TOTAL", total[0], total[1])
	if testing.Verbose() {
		type kv struct {
			k string
			v int
		}
		var top []kv
		for k, v := range reasons {
			top = append(top, kv{k, v})
		}
		sort.Slice(top, func(i, j int) bool { return top[i].v > top[j].v })
		for _, r := range top[:min(len(top), 40)] {
			t.Logf("%4d  %s", r.v, r.k)
		}
	}
	if *updateGolden {
		sort.Strings(passing)
		if err := os.WriteFile(baselineFile, []byte(strings.Join(passing, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(s, "\n")
	if len(s) > 110 {
		s = s[:110]
	}
	return s
}
