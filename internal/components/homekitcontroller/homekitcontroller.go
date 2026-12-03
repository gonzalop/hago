package homekitcontroller

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/button"
	"github.com/gonzalop/hago/internal/components/climate"
	"github.com/gonzalop/hago/internal/components/cover"
	"github.com/gonzalop/hago/internal/components/fan"
	"github.com/gonzalop/hago/internal/components/light"
	"github.com/gonzalop/hago/internal/components/lock"
	selectent "github.com/gonzalop/hago/internal/components/select"
	"github.com/gonzalop/hago/internal/components/sensor"
	switchcomp "github.com/gonzalop/hago/internal/components/switch"
	"github.com/gonzalop/hago/internal/components/zeroconf"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

var platforms = []string{
	climate.Domain,
	light.Domain,
	switchcomp.Domain,
	lock.Domain,
	cover.Domain,
	fan.Domain,
	sensor.Domain,
	binarysensor.Domain,
	selectent.Domain,
	button.Domain,
}

const (
	defaultPollInterval = 60 * time.Second
	minReconnectBackoff = 2 * time.Second
	maxReconnectBackoff = 60 * time.Second
)

// Options configures the homekit_controller integration.
type Options struct {
	Hass     *core.Hass
	Entries  *configentries.Manager
	Entities *entity.Manager
	Reg      *registry.Registries
	Zeroconf *zeroconf.Zeroconf
	Log      *slog.Logger

	// Optional timing overrides for tests.
	PollInterval     time.Duration
	ReconnectBackoff time.Duration
}

// Integration manages active HomeKit IP pairings.
type Integration struct {
	o   Options
	log *slog.Logger

	mu      sync.Mutex
	devices map[string]*hkDevice // keyed by entry.EntryID
}

// Setup registers the homekit_controller integration with configentries.
func Setup(o Options) *Integration {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	in := &Integration{
		o:       o,
		log:     o.Log.With("component", Domain),
		devices: make(map[string]*hkDevice),
	}

	platMap := make(map[string]configentries.PlatformSetup, len(platforms))
	for _, plat := range platforms {
		p := plat
		platMap[p] = func(ctx context.Context, entry *configentries.Entry, ep *entity.Platform) error {
			return in.setupPlatform(ctx, entry, ep, p)
		}
	}
	o.Entries.Register(&configentries.Integration{
		Domain:    Domain,
		Setup:     in.setupEntry,
		Unload:    in.unloadEntry,
		Remove:    in.removeEntry,
		Platforms: platMap,
		Flow: &configentries.Flow{
			Version: 1,
			New: func(cf *configentries.ConfigFlow) flow.Handler {
				return &configFlow{in: in, cf: cf}
			},
		},
	})

	if o.Zeroconf != nil {
		o.Zeroconf.Subscribe(in.onZeroconfUpdate, nil)
	}
	return in
}

func zeroconfProp(props map[string]string, key string) string {
	if v, ok := props[key]; ok {
		return v
	}
	for k, v := range props {
		if strings.EqualFold(k, key) {
			return v
		}
	}
	return ""
}

func endpointIPs(info zeroconf.ServiceInfo) []string {
	var ips []string
	for _, addr := range info.IPAddresses {
		if !addr.IsLinkLocalUnicast() && !addr.IsUnspecified() {
			ips = append(ips, addr.String())
		}
	}
	if len(ips) == 0 && info.IPAddress.IsValid() {
		ips = append(ips, info.IPAddress.String())
	}
	return ips
}

func endpointUpdatesDict(ip string, ips []string, port int) *pyval.Dict {
	rawIPs := make([]any, 0, len(ips))
	for _, addr := range ips {
		rawIPs = append(rawIPs, addr)
	}
	if len(rawIPs) == 0 && ip != "" {
		rawIPs = append(rawIPs, ip)
	}
	return pyval.DictOf(
		KeyAccessoryIP, ip,
		KeyAccessoryIPs, pyval.NewList(rawIPs...),
		KeyAccessoryPort, int64(port),
	)
}

func (in *Integration) findEntryByHKID(normID string) *configentries.Entry {
	if in.o.Entries == nil || normID == "" {
		return nil
	}
	if e := in.o.Entries.EntryForUniqueID(Domain, normID); e != nil {
		return e
	}
	for _, e := range in.o.Entries.Entries(Domain, false, true) {
		if d := e.Data(); d != nil && normalizeHKID(d.Str(KeyAccessoryPairingID)) == normID {
			return e
		}
	}
	return nil
}

func (in *Integration) persistEntryEndpoint(entry *configentries.Entry, ip string, ips []string, port int) bool {
	if entry == nil || in.o.Entries == nil {
		return false
	}
	data := entry.Data().Copy()
	updates := endpointUpdatesDict(ip, ips, port)
	for i := range updates.Len() {
		k, v := updates.At(i)
		_ = data.Set(k, v)
	}
	changed, err := in.o.Entries.Update(entry, configentries.Update{Data: data})
	if err != nil {
		in.log.Warn("failed to persist accessory endpoint", "entry_id", entry.EntryID, "ip", ip, "port", port, "err", err)
		return false
	}
	if changed {
		in.log.Info("persisted accessory endpoint via zeroconf", "entry_id", entry.EntryID, "ip", ip, "port", port)
	}
	return changed
}

func (in *Integration) onZeroconfUpdate(info zeroconf.ServiceInfo) {
	if !strings.EqualFold(info.Type, "_hap._tcp.local.") || !info.IPAddress.IsValid() || info.Port <= 0 {
		return
	}
	id := normalizeHKID(zeroconfProp(info.Properties, "id"))
	if id == "" {
		return
	}
	ip := info.IPAddress.String()
	ips := endpointIPs(info)

	in.mu.Lock()
	var matched []*hkDevice
	for _, dev := range in.devices {
		if normalizeHKID(dev.uniqueID) == id {
			matched = append(matched, dev)
		}
	}
	in.mu.Unlock()

	if entry := in.findEntryByHKID(id); entry != nil {
		changed := in.persistEntryEndpoint(entry, ip, ips, info.Port)
		if len(matched) == 0 {
			st, _ := entry.State()
			if st == configentries.SetupRetry || (changed && st == configentries.SetupError) {
				_ = in.o.Entries.ScheduleReload(entry.EntryID)
			}
		}
	}

	for _, dev := range matched {
		dev.updateEndpoint(ip, info.Port)
	}
}

func pairingFromEntry(entry *configentries.Entry) (PairingData, error) {
	d := entry.Data()
	if d == nil {
		return PairingData{}, errors.New("homekit_controller: empty config entry data")
	}
	if connType := d.Str(KeyConnection); connType != "" && connType != ConnectionIP {
		return PairingData{}, fmt.Errorf("homekit_controller: unsupported transport %q (only IP is supported)", connType)
	}
	p := PairingData{
		AccessoryPairingID: d.Str(KeyAccessoryPairingID),
		AccessoryIP:        d.Str(KeyAccessoryIP),
		AccessoryLTPK:      d.Str(KeyAccessoryLTPK),
		IOSPairingID:       d.Str(KeyIOSPairingID),
		IOSDeviceLTSK:      d.Str(KeyIOSDeviceLTSK),
		IOSDeviceLTPK:      d.Str(KeyIOSDeviceLTPK),
	}
	if v, ok := d.GetStr(KeyAccessoryPort); ok {
		if port, ok := toInt(v); ok {
			p.AccessoryPort = port
		}
	}
	if p.AccessoryIP == "" {
		if v, ok := d.GetStr(KeyAccessoryIPs); ok {
			switch list := v.(type) {
			case *pyval.List:
				if len(list.Items) > 0 {
					if s, ok := list.Items[0].(string); ok {
						p.AccessoryIP = s
					}
				}
			case []any:
				if len(list) > 0 {
					if s, ok := list[0].(string); ok {
						p.AccessoryIP = s
					}
				}
			}
		}
	}
	if p.AccessoryPairingID == "" || p.AccessoryIP == "" || p.AccessoryPort <= 0 || p.AccessoryLTPK == "" || p.IOSPairingID == "" || p.IOSDeviceLTSK == "" {
		return PairingData{}, errors.New("homekit_controller: incomplete IP pairing data in config entry")
	}
	return p, nil
}

func pairingToDict(p PairingData) *pyval.Dict {
	var rawIPs []any
	for _, ip := range p.AccessoryIPs {
		rawIPs = append(rawIPs, ip)
	}
	if len(rawIPs) == 0 && p.AccessoryIP != "" {
		rawIPs = append(rawIPs, p.AccessoryIP)
	}
	ips := pyval.NewList(rawIPs...)
	return pyval.DictOf(
		KeyConnection, ConnectionIP,
		KeyAccessoryPairingID, p.AccessoryPairingID,
		KeyAccessoryIP, p.AccessoryIP,
		KeyAccessoryIPs, ips,
		KeyAccessoryPort, int64(p.AccessoryPort),
		KeyAccessoryLTPK, p.AccessoryLTPK,
		KeyIOSPairingID, p.IOSPairingID,
		KeyIOSDeviceLTSK, p.IOSDeviceLTSK,
		KeyIOSDeviceLTPK, p.IOSDeviceLTPK,
	)
}

func (in *Integration) setupEntry(ctx context.Context, entry *configentries.Entry) error {
	pairing, err := pairingFromEntry(entry)
	if err != nil {
		return err
	}

	// Refresh IP/port from any already-discovered zeroconf service before dialing.
	if in.o.Zeroconf != nil {
		wantID := normalizeHKID(pairing.AccessoryPairingID)
		for _, svc := range in.o.Zeroconf.Services() {
			if !strings.EqualFold(svc.Type, "_hap._tcp.local.") || !svc.IPAddress.IsValid() || svc.Port <= 0 {
				continue
			}
			if normalizeHKID(zeroconfProp(svc.Properties, "id")) != wantID {
				continue
			}
			ip := svc.IPAddress.String()
			ips := endpointIPs(svc)
			if ip != pairing.AccessoryIP || svc.Port != pairing.AccessoryPort {
				pairing.AccessoryIP = ip
				pairing.AccessoryIPs = ips
				pairing.AccessoryPort = svc.Port
				in.persistEntryEndpoint(entry, ip, ips, svc.Port)
			}
			break
		}
	}

	devCtx, cancel := context.WithCancel(context.Background())
	pollInt := in.o.PollInterval
	if pollInt <= 0 {
		pollInt = defaultPollInterval
	}
	dev := &hkDevice{
		in:    in,
		entry: entry,
		// Preserve exact AccessoryPairingID case to match HA's HKDevice.unique_id
		// (used in device identifiers and entity unique_ids; only the config
		// entry unique_id is lowercased via normalizeHKID).
		uniqueID:     pairing.AccessoryPairingID,
		pairing:      pairing,
		pollInterval: pollInt,
		ctx:          devCtx,
		cancel:       cancel,
		done:         make(chan struct{}),
		endpointCh:   make(chan struct{}, 1),
	}

	// Perform initial Pair-Verify + GET /accessories before forwarding platforms
	// so all entities are ready immediately.
	dialCtx, dialCancel := context.WithTimeout(ctx, 15*time.Second)
	defer dialCancel()
	client, err := dialHAP(dialCtx, pairing, dev.onEvent)
	if err != nil {
		cancel()
		return &core.ConfigEntryNotReady{
			Err: fmt.Errorf("homekit_controller: connect %s:%d: %w", pairing.AccessoryIP, pairing.AccessoryPort, err),
		}
	}
	accessories, err := client.GetAccessories(dialCtx)
	if err != nil {
		_ = client.Close()
		cancel()
		return &core.ConfigEntryNotReady{
			Err: fmt.Errorf("homekit_controller: GET /accessories: %w", err),
		}
	}

	dev.client = client
	dev.entities = buildEntities(dev, accessories)
	dev.chars = make(map[CharID]Characteristic)
	for _, acc := range accessories {
		for _, svc := range acc.Services {
			for _, ch := range svc.Characteristics {
				dev.chars[CharID{AID: acc.AID, IID: ch.IID}] = ch
			}
		}
	}
	dev.collectIDs()

	// Subscribe to push events on the initial connection (best-effort).
	if len(dev.watchIDs) > 0 {
		if err := client.Subscribe(dialCtx, dev.watchIDs); err != nil {
			in.log.Warn("initial event subscribe failed", "hkid", dev.uniqueID, "err", err)
		}
	}
	// Run an initial characteristic poll so entities do not start with stale /accessories cache.
	if err := dev.pollOnce(dialCtx, client); err != nil {
		in.log.Warn("initial characteristic poll failed", "hkid", dev.uniqueID, "err", err)
	}

	in.mu.Lock()
	in.devices[entry.EntryID] = dev
	in.mu.Unlock()

	if err := in.o.Entries.ForwardSetups(ctx, entry, platforms); err != nil {
		in.mu.Lock()
		delete(in.devices, entry.EntryID)
		in.mu.Unlock()
		_ = client.Close()
		cancel()
		return err
	}

	go dev.runLoop()
	return nil
}

func (in *Integration) setupPlatform(ctx context.Context, entry *configentries.Entry, plat *entity.Platform, domain string) error {
	in.mu.Lock()
	dev := in.devices[entry.EntryID]
	in.mu.Unlock()
	if dev == nil {
		return fmt.Errorf("homekit_controller: device for entry %s not found", entry.EntryID)
	}
	var toAdd []entity.Entity
	for _, e := range dev.entities {
		if e.platform() == domain {
			toAdd = append(toAdd, e)
		}
	}
	if len(toAdd) == 0 {
		return nil
	}
	return plat.AddEntities(ctx, toAdd, false, nil)
}

func (in *Integration) unloadEntry(ctx context.Context, entry *configentries.Entry) error {
	in.mu.Lock()
	dev := in.devices[entry.EntryID]
	delete(in.devices, entry.EntryID)
	in.mu.Unlock()

	if dev != nil {
		dev.stop()
	}
	if !in.o.Entries.UnloadPlatforms(ctx, entry, platforms) {
		return fmt.Errorf("homekit_controller: failed to unload platforms for %s", entry.EntryID)
	}
	return nil
}

// hkDevice manages a single paired HAP IP accessory/bridge connection.
type hkDevice struct {
	in           *Integration
	entry        *configentries.Entry
	uniqueID     string
	pollInterval time.Duration

	mu       sync.Mutex
	pairing  PairingData
	client   *hapClient
	entities []hkEntity
	chars    map[CharID]Characteristic // metadata for write conversion
	watchIDs []CharID
	pollIDs  []CharID

	ctx        context.Context
	cancel     context.CancelFunc
	done       chan struct{}
	endpointCh chan struct{}
}

func (d *hkDevice) collectIDs() {
	watchSeen := make(map[CharID]bool)
	pollSeen := make(map[CharID]bool)
	for _, e := range d.entities {
		for _, id := range e.watchIDs() {
			if !watchSeen[id] {
				watchSeen[id] = true
				d.watchIDs = append(d.watchIDs, id)
			}
		}
		for _, id := range e.pollIDs() {
			if !pollSeen[id] {
				pollSeen[id] = true
				d.pollIDs = append(d.pollIDs, id)
			}
		}
	}
}

func (d *hkDevice) updateEndpoint(ip string, port int) {
	d.mu.Lock()
	changed := d.pairing.AccessoryIP != ip || d.pairing.AccessoryPort != port
	if changed {
		d.pairing.AccessoryIP = ip
		d.pairing.AccessoryPort = port
	}
	d.mu.Unlock()
	if changed {
		d.in.log.Info("updated accessory endpoint via zeroconf", "hkid", d.uniqueID, "ip", ip, "port", port)
		select {
		case d.endpointCh <- struct{}{}:
		default:
		}
	}
}

func (d *hkDevice) onEvent(vals []CharValue) {
	m := make(map[CharID]any, len(vals))
	for _, v := range vals {
		m[CharID{AID: v.AID, IID: v.IID}] = v.Value
	}
	for _, e := range d.entities {
		e.applyValues(m)
	}
}

func (d *hkDevice) setAllAvailable(avail bool) {
	for _, e := range d.entities {
		e.setAvailable(avail)
	}
}

func (d *hkDevice) putCharacteristics(ctx context.Context, updates []CharValue) error {
	d.mu.Lock()
	c := d.client
	d.mu.Unlock()
	if c == nil {
		return errors.New("homekit_controller: accessory not connected")
	}
	for i, u := range updates {
		if ch, ok := d.chars[CharID{AID: u.AID, IID: u.IID}]; ok && u.Value != nil {
			updates[i].Value = convertValue(ch, u.Value)
		}
	}
	if err := c.PutCharacteristics(ctx, updates); err != nil {
		return err
	}
	// Per HAP spec §5.8.2, accessories do not echo EVENT/1.0 notifications
	// back to the controller that performed the PUT. Apply the written values
	// locally (matching HA's aiohomekit cache update) so state reflects the
	// write immediately instead of waiting for the 60s poll.
	d.onEvent(updates)
	return nil
}

func (d *hkDevice) pollOnce(ctx context.Context, c *hapClient) error {
	if len(d.pollIDs) == 0 {
		return nil
	}
	pollCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	vals, err := c.GetCharacteristics(pollCtx, d.pollIDs)
	if err != nil {
		return err
	}
	d.onEvent(vals)
	return nil
}

const maxPollFailuresUnavailable = 3

func (in *Integration) removeEntry(ctx context.Context, entry *configentries.Entry) error {
	pairing, err := pairingFromEntry(entry)
	if err != nil || pairing.IOSPairingID == "" {
		return nil
	}
	rmCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c, err := dialHAP(rmCtx, pairing, nil)
	if err != nil {
		in.log.Debug("homekit_controller removeEntry dial skipped", "hkid", pairing.AccessoryPairingID, "err", err)
		return nil
	}
	defer func() { _ = c.Close() }()
	if err := c.RemovePairing(rmCtx, pairing.IOSPairingID); err != nil {
		in.log.Warn("homekit_controller remove pairing failed", "hkid", pairing.AccessoryPairingID, "err", err)
	}
	return nil
}

func (d *hkDevice) runLoop() {
	defer close(d.done)
	baseBackoff := d.in.o.ReconnectBackoff
	if baseBackoff <= 0 {
		baseBackoff = minReconnectBackoff
	}
	backoff := baseBackoff

	for {
		d.mu.Lock()
		c := d.client
		d.mu.Unlock()

		endpointChanged := false
		if c != nil {
			backoff = baseBackoff
			ticker := time.NewTicker(d.pollInterval)
			disconnected := false
			pollFailures := 0
			for !disconnected {
				select {
				case <-d.ctx.Done():
					ticker.Stop()
					_ = c.Close()
					return
				case <-c.Closed():
					disconnected = true
				case <-d.endpointCh:
					_ = c.Close()
					disconnected = true
					endpointChanged = true
				case <-ticker.C:
					if err := d.pollOnce(d.ctx, c); err != nil {
						pollFailures++
						if pollFailures >= maxPollFailuresUnavailable {
							d.in.log.Warn("poll failed, reconnecting", "hkid", d.uniqueID, "failures", pollFailures, "err", err)
							_ = c.Close()
							disconnected = true
						} else {
							d.in.log.Debug("transient poll failure", "hkid", d.uniqueID, "failures", pollFailures, "err", err)
						}
					} else {
						pollFailures = 0
					}
				}
			}
			ticker.Stop()
			d.mu.Lock()
			if d.client == c {
				d.client = nil
			}
			d.mu.Unlock()
			d.setAllAvailable(false)
		}

		// Wait backoff (or early wakeup on zeroconf IP/port change) before reconnecting.
		if !endpointChanged {
			timer := time.NewTimer(backoff)
			select {
			case <-d.ctx.Done():
				timer.Stop()
				return
			case <-d.endpointCh:
				timer.Stop()
			case <-timer.C:
			}
		}

		d.mu.Lock()
		p := d.pairing
		d.mu.Unlock()

		dialCtx, dialCancel := context.WithTimeout(d.ctx, 15*time.Second)
		nc, err := dialHAP(dialCtx, p, d.onEvent)
		if err != nil {
			dialCancel()
			d.in.log.Debug("reconnect failed", "hkid", d.uniqueID, "err", err)
			backoff *= 2
			if backoff > maxReconnectBackoff {
				backoff = maxReconnectBackoff
			}
			continue
		}
		if len(d.watchIDs) > 0 {
			if err := nc.Subscribe(dialCtx, d.watchIDs); err != nil {
				d.in.log.Warn("resubscribe failed", "hkid", d.uniqueID, "err", err)
			}
		}
		_ = d.pollOnce(dialCtx, nc)
		dialCancel()

		d.mu.Lock()
		d.client = nc
		d.mu.Unlock()
		d.setAllAvailable(true)
	}
}

func (d *hkDevice) stop() {
	d.cancel()
	d.mu.Lock()
	c := d.client
	d.client = nil
	d.mu.Unlock()
	if c != nil {
		_ = c.Close()
	}
	<-d.done
}

// --- Config Flow (manual IP pairing) ---

type configFlow struct {
	in       *Integration
	cf       *configentries.ConfigFlow
	host     string
	port     int
	name     string
	category string
}

func (f *configFlow) Step(name string) flow.StepFunc {
	switch name {
	case "user":
		return f.stepUser
	case "zeroconf":
		return f.stepZeroconf
	case "pair":
		return f.stepPair
	default:
		return nil
	}
}

var pinFormatRE = regexp.MustCompile(`^(\d{3})-?(\d{2})-?(\d{3})$`)

var insecureSetupCodes = map[string]bool{
	"00000000": true, "11111111": true, "22222222": true, "33333333": true,
	"44444444": true, "55555555": true, "66666666": true, "77777777": true,
	"88888888": true, "99999999": true, "12345678": true, "87654321": true,
}

func ensurePinFormat(pin string) (formatted string, errKey string) {
	m := pinFormatRE.FindStringSubmatch(strings.TrimSpace(pin))
	if m == nil {
		return "", "invalid_pairing_code"
	}
	digits := m[1] + m[2] + m[3]
	if insecureSetupCodes[digits] {
		return "", "insecure_setup_code"
	}
	return m[1] + "-" + m[2] + "-" + m[3], ""
}

func (f *configFlow) stepUser(input *pyval.Dict) (*flow.Result, error) {
	s := form.New(
		form.Field{Key: schema.Required("host"), Value: form.Str},
		form.Field{Key: schema.Required("port"), Value: form.Str},
		form.Field{Key: schema.Required("pairing_code"), Value: form.Str},
	)
	errs := pyval.NewDict()
	if input == nil {
		return f.cf.ShowForm(flow.FormOpts{StepID: "user", Schema: s, Errors: errs}), nil
	}

	host := strings.TrimSpace(input.Str("host"))
	portStr := strings.TrimSpace(input.Str("port"))
	rawCode := strings.TrimSpace(input.Str("pairing_code"))
	port, err := strconv.Atoi(portStr)

	if host == "" {
		_ = errs.Set("host", "invalid_host")
	}
	if err != nil || port <= 0 || port > 65535 {
		_ = errs.Set("port", "invalid_port")
	}
	code, pinErr := ensurePinFormat(rawCode)
	if pinErr != "" {
		_ = errs.Set("pairing_code", pinErr)
	}
	if errs.Len() > 0 {
		return f.cf.ShowForm(flow.FormOpts{StepID: "user", Schema: s, Errors: errs}), nil
	}

	return f.completePairing(host, port, code, "user", s, errs, nil)
}

func (f *configFlow) completePairing(host string, port int, code, stepID string, s *form.Schema, errs, placeholders *pyval.Dict) (*flow.Result, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	pairing, err := PairSetup(ctx, host, port, code)
	if err != nil {
		f.in.log.Warn("pair-setup failed", "host", host, "port", port, "err", err)
		_ = errs.Set("base", "pairing_failed")
		return f.cf.ShowForm(flow.FormOpts{
			StepID:       stepID,
			Schema:       s,
			Errors:       errs,
			Placeholders: placeholders,
		}), nil
	}

	uid := normalizeHKID(pairing.AccessoryPairingID)
	if _, err := f.cf.SetUniqueID(&uid, false); err != nil {
		return nil, err
	}
	if abort := f.cf.AbortIfUniqueIDConfigured(nil, false); abort != nil {
		return nil, abort
	}

	title := pairing.AccessoryPairingID
	if c, err := dialHAP(ctx, pairing, nil); err == nil {
		if accs, err := c.GetAccessories(ctx); err == nil && len(accs) > 0 {
			if name := accs[0].infoString(CharName); name != "" {
				title = name
			}
		}
		_ = c.Close()
	}

	return f.cf.CreateEntry(configentries.ConfigEntryOpts{
		Title: title,
		Data:  pairingToDict(pairing),
	})
}

func dictPropCI(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	if v, ok := d.GetStr(key); ok {
		if s, ok := v.(string); ok {
			return s
		}
	}
	for i := range d.Len() {
		k, v := d.At(i)
		if ks, ok := k.(string); ok && strings.EqualFold(ks, key) {
			if vs, ok := v.(string); ok {
				return vs
			}
		}
	}
	return ""
}

func (f *configFlow) stepZeroconf(in *pyval.Dict) (*flow.Result, error) {
	if in == nil {
		return f.cf.Abort("invalid_properties", nil, nil), nil
	}
	var props *pyval.Dict
	if p, ok := in.GetStr("properties"); ok {
		props, _ = p.(*pyval.Dict)
	}
	id := normalizeHKID(dictPropCI(props, "id"))
	host := strings.TrimSpace(in.Str("host"))
	var port int
	if pv, ok := in.GetStr("port"); ok {
		port, _ = toInt(pv)
	}
	if id == "" || host == "" || port <= 0 {
		return f.cf.Abort("invalid_properties", nil, nil), nil
	}

	var ips []string
	if av, ok := in.GetStr("addresses"); ok {
		if list, ok := av.(*pyval.List); ok {
			for _, item := range list.Items {
				s, ok := item.(string)
				if !ok {
					continue
				}
				if addr, err := netip.ParseAddr(s); err == nil && !addr.IsLinkLocalUnicast() && !addr.IsUnspecified() {
					ips = append(ips, addr.String())
				}
			}
		}
	}
	if len(ips) == 0 {
		ips = []string{host}
	}

	if _, err := f.cf.SetUniqueID(&id, false); err != nil {
		return nil, err
	}
	updates := endpointUpdatesDict(host, ips, port)
	if abort := f.cf.AbortIfUniqueIDConfigured(updates, false); abort != nil {
		return nil, abort
	}
	if entry := f.in.findEntryByHKID(id); entry != nil {
		changed := f.in.persistEntryEndpoint(entry, host, ips, port)
		st, _ := entry.State()
		if st == configentries.SetupRetry || (changed && st == configentries.SetupError) {
			_ = f.in.o.Entries.ScheduleReload(entry.EntryID)
		}
		return f.cf.Abort("already_configured", nil, nil), nil
	}

	sfStr := dictPropCI(props, "sf")
	sf, err := strconv.Atoi(sfStr)
	if sfStr == "" || err != nil {
		return f.cf.Abort("invalid_properties", nil, nil), nil
	}
	paired := sf&0x01 == 0
	if paired {
		return f.cf.Abort("already_paired", nil, nil), nil
	}

	name := strings.TrimSuffix(in.Str("name"), "._hap._tcp.local.")
	if name == "" {
		name = host
	}
	category := dictPropCI(props, "md")
	if category == "" {
		category = "Accessory"
	}
	f.host = host
	f.port = port
	f.name = name
	f.category = category

	placeholders := pyval.DictOf("name", name, "category", category)
	_ = f.cf.Context().Set("title_placeholders", placeholders)
	return f.stepPair(nil)
}

func (f *configFlow) stepPair(input *pyval.Dict) (*flow.Result, error) {
	s := form.New(
		form.Field{Key: schema.Required("pairing_code"), Value: form.Str},
	)
	errs := pyval.NewDict()
	placeholders := pyval.DictOf("name", f.name, "category", f.category)
	if input == nil {
		return f.cf.ShowForm(flow.FormOpts{
			StepID:       "pair",
			Schema:       s,
			Errors:       errs,
			Placeholders: placeholders,
		}), nil
	}
	code, pinErr := ensurePinFormat(strings.TrimSpace(input.Str("pairing_code")))
	if pinErr != "" {
		_ = errs.Set("pairing_code", pinErr)
		return f.cf.ShowForm(flow.FormOpts{
			StepID:       "pair",
			Schema:       s,
			Errors:       errs,
			Placeholders: placeholders,
		}), nil
	}
	return f.completePairing(f.host, f.port, code, "pair", s, errs, placeholders)
}
