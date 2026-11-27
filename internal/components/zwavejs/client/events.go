package client

import (
	"encoding/json"
	"maps"
	"sync"
)

// Event represents a dispatched event from Driver, Controller, or Node.
type Event struct {
	Source            string
	Type              string
	NodeID            int
	Node              *Node
	Value             *Value
	Notification      *NotificationEvent
	ValueNotification *ValueNotificationEvent
	Args              map[string]any
	Raw               map[string]any
}

// EventHandler is invoked synchronously when an event fires.
type EventHandler func(Event)

type listenerEntry struct {
	id   uint64
	once bool
	fn   EventHandler
}

// EventEmitter provides thread-safe On/Once/Emit pub-sub.
type EventEmitter struct {
	mu        sync.Mutex
	nextID    uint64
	listeners map[string][]listenerEntry
}

func newEventEmitter() *EventEmitter {
	return &EventEmitter{
		listeners: make(map[string][]listenerEntry),
	}
}

// On subscribes fn to event and returns an unsubscribe function.
func (e *EventEmitter) On(event string, fn EventHandler) func() {
	return e.add(event, fn, false)
}

// Once subscribes fn for a single firing of event and returns an unsubscribe function.
func (e *EventEmitter) Once(event string, fn EventHandler) func() {
	return e.add(event, fn, true)
}

func (e *EventEmitter) add(event string, fn EventHandler, once bool) func() {
	e.mu.Lock()
	e.nextID++
	id := e.nextID
	e.listeners[event] = append(e.listeners[event], listenerEntry{id: id, once: once, fn: fn})
	e.mu.Unlock()

	return func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		list := e.listeners[event]
		for i, entry := range list {
			if entry.id == id {
				e.listeners[event] = append(list[:i], list[i+1:]...)
				break
			}
		}
	}
}

// Emit invokes all listeners registered for event.
func (e *EventEmitter) Emit(event string, payload Event) {
	e.mu.Lock()
	list := e.listeners[event]
	if len(list) == 0 {
		e.mu.Unlock()
		return
	}
	snapshot := make([]listenerEntry, len(list))
	copy(snapshot, list)

	// Remove once-listeners before invoking callbacks so re-entrant Emits don't double-fire.
	kept := list[:0]
	for _, entry := range list {
		if !entry.once {
			kept = append(kept, entry)
		}
	}
	if len(kept) == 0 {
		delete(e.listeners, event)
	} else {
		e.listeners[event] = kept
	}
	e.mu.Unlock()

	for _, entry := range snapshot {
		entry.fn(payload)
	}
}

type rawEventEnvelope struct {
	Source        string          `json:"source"`
	Event         string          `json:"event"`
	NodeID        int             `json:"nodeId"`
	EndpointIndex int             `json:"endpointIndex"`
	CCID          CommandClass    `json:"ccId"`
	Node          json.RawMessage `json:"node"`
	NodeState     json.RawMessage `json:"nodeState"`
	Args          json.RawMessage `json:"args"`
	Statistics    map[string]any  `json:"statistics"`
	StageName     string          `json:"stageName"`
}

type rawValueEventArgs struct {
	Endpoint         int            `json:"endpoint"`
	CommandClass     CommandClass   `json:"commandClass"`
	CommandClassName string         `json:"commandClassName"`
	Property         ValueKey       `json:"property"`
	PropertyName     string         `json:"propertyName"`
	PropertyKey      *ValueKey      `json:"propertyKey"`
	PropertyKeyName  string         `json:"propertyKeyName"`
	CCVersion        int            `json:"ccVersion"`
	Metadata         *ValueMetadata `json:"metadata"`
	NewValue         any            `json:"newValue"`
	PrevValue        any            `json:"prevValue"`
	Value            any            `json:"value"`
	HasNewValue      bool           `json:"-"`
}

func parseValueEventArgs(raw json.RawMessage) (rawValueEventArgs, map[string]any, error) {
	var args rawValueEventArgs
	if err := json.Unmarshal(raw, &args); err != nil {
		return args, nil, err
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err == nil {
		_, args.HasNewValue = m["newValue"]
	}
	return args, m, nil
}

// ReceiveEvent applies an incoming zwave-js-server event payload to the Driver
// state model in place and emits corresponding events on Driver, Controller, or Node.
func (d *Driver) ReceiveEvent(raw json.RawMessage) error {
	var env rawEventEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return err
	}
	var rawMap map[string]any
	_ = json.Unmarshal(raw, &rawMap)

	switch env.Source {
	case "driver":
		return d.handleDriverEvent(env, rawMap)
	case "controller":
		return d.handleControllerEvent(env, rawMap)
	case "node":
		return d.handleNodeEvent(env, rawMap)
	default:
		return nil
	}
}

func (d *Driver) handleDriverEvent(env rawEventEnvelope, rawMap map[string]any) error {
	ev := Event{
		Source: env.Source,
		Type:   env.Event,
		Raw:    rawMap,
	}
	switch env.Event {
	case "all nodes ready":
		d.mu.Lock()
		d.AllNodesReady = true
		d.mu.Unlock()
	case "log config updated":
		// handle_log_config_updated
		if raw, err := json.Marshal(rawMap["config"]); err == nil {
			var lc LogConfig
			if json.Unmarshal(raw, &lc) == nil {
				d.mu.Lock()
				d.Data.LogConfig = lc
				d.mu.Unlock()
			}
		}
	case "firmware update progress":
		p, _ := rawMap["progress"].(map[string]any)
		d.mu.Lock()
		d.FirmwareUpdateProgress = p
		d.mu.Unlock()
	case "firmware update finished":
		d.mu.Lock()
		d.FirmwareUpdateProgress = nil
		d.mu.Unlock()
	}
	d.events.Emit(env.Event, ev)
	return nil
}

func (d *Driver) handleControllerEvent(env rawEventEnvelope, rawMap map[string]any) error {
	ev := Event{
		Source: env.Source,
		Type:   env.Event,
		Raw:    rawMap,
	}
	switch env.Event {
	case "node added":
		if len(env.Node) > 0 {
			var ns NodeState
			if err := json.Unmarshal(env.Node, &ns); err != nil {
				return err
			}
			d.mu.Lock()
			node := newNode(d, ns)
			d.Controller.Nodes[ns.NodeID] = node
			d.mu.Unlock()
			ev.NodeID = ns.NodeID
			ev.Node = node
		}
	case "node removed":
		var nodeID int
		if len(env.Node) > 0 {
			var ns struct {
				NodeID int `json:"nodeId"`
			}
			if err := json.Unmarshal(env.Node, &ns); err == nil {
				nodeID = ns.NodeID
			}
		}
		if nodeID == 0 {
			nodeID = env.NodeID
		}
		d.mu.Lock()
		node := d.Controller.Nodes[nodeID]
		delete(d.Controller.Nodes, nodeID)
		d.mu.Unlock()
		ev.NodeID = nodeID
		ev.Node = node
	case "statistics updated":
		if env.Statistics != nil {
			d.mu.Lock()
			d.Controller.State.Statistics = maps.Clone(env.Statistics)
			d.mu.Unlock()
		}
	case "rebuild routes progress":
		p, _ := rawMap["progress"].(map[string]any)
		d.mu.Lock()
		d.Controller.RebuildRoutesProgress = rebuildRoutesStatus(p)
		d.Controller.State.IsRebuildingRoutes = true
		d.mu.Unlock()
	case "inclusion state changed":
		if s, ok := rawMap["state"].(float64); ok {
			d.mu.Lock()
			d.Controller.State.InclusionState = InclusionState(s)
			d.mu.Unlock()
		}
	case "rebuild routes done":
		d.mu.Lock()
		d.Controller.RebuildRoutesProgress = nil
		d.Controller.State.IsRebuildingRoutes = false
		d.mu.Unlock()
	}
	d.Controller.events.Emit(env.Event, ev)
	return nil
}

func (d *Driver) handleNodeEvent(env rawEventEnvelope, rawMap map[string]any) error {
	d.mu.RLock()
	node := d.Controller.Nodes[env.NodeID]
	d.mu.RUnlock()
	if node == nil {
		return nil
	}

	ev := Event{
		Source: env.Source,
		Type:   env.Event,
		NodeID: env.NodeID,
		Node:   node,
		Raw:    rawMap,
	}

	switch env.Event {
	case "ready":
		if len(env.NodeState) > 0 {
			var ns NodeState
			if err := json.Unmarshal(env.NodeState, &ns); err != nil {
				return err
			}
			if ns.NodeID == 0 {
				ns.NodeID = env.NodeID
			}
			ns.Ready = true
			d.mu.Lock()
			node.applyStateLocked(ns)
			d.mu.Unlock()
		} else {
			d.mu.Lock()
			node.Ready = true
			d.mu.Unlock()
		}

	case "alive":
		d.mu.Lock()
		node.Status = NodeStatusAlive
		d.mu.Unlock()

	case "dead":
		d.mu.Lock()
		node.Status = NodeStatusDead
		d.mu.Unlock()

	case "wake up":
		d.mu.Lock()
		node.Status = NodeStatusAwake
		d.mu.Unlock()

	case "sleep":
		d.mu.Lock()
		node.Status = NodeStatusAsleep
		d.mu.Unlock()

	case "interview stage completed":
		if env.StageName != "" {
			d.mu.Lock()
			node.InterviewStage = env.StageName
			d.mu.Unlock()
		}

	case "interview completed":
		d.mu.Lock()
		node.InterviewStage = "Complete"
		d.mu.Unlock()

	case "statistics updated":
		if env.Statistics != nil {
			d.mu.Lock()
			node.Statistics = maps.Clone(env.Statistics)
			d.mu.Unlock()
		}

	case "firmware update progress":
		p, _ := rawMap["progress"].(map[string]any)
		d.mu.Lock()
		node.FirmwareUpdateProgress = p
		d.mu.Unlock()

	case "firmware update finished":
		d.mu.Lock()
		node.FirmwareUpdateProgress = nil
		d.mu.Unlock()

	case "value added":
		args, argsMap, err := parseValueEventArgs(env.Args)
		if err != nil {
			return err
		}
		ev.Args = argsMap
		val := args.Value
		if args.HasNewValue {
			val = args.NewValue
		}
		var meta ValueMetadata
		if args.Metadata != nil {
			meta = args.Metadata.Clone()
		}
		vs := ValueState{
			Endpoint:         args.Endpoint,
			CommandClass:     args.CommandClass,
			CommandClassName: args.CommandClassName,
			Property:         args.Property,
			PropertyName:     args.PropertyName,
			PropertyKey:      args.PropertyKey,
			PropertyKeyName:  args.PropertyKeyName,
			CCVersion:        args.CCVersion,
			Metadata:         meta,
			Value:            val,
		}
		d.mu.Lock()
		v := valueFromState(env.NodeID, vs)
		node.Values[v.ID] = v
		ev.Value = v.Clone()
		d.mu.Unlock()

	case "value updated":
		args, argsMap, err := parseValueEventArgs(env.Args)
		if err != nil {
			return err
		}
		ev.Args = argsMap
		vid := ValueID{
			CommandClass: args.CommandClass,
			Endpoint:     args.Endpoint,
			Property:     args.Property,
			PropertyKey:  args.PropertyKey,
		}.StringForNode(env.NodeID)
		val := args.Value
		if args.HasNewValue {
			val = args.NewValue
		}
		d.mu.Lock()
		v, ok := node.Values[vid]
		if !ok {
			var meta ValueMetadata
			if args.Metadata != nil {
				meta = args.Metadata.Clone()
			}
			v = valueFromState(env.NodeID, ValueState{
				Endpoint:         args.Endpoint,
				CommandClass:     args.CommandClass,
				CommandClassName: args.CommandClassName,
				Property:         args.Property,
				PropertyName:     args.PropertyName,
				PropertyKey:      args.PropertyKey,
				PropertyKeyName:  args.PropertyKeyName,
				CCVersion:        args.CCVersion,
				Metadata:         meta,
				Value:            val,
			})
			v.PrevValue = args.PrevValue
			node.Values[vid] = v
		} else {
			if args.PrevValue != nil {
				v.PrevValue = args.PrevValue
			} else {
				v.PrevValue = v.Value
			}
			v.Value = val
		}
		ev.Value = v.Clone()
		d.mu.Unlock()

	case "value removed":
		args, argsMap, err := parseValueEventArgs(env.Args)
		if err != nil {
			return err
		}
		ev.Args = argsMap
		vid := ValueID{
			CommandClass: args.CommandClass,
			Endpoint:     args.Endpoint,
			Property:     args.Property,
			PropertyKey:  args.PropertyKey,
		}.StringForNode(env.NodeID)
		d.mu.Lock()
		if v, ok := node.Values[vid]; ok {
			ev.Value = v.Clone()
			delete(node.Values, vid)
		}
		d.mu.Unlock()

	case "metadata updated":
		args, argsMap, err := parseValueEventArgs(env.Args)
		if err != nil {
			return err
		}
		ev.Args = argsMap
		vid := ValueID{
			CommandClass: args.CommandClass,
			Endpoint:     args.Endpoint,
			Property:     args.Property,
			PropertyKey:  args.PropertyKey,
		}.StringForNode(env.NodeID)
		d.mu.Lock()
		v, ok := node.Values[vid]
		if ok && args.Metadata != nil {
			v.Metadata = args.Metadata.Clone()
			ev.Value = v.Clone()
		}
		d.mu.Unlock()

	case "notification":
		var argsMap map[string]any
		if len(env.Args) > 0 {
			_ = json.Unmarshal(env.Args, &argsMap)
		}
		ev.Args = argsMap
		ev.Notification = &NotificationEvent{
			NodeID:       env.NodeID,
			Endpoint:     env.EndpointIndex,
			CommandClass: env.CCID,
			Args:         argsMap,
		}

	case "value notification":
		var vn ValueNotificationEvent
		if len(env.Args) > 0 {
			if err := json.Unmarshal(env.Args, &vn); err != nil {
				return err
			}
		}
		vn.NodeID = env.NodeID
		var argsMap map[string]any
		if len(env.Args) > 0 {
			_ = json.Unmarshal(env.Args, &argsMap)
		}
		ev.Args = argsMap
		ev.ValueNotification = &vn

	default:
		if len(env.Args) > 0 {
			var argsMap map[string]any
			if err := json.Unmarshal(env.Args, &argsMap); err == nil {
				ev.Args = argsMap
			}
		}
	}

	node.events.Emit(env.Event, ev)
	return nil
}
