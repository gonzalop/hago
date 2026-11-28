package esphome

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/components/tag"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
	"google.golang.org/protobuf/proto"
)

const (
	serviceCallTimeout = 30 * time.Second
)

// EntryManager manages the runtime connection, device registry, user services,
// and HA bridge for a single ESPHome config entry.
type EntryManager struct {
	e     *ESPHome
	entry *configentries.Entry
	rd    *RuntimeEntryData
	log   *slog.Logger

	ctx    context.Context
	cancel context.CancelFunc

	mu                 sync.Mutex
	msgUnsub           func()
	zcUnsub            func()
	disconnectCancels  []func()
	registeredServices []string
	reconnect          *api.ReconnectClient
	nextCallID         atomic.Uint32
}

var ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

func newEntryManager(e *ESPHome, entry *configentries.Entry, rd *RuntimeEntryData) *EntryManager {
	return &EntryManager{
		e:     e,
		entry: entry,
		rd:    rd,
		log:   e.log,
	}
}

func (m *EntryManager) start() error {
	m.ctx, m.cancel = context.WithCancel(context.Background())

	if m.e.o.Registries != nil {
		if allowCalls := boolFromDict(m.entry.Options(), ConfAllowServiceCalls, DefaultAllowServiceCalls); allowCalls {
			m.e.o.Registries.Issues.Delete(Domain, m.servicesIssueID())
		}
	}

	snap, err := m.rd.Store.Load()
	if err != nil {
		m.log.Debug("failed to load esphome store", "entry_id", m.entry.EntryID, "error", err)
	}
	if snap != nil {
		m.rd.mu.Lock()
		m.rd.DeviceInfo = snap.DeviceInfo
		m.rd.APIVersion = snap.APIVersion
		m.rd.Entities = snap.Entities
		m.rd.Services = snap.Services
		m.rd.setSubDevices(snap.DeviceInfo)
		if snap.DeviceInfo != nil && snap.DeviceInfo.HasDeepSleep {
			m.rd.ExpectedDisconnect = snap.ExpectedDisconnect
			validSlots := make(map[stateSlot]struct{}, len(snap.Entities))
			for _, info := range snap.Entities {
				if ci, ok := extractCommonInfo(info); ok && ci.stateKind != stateKindNone {
					validSlots[stateSlot{kind: ci.stateKind, deviceID: ci.deviceID, key: ci.key}] = struct{}{}
				}
			}
			for _, st := range snap.States {
				if slot, ok := stateMeta(st); ok {
					if _, valid := validSlots[slot]; valid {
						m.rd.States[slot] = st
						m.rd.StaleStates[slot] = struct{}{}
					}
				}
			}
		}
		m.rd.mu.Unlock()

		uid := strAny(m.entry.UniqueID())
		if snap.DeviceInfo != nil {
			if m.e.o.Registries != nil {
				m.setupDeviceRegistry(snap.DeviceInfo)
			}
			m.setupUserServices(snap.DeviceInfo, snap.Services)
			if uid == "" {
				var mac any = FormatMAC(snap.DeviceInfo.MacAddress)
				_, _ = m.e.o.ConfigEntries.Update(m.entry, configentries.Update{UniqueID: &mac})
			}
			m.rd.updateStaticInfos(m.ctx, m.e, m.entry, snap.Entities, FormatMAC(snap.DeviceInfo.MacAddress))
		} else if uid != "" && len(snap.Entities) > 0 && m.e.o.Registries != nil {
			if dev, err := m.e.o.Registries.Devices.GetOrCreate(m.entry.EntryID, registry.DeviceInfo{
				Connections: [][2]string{{"mac", uid}},
			}); err == nil {
				m.rd.mu.Lock()
				m.rd.MainDeviceEntryID = dev.ID
				m.rd.mu.Unlock()
			}
		}
	}

	host := strFromDict(m.entry.Data(), ConfHost)
	port := intFromDict(m.entry.Data(), ConfPort, DefaultPort)
	password := strFromDict(m.entry.Data(), ConfPassword)
	psk := strFromDict(m.entry.Data(), ConfNoisePSK)
	devName := strFromDict(m.entry.Data(), ConfDeviceName)
	expectedMAC := strAny(m.entry.UniqueID())

	addr := hostPort(host, port)
	if m.e.o.Zeroconf != nil && isLocalHost(host) {
		if addrs := m.e.o.Zeroconf.LookupHost(host); len(addrs) > 0 {
			addr = hostPort(addrs[0].String(), port)
		}
		unsub := m.e.o.Zeroconf.WatchHost(host, func() {
			m.mu.Lock()
			rc := m.reconnect
			m.mu.Unlock()
			if rc != nil {
				rc.TriggerReconnect()
			}
		})
		m.mu.Lock()
		m.zcUnsub = unsub
		m.mu.Unlock()
	}

	rc := api.StartReconnectClient(m.ctx, api.ReconnectOptions{
		Config: api.Config{
			Address:      addr,
			NoisePSK:     psk,
			Password:     password,
			ExpectedName: devName,
			ExpectedMAC:  expectedMAC,
			ClientInfo:   ClientInfo,
			Logger:       m.log,
		},
		OnConnect:      m.onConnect,
		OnConnectError: m.onConnectError,
		OnDisconnect:   m.onDisconnect,
	})
	m.mu.Lock()
	m.reconnect = rc
	m.rd.mu.Lock()
	m.rd.Reconnect = rc
	m.rd.mu.Unlock()
	m.mu.Unlock()

	return nil
}

func (m *EntryManager) stop() {
	if m.cancel != nil {
		m.cancel()
	}
	m.mu.Lock()
	rc := m.reconnect
	m.reconnect = nil
	zcUnsub := m.zcUnsub
	m.zcUnsub = nil
	msgUnsub := m.msgUnsub
	m.msgUnsub = nil
	cancels := m.disconnectCancels
	m.disconnectCancels = nil
	svcs := m.registeredServices
	m.registeredServices = nil
	m.mu.Unlock()

	if msgUnsub != nil {
		msgUnsub()
	}
	for _, fn := range cancels {
		fn()
	}
	if zcUnsub != nil {
		zcUnsub()
	}
	for _, svcName := range svcs {
		m.e.o.Hass.Services.Remove(Domain, svcName)
	}
	if rc != nil {
		_ = rc.Close()
	}
}

func (m *EntryManager) onConnect(ctx context.Context, conn *api.Conn) {
	m.rd.mu.Lock()
	m.rd.Conn = conn
	m.rd.APIVersion = conn.Version()
	m.rd.mu.Unlock()

	unsub := conn.Subscribe(func(msg proto.Message) {
		m.onMessage(conn, msg)
	})
	m.mu.Lock()
	if m.msgUnsub != nil {
		m.msgUnsub()
	}
	m.msgUnsub = unsub
	m.mu.Unlock()

	if boolFromDict(m.entry.Options(), ConfSubscribeLogs, false) {
		_ = conn.Send(&pb.SubscribeLogsRequest{
			Level:      esphomeSubscribeLogLevel(m.log),
			DumpConfig: false,
		})
		if m.e.o.Hass != nil && m.e.o.Hass.Bus != nil {
			if unsubLog, err := m.e.o.Hass.Bus.Listen(core.EventLoggingChanged, func(*core.Event) {
				_ = conn.Send(&pb.SubscribeLogsRequest{
					Level:      esphomeSubscribeLogLevel(m.log),
					DumpConfig: false,
				})
			}, nil); err == nil {
				m.addDisconnectCancel(unsubLog)
			}
		}
	}

	di, err := conn.DeviceInfo(ctx)
	if err != nil {
		m.log.Warn("esphome DeviceInfo failed", "entry_id", m.entry.EntryID, "error", err)
		_ = conn.Close()
		return
	}
	allInfos, err := conn.ListEntities(ctx)
	if err != nil {
		m.log.Warn("esphome ListEntities failed", "entry_id", m.entry.EntryID, "error", err)
		_ = conn.Close()
		return
	}

	deviceMAC := FormatMAC(di.MacAddress)
	uid := strAny(m.entry.UniqueID())
	uidIsMAC := uid != "" && strings.Contains(uid, ":")
	if uid != deviceMAC && !uidIsMAC {
		var macAny any = deviceMAC
		_, _ = m.e.o.ConfigEntries.Update(m.entry, configentries.Update{UniqueID: &macAny})
	} else if uidIsMAC && uid != deviceMAC {
		m.log.Error("esphome MAC mismatch on connect", "expected", uid, "got", deviceMAC, "name", di.Name)
		if m.e.o.Registries != nil && strFromDict(m.entry.Data(), ConfDeviceName) == di.Name {
			eid := m.entry.EntryID
			_, _ = m.e.o.Registries.Issues.GetOrCreate(Domain, "device_conflict-"+eid, registry.IssueCreate{
				ConfigEntryID:  &eid,
				IsFixable:      true,
				Severity:       "error",
				TranslationKey: "device_conflict",
				Data: pyval.DictOf(
					"entry_id", eid,
					"mac", deviceMAC,
					"stored_mac", uid,
				),
				TranslationPlaceholders: pyval.DictOf(
					"name", di.Name,
					"mac", deviceMAC,
					"stored_mac", uid,
					"model", di.Model,
					"ip", strFromDict(m.entry.Data(), ConfHost),
				),
			})
		}
		_ = conn.Close()
		return
	}

	var entities []proto.Message
	var services []*pb.ListEntitiesServicesResponse
	for _, msg := range allInfos {
		if svc, ok := msg.(*pb.ListEntitiesServicesResponse); ok {
			services = append(services, svc)
		} else {
			entities = append(entities, msg)
		}
	}

	m.waitEntryLoaded(ctx)

	m.rd.mu.Lock()
	m.rd.DeviceInfo = di
	m.rd.Entities = entities
	m.rd.Services = services
	m.rd.setSubDevices(di)
	m.rd.Available = true
	m.rd.ExpectedDisconnect = true
	m.rd.mu.Unlock()

	if m.e.o.Registries != nil {
		m.setupDeviceRegistry(di)
	}
	m.setupUserServices(di, services)
	m.rd.updateStaticInfos(ctx, m.e, m.entry, entities, deviceMAC)
	m.rd.notifyDeviceUpdate()

	if err := m.rd.Store.Save(m.rd.snapshot()); err != nil {
		m.log.Debug("failed to save esphome store", "entry_id", m.entry.EntryID, "error", err)
	}

	_ = conn.Send(&pb.SubscribeStatesRequest{})
	_ = conn.Send(&pb.SubscribeHomeassistantServicesRequest{})
	_ = conn.Send(&pb.SubscribeHomeAssistantStatesRequest{})
}

func (m *EntryManager) waitEntryLoaded(ctx context.Context) {
	if m.entry == nil {
		return
	}
	for range 50 {
		if st, _ := m.entry.State(); st == configentries.Loaded {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Millisecond):
		}
	}
}

func (m *EntryManager) onDisconnect(err error) {
	expected := err == nil && m.ctx.Err() == nil
	m.rd.mu.Lock()
	m.rd.Available = false
	m.rd.ExpectedDisconnect = expected
	m.rd.Conn = nil
	clear(m.rd.cameraBuffers)
	hasDeepSleep := m.rd.DeviceInfo != nil && m.rd.DeviceInfo.HasDeepSleep
	m.rd.mu.Unlock()

	m.rd.markStatesStale()
	if hasDeepSleep && m.ctx.Err() == nil {
		if saveErr := m.rd.Store.Save(m.rd.snapshot()); saveErr != nil {
			m.log.Debug("failed to save deep sleep esphome store", "entry_id", m.entry.EntryID, "error", saveErr)
		}
	}
	m.rd.notifyDeviceUpdate()

	m.mu.Lock()
	msgUnsub := m.msgUnsub
	m.msgUnsub = nil
	cancels := m.disconnectCancels
	m.disconnectCancels = nil
	m.mu.Unlock()

	if msgUnsub != nil {
		msgUnsub()
	}
	for _, fn := range cancels {
		fn()
	}

	m.maybeStartReauth(err)
}

func (m *EntryManager) onConnectError(err error) {
	if m.maybeStartReauth(err) && m.cancel != nil {
		m.cancel()
	}
}

func (m *EntryManager) maybeStartReauth(err error) bool {
	if err == nil {
		return false
	}
	if pskErr, ok := errors.AsType[*api.InvalidPSKError](err); ok {
		if pskErr.ReceivedMAC != "" {
			if uid := strAny(m.entry.UniqueID()); uid != "" && FormatMAC(pskErr.ReceivedMAC) != FormatMAC(uid) {
				m.log.Warn("esphome invalid PSK from unexpected MAC, skipping reauth", "expected", uid, "received", pskErr.ReceivedMAC)
				return false
			}
		}
		m.entry.StartReauth(nil, m.entry.Data())
		return true
	}
	if errors.Is(err, api.ErrInvalidAuth) || errors.Is(err, api.ErrInvalidPSK) ||
		errors.Is(err, api.ErrRequiresEncryption) || errors.Is(err, api.ErrPlaintextDevice) {
		m.entry.StartReauth(nil, m.entry.Data())
		return true
	}
	return false
}

func (m *EntryManager) addDisconnectCancel(fn func()) {
	m.mu.Lock()
	m.disconnectCancels = append(m.disconnectCancels, fn)
	m.mu.Unlock()
}

func (m *EntryManager) onMessage(conn *api.Conn, msg proto.Message) {
	switch req := msg.(type) {
	case *pb.GetTimeRequest:
		now := m.e.o.Hass.Clock.Now()
		_ = conn.Send(&pb.GetTimeResponse{
			EpochSeconds: uint32(now.Unix()),
			//lint:ignore SA1019 sent for older ESPHome firmware compatibility
			Timezone: now.Location().String(),
		})
	case *pb.HomeassistantActionRequest:
		m.handleServiceCall(conn, req)
	case *pb.SubscribeHomeAssistantStateResponse:
		m.handleStateSubscription(conn, req)
	case *pb.SubscribeLogsResponse:
		clean := ansiEscapeRE.ReplaceAllString(string(req.Message), "")
		m.log.Log(context.Background(), mapLogLevel(req.Level), "esphome device log", "entry", m.entry.Title(), "message", clean)
	default:
		m.rd.updateState(msg, m.log)
	}
}

func esphomeSubscribeLogLevel(log *slog.Logger) pb.LogLevel {
	if log == nil {
		return pb.LogLevel_LOG_LEVEL_DEBUG
	}
	ctx := context.Background()
	switch {
	case log.Enabled(ctx, slog.LevelDebug):
		return pb.LogLevel_LOG_LEVEL_DEBUG
	case log.Enabled(ctx, slog.LevelInfo):
		return pb.LogLevel_LOG_LEVEL_INFO
	case log.Enabled(ctx, slog.LevelWarn):
		return pb.LogLevel_LOG_LEVEL_WARN
	default:
		return pb.LogLevel_LOG_LEVEL_ERROR
	}
}

func mapLogLevel(lvl pb.LogLevel) slog.Level {
	switch lvl {
	case pb.LogLevel_LOG_LEVEL_ERROR:
		return slog.LevelError
	case pb.LogLevel_LOG_LEVEL_WARN:
		return slog.LevelWarn
	case pb.LogLevel_LOG_LEVEL_INFO:
		return slog.LevelInfo
	default:
		return slog.LevelDebug
	}
}

func (m *EntryManager) handleServiceCall(conn *api.Conn, req *pb.HomeassistantActionRequest) {
	domain, svcName, ok := strings.Cut(req.Service, ".")
	if !ok {
		return
	}
	data := pyval.NewDict()
	for _, kv := range req.Data {
		_ = data.Set(kv.Key, kv.Value)
	}
	if len(req.DataTemplate) > 0 && m.e.o.Templates != nil {
		vars := map[string]any{}
		for _, kv := range req.Variables {
			vars[kv.Key] = kv.Value
		}
		for _, kv := range req.DataTemplate {
			val, _, err := m.e.o.Templates.RenderHA(kv.Value, vars, template.RenderOptions{ParseResult: true})
			if err != nil {
				m.log.Error("esphome data_template render failed", "host", strFromDict(m.entry.Data(), ConfHost), "key", kv.Key, "error", err)
				return
			}
			_ = data.Set(kv.Key, val)
		}
	}

	m.rd.mu.RLock()
	mainDevID := m.rd.MainDeviceEntryID
	devInfo := m.rd.DeviceInfo
	m.rd.mu.RUnlock()

	if req.IsEvent {
		if domain != Domain {
			m.log.Error("can only generate events under esphome domain", "service", req.Service)
			return
		}
		if svcName == "tag_scanned" && mainDevID != "" {
			tagID := strFromDict(data, "tag_id")
			if tagID != "" {
				_ = tag.ScanTag(m.e.o.Hass, tagID, mainDevID)
			}
			return
		}
		if mainDevID != "" {
			_ = data.Set("device_id", mainDevID)
		}
		_ = m.e.o.Hass.Bus.Fire(req.Service, data, core.OriginLocal, nil)
		return
	}

	if !boolFromDict(m.entry.Options(), ConfAllowServiceCalls, DefaultAllowServiceCalls) {
		if m.e.o.Registries != nil && devInfo != nil {
			eid := m.entry.EntryID
			name := devInfo.FriendlyName
			if name == "" {
				name = devInfo.Name
			}
			_, _ = m.e.o.Registries.Issues.GetOrCreate(Domain, m.servicesIssueID(), registry.IssueCreate{
				ConfigEntryID:           &eid,
				IsFixable:               false,
				Severity:                "warning",
				TranslationKey:          "service_calls_not_allowed",
				TranslationPlaceholders: pyval.DictOf("name", name),
			})
		}
		m.log.Error("esphome service call rejected (allow_service_calls=false)", "service", req.Service)
		return
	}

	go func() {
		ctx, cancel := context.WithTimeout(m.ctx, serviceCallTimeout)
		defer cancel()

		callID := req.CallId
		res, err := m.e.o.Hass.Services.Call(ctx, domain, svcName, data, core.CallOptions{
			Blocking:       callID != 0,
			ReturnResponse: callID != 0 && req.WantsResponse,
		})
		if callID == 0 {
			return
		}
		if err != nil {
			_ = conn.Send(&pb.HomeassistantActionResponse{
				CallId:       callID,
				Success:      false,
				ErrorMessage: err.Error(),
			})
			return
		}
		var respBytes []byte
		if req.WantsResponse {
			var outVal any = res
			if req.ResponseTemplate != "" && m.e.o.Templates != nil {
				var respGo any
				if res != nil {
					if raw, err := pyval.Orjson(res); err == nil {
						_ = json.Unmarshal(raw, &respGo)
					}
				}
				rendered, _, err := m.e.o.Templates.RenderHA(req.ResponseTemplate, map[string]any{"response": respGo}, template.RenderOptions{ParseResult: true})
				if err != nil {
					_ = conn.Send(&pb.HomeassistantActionResponse{
						CallId:       callID,
						Success:      false,
						ErrorMessage: fmt.Sprintf("Error rendering response template: %v", err),
					})
					return
				}
				outVal = rendered
			}
			b, err := pyval.Orjson(pyval.DictOf("response", outVal))
			if err != nil {
				_ = conn.Send(&pb.HomeassistantActionResponse{
					CallId:       callID,
					Success:      false,
					ErrorMessage: err.Error(),
				})
				return
			}
			respBytes = b
		}
		_ = conn.Send(&pb.HomeassistantActionResponse{
			CallId:       callID,
			Success:      true,
			ResponseData: respBytes,
		})
	}()
}

func (m *EntryManager) handleStateSubscription(conn *api.Conn, req *pb.SubscribeHomeAssistantStateResponse) {
	entityID := req.EntityId
	attr := req.Attribute

	sendState := func(st *core.State) {
		if st == nil {
			return
		}
		val := st.State
		if attr != "" {
			if st.Attributes == nil {
				return
			}
			av, ok := st.Attributes.GetStr(attr)
			if !ok {
				return
			}
			if b, isBool := av.(bool); isBool {
				if b {
					val = "on"
				} else {
					val = "off"
				}
			} else {
				val = fmt.Sprint(av)
			}
		}
		_ = conn.Send(&pb.HomeAssistantStateResponse{
			EntityId:  entityID,
			Attribute: attr,
			State:     val,
		})
	}

	if !req.Once {
		unsub := m.e.o.Hass.TrackStateChangeEvent([]string{entityID}, func(ev *core.Event) {
			if ev.Data == nil {
				return
			}
			newObj, _ := ev.Data.GetStr("new_state")
			newSt, _ := newObj.(*core.State)
			if newSt == nil {
				return
			}
			oldObj, _ := ev.Data.GetStr("old_state")
			if oldSt, ok := oldObj.(*core.State); ok && oldSt != nil {
				if attr == "" {
					if oldSt.State == newSt.State {
						return
					}
				} else {
					var oldAttr, newAttr any
					if oldSt.Attributes != nil {
						oldAttr, _ = oldSt.Attributes.GetStr(attr)
					}
					if newSt.Attributes != nil {
						newAttr, _ = newSt.Attributes.GetStr(attr)
					}
					if oldAttr == newAttr {
						return
					}
				}
			}
			sendState(newSt)
		})
		m.addDisconnectCancel(unsub)
	}

	sendState(m.e.o.Hass.States.Get(entityID))
}

func (m *EntryManager) setupDeviceRegistry(di *pb.DeviceInfoResponse) {
	dr := m.e.o.Registries.Devices
	er := m.e.o.Registries.Entities

	manufacturer, model := manufacturerAndModel(di)
	swVersion := di.EsphomeVersion
	if di.ProjectName != "" {
		swVersion = fmt.Sprintf("%s (ESPHome %s)", di.ProjectVersion, di.EsphomeVersion)
	} else if di.CompilationTime != "" {
		swVersion = fmt.Sprintf("%s (%s)", di.EsphomeVersion, di.CompilationTime)
	}

	var configURL *string
	if di.WebserverPort > 0 {
		h := strFromDict(m.entry.Data(), ConfHost)
		if strings.Contains(h, ":") && !strings.HasPrefix(h, "[") {
			h = "[" + h + "]"
		}
		u := fmt.Sprintf("http://%s:%d", h, di.WebserverPort)
		configURL = &u
	}

	var suggestedArea *string
	if di.Area != nil && di.Area.Name != "" {
		suggestedArea = &di.Area.Name
	} else if di.SuggestedArea != "" {
		suggestedArea = &di.SuggestedArea
	}

	name := di.FriendlyName
	if name == "" {
		name = di.Name
	}

	devInfo := registry.DeviceInfo{
		Connections:  [][2]string{{"mac", di.MacAddress}},
		Manufacturer: registry.Set(&manufacturer),
		Model:        registry.Set(&model),
		Name:         registry.Set(&name),
		SWVersion:    registry.Set(&swVersion),
	}
	if configURL != nil {
		devInfo.ConfigurationURL = registry.Set(configURL)
	}
	if suggestedArea != nil {
		devInfo.SuggestedArea = registry.Set(suggestedArea)
	}

	mainDev, err := dr.GetOrCreate(m.entry.EntryID, devInfo)
	if err != nil {
		m.log.Warn("failed to register main esphome device", "error", err)
		return
	}
	m.rd.mu.Lock()
	m.rd.MainDeviceEntryID = mainDev.ID
	subIDs := m.rd.SubDeviceIDs
	m.rd.mu.Unlock()

	areasByID := make(map[uint32]string, len(di.Areas))
	for _, a := range di.Areas {
		areasByID[a.AreaId] = a.Name
	}

	validIdents := map[[2]string]bool{}
	for _, sd := range di.Devices {
		if _, ok := subIDs[sd.DeviceId]; !ok {
			continue
		}
		ident := [2]string{Domain, fmt.Sprintf("%s_%d", di.MacAddress, sd.DeviceId)}
		validIdents[ident] = true

		sdName := sd.Name
		if sdName == "" {
			sdName = name
		}
		var sdArea *string
		if an := areasByID[sd.AreaId]; an != "" {
			sdArea = &an
		}

		var detached []string
		var subDev *registry.DeviceEntry
		if sd.Relation == pb.DeviceRelation_DEVICE_RELATION_VIA {
			if child := dr.GetChildDeviceByIdentifier(ident, m.entry.EntryID); child != nil {
				detached = detachEntities(er, child.ID)
				_ = dr.RemoveDevice(child.ID)
			}
			sdInfo := registry.DeviceInfo{
				Identifiers:  [][2]string{ident},
				Name:         registry.Set(&sdName),
				Manufacturer: registry.Set(&manufacturer),
				Model:        registry.Set(&model),
				SWVersion:    registry.Set(&swVersion),
				ViaDeviceID:  registry.Set(&mainDev.ID),
			}
			if sdArea != nil {
				sdInfo.SuggestedArea = registry.Set(sdArea)
			}
			subDev, err = dr.GetOrCreate(m.entry.EntryID, sdInfo)
		} else {
			if via := dr.GetDeviceByIdentifier(ident, m.entry.EntryID); via != nil {
				detached = detachEntities(er, via.ID)
				_ = dr.RemoveDevice(via.ID)
			}
			cdInfo := registry.ChildDeviceInfo{
				Identifiers:    [][2]string{ident},
				Name:           registry.Set(&sdName),
				ParentDeviceID: mainDev.ID,
			}
			if sdArea != nil {
				cdInfo.SuggestedArea = registry.Set(sdArea)
			}
			subDev, err = dr.GetOrCreateChild(m.entry.EntryID, cdInfo)
		}
		if err == nil && subDev != nil {
			attachEntities(er, detached, subDev.ID)
		}
	}

	for _, d := range dr.ForConfigEntry(m.entry.EntryID) {
		if d.ID == mainDev.ID || d.IsChild() {
			continue
		}
		if !hasAnyIdent(d.Identifiers, validIdents) {
			_ = dr.RemoveDevice(d.ID)
		}
	}
	for _, cd := range dr.Children(mainDev.ID) {
		if !hasAnyIdent(cd.Identifiers, validIdents) {
			_ = dr.RemoveDevice(cd.ID)
		}
	}
}

func manufacturerAndModel(di *pb.DeviceInfoResponse) (string, string) {
	if di.ProjectName != "" {
		if mfg, mod, ok := strings.Cut(di.ProjectName, "."); ok {
			return mfg, mod
		}
	}
	mfg := di.Manufacturer
	if mfg == "" {
		mfg = "Espressif"
	}
	mod := di.Model
	if mod == "" {
		mod = di.EsphomeVersion
	}
	return mfg, mod
}

func detachEntities(er *registry.EntityRegistry, deviceID string) []string {
	ents := er.ForDevice(deviceID, true)
	ids := make([]string, 0, len(ents))
	for _, ent := range ents {
		ids = append(ids, ent.EntityID)
		_, _ = er.UpdateEntity(ent.EntityID, registry.EntityUpdate{DeviceID: registry.Null()})
	}
	return ids
}

func attachEntities(er *registry.EntityRegistry, entityIDs []string, deviceID string) {
	for _, eid := range entityIDs {
		_, _ = er.UpdateEntity(eid, registry.EntityUpdate{DeviceID: registry.Set(&deviceID)})
	}
}

func hasAnyIdent(idents [][2]string, valid map[[2]string]bool) bool {
	for _, id := range idents {
		if valid[id] {
			return true
		}
	}
	return false
}

func (m *EntryManager) setupUserServices(di *pb.DeviceInfoResponse, services []*pb.ListEntitiesServicesResponse) {
	devPrefix := strings.ReplaceAll(di.Name, "-", "_")
	nextNames := make([]string, 0, len(services))

	for _, svc := range services {
		svcCopy := svc
		svcName := devPrefix + "_" + svc.Name
		nextNames = append(nextNames, svcName)

		sr := mapSupportsResponse(svc.SupportsResponse)
		s := buildUserServiceSchema(svc)
		m.e.o.Hass.Services.Register(Domain, svcName, &core.Service{
			SupportsResponse: sr,
			Schema: func(d *pyval.Dict) (*pyval.Dict, error) {
				v, err := s(d)
				if err != nil {
					return nil, err
				}
				return v.(*pyval.Dict), nil
			},
			Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
				return m.executeUserService(ctx, svcCopy, call)
			},
		})
	}

	m.mu.Lock()
	oldNames := m.registeredServices
	m.registeredServices = nextNames
	m.mu.Unlock()

	for _, old := range oldNames {
		if !slices.Contains(nextNames, old) {
			m.e.o.Hass.Services.Remove(Domain, old)
		}
	}
}

func mapSupportsResponse(sr pb.SupportsResponseType) core.SupportsResponse {
	switch sr {
	case pb.SupportsResponseType_SUPPORTS_RESPONSE_ONLY:
		return core.ResponseOnly
	case pb.SupportsResponseType_SUPPORTS_RESPONSE_OPTIONAL:
		return core.ResponseOptional
	default:
		return core.ResponseNone
	}
}

func buildUserServiceSchema(svc *pb.ListEntitiesServicesResponse) schema.Validator {
	fields := make([]schema.Field, 0, len(svc.Args))
	for _, arg := range svc.Args {
		var val schema.Validator
		switch arg.Type {
		case pb.ServiceArgType_SERVICE_ARG_TYPE_BOOL:
			val = schema.Bool
		case pb.ServiceArgType_SERVICE_ARG_TYPE_INT:
			val = schema.CoerceInt
		case pb.ServiceArgType_SERVICE_ARG_TYPE_FLOAT:
			val = schema.CoerceFloat
		case pb.ServiceArgType_SERVICE_ARG_TYPE_STRING:
			val = schema.String
		case pb.ServiceArgType_SERVICE_ARG_TYPE_BOOL_ARRAY:
			val = schema.ListOf(schema.Bool)
		case pb.ServiceArgType_SERVICE_ARG_TYPE_INT_ARRAY:
			val = schema.ListOf(schema.CoerceInt)
		case pb.ServiceArgType_SERVICE_ARG_TYPE_FLOAT_ARRAY:
			val = schema.ListOf(schema.CoerceFloat)
		case pb.ServiceArgType_SERVICE_ARG_TYPE_STRING_ARRAY:
			val = schema.ListOf(schema.String)
		default:
			val = schema.Any()
		}
		fields = append(fields, schema.F(schema.Required(arg.Name), val))
	}
	return schema.NewDict(schema.PreventExtra, fields...).Validate
}

func (m *EntryManager) executeUserService(ctx context.Context, svc *pb.ListEntitiesServicesResponse, call *core.ServiceCall) (*pyval.Dict, error) {
	m.rd.mu.RLock()
	conn := m.rd.Conn
	m.rd.mu.RUnlock()
	if conn == nil {
		return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("Error executing service %s: not connected", svc.Name)}
	}

	args := make([]*pb.ExecuteServiceArgument, 0, len(svc.Args))
	for _, a := range svc.Args {
		v, _ := call.Data.GetStr(a.Name)
		pbArg := &pb.ExecuteServiceArgument{}
		switch a.Type {
		case pb.ServiceArgType_SERVICE_ARG_TYPE_BOOL:
			pbArg.Bool_, _ = v.(bool)
		case pb.ServiceArgType_SERVICE_ARG_TYPE_INT:
			if n, ok := v.(int64); ok {
				pbArg.Int_ = int32(n)
			}
		case pb.ServiceArgType_SERVICE_ARG_TYPE_FLOAT:
			switch n := v.(type) {
			case float64:
				pbArg.Float_ = float32(n)
			case int64:
				pbArg.Float_ = float32(n)
			}
		case pb.ServiceArgType_SERVICE_ARG_TYPE_STRING:
			pbArg.String_, _ = v.(string)
		case pb.ServiceArgType_SERVICE_ARG_TYPE_BOOL_ARRAY:
			if l, ok := v.(*pyval.List); ok {
				for _, item := range l.Items {
					b, _ := item.(bool)
					pbArg.BoolArray = append(pbArg.BoolArray, b)
				}
			}
		case pb.ServiceArgType_SERVICE_ARG_TYPE_INT_ARRAY:
			if l, ok := v.(*pyval.List); ok {
				for _, item := range l.Items {
					if n, ok := item.(int64); ok {
						pbArg.IntArray = append(pbArg.IntArray, int32(n))
					}
				}
			}
		case pb.ServiceArgType_SERVICE_ARG_TYPE_FLOAT_ARRAY:
			if l, ok := v.(*pyval.List); ok {
				for _, item := range l.Items {
					switch n := item.(type) {
					case float64:
						pbArg.FloatArray = append(pbArg.FloatArray, float32(n))
					case int64:
						pbArg.FloatArray = append(pbArg.FloatArray, float32(n))
					}
				}
			}
		case pb.ServiceArgType_SERVICE_ARG_TYPE_STRING_ARRAY:
			if l, ok := v.(*pyval.List); ok {
				for _, item := range l.Items {
					s, _ := item.(string)
					pbArg.StringArray = append(pbArg.StringArray, s)
				}
			}
		}
		args = append(args, pbArg)
	}

	waitResp := svc.SupportsResponse != pb.SupportsResponseType_SUPPORTS_RESPONSE_NONE
	if !waitResp {
		if err := conn.Send(&pb.ExecuteServiceRequest{Key: svc.Key, Args: args}); err != nil {
			return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("Error executing service %s: %v", svc.Name, err)}
		}
		return nil, nil
	}

	needData := svc.SupportsResponse == pb.SupportsResponseType_SUPPORTS_RESPONSE_ONLY ||
		(svc.SupportsResponse == pb.SupportsResponseType_SUPPORTS_RESPONSE_OPTIONAL && call.ReturnResponse)

	callID := m.nextCallID.Add(1)
	req := &pb.ExecuteServiceRequest{
		Key:            svc.Key,
		Args:           args,
		CallId:         callID,
		ReturnResponse: needData,
	}
	respMsg, err := conn.Call(ctx, req, func(msg proto.Message) bool {
		resp, ok := msg.(*pb.ExecuteServiceResponse)
		if !ok {
			return false
		}
		return resp.CallId == 0 || resp.CallId == callID
	})
	if err != nil {
		return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("Error executing service %s: %v", svc.Name, err)}
	}
	resp := respMsg.(*pb.ExecuteServiceResponse)
	if !resp.Success {
		return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("Error executing service %s: %s", svc.Name, resp.ErrorMessage)}
	}
	if needData && len(resp.ResponseData) > 0 {
		v, err := pyval.FromJSON(resp.ResponseData)
		if err != nil {
			return nil, &core.HomeAssistantError{Msg: fmt.Sprintf("Invalid JSON response from %s: %v", svc.Name, err)}
		}
		dict, _ := v.(*pyval.Dict)
		return dict, nil
	}
	return nil, nil
}

func (m *EntryManager) servicesIssueID() string {
	return "service_calls_not_enabled-" + strAny(m.entry.UniqueID())
}

func (e *ESPHome) replaceDevice(entryID, oldMAC, newMAC string) error {
	entry := e.o.ConfigEntries.Entry(entryID)
	if entry == nil {
		return fmt.Errorf("esphome: entry %s not found", entryID)
	}
	newLower := FormatMAC(newMAC)
	oldLower := FormatMAC(oldMAC)
	var newUIDAny any = newLower
	if _, err := e.o.ConfigEntries.Update(entry, configentries.Update{UniqueID: &newUIDAny}); err != nil {
		return err
	}

	upperNew := strings.ToUpper(newLower)
	upperOld := strings.ToUpper(oldLower)

	swapIdents := func(idents [][2]string) ([][2]string, bool) {
		changed := false
		out := make([][2]string, len(idents))
		for i, id := range idents {
			if strings.HasPrefix(id[1], upperOld) {
				out[i] = [2]string{id[0], upperNew + id[1][len(upperOld):]}
				changed = true
			} else {
				out[i] = id
			}
		}
		return out, changed
	}

	if e.o.Registries != nil {
		dr := e.o.Registries.Devices
		er := e.o.Registries.Entities

		for _, dev := range dr.ForConfigEntry(entryID) {
			if slices.Contains(dev.Connections, [2]string{"mac", oldLower}) {
				_, _ = dr.UpdateDevice(dev.ID, registry.DeviceUpdate{
					NewConnections: registry.Set([][2]string{{"mac", newLower}}),
				})
			} else if swapped, ok := swapIdents(dev.Identifiers); ok {
				_, _ = dr.UpdateDevice(dev.ID, registry.DeviceUpdate{
					NewIdentifiers: registry.Set(swapped),
				})
			}
			for _, child := range dr.Children(dev.ID) {
				if swapped, ok := swapIdents(child.Identifiers); ok {
					_, _ = dr.UpdateChildDevice(child.ID, registry.ChildDeviceUpdate{
						NewIdentifiers: registry.Set(swapped),
					})
				}
			}
		}

		for _, ent := range er.ForConfigEntry(entryID) {
			if strings.HasPrefix(ent.UniqueID, upperOld) {
				newUID := upperNew + ent.UniqueID[len(upperOld):]
				if newUID != ent.UniqueID {
					_, _ = er.UpdateEntity(ent.EntityID, registry.EntityUpdate{
						NewUniqueID: registry.Set(newUID),
					})
				}
			}
		}
	}

	store := NewEntryStore(e.o.Hass, entryID, e.o.Store)
	if snap, err := store.Load(); err == nil && snap != nil && snap.DeviceInfo != nil {
		snap.DeviceInfo.MacAddress = upperNew
		_ = store.Save(snap)
	}
	return nil
}

func isLocalHost(host string) bool {
	if net.ParseIP(host) != nil {
		return false
	}
	return strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".local.")
}
