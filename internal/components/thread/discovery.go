package thread

import (
	"encoding/binary"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/components/zeroconf"
	"github.com/gonzalop/hago/internal/pyval"
)

// ThreadServiceType is the mDNS service type advertised by Thread Border Routers.
const ThreadServiceType = "_meshcop._udp.local."

// knownBrands maps MeshCoP vn (vendor name) TXT values to Home Assistant brand slugs.
var knownBrands = map[string]string{
	"Amazon":         "amazon",
	"amazon":         "amazon",
	"Apple":          "apple",
	"Apple Inc.":     "apple",
	"Aqara":          "aqara_gateway",
	"AthomBV":        "homey",
	"eero":           "eero",
	"GL.iNET Inc.":   "glinet",
	"Google Inc.":    "google",
	"Heffeix":        "heffeix",
	"HomeAssistant":  "homeassistant",
	"Home Assistant": "homeassistant",
	"IKEA":           "ikea",
	"Nanoleaf":       "nanoleaf",
	"OpenThread":     "openthread",
	"Samsung":        "samsung",
	"SmartThings":    "smartthings",
	"SMLIGHT":        "smlight",
	"Yeelight":       "yeelight",
}

// RouterDiscoveryData matches HA's ThreadRouterDiscoveryData.
type RouterDiscoveryData struct {
	InstanceName    string
	Addresses       []string
	BorderAgentID   *string
	Brand           *string
	ExtendedAddress string
	ExtendedPanID   string
	ModelName       *string
	NetworkName     *string
	Server          *string
	ThreadVersion   *string
	Unconfigured    *bool
	VendorName      *string
}

func (d RouterDiscoveryData) equal(o RouterDiscoveryData) bool {
	return d.InstanceName == o.InstanceName &&
		slices.Equal(d.Addresses, o.Addresses) &&
		ptrEqual(d.BorderAgentID, o.BorderAgentID) &&
		ptrEqual(d.Brand, o.Brand) &&
		d.ExtendedAddress == o.ExtendedAddress &&
		d.ExtendedPanID == o.ExtendedPanID &&
		ptrEqual(d.ModelName, o.ModelName) &&
		ptrEqual(d.NetworkName, o.NetworkName) &&
		ptrEqual(d.Server, o.Server) &&
		ptrEqual(d.ThreadVersion, o.ThreadVersion) &&
		ptrEqual(d.Unconfigured, o.Unconfigured) &&
		ptrEqual(d.VendorName, o.VendorName)
}

func (d RouterDiscoveryData) pyDict() *pyval.Dict {
	addrs := pyval.NewList()
	for _, a := range d.Addresses {
		addrs.Items = append(addrs.Items, a)
	}
	return pyval.DictOf(
		"instance_name", d.InstanceName,
		"addresses", addrs,
		"border_agent_id", optStr(d.BorderAgentID),
		"brand", optStr(d.Brand),
		"extended_address", d.ExtendedAddress,
		"extended_pan_id", d.ExtendedPanID,
		"model_name", optStr(d.ModelName),
		"network_name", optStr(d.NetworkName),
		"server", optStr(d.Server),
		"thread_version", optStr(d.ThreadVersion),
		"unconfigured", optBool(d.Unconfigured),
		"vendor_name", optStr(d.VendorName),
	)
}

func ptrEqual[T comparable](a, b *T) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func optStr(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

func optBool(p *bool) any {
	if p == nil {
		return nil
	}
	return *p
}

func tryDecodeUTF8(props map[string]string, key string) *string {
	v, ok := props[key]
	if !ok || !utf8.ValidString(v) {
		return nil
	}
	return &v
}

// parseStateBitmap decodes the 4-byte MeshCoP State Bitmap (sb) TXT property.
// Bit 7 (0x80) is BBR Is Active; bits 12..31 are reserved and must be zero.
func parseStateBitmap(b []byte) (isActive bool, ok bool) {
	if len(b) != 4 {
		return false, false
	}
	v := binary.BigEndian.Uint32(b)
	if v>>12 != 0 {
		return false, false
	}
	return (v & (1 << 7)) != 0, true
}

// DiscoveryDataFromService builds RouterDiscoveryData from a resolved
// _meshcop._udp.local. zeroconf ServiceInfo. Returns ok=false if mandatory
// xa (extended address) or xp (extended PAN ID) properties are missing.
func DiscoveryDataFromService(info zeroconf.ServiceInfo) (RouterDiscoveryData, bool) {
	if !strings.EqualFold(info.Type, ThreadServiceType) {
		return RouterDiscoveryData{}, false
	}
	xa := info.Properties["xa"]
	xp := info.Properties["xp"]
	if len(xa) == 0 || len(xp) == 0 {
		return RouterDiscoveryData{}, false
	}

	var borderAgentID *string
	if id, ok := info.Properties["id"]; ok {
		s := hex.EncodeToString([]byte(id))
		borderAgentID = &s
	}

	modelName := tryDecodeUTF8(info.Properties, "mn")
	networkName := tryDecodeUTF8(info.Properties, "nn")
	threadVersion := tryDecodeUTF8(info.Properties, "tv")
	vendorName := tryDecodeUTF8(info.Properties, "vn")

	var server *string
	if info.Hostname != "" {
		h := info.Hostname
		server = &h
	}

	var brand *string
	if vendorName != nil {
		if b, ok := knownBrands[*vendorName]; ok {
			brand = &b
		}
	}

	var unconfigured *bool
	if brand != nil && *brand == "homeassistant" {
		if sb, ok := info.Properties["sb"]; ok {
			if isActive, valid := parseStateBitmap([]byte(sb)); valid && !isActive {
				t := true
				unconfigured = &t
			}
		}
		if _, hasAT := info.Properties["at"]; !hasAT {
			t := true
			unconfigured = &t
		}
	}

	addrs := make([]string, 0, len(info.IPAddresses))
	for _, ip := range info.IPAddresses {
		addrs = append(addrs, ip.String())
	}

	return RouterDiscoveryData{
		InstanceName:    info.InstanceName(),
		Addresses:       addrs,
		BorderAgentID:   borderAgentID,
		Brand:           brand,
		ExtendedAddress: hex.EncodeToString([]byte(xa)),
		ExtendedPanID:   hex.EncodeToString([]byte(xp)),
		ModelName:       modelName,
		NetworkName:     networkName,
		Server:          server,
		ThreadVersion:   threadVersion,
		Unconfigured:    unconfigured,
		VendorName:      vendorName,
	}, true
}

type knownRouter struct {
	extAddr string
	data    RouterDiscoveryData
}

// RouterDiscovery watches zeroconf for _meshcop._udp.local. Thread Border
// Routers and forwards deduplicated discovery/removal notifications.
type RouterDiscovery struct {
	zc           *zeroconf.Zeroconf
	onDiscovered func(key string, data RouterDiscoveryData)
	onRemoved    func(key string)

	mu      sync.Mutex
	known   map[string]knownRouter // full service name -> (extAddr, data)
	unsub   func()
	stopped bool
}

// NewRouterDiscovery creates a RouterDiscovery bound to zc.
func NewRouterDiscovery(zc *zeroconf.Zeroconf, onDiscovered func(string, RouterDiscoveryData), onRemoved func(string)) *RouterDiscovery {
	return &RouterDiscovery{
		zc:           zc,
		onDiscovered: onDiscovered,
		onRemoved:    onRemoved,
		known:        map[string]knownRouter{},
	}
}

// Start begins listening for Thread Border Routers and replays any already
// cached _meshcop._udp.local. services.
func (d *RouterDiscovery) Start() {
	if d.zc == nil {
		return
	}
	unsub := d.zc.Subscribe(d.handleUpdate, d.handleRemove)
	d.mu.Lock()
	if d.stopped {
		d.mu.Unlock()
		unsub()
		return
	}
	d.unsub = unsub
	d.mu.Unlock()

	for _, info := range d.zc.Services() {
		d.mu.Lock()
		stopped := d.stopped
		d.mu.Unlock()
		if stopped {
			return
		}
		d.handleUpdate(info)
	}
}

// Stop unsubscribes from zeroconf updates.
func (d *RouterDiscovery) Stop() {
	d.mu.Lock()
	d.stopped = true
	unsub := d.unsub
	d.unsub = nil
	d.mu.Unlock()
	if unsub != nil {
		unsub()
	}
}

func (d *RouterDiscovery) handleUpdate(info zeroconf.ServiceInfo) {
	data, ok := DiscoveryDataFromService(info)
	if !ok {
		return
	}
	d.mu.Lock()
	if prev, exists := d.known[info.Name]; exists && prev.extAddr == data.ExtendedAddress && prev.data.equal(data) {
		d.mu.Unlock()
		return
	}
	d.known[info.Name] = knownRouter{extAddr: data.ExtendedAddress, data: data}
	d.mu.Unlock()
	if d.onDiscovered != nil {
		d.onDiscovered(data.ExtendedAddress, data)
	}
}

func (d *RouterDiscovery) handleRemove(name string) {
	d.mu.Lock()
	prev, exists := d.known[name]
	if !exists {
		d.mu.Unlock()
		return
	}
	delete(d.known, name)
	d.mu.Unlock()
	if d.onRemoved != nil {
		d.onRemoved(prev.extAddr)
	}
}
