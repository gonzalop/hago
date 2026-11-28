package ssdp

import (
	"context"
	"testing"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/pyval"
)

func TestMatchAllAndByeByeDismissal(t *testing.T) {
	info := ServiceInfo{
		SSDPST:       "urn:schemas-upnp-org:device:ZonePlayer:1",
		SSDPUDN:      "uuid:RINCON_123",
		SSDPUSN:      "uuid:RINCON_123::urn:schemas-upnp-org:device:ZonePlayer:1",
		SSDPLocation: "http://192.168.1.20:1400/xml/device_description.xml",
		UPnP: map[string]string{
			"manufacturer": "Sonos, Inc.",
		},
	}

	if !matchRule(map[string]string{"manufacturer": MatchAll}, info) {
		t.Fatal("expected MatchAll to match non-empty manufacturer")
	}
	if matchRule(map[string]string{"modelNumber": MatchAll}, info) {
		t.Fatal("expected MatchAll NOT to match missing modelNumber")
	}

	dir := t.TempDir()
	h := core.New(core.Options{ConfigDir: dir})
	h.Start()
	t.Cleanup(func() { h.Stop(context.Background()) })
	entries := configentries.New(h, configentries.Options{})
	entries.Register(&configentries.Integration{
		Domain: "sonos",
		Flow: &configentries.Flow{
			Version: 1,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return flow.Steps{
					Domain: func(_ *pyval.Dict) (*flow.Result, error) {
						return cf.ShowForm(flow.FormOpts{StepID: "confirm"}), nil
					},
					"confirm": func(_ *pyval.Dict) (*flow.Result, error) {
						return cf.ShowForm(flow.FormOpts{StepID: "confirm"}), nil
					},
				}
			},
		},
	})

	s := Setup(Options{
		Hass:          h,
		ConfigEntries: entries,
		Offline:       true,
		Matchers: map[string][]map[string]string{
			"sonos": {{"manufacturer": MatchAll}},
		},
	})

	s.onServiceChange(info, Alive)
	h.BlockTillDone()
	entries.Wait()
	if got := entries.Flows().ProgressByHandler("sonos", true, nil); len(got) != 1 {
		t.Fatalf("expected 1 active flow after Alive, got %d", len(got))
	}

	s.onServiceChange(info, ByeBye)
	if got := entries.Flows().ProgressByHandler("sonos", true, nil); len(got) != 0 {
		t.Fatalf("expected 0 active flows after ByeBye, got %d", len(got))
	}
}
