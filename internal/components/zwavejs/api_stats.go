package zwavejs

import (
	"slices"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Statistics subscriptions of the zwave_js WebSocket API.

// rssiErrors are the RssiError values.
var rssiErrors = []int64{125, 126, 127}

// statNum is a statistics counter, 0 when missing (the DEFAULT_*_STATISTICS).
func statNum(s map[string]any, key string) any {
	if v, ok := s[key]; ok {
		return goToPyval(v)
	}
	return int64(0)
}

// controllerStatisticsDict is _get_controller_statistics_dict.
func controllerStatisticsDict(s map[string]any) *pyval.Dict {
	return pyval.DictOf(
		"messages_tx", statNum(s, "messagesTX"),
		"messages_rx", statNum(s, "messagesRX"),
		"messages_dropped_tx", statNum(s, "messagesDroppedTX"),
		"messages_dropped_rx", statNum(s, "messagesDroppedRX"),
		"nak", statNum(s, "NAK"),
		"can", statNum(s, "CAN"),
		"timeout_ack", statNum(s, "timeoutACK"),
		"timeout_response", statNum(s, "timeoutResponse"),
		"timeout_callback", statNum(s, "timeoutCallback"),
	)
}

func (z *ZWaveJS) wsSubscribeControllerStatistics(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	ctrl := rt.Driver().Controller
	id := msg.ID
	send := func(s map[string]any) {
		c.SendEvent(id, withEvent("statistics updated", withSource("controller", nil, controllerStatisticsDict(s))))
	}
	unsub := ctrl.On("statistics updated", func(ev client.Event) {
		s, _ := ev.Raw["statistics"].(map[string]any)
		send(s)
	})
	c.Subscribe(id, unsub)
	c.SendResult(id, nil)
	send(ctrl.StatisticsSnapshot())
	return nil
}

// withSource puts source (and node_id) before d's keys.
func withSource(source string, nodeID any, d *pyval.Dict) *pyval.Dict {
	out := pyval.DictOf("source", source)
	if nodeID != nil {
		_ = out.Set("node_id", nodeID)
	}
	for i := range d.Len() {
		k, v := d.At(i)
		_ = out.Set(k, v)
	}
	return out
}

// routeStatisticsDict is _get_route_statistics_dict: the route with its
// repeaters and failed hop as device ids, or None when a node or device is
// gone.
func (z *ZWaveJS) routeStatisticsDict(rt *EntryRuntime, r map[string]any) any {
	if r == nil {
		return nil
	}
	devices := func(v any) (any, bool) {
		ids, _ := v.([]any)
		if len(ids) == 0 {
			return goToPyval(v), true
		}
		l := pyval.NewList()
		for _, raw := range ids {
			n, _ := goToPyval(raw).(int64)
			node := rt.Driver().Controller.Node(int(n))
			if node == nil {
				return nil, false
			}
			dev := z.deviceIDForNode(rt, node)
			if dev == "" {
				return nil, false
			}
			l.Items = append(l.Items, dev)
		}
		return l, true
	}
	repeaters, ok := devices(r["repeaters"])
	if !ok {
		return nil
	}
	var failedBetween any
	if fb, present := r["routeFailedBetween"]; present && fb != nil {
		if failedBetween, ok = devices(fb); !ok {
			return nil
		}
	}
	repeaterRSSI := r["repeaterRSSI"]
	if repeaterRSSI == nil {
		repeaterRSSI = []any{}
	}
	return pyval.DictOf(
		"protocol_data_rate", goToPyval(r["protocolDataRate"]),
		"repeaters", repeaters,
		"rssi", goToPyval(r["rssi"]),
		"repeater_rssi", goToPyval(repeaterRSSI),
		"route_failed_between", failedBetween,
	)
}

// nodeStatisticsDict is _get_node_statistics_dict. ok is false when the
// rssi is an RssiError, which HA's NodeStatistics.rssi raises.
//
// shortcut: HA's raise ends the event (and, for the first message, errors
// the command after its result); here the message is just not sent.
func (z *ZWaveJS) nodeStatisticsDict(rt *EntryRuntime, s map[string]any) (*pyval.Dict, bool) {
	rssi := goToPyval(s["rssi"])
	if n, isInt := rssi.(int64); isInt && slices.Contains(rssiErrors, n) {
		return nil, false
	}
	route := func(k string) any {
		r, _ := s[k].(map[string]any)
		return z.routeStatisticsDict(rt, r)
	}
	return pyval.DictOf(
		"commands_tx", statNum(s, "commandsTX"),
		"commands_rx", statNum(s, "commandsRX"),
		"commands_dropped_tx", statNum(s, "commandsDroppedTX"),
		"commands_dropped_rx", statNum(s, "commandsDroppedRX"),
		"timeout_response", statNum(s, "timeoutResponse"),
		"rtt", goToPyval(s["rtt"]),
		"rssi", rssi,
		"lwr", route("lwr"),
		"nlwr", route("nlwr"),
	), true
}

func (z *ZWaveJS) wsSubscribeNodeStatistics(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	id := msg.ID
	send := func(s map[string]any) {
		if d, ok := z.nodeStatisticsDict(rt, s); ok {
			c.SendEvent(id, withEvent("statistics updated", withSource("node", int64(node.NodeID), d)))
		}
	}
	unsub := node.On("statistics updated", func(ev client.Event) {
		s, _ := ev.Raw["statistics"].(map[string]any)
		send(s)
	})
	c.Subscribe(id, unsub)
	c.SendResult(id, nil)
	send(node.StatisticsSnapshot())
	return nil
}
