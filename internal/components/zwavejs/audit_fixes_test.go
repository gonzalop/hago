package zwavejs

import (
	"encoding/json"
	"testing"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
)

func TestLookupNestedStat(t *testing.T) {
	stats := map[string]any{
		"messagesTX": 42,
		"backgroundRSSI": map[string]any{
			"channel0": map[string]any{"average": -95},
		},
	}
	if got := lookupNestedStat(stats, "messagesTX"); got != 42 {
		t.Fatalf("messagesTX = %v, want 42", got)
	}
	if got := lookupNestedStat(stats, "backgroundRSSI.channel0.average"); got != -95 {
		t.Fatalf("nested = %v, want -95", got)
	}
	if got := lookupNestedStat(stats, "backgroundRSSI.missing.average"); got != nil {
		t.Fatalf("missing = %v, want nil", got)
	}
}

func TestConfigurableFanValueMappingReadsFreshValue(t *testing.T) {
	drv := client.NewDriver(client.ServerState{
		Controller: client.ControllerState{HomeID: 1, OwnNodeID: 1},
		Nodes: []client.NodeState{
			{
				NodeID: 2,
				Values: []client.ValueState{
					{
						Endpoint:     0,
						CommandClass: client.CCConfiguration,
						Property:     client.IntKey(1),
						Value:        float64(0),
					},
				},
			},
		},
	})
	node := drv.Controller.Node(2)
	valID := "2-112-0-1"
	tmpl := ConfigurableFanValueMappingDataTemplate{
		ConfigurationOption: ValueIDSpec{
			CommandClass: client.CCConfiguration,
			Property:     client.IntKey(1),
		},
		ConfigurationValueToFanValueMapping: map[int]FanValueMapping{
			0: {Speeds: [][2]int{{1, 50}, {51, 99}}},
			1: {Speeds: [][2]int{{1, 33}, {34, 66}, {67, 99}}},
		},
	}
	resolved, err := tmpl.ResolveData(node, nil)
	if err != nil {
		t.Fatal(err)
	}
	if m := tmpl.GetFanValueMapping(resolved); m == nil || len(m.Speeds) != 2 {
		t.Fatalf("initial mapping = %+v, want 2 speeds", m)
	}
	rawEv, err := json.Marshal(map[string]any{
		"source": "node",
		"event":  "value updated",
		"nodeId": 2,
		"args": map[string]any{
			"commandClass": client.CCConfiguration,
			"endpoint":     0,
			"property":     1,
			"newValue":     1,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := drv.ReceiveEvent(rawEv); err != nil {
		t.Fatal(err)
	}
	if v, ok := node.GetValue(valID); !ok || v.Value != float64(1) {
		t.Fatalf("node value not updated: %v %+v", ok, v)
	}
	if m := tmpl.GetFanValueMapping(resolved); m == nil || len(m.Speeds) != 3 {
		t.Fatalf("updated mapping = %+v, want 3 speeds", m)
	}
}
