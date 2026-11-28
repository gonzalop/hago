package esphome

import (
	"context"
	"io"
	"log/slog"
	"testing"

	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/repairs"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func TestMaybeStartReauth(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	entries := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	em := entity.NewManager(h, reg, entity.Options{})
	entries.Attach(configentries.Env{Registries: reg, Component: em.Component})

	esp := Register(Options{
		Hass:          h,
		ConfigEntries: entries,
		Registries:    reg,
		Entities:      em,
	})

	uid := "aa:bb:cc:dd:ee:ff"
	entry, err := entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Title:    "Node",
		Data:     pyval.DictOf(ConfHost, "127.0.0.1", ConfPort, int64(6053)),
		UniqueID: &uid,
	})
	if err != nil {
		t.Fatal(err)
	}
	mgr := newEntryManager(esp, entry, &RuntimeEntryData{})

	// Mismatched ReceivedMAC on InvalidPSKError must NOT trigger reauth.
	if mgr.maybeStartReauth(&api.InvalidPSKError{ReceivedMAC: "11:22:33:44:55:66"}) {
		t.Fatal("expected mismatched MAC InvalidPSKError not to start reauth")
	}

	// Matching ReceivedMAC on InvalidPSKError triggers reauth.
	if !mgr.maybeStartReauth(&api.InvalidPSKError{ReceivedMAC: "aa:bb:cc:dd:ee:ff"}) {
		t.Fatal("expected matching MAC InvalidPSKError to start reauth")
	}

	// ErrPlaintextDevice triggers reauth.
	if !mgr.maybeStartReauth(api.ErrPlaintextDevice) {
		t.Fatal("expected ErrPlaintextDevice to start reauth")
	}
}

func TestDeviceConflictRepairFlow(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	entries := configentries.New(h, configentries.Options{})
	reg := registry.New(h, registry.Options{ConfigEntries: entries})
	em := entity.NewManager(h, reg, entity.Options{})
	entries.Attach(configentries.Env{Registries: reg, Component: em.Component})

	esp := Register(Options{
		Hass:          h,
		ConfigEntries: entries,
		Registries:    reg,
		Entities:      em,
	})
	rep := repairs.Setup(repairs.Options{
		Hass:   h,
		Issues: reg.Issues,
	})
	esp.RegisterRepairs(rep)

	oldMAC := "aa:bb:cc:dd:ee:ff"
	newMAC := "11:22:33:44:55:66"
	uid := oldMAC
	entry, err := entries.Add(context.Background(), configentries.NewEntry{
		Domain:   Domain,
		Title:    "Conflict Node",
		Data:     pyval.DictOf(ConfHost, "127.0.0.1", ConfPort, int64(6053)),
		UniqueID: &uid,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Devices.GetOrCreate(entry.EntryID, registry.DeviceInfo{
		Connections: [][2]string{{"mac", oldMAC}},
	}); err != nil {
		t.Fatal(err)
	}

	issueID := "device_conflict-" + entry.EntryID
	_, err = reg.Issues.GetOrCreate(Domain, issueID, registry.IssueCreate{
		ConfigEntryID:  &entry.EntryID,
		IsFixable:      true,
		Severity:       "error",
		TranslationKey: "device_conflict",
		Data: pyval.DictOf(
			"entry_id", entry.EntryID,
			"mac", newMAC,
			"stored_mac", oldMAC,
		),
	})
	if err != nil {
		t.Fatal(err)
	}

	// Start repair flow -> menu with migrate/manual.
	res, err := rep.FlowManager().Init(Domain, pyval.DictOf("issue_id", issueID), nil)
	if err != nil {
		t.Fatalf("Init repair flow: %v", err)
	}
	if res.Type != flow.Menu || res.StepID != "init" {
		t.Fatalf("expected menu init, got type=%s step=%s", res.Type, res.StepID)
	}

	// Select migrate -> shows form.
	res, err = rep.FlowManager().Configure(res.FlowID, pyval.DictOf("next_step_id", "migrate"))
	if err != nil {
		t.Fatalf("select migrate: %v", err)
	}
	if res.Type != flow.Form || res.StepID != "migrate" {
		t.Fatalf("expected migrate form, got type=%s step=%s", res.Type, res.StepID)
	}

	// Confirm migrate -> replaces device MAC and creates entry.
	res, err = rep.FlowManager().Configure(res.FlowID, pyval.NewDict())
	if err != nil {
		t.Fatalf("confirm migrate: %v", err)
	}
	if res.Type != flow.CreateEntry {
		t.Fatalf("expected create_entry, got %s", res.Type)
	}
	if got := strAny(entry.UniqueID()); got != newMAC {
		t.Fatalf("entry UniqueID after migrate = %q, want %q", got, newMAC)
	}
	if dev := reg.Devices.GetDeviceByConnection([2]string{"mac", newMAC}, entry.EntryID); dev == nil {
		t.Fatal("expected device MAC updated to newMAC")
	}
}

func TestLogLevelAndANSIStrip(t *testing.T) {
	raw := "\x1b[0;32m[I][sensor:094]: 'Temp': Sending state 21.5\x1b[0m"
	if got := ansiEscapeRE.ReplaceAllString(raw, ""); got != "[I][sensor:094]: 'Temp': Sending state 21.5" {
		t.Fatalf("ansi strip got %q", got)
	}

	cases := []struct {
		lvl  slog.Level
		want pb.LogLevel
	}{
		{slog.LevelDebug, pb.LogLevel_LOG_LEVEL_DEBUG},
		{slog.LevelInfo, pb.LogLevel_LOG_LEVEL_INFO},
		{slog.LevelWarn, pb.LogLevel_LOG_LEVEL_WARN},
		{slog.LevelError, pb.LogLevel_LOG_LEVEL_ERROR},
	}
	for _, tc := range cases {
		l := slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{Level: tc.lvl}))
		if got := esphomeSubscribeLogLevel(l); got != tc.want {
			t.Fatalf("level %v: got %v, want %v", tc.lvl, got, tc.want)
		}
	}
	_ = context.Background()
}
