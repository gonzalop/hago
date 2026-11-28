package zeroconf

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestDiscoveryKeyTupleAndGoodbyeDismissal(t *testing.T) {
	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	h.Start()
	t.Cleanup(func() { h.Stop(context.Background()) })
	entries := configentries.New(h, configentries.Options{})

	var capturedKey any
	entries.Register(&configentries.Integration{
		Domain: "testdom",
		Flow: &configentries.Flow{
			Version: 1,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return flow.Steps{
					Domain: func(_ *pyval.Dict) (*flow.Result, error) {
						if dk, ok := cf.Context().GetStr("discovery_key"); ok {
							if d, ok := dk.(*pyval.Dict); ok {
								capturedKey, _ = d.GetStr("key")
							}
						}
						return cf.ShowForm(flow.FormOpts{StepID: "confirm"}), nil
					},
					"confirm": func(_ *pyval.Dict) (*flow.Result, error) {
						return cf.ShowForm(flow.FormOpts{StepID: "confirm"}), nil
					},
				}
			},
		},
	})

	zc := Setup(Options{
		Hass:          h,
		ConfigEntries: entries,
		Offline:       true,
		Matchers: map[string][]Matcher{
			"_test._tcp.local.": {{Domain: "testdom"}},
		},
	})

	svcType := "_test._tcp.local."
	svcName := "mydev._test._tcp.local."
	zc.onServiceUpdate(ServiceInfo{
		Type: svcType,
		Name: svcName,
		Port: 80,
	})
	h.BlockTillDone()
	entries.Wait()

	wantKey := pyval.Tuple{svcType, svcName}
	if !pyval.Equal(capturedKey, wantKey) {
		t.Fatalf("discovery_key.key = %#v, want %#v", capturedKey, wantKey)
	}
	if got := entries.Flows().ProgressByHandler("testdom", true, nil); len(got) != 1 {
		t.Fatalf("expected 1 active flow before goodbye, got %d", len(got))
	}

	// Goodbye packet removes service and dismisses the discovery flow.
	zc.onServiceRemove(svcName)
	if got := entries.Flows().ProgressByHandler("testdom", true, nil); len(got) != 0 {
		t.Fatalf("expected 0 active flows after goodbye, got %d", len(got))
	}
}
