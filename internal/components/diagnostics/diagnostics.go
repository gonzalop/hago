// Package diagnostics implements Home Assistant's diagnostics integration
// (diagnostics/list, diagnostics/get, and /api/diagnostics/... download view).
package diagnostics

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/compat"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// Domain is the diagnostics integration domain.
const Domain = "diagnostics"

// Redacted is the standard placeholder for redacted fields in diagnostics output.
const Redacted = "**REDACTED**"

const (
	typeConfigEntry = "config_entry"
	subTypeDevice   = "device"
)

// Platform defines optional diagnostics callbacks for an integration domain.
type Platform struct {
	ConfigEntry func(ctx context.Context, entry *registry.ConfigEntry) (any, error)
	Device      func(ctx context.Context, entry *registry.ConfigEntry, dev *registry.DeviceEntry) (any, error)
}

// Options configures the diagnostics integration.
type Options struct {
	Registries    *registry.Registries
	ConfigEntries *configentries.Manager
	WS            *wsapi.API
	HTTP          *httpapi.Server
}

// Diagnostics manages registered per-domain diagnostics providers.
type Diagnostics struct {
	opts      Options
	mu        sync.RWMutex
	platforms map[string]Platform
}

var getFields = []schema.Field{
	schema.F(schema.Required("domain"), schema.Str),
}

// Setup registers the diagnostics WebSocket commands and HTTP download view.
func Setup(opts Options) *Diagnostics {
	d := &Diagnostics{
		opts:      opts,
		platforms: make(map[string]Platform),
	}
	if opts.WS != nil {
		opts.WS.Register(&wsapi.Command{
			Type:    "diagnostics/list",
			Admin:   true,
			Handler: d.wsList,
		})
		opts.WS.Register(&wsapi.Command{
			Type:    "diagnostics/get",
			Admin:   true,
			Fields:  getFields,
			Handler: d.wsGet,
		})
	}
	if opts.HTTP != nil {
		opts.HTTP.RegisterView(&httpapi.View{
			URL:       "/api/diagnostics/{d_type}/{d_id}",
			ExtraURLs: []string{"/api/diagnostics/{d_type}/{d_id}/{sub_type}/{sub_id}"},
			Name:      "api:diagnostics",
			Methods: map[string]httpapi.HandlerFunc{
				http.MethodGet: d.httpDownload,
			},
		})
	}
	return d
}

// Register registers a diagnostics platform for an integration domain.
func (d *Diagnostics) Register(domain string, p Platform) {
	if d == nil || domain == "" {
		return
	}
	d.mu.Lock()
	d.platforms[domain] = p
	d.mu.Unlock()
}

func platformEntry(domain string, p Platform) *pyval.Dict {
	return pyval.DictOf(
		"domain", domain,
		"handlers", pyval.DictOf(
			typeConfigEntry, p.ConfigEntry != nil,
			subTypeDevice, p.Device != nil,
		),
	)
}

func (d *Diagnostics) wsList(c *wsapi.Conn, m *wsapi.Msg) error {
	d.mu.RLock()
	domains := make([]string, 0, len(d.platforms))
	for dom := range d.platforms {
		domains = append(domains, dom)
	}
	sort.Strings(domains)
	items := make([]any, 0, len(domains))
	for _, dom := range domains {
		items = append(items, platformEntry(dom, d.platforms[dom]))
	}
	d.mu.RUnlock()

	c.SendResult(m.ID, pyval.NewList(items...))
	return nil
}

func (d *Diagnostics) wsGet(c *wsapi.Conn, m *wsapi.Msg) error {
	dom := m.Str("domain")
	d.mu.RLock()
	p, ok := d.platforms[dom]
	d.mu.RUnlock()
	if !ok {
		c.SendError(m.ID, wsapi.ErrNotFound, "Domain not supported")
		return nil
	}
	c.SendResult(m.ID, platformEntry(dom, p))
	return nil
}

func (d *Diagnostics) httpDownload(w http.ResponseWriter, r *http.Request) error {
	ri := httpapi.Info(r)
	if ri == nil || ri.User == nil || !ri.User.IsAdmin() {
		return &httpapi.StatusError{Code: http.StatusUnauthorized}
	}
	dType := r.PathValue("d_type")
	dID := r.PathValue("d_id")
	subType := r.PathValue("sub_type")
	subID := r.PathValue("sub_id")

	if dType != typeConfigEntry {
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}
	isDevice := subType != ""
	if isDevice && subType != subTypeDevice {
		return &httpapi.StatusError{Code: http.StatusBadRequest}
	}
	if d.opts.ConfigEntries == nil {
		return &httpapi.StatusError{Code: http.StatusNotFound}
	}
	entry := d.opts.ConfigEntries.Get(dID)
	if entry == nil {
		return &httpapi.StatusError{Code: http.StatusNotFound}
	}

	d.mu.RLock()
	p, ok := d.platforms[entry.Domain]
	d.mu.RUnlock()
	if !ok {
		return &httpapi.StatusError{Code: http.StatusNotFound}
	}

	filename := fmt.Sprintf("%s-%s", entry.Domain, entry.EntryID)
	var (
		data any
		err  error
	)
	if !isDevice {
		if p.ConfigEntry == nil {
			return &httpapi.StatusError{Code: http.StatusNotFound}
		}
		data, err = p.ConfigEntry(r.Context(), entry)
		filename = fmt.Sprintf("%s-%s", typeConfigEntry, filename)
	} else {
		if subID == "" {
			return &httpapi.StatusError{Code: http.StatusBadRequest}
		}
		if d.opts.Registries == nil || d.opts.Registries.Devices == nil {
			return &httpapi.StatusError{Code: http.StatusNotFound}
		}
		dev := d.opts.Registries.Devices.Get(subID)
		if dev == nil || len(dev.Composite) > 0 || dev.ConfigEntryID != entry.EntryID {
			return &httpapi.StatusError{Code: http.StatusNotFound}
		}
		if p.Device == nil {
			return &httpapi.StatusError{Code: http.StatusNotFound}
		}
		devName := ""
		if dev.Name != nil {
			devName = *dev.Name
		}
		filename = fmt.Sprintf("%s-%s-%s", filename, devName, dev.ID)
		data, err = p.Device(r.Context(), entry, dev)
	}
	if err != nil {
		return &httpapi.StatusError{Code: http.StatusInternalServerError}
	}

	manifest := map[string]any{"domain": entry.Domain}
	if raw, ok := metadata.File(entry.Domain, "manifest.json"); ok {
		var m map[string]any
		if json.Unmarshal(raw, &m) == nil {
			if owners, ok := m["codeowners"].([]any); ok {
				cleaned := make([]any, 0, len(owners))
				for _, o := range owners {
					if s, ok := o.(string); ok {
						cleaned = append(cleaned, strings.TrimPrefix(s, "@"))
					}
				}
				m["codeowners"] = cleaned
			}
			manifest = m
		}
	}

	payload := map[string]any{
		"home_assistant": map[string]any{
			"installation_type": "hago",
			"version":           compat.HAVersion,
			"os_name":           runtime.GOOS,
			"arch":              runtime.GOARCH,
		},
		"custom_components":    map[string]any{},
		"integration_manifest": manifest,
		"setup_times":          map[string]any{},
		"data":                 data,
		"issues":               []any{},
	}

	out, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return &httpapi.StatusError{Code: http.StatusInternalServerError}
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s.json"`, sanitizeFilename(filename)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(out)
	return nil
}

func sanitizeFilename(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\r' || r == '\n' || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, s)
}
