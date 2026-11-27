package zwavejs

import (
	"slices"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Inclusion and exclusion commands of HA's zwave_js WebSocket API
// (api.py): add_node with its S2 grant and DSK steps, stop_inclusion,
// remove_node, stop_exclusion, subscribe_s2_inclusion and
// subscribe_new_devices.

// Enum values (zwave_js_server.const).
const (
	inclusionStrategyDefault    = 0
	inclusionStrategySecurityS2 = 4
	qrCodeVersionSmartStart     = 1
)

var (
	// securityClassEnum is probatio.Coerce(SecurityClass).
	securityClassEnum = intEnum("SecurityClass", -1, 0, 1, 2, 7)
	// securityClassList is probatio.All(EnsureList(), [Coerce(SecurityClass)]).
	securityClassList = schema.All(schema.EnsureList, schema.ListOf(securityClassEnum))
	// provisioningStatusEnum is probatio.Coerce(ProvisioningEntryStatus).
	provisioningStatusEnum = intEnum("ProvisioningEntryStatus", 0, 1)
	// protocolsEnum is probatio.Coerce(Protocols).
	protocolsEnum = intEnum("Protocols", 0, 1)
)

// plannedProvisioningEntrySchema is PLANNED_PROVISIONING_ENTRY_SCHEMA,
// converted to the ProvisioningEntry's to_dict.
var plannedProvisioningEntrySchema = schema.All(
	schema.NewDict(schema.AllowExtra,
		schema.F(schema.Required("dsk"), schema.Str),
		schema.F(schema.Required("securityClasses"), securityClassList),
		schema.F(schema.Default("status", int64(0)), provisioningStatusEnum),
		schema.F(schema.Optional("requestedSecurityClasses"), securityClassList),
	).Validate,
	func(v any) (any, error) { return provisioningEntry(v.(*pyval.Dict)), nil },
)

// qrProvisioningInformationSchema is QR_PROVISIONING_INFORMATION_SCHEMA,
// converted to the QRProvisioningInformation's to_dict.
var qrProvisioningInformationSchema = schema.All(
	schema.NewDict(schema.AllowExtra,
		schema.F(schema.Required("version"), intEnum("QRCodeVersion", 0, 1)),
		schema.F(schema.Required("securityClasses"), securityClassList),
		schema.F(schema.Required("dsk"), schema.Str),
		schema.F(schema.Required("genericDeviceClass"), schema.Int),
		schema.F(schema.Required("specificDeviceClass"), schema.Int),
		schema.F(schema.Required("installerIconType"), schema.Int),
		schema.F(schema.Required("manufacturerId"), schema.Int),
		schema.F(schema.Required("productType"), schema.Int),
		schema.F(schema.Required("productId"), schema.Int),
		schema.F(schema.Required("applicationVersion"), schema.Str),
		schema.F(schema.Optional("maxInclusionRequestInterval"), schema.Any(schema.Int, schema.Literal(nil))),
		schema.F(schema.Optional("uuid"), schema.Any(schema.Str, schema.Literal(nil))),
		schema.F(schema.Optional("supportedProtocols"), schema.All(schema.EnsureList, schema.ListOf(protocolsEnum))),
		schema.F(schema.Default("status", int64(0)), provisioningStatusEnum),
		schema.F(schema.Optional("requestedSecurityClasses"), securityClassList),
	).Validate,
	func(v any) (any, error) { return qrInformation(v.(*pyval.Dict)), nil },
)

// qrCodeStringSchema is QR_CODE_STRING_SCHEMA.
var qrCodeStringSchema = schema.All(schema.Str, schema.Length(minimumQRStringLength, -1))

// inclusionStrategyField is add_node's INCLUSION_STRATEGY: any strategy
// but SmartStart.
var inclusionStrategyField = schema.F(schema.Default("inclusion_strategy", int64(inclusionStrategyDefault)),
	schema.All(schema.CoerceInt, schema.In(int64(0), int64(2), int64(3), int64(4))))

// provisioningFields are the exclusive "options" of add_node.
var provisioningFields = []schema.Field{
	schema.F(schema.Exclusive("planned_provisioning_entry", "options"), plannedProvisioningEntrySchema),
	schema.F(schema.Exclusive("qr_provisioning_information", "options"), qrProvisioningInformationSchema),
	schema.F(schema.Exclusive("qr_code_string", "options"), qrCodeStringSchema),
}

func (z *ZWaveJS) registerInclusionWS(reg func(typ string, admin bool, h wsapi.Handler, fields ...schema.Field)) {
	addNode := append([]schema.Field{entryIDField, inclusionStrategyField,
		schema.F(schema.Optional("force_security"), schema.Bool)}, provisioningFields...)
	addNode = append(addNode, schema.F(schema.Exclusive("dsk", "options"), schema.Str))
	reg("zwave_js/add_node", true, z.wsAddNode, addNode...)
	reg("zwave_js/cancel_secure_bootstrap_s2", true, z.wsCancelSecureBootstrapS2, entryIDField)
	reg("zwave_js/subscribe_s2_inclusion", true, z.wsSubscribeS2Inclusion, entryIDField)
	reg("zwave_js/grant_security_classes", true, z.wsGrantSecurityClasses, entryIDField,
		schema.F(schema.Required("securityClasses"), securityClassList),
		schema.F(schema.Default("clientSideAuth", false), schema.Bool))
	reg("zwave_js/validate_dsk_and_enter_pin", true, z.wsValidateDSKAndEnterPIN, entryIDField,
		schema.F(schema.Required("pin"), schema.Str))
	reg("zwave_js/subscribe_new_devices", true, z.wsSubscribeNewDevices, entryIDField)
	reg("zwave_js/stop_inclusion", true, z.wsStopInclusion, entryIDField)
	reg("zwave_js/stop_exclusion", true, z.wsStopExclusion, entryIDField)
	reg("zwave_js/remove_node", true, z.wsRemoveNode, entryIDField,
		schema.F(schema.Optional("strategy"), intEnum("ExclusionStrategy", 0, 1, 2)))
}

// --- EVENT_DEVICE_ADDED_TO_REGISTRY ---

// deviceAddedListeners dispatches the devices registered for nodes (HA's
// EVENT_DEVICE_ADDED_TO_REGISTRY signal).
type deviceAddedListeners struct {
	mu   sync.Mutex
	next int
	fns  map[int]func(*registry.DeviceEntry)
}

func (l *deviceAddedListeners) connect(fn func(*registry.DeviceEntry)) func() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fns == nil {
		l.fns = map[int]func(*registry.DeviceEntry){}
	}
	l.next++
	id := l.next
	l.fns[id] = fn
	return func() {
		l.mu.Lock()
		delete(l.fns, id)
		l.mu.Unlock()
	}
}

func (l *deviceAddedListeners) dispatch(dev *registry.DeviceEntry) {
	l.mu.Lock()
	ids := make([]int, 0, len(l.fns))
	for id := range l.fns {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	fns := make([]func(*registry.DeviceEntry), len(ids))
	for i, id := range ids {
		fns[i] = l.fns[id]
	}
	l.mu.Unlock()
	for _, fn := range fns {
		fn(dev)
	}
}

func optStr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
}

// deviceRegisteredEvent is the "device registered" event of add_node and
// subscribe_new_devices.
func deviceRegisteredEvent(dev *registry.DeviceEntry) *pyval.Dict {
	return pyval.DictOf("event", "device registered", "device", pyval.DictOf(
		"name", optStr(dev.Name),
		"id", dev.ID,
		"manufacturer", optStr(dev.Manufacturer),
		"model", optStr(dev.Model),
	))
}

// --- Subscriptions ---

// unsubs collects a command's listeners; listeners may be added after the
// subscription is registered (a node's interview events in add_node).
type unsubs struct {
	mu   sync.Mutex
	done bool
	fns  []func()
}

func (u *unsubs) add(fns ...func()) {
	u.mu.Lock()
	if u.done {
		u.mu.Unlock()
		for _, fn := range fns {
			fn()
		}
		return
	}
	u.fns = append(u.fns, fns...)
	u.mu.Unlock()
}

func (u *unsubs) cancel() {
	u.mu.Lock()
	fns := u.fns
	u.fns, u.done = nil, true
	u.mu.Unlock()
	for _, fn := range fns {
		fn()
	}
}

// eventForwarder sends events for one subscription.
type eventForwarder struct {
	c  *wsapi.Conn
	id int64
}

func (f eventForwarder) simple(ev client.Event) {
	f.c.SendEvent(f.id, pyval.DictOf("event", ev.Type))
}

func (f eventForwarder) dsk(ev client.Event) {
	f.c.SendEvent(f.id, pyval.DictOf("event", ev.Type, "dsk", goToPyval(ev.Raw["dsk"])))
}

// interview subscribes to a node's interview events.
func (f eventForwarder) interview(node *client.Node) []func() {
	return []func(){
		node.On("interview started", f.simple),
		node.On("interview completed", f.simple),
		node.On("interview stage completed", func(ev client.Event) {
			f.c.SendEvent(f.id, pyval.DictOf("event", ev.Type, "stage", goToPyval(ev.Raw["stageName"])))
		}),
		node.On("interview progress", func(ev client.Event) {
			f.c.SendEvent(f.id, pyval.DictOf("event", ev.Type, "stage", goToPyval(ev.Raw["stage"]), "progress", goToPyval(ev.Raw["progress"])))
		}),
		node.On("interview failed", f.simple),
	}
}

// inclusionListeners are the listeners add_node and replace_failed_node
// share: the inclusion, DSK, grant and node found events and the devices
// registered.
func (z *ZWaveJS) inclusionListeners(ctrl *client.Controller, f eventForwarder) []func() {
	return []func(){
		ctrl.On("inclusion started", f.simple),
		ctrl.On("inclusion failed", f.simple),
		ctrl.On("inclusion stopped", f.simple),
		ctrl.On("validate dsk and enter pin", f.dsk),
		ctrl.On("grant security classes", func(ev client.Event) {
			req, _ := ev.Raw["requested"].(map[string]any)
			f.c.SendEvent(f.id, pyval.DictOf("event", ev.Type, "requested_grant", pyval.DictOf(
				"securityClasses", goToPyval(req["securityClasses"]),
				"clientSideAuth", req["clientSideAuth"],
			)))
		}),
		ctrl.On("node found", func(ev client.Event) {
			n, _ := ev.Raw["node"].(map[string]any)
			f.c.SendEvent(f.id, pyval.DictOf("event", ev.Type, "node", pyval.DictOf("node_id", goToPyval(n["nodeId"]))))
		}),
		z.deviceAdded.connect(func(dev *registry.DeviceEntry) { f.c.SendEvent(f.id, deviceRegisteredEvent(dev)) }),
	}
}

// --- add_node ---

// inclusionLowSecurity is `not node.is_secure` (None and False are low
// security; a string such as "unknown" is truthy, so not).
func inclusionLowSecurity(n *client.Node) bool {
	switch {
	case !n.IsSecure.IsSet:
		return true
	case n.IsSecure.Raw != "":
		return false
	}
	return !n.IsSecure.Bool
}

// errInclusionOption is the ValueError async_begin_inclusion raises.
type errInclusionOption string

func (e errInclusionOption) Error() string { return string(e) }

// inclusionOptions is async_begin_inclusion's options (or, for replace,
// async_replace_failed_node's, which has no dsk and no SmartStart QR
// check): the strategy, forceSecurity, provisioning (a QR code string or
// an entry's to_dict) and dsk.
func inclusionOptions(msg *wsapi.Msg, replace bool) (map[string]any, error) {
	strategy, _ := msg.Data.GetStr("inclusion_strategy")
	s, _ := strategy.(int64)
	options := map[string]any{"strategy": int(s)}
	if force, ok := msg.Data.GetStr("force_security"); ok && force != nil {
		if s != inclusionStrategyDefault {
			return nil, errInclusionOption("`forceSecurity` option is only supported with inclusion_strategy=DEFAULT")
		}
		options["forceSecurity"] = force
	}
	dsk, hasDSK := msg.Data.GetStr("dsk")
	var provisioning any
	isQRInfo := false
	for _, k := range []string{"planned_provisioning_entry", "qr_provisioning_information", "qr_code_string"} {
		if v, ok := msg.Data.GetStr(k); ok && pyval.Truthy(v) {
			provisioning, isQRInfo = v, k == "qr_provisioning_information"
			break
		}
	}
	if provisioning != nil {
		if s != inclusionStrategySecurityS2 {
			return nil, errInclusionOption("`provisioning` option is only supported with inclusion_strategy=SECURITY_S2")
		}
		if hasDSK {
			return nil, errInclusionOption("Only one of `provisioning` and `dsk` can be provided")
		}
		switch p := provisioning.(type) {
		case string:
			if len(p) < minimumQRStringLength || !strings.HasPrefix(p, "90") {
				return nil, errInclusionOption("QR code string must be at least 52 characters long and start with `90`")
			}
			options["provisioning"] = p
		case *pyval.Dict:
			if v, _ := p.GetStr("version"); !replace && isQRInfo && v == int64(qrCodeVersionSmartStart) {
				return nil, errInclusionOption("Smart Start QR codes can't use the normal inclusion process. " +
					"Use the provision_smart_start_node command to provision this device.")
			}
			options["provisioning"] = pyvalToGo(p)
		}
	}
	if hasDSK {
		if s != inclusionStrategySecurityS2 {
			return nil, errInclusionOption("`dsk` option is only supported with inclusion_strategy=SECURITY_S2")
		}
		options["dsk"] = dsk
	}
	return options, nil
}

func (z *ZWaveJS) wsAddNode(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	ctrl := rt.Driver().Controller
	id := msg.ID
	fw := eventForwarder{c, id}
	subs := &unsubs{}

	forwardNodeAdded := func(node *client.Node, lowSecurity bool, lowSecurityReason any) {
		subs.add(fw.interview(node)...)
		c.SendEvent(id, pyval.DictOf("event", "node added", "node", pyval.DictOf(
			"node_id", int64(node.NodeID),
			"status", int64(node.Status),
			"ready", node.Ready,
			"low_security", lowSecurity,
			"low_security_reason", lowSecurityReason,
		)))
	}

	c.Subscribe(id, subs.cancel)
	subs.add(z.inclusionListeners(ctrl, fw)...)
	subs.add(
		ctrl.On("node added", func(ev client.Event) {
			if ev.Node == nil {
				return
			}
			res, _ := ev.Raw["result"].(map[string]any)
			low, _ := res["lowSecurity"].(bool)
			forwardNodeAdded(ev.Node, low, goToPyval(res["lowSecurityReason"]))
		}),
	)

	if st := ctrl.InclusionStateSnapshot(); st == client.InclusionStateIncluding || st == client.InclusionStateBusy {
		// Inclusion is already in progress: replay the nodes added but
		// not fully included.
		c.SendResult(id, true)
		nodes := ctrl.AllNodes()
		slices.SortFunc(nodes, func(a, b *client.Node) int { return a.NodeID - b.NodeID })
		for _, node := range nodes {
			if node.Status != client.NodeStatusDead && !node.Ready {
				forwardNodeAdded(node, inclusionLowSecurity(node), nil)
			}
		}
		return nil
	}
	options, err := inclusionOptions(msg, false)
	if err != nil {
		c.Unsubscribe(id)
		c.SendError(id, wsapi.ErrInvalidFormat, err.Error())
		return nil
	}
	res, err := rt.client.BeginInclusion(bg(), options)
	if err != nil {
		return failed(c, id, err)
	}
	c.SendResult(id, res)
	return nil
}

func (z *ZWaveJS) wsCancelSecureBootstrapS2(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	if err := rt.client.CancelSecureBootstrapS2(bg()); err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, nil)
	return nil
}

// wsSubscribeS2Inclusion forwards the DSK requests of an S2 inclusion the
// controller started (SmartStart), granting the requested security
// classes without asking.
func (z *ZWaveJS) wsSubscribeS2Inclusion(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	ctrl := rt.Driver().Controller
	fw := eventForwarder{c, msg.ID}
	subs := &unsubs{}
	c.Subscribe(msg.ID, subs.cancel)
	subs.add(
		ctrl.On("grant security classes", func(ev client.Event) {
			req, _ := ev.Raw["requested"].(map[string]any)
			classes, auth := requestedGrant(req)
			go func() {
				if err := rt.client.GrantSecurityClasses(bg(), classes, auth); err != nil {
					z.log.Error("Error granting security classes", "err", err)
				}
			}()
		}),
		ctrl.On("validate dsk and enter pin", fw.dsk),
	)
	c.SendResult(msg.ID, nil)
	return nil
}

// requestedGrant is InclusionGrant.from_dict of a "grant security classes"
// event's requested grant.
func requestedGrant(req map[string]any) ([]int, bool) {
	raw, _ := req["securityClasses"].([]any)
	classes := make([]int, 0, len(raw))
	for _, v := range raw {
		if n, ok := v.(float64); ok {
			classes = append(classes, int(n))
		}
	}
	auth, _ := req["clientSideAuth"].(bool)
	return classes, auth
}

func (z *ZWaveJS) wsGrantSecurityClasses(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	raw, _ := msg.Data.GetStr("securityClasses")
	var classes []int
	if l, ok := raw.(*pyval.List); ok {
		for _, v := range l.Items {
			n, _ := v.(int64)
			classes = append(classes, int(n))
		}
	}
	auth, _ := msg.Data.GetStr("clientSideAuth")
	b, _ := auth.(bool)
	if err := rt.client.GrantSecurityClasses(bg(), classes, b); err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, nil)
	return nil
}

func (z *ZWaveJS) wsValidateDSKAndEnterPIN(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	if err := rt.client.ValidateDSKAndEnterPIN(bg(), msg.Str("pin")); err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, nil)
	return nil
}

// wsSubscribeNewDevices forwards every device registered for a node. As in
// HA, the entry is not looked up.
func (z *ZWaveJS) wsSubscribeNewDevices(c *wsapi.Conn, msg *wsapi.Msg) error {
	id := msg.ID
	c.Subscribe(id, z.deviceAdded.connect(func(dev *registry.DeviceEntry) { c.SendEvent(id, deviceRegisteredEvent(dev)) }))
	c.SendResult(id, nil)
	return nil
}

func (z *ZWaveJS) wsStopInclusion(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	res, err := rt.client.StopInclusion(bg())
	if err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, res)
	return nil
}

func (z *ZWaveJS) wsStopExclusion(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	res, err := rt.client.StopExclusion(bg())
	if err != nil {
		return failed(c, msg.ID, err)
	}
	c.SendResult(msg.ID, res)
	return nil
}

// --- remove_node ---

func (z *ZWaveJS) wsRemoveNode(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	ctrl := rt.Driver().Controller
	id := msg.ID
	fw := eventForwarder{c, id}
	subs := &unsubs{}
	c.Subscribe(id, subs.cancel)
	subs.add(
		ctrl.On("exclusion started", fw.simple),
		ctrl.On("exclusion failed", fw.simple),
		ctrl.On("exclusion stopped", fw.simple),
		ctrl.On("node removed", func(ev client.Event) {
			c.SendEvent(id, pyval.DictOf("event", "node removed", "node", pyval.DictOf(
				"node_id", int64(ev.NodeID),
				"reason", goToPyval(ev.Raw["reason"]),
			)))
		}),
	)
	var strategy *int
	if v, ok := msg.Data.GetStr("strategy"); ok {
		n, _ := v.(int64)
		s := int(n)
		strategy = &s
	}
	res, err := rt.client.BeginExclusion(bg(), strategy)
	if err != nil {
		return failed(c, id, err)
	}
	c.SendResult(id, res)
	return nil
}
