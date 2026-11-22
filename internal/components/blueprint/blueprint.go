// Package blueprint is the blueprint component: schema validation,
// !input substitution, domain blueprint loading/saving, URL importing
// and the blueprint/* websocket API.
package blueprint

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"time"

	acv "github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/hayaml"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

const importTimeout = 10 * time.Second

// Options configure Setup.
type Options struct {
	Hass       *core.Hass
	WS         *wsapi.API
	HTTPClient *http.Client
}

// Setup returns the blueprint Registry for h and registers blueprint/* WS
// commands when WS is non-nil.
func Setup(h *core.Hass, ws *wsapi.API) *Registry {
	return SetupWithOptions(Options{Hass: h, WS: ws})
}

// SetupWithOptions returns the blueprint Registry for o.Hass and registers
// blueprint/* WS commands on o.WS.
func SetupWithOptions(o Options) *Registry {
	reg := ForHass(o.Hass)
	if o.WS == nil {
		return reg
	}
	client := o.HTTPClient
	var clientMu sync.RWMutex
	getClient := func() *http.Client {
		clientMu.RLock()
		c := client
		clientMu.RUnlock()
		return c
	}

	withDomain := func(fn func(*wsapi.Conn, *wsapi.Msg, *DomainBlueprints) error) func(*wsapi.Conn, *wsapi.Msg) error {
		return func(c *wsapi.Conn, m *wsapi.Msg) error {
			dom, _ := m.Data.GetStr("domain")
			db := reg.Domain(pyval.Str(dom))
			if db == nil {
				c.SendError(m.ID, wsapi.ErrInvalidFormat, "Unsupported domain")
				return nil
			}
			return fn(c, m, db)
		}
	}

	o.WS.Register(&wsapi.Command{
		Type:  "blueprint/list",
		Async: true,
		Admin: true,
		Fields: []schema.Field{
			schema.F(schema.Required("domain"), schema.String),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			dom, _ := m.Data.GetStr("domain")
			db := reg.Domain(pyval.Str(dom))
			results := pyval.NewDict()
			if db == nil {
				c.SendResult(m.ID, results)
				return nil
			}
			for path, entry := range db.GetBlueprints() {
				if entry.Err != nil {
					_ = results.Set(path, pyval.DictOf("error", entry.Err.Error()))
					continue
				}
				_ = results.Set(path, pyval.DictOf("metadata", entry.Blueprint.Metadata()))
			}
			c.SendResult(m.ID, results)
			return nil
		},
	})

	o.WS.Register(&wsapi.Command{
		Type:  "blueprint/import",
		Async: true,
		Admin: true,
		Fields: []schema.Field{
			schema.F(schema.Required("url"), schema.URL),
		},
		Handler: func(c *wsapi.Conn, m *wsapi.Msg) error {
			urlVal, _ := m.Data.GetStr("url")
			ctx, cancel := context.WithTimeout(context.Background(), importTimeout)
			defer cancel()
			imported, err := FetchFromURL(ctx, getClient(), pyval.Str(urlVal))
			if err != nil {
				return err
			}
			domVal, _ := imported.Blueprint.Metadata().GetStr("domain")
			domain := pyval.Str(domVal)
			db := reg.Domain(domain)
			if db == nil {
				c.SendError(m.ID, wsapi.ErrInvalidFormat, "Unsupported domain")
				return nil
			}
			suggestedPath := imported.SuggestedFilename + ".yaml"
			_, bpErr := db.GetBlueprint(suggestedPath)
			exists := bpErr == nil

			var valErrs any
			if l := listToPy(imported.Blueprint.Validate(reg.HAVersion())); l != nil {
				valErrs = l
			}
			c.SendResult(m.ID, pyval.DictOf(
				"suggested_filename", imported.SuggestedFilename,
				"raw_data", imported.RawData,
				"blueprint", pyval.DictOf("metadata", imported.Blueprint.Metadata()),
				"validation_errors", valErrs,
				"exists", exists,
			))
			return nil
		},
	})

	o.WS.Register(&wsapi.Command{
		Type:  "blueprint/save",
		Async: true,
		Admin: true,
		Fields: []schema.Field{
			schema.F(schema.Required("domain"), schema.String),
			schema.F(schema.Required("path"), schema.Path),
			schema.F(schema.Required("yaml"), schema.String),
			schema.F(schema.Optional(ConfSourceURL), schema.URL),
			schema.F(schema.Optional("allow_override"), schema.Bool),
		},
		Handler: withDomain(func(c *wsapi.Conn, m *wsapi.Msg, db *DomainBlueprints) error {
			domVal, _ := m.Data.GetStr("domain")
			domain := pyval.Str(domVal)
			pathVal, _ := m.Data.GetStr("path")
			bpPath := pyval.Str(pathVal)
			yamlVal, _ := m.Data.GetStr("yaml")
			rawYAML := pyval.Str(yamlVal)

			data, err := parseYAMLDict(rawYAML)
			if err != nil {
				c.SendError(m.ID, wsapi.ErrInvalidFormat, err.Error())
				return nil
			}
			bp, err := NewBlueprint(data, SpecOptions{
				ExpectedDomain: domain,
				Schema:         BlueprintSchema,
			})
			if err != nil {
				c.SendError(m.ID, wsapi.ErrInvalidFormat, err.Error())
				return nil
			}
			if srcRaw, ok := m.Data.GetStr(ConfSourceURL); ok {
				s := pyval.Str(srcRaw)
				bp.UpdateMetadata(&s)
			}
			if !strings.HasSuffix(bpPath, ".yaml") {
				bpPath += ".yaml"
			}
			allowOverride := false
			if ovRaw, ok := m.Data.GetStr("allow_override"); ok {
				allowOverride = ovRaw == true
			}
			overridesExisting, err := db.AddBlueprint(context.Background(), bp, bpPath, allowOverride)
			if err != nil {
				if IsKind(err, ErrFileAlreadyExists) {
					c.SendError(m.ID, "already_exists", "File already exists")
					return nil
				}
				return err
			}
			c.SendResult(m.ID, pyval.DictOf("overrides_existing", overridesExisting))
			return nil
		}),
	})

	o.WS.Register(&wsapi.Command{
		Type:  "blueprint/delete",
		Async: true,
		Admin: true,
		Fields: []schema.Field{
			schema.F(schema.Required("domain"), schema.String),
			schema.F(schema.Required("path"), schema.Path),
		},
		Handler: withDomain(func(c *wsapi.Conn, m *wsapi.Msg, db *DomainBlueprints) error {
			pathVal, _ := m.Data.GetStr("path")
			err := db.RemoveBlueprint(pyval.Str(pathVal))
			if err != nil {
				if _, ok := errors.AsType[*Error](err); ok {
					return err
				}
				c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
				return nil
			}
			c.SendResult(m.ID, nil)
			return nil
		}),
	})

	o.WS.Register(&wsapi.Command{
		Type:  "blueprint/substitute",
		Async: true,
		Admin: true,
		Fields: []schema.Field{
			schema.F(schema.Required("domain"), schema.String),
			schema.F(schema.Required("path"), schema.Path),
			schema.F(schema.Required(ConfInput), schema.KeyedBy(schema.Str, acv.MatchAll)),
		},
		Handler: withDomain(func(c *wsapi.Conn, m *wsapi.Msg, db *DomainBlueprints) error {
			pathVal, _ := m.Data.GetStr("path")
			inpVal, _ := m.Data.GetStr(ConfInput)
			bpConf := pyval.DictOf(ConfUseBlueprint, pyval.DictOf("path", pyval.Str(pathVal), ConfInput, inpVal))
			bpInputs, err := db.InputsFromConfig(bpConf)
			if err != nil {
				if _, ok := errors.AsType[*Error](err); ok {
					c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
					return nil
				}
				return err
			}
			substituted, err := bpInputs.Substitute()
			if err != nil {
				if _, ok := errors.AsType[*hayaml.UndefinedSubstitutionError](err); ok {
					c.SendError(m.ID, wsapi.ErrUnknownError, err.Error())
					return nil
				}
				return err
			}
			c.SendResult(m.ID, pyval.DictOf("substituted_config", substituted))
			return nil
		}),
	})

	return reg
}
