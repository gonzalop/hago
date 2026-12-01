package zwavejs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
)

const (
	connectTimeout     = 10 * time.Second
	driverReadyTimeout = 60 * time.Second
)

// EntryRuntime manages the live zwave-js-server connection, devices, and event
// listeners for a single zwave_js config entry.
type EntryRuntime struct {
	z      *ZWaveJS
	entry  *configentries.Entry
	client *client.Client
	driver *client.Driver

	// neighborsMu serializes network_neighbors reads (network_neighbors_lock).
	neighborsMu sync.Mutex

	cancel context.CancelFunc
	done   chan struct{}

	mu                    sync.Mutex
	unloading             bool
	unsubs                []func()
	nodeUnsubs            map[int][]func()
	watchedValueIDs       map[int]map[string]string // nodeID -> valueID -> platform
	platforms             map[string]*entity.Platform
	discoveredValueIDs    map[string]map[string]struct{} // deviceID -> set(valueID)
	endpointDevicesByNode map[int]map[string]*EndpointDeviceRef
	readyNodes            map[int]bool
	nextCallbackID        uint64
	nodeRemoveCbs         map[int]map[uint64]func()
	nodeReinterviewCbs    map[int]map[uint64]func()
	pollCallbacks         map[string]func(context.Context, bool)
}

// Client returns the underlying zwave-js-server WS client.
func (r *EntryRuntime) Client() *client.Client { return r.client }

// Driver returns the active Driver state model.
func (r *EntryRuntime) Driver() *client.Driver { return r.driver }

// WatchValueUpdates registers a value ID on a node to emit zwave_js_value_updated
// events when updated (used for assumed-state entities).
func (r *EntryRuntime) WatchValueUpdates(nodeID int, valueID, platform string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.watchedValueIDs[nodeID] == nil {
		r.watchedValueIDs[nodeID] = make(map[string]string)
	}
	r.watchedValueIDs[nodeID][valueID] = platform
}

func (z *ZWaveJS) setupEntry(ctx context.Context, entry *configentries.Entry) error {
	z.ensureSetup()
	wsURL := strFromDict(entry.Data(), ConfURL)
	if wsURL == "" {
		return &core.ConfigEntryNotReady{Msg: "Missing Z-Wave JS server URL"}
	}

	c := client.New(wsURL, client.Options{
		Logger: z.log,
	})

	connCtx, connCancel := context.WithTimeout(ctx, connectTimeout)
	err := c.Connect(connCtx)
	connCancel()
	if err != nil {
		if _, ok := errors.AsType[*client.InvalidServerVersionError](err); ok {
			return &core.ConfigEntryNotReady{Msg: fmt.Sprintf("Invalid server version: %v", err)}
		}
		return &core.ConfigEntryNotReady{Msg: fmt.Sprintf("Failed to connect: %v", err)}
	}

	startCtx, startCancel := context.WithTimeout(ctx, driverReadyTimeout)
	drv, err := c.StartListening(startCtx)
	startCancel()
	if err != nil {
		_ = c.Disconnect()
		return &core.ConfigEntryNotReady{Msg: fmt.Sprintf("Start listening failed: %v", err)}
	}
	if drv == nil {
		_ = c.Disconnect()
		return &core.ConfigEntryNotReady{Msg: "Driver is not initialized"}
	}

	runCtx, cancel := context.WithCancel(context.Background())
	rt := &EntryRuntime{
		z:                     z,
		entry:                 entry,
		client:                c,
		driver:                drv,
		cancel:                cancel,
		done:                  make(chan struct{}),
		nodeUnsubs:            make(map[int][]func()),
		watchedValueIDs:       make(map[int]map[string]string),
		platforms:             make(map[string]*entity.Platform),
		discoveredValueIDs:    make(map[string]map[string]struct{}),
		endpointDevicesByNode: make(map[int]map[string]*EndpointDeviceRef),
		readyNodes:            make(map[int]bool),
		nodeRemoveCbs:         make(map[int]map[uint64]func()),
		nodeReinterviewCbs:    make(map[int]map[uint64]func()),
		pollCallbacks:         make(map[string]func(context.Context, bool)),
	}

	z.mu.Lock()
	z.entries[entry.EntryID] = rt
	z.mu.Unlock()

	if z.o.ConfigEntries != nil {
		if err := z.o.ConfigEntries.ForwardSetups(ctx, entry, supportedPlatforms); err != nil {
			close(rt.done)
			_ = z.unloadEntry(ctx, entry)
			return &core.ConfigEntryNotReady{Msg: err.Error()}
		}
	}

	if err := rt.setupDriver(); err != nil {
		close(rt.done)
		_ = z.unloadEntry(ctx, entry)
		return &core.ConfigEntryNotReady{Msg: err.Error()}
	}
	// The data collection preference, when the user gave one.
	optedIn, _ := entry.Data().GetStr(confDataCollectionOptedIn)
	if err := rt.applyDataCollection(ctx, optedIn); err != nil {
		z.log.Warn("Failed to apply the Z-Wave JS data collection preference", "error", err)
	}

	go func() {
		defer close(rt.done)
		waitErr := c.Wait(runCtx)
		rt.onListenExit(waitErr)
	}()

	return nil
}

func (z *ZWaveJS) unloadEntry(ctx context.Context, entry *configentries.Entry) error {
	if z.o.ConfigEntries != nil {
		_ = z.o.ConfigEntries.UnloadPlatforms(ctx, entry, supportedPlatforms)
	}

	z.mu.Lock()
	rt := z.entries[entry.EntryID]
	delete(z.entries, entry.EntryID)
	z.mu.Unlock()

	if rt == nil {
		return nil
	}

	rt.mu.Lock()
	rt.unloading = true
	unsubs := rt.unsubs
	rt.unsubs = nil
	nodeUnsubs := rt.nodeUnsubs
	rt.nodeUnsubs = make(map[int][]func())
	rt.mu.Unlock()

	for _, unsub := range unsubs {
		unsub()
	}
	for _, list := range nodeUnsubs {
		for _, unsub := range list {
			unsub()
		}
	}

	rt.cancel()
	_ = rt.client.Disconnect()
	<-rt.done
	return nil
}

func (r *EntryRuntime) onListenExit(err error) {
	r.mu.Lock()
	unloading := r.unloading
	r.mu.Unlock()
	if unloading {
		return
	}
	if r.z.o.Hass != nil && r.z.o.Hass.State() == core.StateStopping {
		return
	}
	st, _ := r.entry.State()
	if st == configentries.SetupInProgress {
		return
	}
	if err != nil {
		r.z.log.Error("Z-Wave JS client listen failed; scheduling reload", "entry_id", r.entry.EntryID, "err", err)
	} else {
		r.z.log.Debug("Disconnected from Z-Wave JS server; scheduling reload", "entry_id", r.entry.EntryID)
	}
	if r.z.o.ConfigEntries != nil {
		_ = r.z.o.ConfigEntries.ScheduleReload(r.entry.EntryID)
	}
}

func (r *EntryRuntime) setupDriver() error {
	drv := r.driver
	ctrl := drv.Controller

	// Register the controller node first so child nodes can reference it via via_device_id.
	ownNode := ctrl.OwnNode()
	if ownNode != nil {
		r.onNodeAdded(ownNode)
	}

	for _, node := range ctrl.AllNodes() {
		if ownNode != nil && node.NodeID == ownNode.NodeID {
			continue
		}
		r.onNodeAdded(node)
	}

	r.addUnsub(drv.On("driver ready", func(_ client.Event) {
		if r.z.o.ConfigEntries != nil {
			_ = r.z.o.ConfigEntries.ScheduleReload(r.entry.EntryID)
		}
	}))

	r.addUnsub(ctrl.On("node added", func(ev client.Event) {
		if ev.Node != nil {
			r.adoptPreProvisionedDevice(ev.Node)
			r.onNodeAdded(ev.Node)
		}
	}))

	r.addUnsub(ctrl.On("node removed", func(ev client.Event) {
		r.onNodeRemoved(ev)
	}))

	if r.z.o.Hass != nil && r.z.o.Hass.Bus != nil {
		if unsubLog, err := r.z.o.Hass.Bus.Listen(core.EventLoggingChanged, func(*core.Event) {
			level := "info"
			if r.z.log != nil && r.z.log.Enabled(context.Background(), slog.LevelDebug) {
				level = "debug"
			}
			_ = r.client.UpdateLogConfig(bg(), map[string]any{"level": level})
		}, nil); err == nil {
			r.addUnsub(unsubLog)
		}
	}

	// Prune devices that are no longer known by the controller, unless connected to a
	// different controller (home_id mismatch).
	r.pruneStaleDevices()

	return nil
}

func (r *EntryRuntime) pruneStaleDevices() {
	if r.z.o.Registries == nil {
		return
	}
	homeID := r.driver.Controller.State.HomeID
	homeIDStr := strconv.FormatUint(uint64(homeID), 10)
	if entryUID, ok := r.entry.UniqueID().(string); ok && entryUID != "" && entryUID != homeIDStr {
		// Unknown controller connected; do not remove existing devices.
		return
	}

	devReg := r.z.o.Registries.Devices
	known := make(map[string]struct{})
	for _, node := range r.driver.Controller.AllNodes() {
		if dev := devReg.GetDeviceByIdentifier(GetDeviceIdentifier(homeID, node.NodeID), r.entry.EntryID); dev != nil {
			known[dev.ID] = struct{}{}
		}
	}
	if provEntries, err := r.client.GetProvisioningEntries(bg()); err == nil {
		for _, raw := range provEntries {
			if devID, _ := provisionedDeviceOf(raw); devID != "" {
				known[devID] = struct{}{}
			}
		}
	}
	for _, dev := range devReg.ForConfigEntry(r.entry.EntryID) {
		if _, ok := known[dev.ID]; !ok {
			_ = devReg.RemoveDevice(dev.ID)
		}
	}
}

func (r *EntryRuntime) addUnsub(fn func()) {
	r.mu.Lock()
	r.unsubs = append(r.unsubs, fn)
	r.mu.Unlock()
}

func (r *EntryRuntime) addNodeUnsub(nodeID int, fn func()) {
	r.mu.Lock()
	r.nodeUnsubs[nodeID] = append(r.nodeUnsubs[nodeID], fn)
	r.mu.Unlock()
}

func (r *EntryRuntime) clearNodeUnsubs(nodeID int) {
	r.mu.Lock()
	list := r.nodeUnsubs[nodeID]
	delete(r.nodeUnsubs, nodeID)
	delete(r.watchedValueIDs, nodeID)
	r.mu.Unlock()
	for _, unsub := range list {
		unsub()
	}
}

func (r *EntryRuntime) registerPlatform(domain string, p *entity.Platform) {
	r.mu.Lock()
	r.platforms[domain] = p
	r.mu.Unlock()
}

func (r *EntryRuntime) addEntities(domain string, entities []entity.Entity) {
	if len(entities) == 0 {
		return
	}
	r.mu.Lock()
	p := r.platforms[domain]
	unloading := r.unloading
	r.mu.Unlock()
	if p == nil || unloading {
		return
	}
	if err := p.AddEntities(context.Background(), entities, false, nil); err != nil {
		r.z.log.Error("Failed to add Z-Wave entities", "platform", domain, "err", err)
	}
}

func (r *EntryRuntime) onNodeRemove(nodeID int, fn func()) func() {
	r.mu.Lock()
	r.nextCallbackID++
	id := r.nextCallbackID
	if r.nodeRemoveCbs[nodeID] == nil {
		r.nodeRemoveCbs[nodeID] = make(map[uint64]func())
	}
	r.nodeRemoveCbs[nodeID][id] = fn
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.nodeRemoveCbs[nodeID], id)
		r.mu.Unlock()
	}
}

func (r *EntryRuntime) onNodeReinterview(nodeID int, fn func()) func() {
	r.mu.Lock()
	r.nextCallbackID++
	id := r.nextCallbackID
	if r.nodeReinterviewCbs[nodeID] == nil {
		r.nodeReinterviewCbs[nodeID] = make(map[uint64]func())
	}
	r.nodeReinterviewCbs[nodeID][id] = fn
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.nodeReinterviewCbs[nodeID], id)
		r.mu.Unlock()
	}
}

func (r *EntryRuntime) fireNodeRemove(nodeID int) {
	r.mu.Lock()
	cbs := make([]func(), 0, len(r.nodeRemoveCbs[nodeID]))
	for _, fn := range r.nodeRemoveCbs[nodeID] {
		cbs = append(cbs, fn)
	}
	delete(r.nodeRemoveCbs, nodeID)
	delete(r.nodeReinterviewCbs, nodeID)
	delete(r.readyNodes, nodeID)
	delete(r.endpointDevicesByNode, nodeID)
	r.mu.Unlock()
	for _, fn := range cbs {
		fn()
	}
}

func (r *EntryRuntime) fireNodeReinterview(nodeID int) {
	r.mu.Lock()
	cbs := make([]func(), 0, len(r.nodeReinterviewCbs[nodeID]))
	for _, fn := range r.nodeReinterviewCbs[nodeID] {
		cbs = append(cbs, fn)
	}
	r.mu.Unlock()
	for _, fn := range cbs {
		fn()
	}
}

func (r *EntryRuntime) registerPollCallback(uniqueID string, fn func(context.Context, bool)) func() {
	r.mu.Lock()
	r.pollCallbacks[uniqueID] = fn
	r.mu.Unlock()
	return func() {
		r.mu.Lock()
		delete(r.pollCallbacks, uniqueID)
		r.mu.Unlock()
	}
}

func (r *EntryRuntime) onNodeAdded(node *client.Node) {
	r.addNodeUnsub(node.NodeID, node.On("interview started", func(_ client.Event) {
		r.fireNodeReinterview(node.NodeID)
	}))
	r.addNodeUnsub(node.NodeID, node.On("ready", func(ev client.Event) {
		if ev.Node != nil {
			r.onNodeReady(ev.Node)
		}
	}))
	r.addNodeUnsub(node.NodeID, node.On("value added", func(ev client.Event) {
		if ev.Node != nil && ev.Value != nil {
			r.onValueAdded(ev.Node, ev.Value)
		}
	}))
	r.addNodeUnsub(node.NodeID, node.On("value notification", func(ev client.Event) {
		if ev.ValueNotification != nil {
			r.onValueNotification(ev.Node, ev.ValueNotification)
		}
	}))
	r.addNodeUnsub(node.NodeID, node.On("notification", func(ev client.Event) {
		if ev.Notification != nil {
			r.onNotification(ev.Node, ev.Notification)
		}
	}))
	r.addNodeUnsub(node.NodeID, node.On("value updated", func(ev client.Event) {
		if ev.Value != nil {
			r.onValueUpdated(ev.Node, ev.Value)
		}
	}))

	_, _ = r.registerNodeDevice(node)

	isController := r.driver.Controller.State.OwnNodeID == node.NodeID
	if isController {
		r.addEntities("sensor", []entity.Entity{newControllerStatusSensor(r, node)})
	} else {
		r.addEntities("sensor", []entity.Entity{newNodeStatusSensor(r, node)})
		r.addEntities("button", []entity.Entity{newNodePingButton(r, node)})
	}
	r.addEntities("sensor", newStatisticsSensors(r, node, isController))

	if _, ready := node.GetStatus(); ready {
		r.onNodeReady(node)
	}
}

func (r *EntryRuntime) onNodeReady(node *client.Node) {
	dev, _ := r.registerNodeDevice(node)
	deviceID := ""
	if dev != nil {
		deviceID = dev.ID
	} else {
		deviceID = fmt.Sprintf("node-%d", node.NodeID)
	}

	r.mu.Lock()
	delete(r.discoveredValueIDs, deviceID)
	r.readyNodes[node.NodeID] = true
	allDisc := DiscoverNodeValues(node, deviceID, r.discoveredValueIDs)
	r.mu.Unlock()

	var realInfos []*DiscoveryInfo
	for _, info := range allDisc {
		if !info.DiscoverySuppressed {
			realInfos = append(realInfos, info)
		}
	}

	epByVal := EndpointDevices(node, realInfos)
	r.mu.Lock()
	r.endpointDevicesByNode[node.NodeID] = epByVal
	r.mu.Unlock()

	for _, info := range realInfos {
		info.EndpointDevice = epByVal[info.PrimaryValue.ID]
		r.dispatchDiscoveryInfo(info)
	}

	if nodeSupportsFirmwareUpdate(r, node) {
		r.addEntities("update", []entity.Entity{newZWaveFirmwareUpdateEntity(r, node)})
	}
}

func (r *EntryRuntime) onValueAdded(node *client.Node, val *client.Value) {
	r.mu.Lock()
	ready := r.readyNodes[node.NodeID]
	r.mu.Unlock()
	if !ready {
		return
	}

	deviceID := r.deviceIDForNode(node.NodeID)
	if deviceID == "" {
		deviceID = fmt.Sprintf("node-%d", node.NodeID)
	}

	r.mu.Lock()
	infos := DiscoverSingleValue(val, node, deviceID, r.discoveredValueIDs)
	cached := r.endpointDevicesByNode[node.NodeID]
	r.mu.Unlock()

	for _, info := range infos {
		if info.DiscoverySuppressed {
			continue
		}
		info.EndpointDevice = EndpointDeviceForLateValue(node, cached, info.PrimaryValue)
		r.dispatchDiscoveryInfo(info)
	}
}

func (r *EntryRuntime) rediscoverValue(node *client.Node, val *client.Value) {
	if val == nil || node == nil {
		return
	}
	deviceID := r.deviceIDForNode(node.NodeID)
	if deviceID == "" {
		deviceID = fmt.Sprintf("node-%d", node.NodeID)
	}
	r.mu.Lock()
	if set := r.discoveredValueIDs[deviceID]; set != nil {
		delete(set, val.ID)
	}
	r.mu.Unlock()
	r.onValueAdded(node, val)
}

func (r *EntryRuntime) dispatchDiscoveryInfo(info *DiscoveryInfo) {
	if info.AssumedState {
		r.WatchValueUpdates(info.Node.NodeID, info.PrimaryValue.ID, info.Platform)
	}
	entities := buildEntitiesForPlatform(r, info)
	if len(entities) > 0 {
		r.addEntities(info.Platform, entities)
	}
}

func (r *EntryRuntime) onNodeRemoved(ev client.Event) {
	nodeID := ev.NodeID
	if nodeID == 0 && ev.Node != nil {
		nodeID = ev.Node.NodeID
	}
	if nodeID == 0 {
		return
	}

	r.fireNodeRemove(nodeID)

	reason, _ := ev.Raw["reason"].(string)
	if reason == "replaced" || reason == "proxy_replaced" {
		// Keep parent device so user customizations are preserved.
		r.clearNodeUnsubs(nodeID)
		return
	}

	r.clearNodeUnsubs(nodeID)
	if r.z.o.Registries == nil {
		return
	}
	devReg := r.z.o.Registries.Devices
	devID := GetDeviceIdentifier(r.driver.Controller.State.HomeID, nodeID)
	if dev := devReg.GetDeviceByIdentifier(devID, r.entry.EntryID); dev != nil {
		_ = devReg.RemoveDevice(dev.ID)
	}
}

func (r *EntryRuntime) registerNodeDevice(node *client.Node) (*registry.DeviceEntry, error) {
	if r.z.o.Registries == nil {
		return nil, nil
	}
	devReg := r.z.o.Registries.Devices
	homeID := r.driver.Controller.State.HomeID
	devID := GetDeviceIdentifier(homeID, node.NodeID)
	extID, hasExt := GetDeviceIdentifierExt(homeID, node)

	nodeIDDev := devReg.GetDeviceByIdentifier(devID, r.entry.EntryID)

	var viaDeviceID *string
	if own := r.driver.Controller.OwnNode(); own != nil && own.NodeID != node.NodeID {
		if ctrlDev := devReg.GetDeviceByIdentifier(GetDeviceIdentifier(homeID, own.NodeID), r.entry.EntryID); ctrlDev != nil {
			id := ctrlDev.ID
			viaDeviceID = &id
		}
	}

	identifiers := [][2]string{devID}
	if hasExt {
		// If an existing device has this node ID but a different hardware signature,
		// detach the node-ID identifier from it so the replacement node gets its own entry.
		if nodeIDDev != nil && len(nodeIDDev.Identifiers) == 2 && !hasIdentifier(nodeIDDev.Identifiers, extID) {
			remaining := removeIdentifier(nodeIDDev.Identifiers, devID)
			_, _ = devReg.UpdateDevice(nodeIDDev.ID, registry.DeviceUpdate{
				NewIdentifiers: registry.Set(remaining),
			})
			for _, child := range devReg.Children(nodeIDDev.ID) {
				_ = devReg.RemoveDevice(child.ID)
			}
		}
		// If an orphaned device already exists with this hardware signature, re-attach devID.
		if hwDev := devReg.GetDeviceByIdentifier(extID, r.entry.EntryID); hwDev != nil && len(hwDev.Identifiers) == 1 {
			merged := append(copyIdentifiers(hwDev.Identifiers), devID)
			_, _ = devReg.UpdateDevice(hwDev.ID, registry.DeviceUpdate{
				NewIdentifiers: registry.Set(merged),
			})
		}
		identifiers = append(identifiers, extID)
	}

	name := node.Name
	if name == "" && node.DeviceConfig != nil {
		name = node.DeviceConfig.Description
	}
	if name == "" {
		name = fmt.Sprintf("Node %d", node.NodeID)
	}

	info := registry.DeviceInfo{
		Identifiers: identifiers,
		Name:        registry.Str(name),
	}
	if node.FirmwareVersion != "" {
		info.SWVersion = registry.Str(node.FirmwareVersion)
	}
	if node.DeviceConfig != nil {
		if node.DeviceConfig.Label != "" {
			info.Model = registry.Str(node.DeviceConfig.Label)
		}
		if node.DeviceConfig.Manufacturer != "" {
			info.Manufacturer = registry.Str(node.DeviceConfig.Manufacturer)
		}
	}
	if node.Location != "" {
		info.SuggestedArea = registry.Str(node.Location)
	}
	if viaDeviceID != nil {
		info.ViaDeviceID = registry.Str(*viaDeviceID)
	}

	dev, err := devReg.GetOrCreate(r.entry.EntryID, info)
	if err == nil && dev != nil {
		r.z.deviceAdded.dispatch(dev)
	}
	return dev, err
}

func (r *EntryRuntime) onValueNotification(node *client.Node, vn *client.ValueNotificationEvent) {
	if r.z.o.Hass == nil || node == nil || vn == nil {
		return
	}
	devID := r.deviceIDForNode(node.NodeID)
	homeID := r.driver.Controller.State.HomeID

	rawVal := vn.Value
	val := rawVal
	label := ""

	// Look up value metadata on the node (zwave-js-server-python maps value_notification
	// states/label through the corresponding node value metadata when present).
	vid := client.ValueID{
		CommandClass: vn.CommandClass,
		Endpoint:     vn.Endpoint,
		Property:     vn.Property,
		PropertyKey:  vn.PropertyKey,
	}.StringForNode(node.NodeID)
	if v, ok := node.GetValue(vid); ok && v != nil {
		label = v.Metadata.Label
		if len(v.Metadata.States) > 0 {
			if mapped, ok := v.Metadata.States[fmt.Sprint(rawVal)]; ok {
				val = mapped
			}
		}
	}

	data := dictFromMap(map[string]any{
		AttrDomain:           Domain,
		AttrNodeID:           node.NodeID,
		AttrHomeID:           homeID,
		AttrHomeIDHex:        FormatHomeID(homeID),
		AttrEndpoint:         vn.Endpoint,
		AttrDeviceID:         devID,
		AttrCommandClass:     int(vn.CommandClass),
		AttrCommandClassName: vn.CommandClassName,
		AttrLabel:            label,
		AttrProperty:         valueKeyVal(vn.Property),
		AttrPropertyName:     vn.PropertyName,
		AttrPropertyKey:      valueKeyPtrVal(vn.PropertyKey),
		AttrPropertyKeyName:  vn.PropertyKeyName,
		AttrValue:            val,
		AttrValueRaw:         rawVal,
	})
	_ = r.z.o.Hass.Bus.Fire(EventValueNotification, data, core.OriginLocal, nil)
}

func (r *EntryRuntime) onNotification(node *client.Node, n *client.NotificationEvent) {
	if r.z.o.Hass == nil || node == nil || n == nil {
		return
	}
	devID := r.deviceIDForNode(node.NodeID)
	homeID := r.driver.Controller.State.HomeID

	fields := map[string]any{
		AttrDomain:       Domain,
		AttrNodeID:       node.NodeID,
		AttrHomeID:       homeID,
		AttrHomeIDHex:    FormatHomeID(homeID),
		AttrEndpoint:     n.Endpoint,
		AttrDeviceID:     devID,
		AttrCommandClass: int(n.CommandClass),
	}

	args := n.Args
	switch n.CommandClass {
	case client.CCBattery:
		fields[AttrCommandClassName] = "Battery"
		fields[AttrEventType] = args["eventType"]
		fields[AttrUrgency] = args["urgency"]
	case client.CCEntryControl:
		fields[AttrCommandClassName] = "Entry Control"
		fields[AttrEventType] = args["eventType"]
		fields[AttrEventTypeLabel] = args["eventTypeLabel"]
		fields[AttrDataType] = args["dataType"]
		fields[AttrDataTypeLabel] = args["dataTypeLabel"]
		fields[AttrEventData] = args["eventData"]
	case client.CCNotification:
		fields[AttrCommandClassName] = "Notification"
		fields[AttrLabel] = args["label"]
		fields[AttrType] = args["type"]
		fields[AttrEvent] = args["event"]
		fields[AttrEventLabel] = args["eventLabel"]
		fields[AttrParameters] = args["parameters"]
	case client.CCPowerlevel:
		fields[AttrCommandClassName] = "Powerlevel"
		fields[AttrTestNodeID] = args["testNodeId"]
		fields[AttrStatus] = args["status"]
		fields[AttrAcknowledgedFrames] = args["acknowledgedFrames"]
	case client.CCSwitchMultilevel:
		fields[AttrCommandClassName] = "Multilevel Switch"
		fields[AttrEventType] = args["eventType"]
		fields[AttrEventTypeLabel] = args["eventTypeLabel"]
		fields[AttrDirection] = args["direction"]
	default:
		r.z.log.Info("Unhandled Z-Wave notification command class", "cc", n.CommandClass, "node_id", node.NodeID)
		return
	}

	_ = r.z.o.Hass.Bus.Fire(EventNotification, dictFromMap(fields), core.OriginLocal, nil)
}

func (r *EntryRuntime) onValueUpdated(node *client.Node, v *client.Value) {
	if r.z.o.Hass == nil || node == nil || v == nil {
		return
	}
	r.mu.Lock()
	platform := ""
	if m := r.watchedValueIDs[node.NodeID]; m != nil {
		platform = m[v.ID]
	}
	r.mu.Unlock()
	if platform == "" {
		return
	}

	homeID := r.driver.Controller.State.HomeID
	var entityID any
	if r.z.o.Registries != nil {
		if eid := r.z.o.Registries.Entities.GetEntityID(platform, Domain, GetUniqueID(homeID, v.ID)); eid != "" {
			entityID = eid
		}
	}
	var deviceID any
	if devID := r.deviceIDForNode(node.NodeID); devID != "" {
		deviceID = devID
	}

	rawVal := v.Value
	val := rawVal
	if len(v.Metadata.States) > 0 {
		if mapped, ok := v.Metadata.States[fmt.Sprint(rawVal)]; ok {
			val = mapped
		}
	}

	data := dictFromMap(map[string]any{
		AttrNodeID:           node.NodeID,
		AttrHomeID:           homeID,
		AttrHomeIDHex:        FormatHomeID(homeID),
		AttrDeviceID:         deviceID,
		AttrEntityID:         entityID,
		AttrCommandClass:     int(v.CommandClass),
		AttrCommandClassName: v.CommandClassName,
		AttrEndpoint:         v.Endpoint,
		AttrProperty:         valueKeyVal(v.Property),
		AttrPropertyName:     v.PropertyName,
		AttrPropertyKey:      valueKeyPtrVal(v.PropertyKey),
		AttrPropertyKeyName:  v.PropertyKeyName,
		AttrValue:            val,
		AttrValueRaw:         rawVal,
	})
	_ = r.z.o.Hass.Bus.Fire(EventValueUpdated, data, core.OriginLocal, nil)
}

func (r *EntryRuntime) deviceIDForNode(nodeID int) string {
	if r.z.o.Registries == nil {
		return ""
	}
	dev := r.z.o.Registries.Devices.GetDeviceByIdentifier(
		GetDeviceIdentifier(r.driver.Controller.State.HomeID, nodeID),
		r.entry.EntryID,
	)
	if dev == nil {
		return ""
	}
	return dev.ID
}

func valueKeyVal(k client.ValueKey) any {
	if !k.Valid {
		return nil
	}
	if k.IsInt {
		return int64(k.Int)
	}
	return k.Str
}

func valueKeyPtrVal(k *client.ValueKey) any {
	if k == nil {
		return nil
	}
	return valueKeyVal(*k)
}

func dictFromMap(m map[string]any) *pyval.Dict {
	d := pyval.NewDict()
	for k, v := range m {
		_ = d.Set(k, toPyVal(v))
	}
	return d
}

func toPyVal(v any) any {
	switch x := v.(type) {
	case nil, bool, string, int64, float64, *pyval.Dict, *pyval.List:
		return x
	case int:
		return int64(x)
	case uint32:
		return int64(x)
	case uint64:
		return int64(x)
	case map[string]any:
		return dictFromMap(x)
	case []any:
		items := make([]any, len(x))
		for i, item := range x {
			items[i] = toPyVal(item)
		}
		return pyval.NewList(items...)
	default:
		return x
	}
}

func hasIdentifier(ids [][2]string, target [2]string) bool {
	return slices.Contains(ids, target)
}

func removeIdentifier(ids [][2]string, target [2]string) [][2]string {
	out := make([][2]string, 0, len(ids))
	for _, id := range ids {
		if id == target {
			continue
		}
		out = append(out, id)
	}
	return out
}

func copyIdentifiers(ids [][2]string) [][2]string {
	out := make([][2]string, len(ids))
	copy(out, ids)
	return out
}
