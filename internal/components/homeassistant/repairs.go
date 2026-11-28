package homeassistant

import (
	"context"
	"strings"

	"github.com/gonzalop/hago/internal/components/repairs"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

// RegisterRepairs registers the homeassistant domain's repair fix flows
// (homeassistant/components/homeassistant/repairs.py): IntegrationNotFoundFlow
// and OrphanedConfigEntryFlow.
func RegisterRepairs(r *repairs.Repairs, issues *registry.IssueRegistry, entries *configentries.Manager) {
	if r == nil {
		return
	}
	r.RegisterHandler(Domain, func(f *flow.Flow, issueID string, data *pyval.Dict) (flow.Handler, error) {
		prefix, _, _ := strings.Cut(issueID, ".")
		switch prefix {
		case "integration_not_found":
			if data != nil {
				return integrationNotFoundFlow(f, issues, entries, data), nil
			}
		case "orphaned_ignored_entry":
			if data != nil {
				return orphanedConfigEntryFlow(f, issues, entries, data), nil
			}
		}
		return repairs.ConfirmRepairFlow(f, issues, Domain, issueID), nil
	})
}

func integrationNotFoundFlow(f *flow.Flow, issues *registry.IssueRegistry, entries *configentries.Manager, data *pyval.Dict) flow.Handler {
	domRaw, _ := data.GetStr("domain")
	dom := pyval.Str(domRaw)
	return flow.Steps{
		"init": func(_ *pyval.Dict) (*flow.Result, error) {
			return f.ShowMenu(flow.MenuOpts{
				StepID:       "init",
				Options:      []string{"confirm", "ignore"},
				Placeholders: data,
			}), nil
		},
		"confirm": func(_ *pyval.Dict) (*flow.Result, error) {
			if entries != nil {
				for _, e := range entries.Entries(dom, true, true) {
					if _, err := entries.Remove(context.Background(), e.EntryID); err != nil {
						return nil, err
					}
				}
			}
			return f.CreateEntry(flow.EntryOpts{Data: pyval.NewDict()}), nil
		},
		"ignore": func(_ *pyval.Dict) (*flow.Result, error) {
			if issues != nil {
				_, _ = issues.Ignore(Domain, "integration_not_found."+dom, true)
			}
			return f.Abort("issue_ignored", data, nil), nil
		},
	}
}

func orphanedConfigEntryFlow(f *flow.Flow, issues *registry.IssueRegistry, entries *configentries.Manager, data *pyval.Dict) flow.Handler {
	idRaw, _ := data.GetStr("entry_id")
	entryID := pyval.Str(idRaw)
	return flow.Steps{
		"init": func(_ *pyval.Dict) (*flow.Result, error) {
			return f.ShowMenu(flow.MenuOpts{
				StepID:       "init",
				Options:      []string{"confirm", "ignore"},
				Placeholders: data,
			}), nil
		},
		"confirm": func(_ *pyval.Dict) (*flow.Result, error) {
			if entries != nil && entries.Entry(entryID) != nil {
				if _, err := entries.Remove(context.Background(), entryID); err != nil {
					return nil, err
				}
			}
			return f.CreateEntry(flow.EntryOpts{Data: pyval.NewDict()}), nil
		},
		"ignore": func(_ *pyval.Dict) (*flow.Result, error) {
			if issues != nil {
				_, _ = issues.Ignore(Domain, "orphaned_ignored_entry."+entryID, true)
			}
			return f.Abort("issue_ignored", data, nil), nil
		},
	}
}
