// Package diagnostics implements Home Assistant's diagnostics integration
// (diagnostics/list, diagnostics/get, and /api/diagnostics/... download view).
package diagnostics

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/systeminfo"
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
	Hass          *core.Hass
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

	tz := "UTC"
	if d.opts.Hass != nil && d.opts.Hass.TimeZone() != nil {
		tz = d.opts.Hass.TimeZone().String()
	}
	sysInfo := json.RawMessage("{}")
	if s, err := pyval.JSONDumps(systeminfo.Info(tz), pyval.JSONOptions{}); err == nil {
		sysInfo = json.RawMessage(s)
	}

	issues := []any{}
	if d.opts.Registries != nil && d.opts.Registries.Issues != nil {
		for _, iss := range d.opts.Registries.Issues.List() {
			if iss.Domain != entry.Domain {
				continue
			}
			if s, err := pyval.JSONDumps(iss.ToJSON(), pyval.JSONOptions{}); err == nil {
				issues = append(issues, json.RawMessage(s))
			}
		}
	}

	payload := map[string]any{
		"home_assistant":       sysInfo,
		"custom_components":    map[string]any{},
		"integration_manifest": manifest,
		"setup_times":          map[string]any{},
		"data":                 data,
		"issues":               issues,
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

// RedactData recursively redacts keys in toRedact from maps, slices, *pyval.Dict,
// and *pyval.List, matching HA's diagnostics.async_redact_data.
// Nil values and empty strings are left untouched.
func RedactData(data any, toRedact ...string) any {
	if len(toRedact) == 0 || data == nil {
		return data
	}
	redact := make(map[string]struct{}, len(toRedact))
	for _, k := range toRedact {
		redact[k] = struct{}{}
	}
	return redactValue(data, redact)
}

func redactValue(data any, redact map[string]struct{}) any {
	switch v := data.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, val := range v {
			if val == nil {
				out[k] = nil
				continue
			}
			if s, ok := val.(string); ok && s == "" {
				out[k] = ""
				continue
			}
			if _, ok := redact[k]; ok {
				out[k] = Redacted
			} else {
				out[k] = redactValue(val, redact)
			}
		}
		return out
	case *pyval.Dict:
		if v == nil {
			return nil
		}
		out := pyval.NewDict()
		for i := range v.Len() {
			k, val := v.At(i)
			if val == nil {
				_ = out.Set(k, nil)
				continue
			}
			if s, ok := val.(string); ok && s == "" {
				_ = out.Set(k, "")
				continue
			}
			if ks, ok := k.(string); ok {
				if _, hit := redact[ks]; hit {
					_ = out.Set(k, Redacted)
					continue
				}
			}
			_ = out.Set(k, redactValue(val, redact))
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = redactValue(item, redact)
		}
		return out
	case *pyval.List:
		if v == nil {
			return nil
		}
		items := make([]any, len(v.Items))
		for i, item := range v.Items {
			items[i] = redactValue(item, redact)
		}
		return pyval.NewList(items...)
	default:
		return data
	}
}

func sanitizeFilename(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '"' || r == '\r' || r == '\n' || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, s)
}
