package configentries

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/storage"
)

type testDiscoveryFlow struct {
	cf *ConfigFlow
}

func (f *testDiscoveryFlow) Step(id string) flow.StepFunc {
	switch id {
	case "zeroconf":
		return f.stepZeroconf
	case "confirm":
		return f.stepConfirm
	case SourceUser:
		return f.stepUser
	}
	return nil
}

func (f *testDiscoveryFlow) stepZeroconf(_ *pyval.Dict) (*flow.Result, error) {
	uid := "dev-123"
	if _, err := f.cf.SetUniqueID(&uid, true); err != nil {
		return nil, err
	}
	if err := f.cf.AbortIfUniqueIDConfigured(nil, false); err != nil {
		return nil, err
	}
	return f.cf.ShowForm(flow.FormOpts{StepID: "confirm"}), nil
}

func (f *testDiscoveryFlow) stepConfirm(input *pyval.Dict) (*flow.Result, error) {
	if input == nil {
		return f.cf.ShowForm(flow.FormOpts{StepID: "confirm"}), nil
	}
	return f.cf.CreateEntry(ConfigEntryOpts{Title: "Test Device", Data: pyval.DictOf("host", "1.2.3.4")})
}

func (f *testDiscoveryFlow) stepUser(_ *pyval.Dict) (*flow.Result, error) {
	return f.cf.ShowForm(flow.FormOpts{StepID: SourceUser}), nil
}

func newTestDiscoveryManager(t *testing.T) (*core.Hass, *Manager) {
	t.Helper()
	clk := core.NewManualClock(time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC))
	h := core.New(core.Options{ConfigDir: t.TempDir(), Clock: clk, Timers: clk})
	m := New(h, Options{Store: storage.Options{
		AfterFunc: func(time.Duration, func()) func() bool { return func() bool { return true } },
	}})
	if err := m.Load(); err != nil {
		t.Fatal(err)
	}
	m.Register(&Integration{
		Domain: "testdom",
		Setup:  func(context.Context, *Entry) error { return nil },
		Flow: &Flow{
			New: func(cf *ConfigFlow) flow.Handler { return &testDiscoveryFlow{cf: cf} },
		},
	})
	return h, m
}

func TestDiscoveryEventsKeysAndDismissProtection(t *testing.T) {
	h, m := newTestDiscoveryManager(t)

	var discovered atomic.Int32
	if _, err := h.Bus.Listen(EventFlowDiscovered, func(*core.Event) {
		discovered.Add(1)
	}, nil); err != nil {
		t.Fatal(err)
	}

	// User flow does not fire EventFlowDiscovered.
	rUser, err := m.InitFlow("testdom", pyval.DictOf("source", SourceUser), nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := discovered.Load(); got != 0 {
		t.Fatalf("user flow fired %d discovery events, want 0", got)
	}
	_ = m.Flows().Abort(rUser.FlowID)

	// Zeroconf discovery flow fires EventFlowDiscovered and is dismissible until interacted with.
	dk1 := DiscoveryKey("zeroconf", "_test._tcp.local.", 1)
	r1, err := m.InitFlow("testdom", pyval.DictOf("source", "zeroconf", "discovery_key", dk1), pyval.DictOf("host", "1.2.3.4"))
	if err != nil {
		t.Fatal(err)
	}
	if r1.Type != flow.Form {
		t.Fatalf("r1.Type = %q, want form", r1.Type)
	}
	if got := discovered.Load(); got != 1 {
		t.Fatalf("discovered = %d, want 1", got)
	}

	// Dismissing non-matching flows keeps r1.
	m.DismissDiscoveryFlows(func(*flow.Flow) bool { return false })
	if len(m.Flows().Progress(false)) != 1 {
		t.Fatal("flow should still be in progress")
	}

	// Dismissing matching flow aborts r1.
	m.DismissDiscoveryFlows(func(f *flow.Flow) bool { return f.ID == r1.FlowID })
	if len(m.Flows().Progress(false)) != 0 {
		t.Fatal("flow should have been dismissed")
	}

	// Start another discovery flow, interact with it (input nil shows form again and sets dismiss_protected).
	r2, err := m.InitFlow("testdom", pyval.DictOf("source", "zeroconf", "discovery_key", dk1), pyval.DictOf("host", "1.2.3.4"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Flows().Configure(r2.FlowID, nil); err != nil {
		t.Fatal(err)
	}
	m.DismissDiscoveryFlows(func(*flow.Flow) bool { return true })
	if len(m.Flows().Progress(false)) != 1 {
		t.Fatal("dismiss-protected flow should not be aborted")
	}

	// Finish r2 to create the entry; discovery_keys must contain dk1.
	res, err := m.Flows().Configure(r2.FlowID, pyval.NewDict())
	if err != nil {
		t.Fatal(err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("res.Type = %q, want create_entry", res.Type)
	}
	entry := res.Value.(*Entry)
	if v, ok := entry.DiscoveryKeys().GetStr("zeroconf"); !ok || len(v.(*pyval.List).Items) != 1 {
		t.Fatalf("entry discovery_keys = %v, want 1 zeroconf key", entry.DiscoveryKeys())
	}

	// A new discovery flow with a new discovery_key aborts with already_configured and appends the key.
	dk2 := DiscoveryKey("zeroconf", "_other._tcp.local.", 1)
	r3, err := m.InitFlow("testdom", pyval.DictOf("source", "zeroconf", "discovery_key", dk2), pyval.DictOf("host", "1.2.3.4"))
	if err != nil {
		t.Fatal(err)
	}
	if r3.Type != flow.Abort || r3.Reason != "already_configured" {
		t.Fatalf("r3 = %+v, want abort already_configured", r3)
	}
	v, ok := entry.DiscoveryKeys().GetStr("zeroconf")
	if !ok {
		t.Fatal("missing zeroconf discovery_keys")
	}
	if got := len(v.(*pyval.List).Items); got != 2 {
		t.Fatalf("len(zeroconf discovery_keys) = %d, want 2", got)
	}

	// Re-running with duplicate dk2 does not duplicate.
	_, err = m.InitFlow("testdom", pyval.DictOf("source", "zeroconf", "discovery_key", dk2), pyval.DictOf("host", "1.2.3.4"))
	if err != nil {
		t.Fatal(err)
	}
	v, _ = entry.DiscoveryKeys().GetStr("zeroconf")
	if got := len(v.(*pyval.List).Items); got != 2 {
		t.Fatalf("duplicate key appended: len = %d, want 2", got)
	}
}
