package esphome

import (
	"context"
	"strings"

	"github.com/gonzalop/hago/internal/components/repairs"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
)

// RegisterRepairs registers the ESPHome domain's repair fix flows
// (homeassistant/components/esphome/repairs.py): DeviceConflictRepair.
func (e *ESPHome) RegisterRepairs(r *repairs.Repairs) {
	if r == nil {
		return
	}
	r.RegisterHandler(Domain, func(f *flow.Flow, issueID string, data *pyval.Dict) (flow.Handler, error) {
		if strings.HasPrefix(issueID, "device_conflict") && data != nil {
			return e.deviceConflictRepairFlow(f, data), nil
		}
		var issues = e.o.Registries.Issues
		return repairs.ConfirmRepairFlow(f, issues, Domain, issueID), nil
	})
}

func (e *ESPHome) deviceConflictRepairFlow(f *flow.Flow, data *pyval.Dict) flow.Handler {
	entryID := strFromDict(data, "entry_id")
	mac := strFromDict(data, "mac")
	storedMAC := strFromDict(data, "stored_mac")

	return flow.Steps{
		"init": func(_ *pyval.Dict) (*flow.Result, error) {
			return f.ShowMenu(flow.MenuOpts{
				StepID:  "init",
				Options: []string{"migrate", "manual"},
			}), nil
		},
		"migrate": func(input *pyval.Dict) (*flow.Result, error) {
			if input == nil {
				return f.ShowForm(flow.FormOpts{StepID: "migrate"}), nil
			}
			if err := e.replaceDevice(entryID, storedMAC, mac); err != nil {
				return nil, err
			}
			if e.o.ConfigEntries != nil {
				go func() {
					_, _ = e.o.ConfigEntries.Reload(context.Background(), entryID)
				}()
			}
			return f.CreateEntry(flow.EntryOpts{Data: pyval.NewDict()}), nil
		},
		"manual": func(input *pyval.Dict) (*flow.Result, error) {
			if input == nil {
				return f.ShowForm(flow.FormOpts{StepID: "manual"}), nil
			}
			if e.o.ConfigEntries != nil {
				go func() {
					_, _ = e.o.ConfigEntries.Reload(context.Background(), entryID)
				}()
			}
			return f.CreateEntry(flow.EntryOpts{Data: pyval.NewDict()}), nil
		},
	}
}
