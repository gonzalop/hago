package homeassistant

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/components/repairs"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

func setupRepairsEnv(t *testing.T) (*repairs.Repairs, *registry.IssueRegistry, *configentries.Manager) {
	t.Helper()
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	reg := registry.New(h, registry.Options{})
	if err := reg.Load(); err != nil {
		t.Fatal(err)
	}
	entries := configentries.New(h, configentries.Options{})
	if err := entries.Load(); err != nil {
		t.Fatal(err)
	}
	rep := repairs.Setup(repairs.Options{Hass: h, Issues: reg.Issues})
	RegisterRepairs(rep, reg.Issues, entries)
	return rep, reg.Issues, entries
}

func TestIntegrationNotFoundRepairFlow(t *testing.T) {
	rep, issues, entries := setupRepairsEnv(t)

	// Add a config entry for a missing domain (ignored source so Setup doesn't run).
	e, err := entries.Add(context.Background(), configentries.NewEntry{
		Domain: "gone_dom",
		Title:  "Gone",
		Source: configentries.SourceIgnore,
	})
	if err != nil {
		t.Fatal(err)
	}
	issueID := "integration_not_found.gone_dom"
	data := pyval.DictOf("domain", "gone_dom")
	_, _ = issues.GetOrCreate(Domain, issueID, registry.IssueCreate{
		IsFixable: true,
		Data:      data,
	})

	// Test ignore branch first.
	res, err := rep.FlowManager().Init(Domain, pyval.DictOf("issue_id", issueID), nil)
	if err != nil || res.Type != flow.Menu {
		t.Fatalf("init = %v, %v; want menu", res, err)
	}
	res, err = rep.FlowManager().Configure(res.FlowID, pyval.DictOf("next_step_id", "ignore"))
	if err != nil || res.Type != flow.Abort || res.Reason != "issue_ignored" {
		t.Fatalf("ignore = %v, %v; want abort issue_ignored", res, err)
	}
	if is := issues.Get(Domain, issueID); is == nil || is.DismissedVersion == nil {
		t.Fatalf("expected issue to be ignored, got %#v", is)
	}

	// Test confirm branch removes the config entry and deletes the issue.
	res, err = rep.FlowManager().Init(Domain, pyval.DictOf("issue_id", issueID), nil)
	if err != nil || res.Type != flow.Menu {
		t.Fatalf("init 2 = %v, %v", res, err)
	}
	res, err = rep.FlowManager().Configure(res.FlowID, pyval.DictOf("next_step_id", "confirm"))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("confirm = %v, %v; want create_entry", res, err)
	}
	if entries.Entry(e.EntryID) != nil {
		t.Fatal("expected config entry to be removed")
	}
	if issues.Get(Domain, issueID) != nil {
		t.Fatal("expected issue to be deleted after confirm")
	}
}

func TestOrphanedConfigEntryRepairFlow(t *testing.T) {
	rep, issues, entries := setupRepairsEnv(t)

	e, err := entries.Add(context.Background(), configentries.NewEntry{
		Domain: "orphan_dom",
		Title:  "Orphan",
		Source: configentries.SourceIgnore,
	})
	if err != nil {
		t.Fatal(err)
	}
	issueID := "orphaned_ignored_entry." + e.EntryID
	data := pyval.DictOf("entry_id", e.EntryID, "title", "Orphan")
	_, _ = issues.GetOrCreate(Domain, issueID, registry.IssueCreate{
		IsFixable: true,
		Data:      data,
	})

	res, err := rep.FlowManager().Init(Domain, pyval.DictOf("issue_id", issueID), nil)
	if err != nil || res.Type != flow.Menu {
		t.Fatalf("init = %v, %v; want menu", res, err)
	}
	res, err = rep.FlowManager().Configure(res.FlowID, pyval.DictOf("next_step_id", "confirm"))
	if err != nil || res.Type != flow.CreateEntry {
		t.Fatalf("confirm = %v, %v; want create_entry", res, err)
	}
	if entries.Entry(e.EntryID) != nil {
		t.Fatal("expected orphaned config entry to be removed")
	}
	if issues.Get(Domain, issueID) != nil {
		t.Fatal("expected issue to be deleted after confirm")
	}
}
