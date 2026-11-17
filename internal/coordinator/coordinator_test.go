package coordinator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/storage"
)

var t0 = time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)

// logRec collects log records as "LEVEL message".
type logRec struct {
	mu   sync.Mutex
	recs []string
}

func (l *logRec) Enabled(context.Context, slog.Level) bool { return true }
func (l *logRec) Handle(_ context.Context, r slog.Record) error {
	if r.Level < slog.LevelInfo {
		return nil
	}
	l.mu.Lock()
	l.recs = append(l.recs, r.Level.String()+" "+r.Message)
	l.mu.Unlock()
	return nil
}
func (l *logRec) WithAttrs([]slog.Attr) slog.Handler { return l }
func (l *logRec) WithGroup(string) slog.Handler      { return l }

func (l *logRec) take() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.recs
	l.recs = nil
	return r
}

func newHass(t *testing.T) (*core.Hass, *core.ManualClock, *logRec) {
	t.Helper()
	clk := core.NewManualClock(t0)
	logs := &logRec{}
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clk, Timers: clk, Log: slog.New(logs)})
	h.Start()
	return h, clk, logs
}

// fetcher returns the results in order, then the last one forever.
type fetcher struct {
	mu      sync.Mutex
	calls   int
	results []error
}

func (f *fetcher) update(context.Context) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	err := f.results[min(f.calls, len(f.results))-1]
	return f.calls, err
}

func (f *fetcher) n() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls
}

func newCoord(h *core.Hass, f *fetcher, o Options[int]) *Coordinator[int] {
	o.Name = "test"
	o.Update = f.update
	c := New(h, o)
	c.microsecond = 100 * time.Millisecond
	return c
}

func TestPollingFollowsListeners(t *testing.T) {
	h, clk, _ := newHass(t)
	f := &fetcher{results: []error{nil}}
	c := newCoord(h, f, Options[int]{UpdateInterval: 10 * time.Second})
	clk.Advance(time.Minute)
	if f.n() != 0 {
		t.Fatalf("polled without listeners: %d", f.n())
	}
	notified := 0
	remove := c.AddListener(func() { notified++ }, "ctx")
	clk.Advance(10*time.Second + 100*time.Millisecond)
	if f.n() != 1 || notified != 1 {
		t.Fatalf("after first interval calls=%d notified=%d", f.n(), notified)
	}
	clk.Advance(10 * time.Second)
	if d, ok := c.Data(); !ok || d != 2 || notified != 2 {
		t.Fatalf("data %d %v notified %d", d, ok, notified)
	}
	if got := c.Contexts(); !slices.Equal(got, []any{"ctx"}) {
		t.Fatalf("contexts %v", got)
	}
	if c.LastUpdateSuccessTime() != clk.Now() {
		t.Fatalf("last success time %v", c.LastUpdateSuccessTime())
	}
	remove()
	clk.Advance(time.Minute)
	if f.n() != 2 {
		t.Fatalf("polled after last listener removed: %d", f.n())
	}
}

func TestFailuresLogOnceAndRetryAfter(t *testing.T) {
	h, clk, logs := newHass(t)
	retry := 3 * time.Second
	f := &fetcher{results: []error{
		&UpdateFailed{Msg: "boom"},
		&UpdateFailed{Msg: "boom again", RetryAfter: &retry},
		nil,
		&UpdateFailed{Msg: "gone", Unreachable: true},
		fmt.Errorf("wrapped: %w", context.DeadlineExceeded),
	}}
	c := newCoord(h, f, Options[int]{UpdateInterval: 10 * time.Second})
	notified := 0
	c.AddListener(func() { notified++ }, nil)
	ctx := context.Background()
	_ = c.Refresh(ctx) // fails: notified, logged
	_ = c.Refresh(ctx) // fails again: silent; next refresh after the retry delay
	if notified != 1 || c.LastUpdateSuccess() {
		t.Fatalf("notified %d success %v", notified, c.LastUpdateSuccess())
	}
	clk.Advance(retry + 100*time.Millisecond)
	if f.n() != 3 || !c.LastUpdateSuccess() || notified != 2 {
		t.Fatalf("after retry: calls %d success %v notified %d", f.n(), c.LastUpdateSuccess(), notified)
	}
	_ = c.Refresh(ctx)
	f.results = f.results[:4] // later calls repeat the unreachable failure
	_ = c.Refresh(ctx)
	want := []string{
		"ERROR Error fetching test data: boom",
		"INFO Fetching test data recovered",
		"INFO test is unavailable: gone",
	}
	if got := logs.take(); !slices.Equal(got, want) {
		t.Fatalf("logs\n got %q\nwant %q", got, want)
	}
	var uf *UpdateFailed
	if !errors.As(c.LastException(), &uf) || uf.Msg != "gone" {
		t.Fatalf("last exception %v", c.LastException())
	}
}

func TestTimeoutAndUnexpected(t *testing.T) {
	h, _, logs := newHass(t)
	f := &fetcher{results: []error{fmt.Errorf("wrapped: %w", context.DeadlineExceeded), nil, errors.New("kaput"), errors.New("kaput")}}
	c := newCoord(h, f, Options[int]{})
	ctx := context.Background()
	for range 4 {
		_ = c.Refresh(ctx)
	}
	want := []string{
		"ERROR Timeout fetching test data",
		"INFO Fetching test data recovered",
		"ERROR Unexpected error fetching test data",
		"ERROR Unexpected error fetching test data",
	}
	if got := logs.take(); !slices.Equal(got, want) {
		t.Fatalf("logs\n got %q\nwant %q", got, want)
	}
	if err := New(h, Options[int]{Name: "x"}).Refresh(ctx); !errors.Is(err, ErrNotImplemented) {
		t.Fatalf("no update method: %v", err)
	}
}

func TestRequestRefreshIsDebounced(t *testing.T) {
	h, clk, _ := newHass(t)
	f := &fetcher{results: []error{nil}}
	c := newCoord(h, f, Options[int]{})
	ctx := context.Background()
	_ = c.RequestRefresh(ctx)
	if f.n() != 1 {
		t.Fatalf("immediate call: %d", f.n())
	}
	_ = c.RequestRefresh(ctx)
	_ = c.RequestRefresh(ctx)
	clk.Advance(RequestRefreshDefaultCooldown - time.Millisecond)
	if f.n() != 1 {
		t.Fatalf("ran during cooldown: %d", f.n())
	}
	clk.Advance(time.Millisecond)
	if f.n() != 2 {
		t.Fatalf("folded calls at end of cooldown: %d", f.n())
	}
	clk.Advance(time.Minute)
	if f.n() != 2 {
		t.Fatalf("extra runs: %d", f.n())
	}
	_ = c.RequestRefresh(ctx)
	if f.n() != 3 {
		t.Fatalf("immediate after cooldown: %d", f.n())
	}
}

func TestSkipUnchanged(t *testing.T) {
	h, _, _ := newHass(t)
	c := New(h, Options[string]{Name: "s", SkipUnchanged: true, Update: func(context.Context) (string, error) { return "same", nil }})
	notified := 0
	c.AddListener(func() { notified++ }, nil)
	for range 3 {
		_ = c.Refresh(context.Background())
	}
	if notified != 1 {
		t.Fatalf("notified %d", notified)
	}
	c.SetUpdatedData("same")
	if notified != 2 {
		t.Fatalf("SetUpdatedData always notifies: %d", notified)
	}
}

func TestConfigEntryFirstRefresh(t *testing.T) {
	h, _, logs := newHass(t)
	ctx := context.Background()
	f := &fetcher{results: []error{nil}}
	var ce *core.ConfigEntryError
	if err := newCoord(h, f, Options[int]{}).ConfigEntryFirstRefresh(ctx); !errors.As(err, &ce) {
		t.Fatalf("without entry: %v", err)
	}
	entry := &registry.ConfigEntry{EntryID: "e1", Domain: "demo", Title: "Demo"}
	retry := 30 * time.Second
	f = &fetcher{results: []error{&UpdateFailed{Msg: "offline", RetryAfter: &retry, Translation: core.Translation{Domain: "demo", Key: "offline"}}}}
	err := newCoord(h, f, Options[int]{ConfigEntry: entry}).ConfigEntryFirstRefresh(ctx)
	var nr *core.ConfigEntryNotReady
	var uf *UpdateFailed
	if !errors.As(err, &nr) || nr.RetryAfter == nil || *nr.RetryAfter != retry || nr.Translation.Key != "offline" || !errors.As(err, &uf) {
		t.Fatalf("not ready: %#v", err)
	}
	if got := logs.take(); len(got) != 0 {
		t.Fatalf("first refresh logged %q", got)
	}
	auth := &core.ConfigEntryAuthFailed{Msg: "bad token"}
	c := newCoord(h, &fetcher{results: []error{nil}}, Options[int]{ConfigEntry: entry, Setup: func(context.Context) error { return auth }})
	if err := c.ConfigEntryFirstRefresh(ctx); err != auth {
		t.Fatalf("auth failure from setup: %v", err)
	}
	c = newCoord(h, &fetcher{results: []error{nil}}, Options[int]{ConfigEntry: entry})
	if err := c.ConfigEntryFirstRefresh(ctx); err != nil {
		t.Fatal(err)
	}
	if d, ok := c.Data(); !ok || d != 1 {
		t.Fatalf("data %d %v", d, ok)
	}
}

func TestShutdownAtStop(t *testing.T) {
	h, clk, _ := newHass(t)
	f := &fetcher{results: []error{nil}}
	c := newCoord(h, f, Options[int]{UpdateInterval: time.Second})
	if err := c.RegisterShutdown(); err != nil {
		t.Fatal(err)
	}
	c.AddListener(func() {}, nil)
	h.Stop(context.Background())
	clk.Advance(time.Minute)
	_ = c.RequestRefresh(context.Background())
	if f.n() != 0 {
		t.Fatalf("refreshed after shutdown: %d", f.n())
	}
}

type coordSensor struct {
	entity.Base
	Entity[int]
}

func (s *coordSensor) State() any {
	if d, ok := s.Coordinator.Data(); ok {
		return int64(d)
	}
	return nil
}

func TestCoordinatorEntity(t *testing.T) {
	h, _, _ := newHass(t)
	reg := registry.New(h, registry.Options{Store: storage.Options{AfterFunc: func(time.Duration, func()) func() bool { return func() bool { return true } }}})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	m := entity.NewManager(h, reg, entity.Options{Translator: func(string, string, string) map[string]string { return nil }})
	p := m.NewPlatform("sensor", "demo", entity.PlatformOptions{})
	f := &fetcher{results: []error{nil}}
	c := newCoord(h, f, Options[int]{UpdateInterval: time.Minute})
	ctx := context.Background()
	_ = c.Refresh(ctx)
	s := &coordSensor{}
	s.Attr.Name = entity.Str("Count")
	s.Init(s, c, "count")
	if s.ShouldPoll() {
		t.Fatal("coordinator entity polls")
	}
	if err := p.AddEntities(ctx, []entity.Entity{s}, false, nil); err != nil {
		t.Fatal(err)
	}
	state := func() string { return h.States.Get("sensor.count").State }
	if state() != "1" {
		t.Fatalf("initial state %s", state())
	}
	c.SetUpdatedData(5)
	if state() != "5" {
		t.Fatalf("pushed state %s", state())
	}
	c.SetUpdateError(errors.New("lost"))
	if state() != entity.StateUnavailable {
		t.Fatalf("after error %s", state())
	}
	if err := m.Entity("sensor.count").(entity.Updater).Update(ctx); err != nil {
		t.Fatal(err)
	}
	if state() != "2" {
		t.Fatalf("after update_entity %s", state())
	}
	p.RemoveEntity(ctx, "sensor.count")
	if len(c.Contexts()) != 0 {
		t.Fatalf("listener kept after removal: %v", c.Contexts())
	}
}
