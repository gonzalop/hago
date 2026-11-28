package repairs

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
)

// FixFlowFactory creates a custom repair flow handler for an issue
// (RepairsProtocol.async_create_fix_flow).
type FixFlowFactory func(f *flow.Flow, issueID string, data *pyval.Dict) (flow.Handler, error)

// Repairs manages repair fix flows and registered domain handlers.
type Repairs struct {
	issues *registry.IssueRegistry
	fm     *flow.Manager
	log    *slog.Logger

	mu       sync.RWMutex
	handlers map[string]FixFlowFactory
}

func newRepairs(o Options) *Repairs {
	log := slog.Default()
	if o.Hass != nil && o.Hass.Log != nil {
		log = o.Hass.Log
	}
	r := &Repairs{
		issues:   o.Issues,
		log:      log,
		handlers: map[string]FixFlowFactory{},
	}
	r.fm = flow.NewManager(flow.Options{
		Hass:  o.Hass,
		Hooks: repairsHooks{r: r},
		Log:   log,
	})
	return r
}

// FlowManager returns the underlying repair flow manager.
func (r *Repairs) FlowManager() *flow.Manager { return r.fm }

// RegisterHandler registers a custom repair flow factory for domain.
func (r *Repairs) RegisterHandler(domain string, fn FixFlowFactory) {
	r.mu.Lock()
	r.handlers[domain] = fn
	r.mu.Unlock()
}

type repairsHooks struct{ r *Repairs }

func (h repairsHooks) CreateFlow(f *flow.Flow, ctx *pyval.Dict, _ *pyval.Dict) (flow.Handler, error) {
	domain := pyval.Str(f.Handler)
	v, ok := ctx.GetStr("issue_id")
	if !ok {
		return nil, &flow.UnknownStep{Msg: "issue_id was not set in context"}
	}
	issueID := pyval.Str(v)
	issue := h.r.issues.Get(domain, issueID)
	if issue == nil || issue.IsFixable == nil || !*issue.IsFixable {
		reason := "not fixable"
		if issue == nil {
			reason = "not found"
		}
		return nil, &flow.UnknownStep{Msg: fmt.Sprintf("issue id %s is %s", issueID, reason)}
	}
	h.r.mu.RLock()
	factory := h.r.handlers[domain]
	h.r.mu.RUnlock()
	if factory != nil {
		return factory(f, issueID, issue.Data)
	}
	return ConfirmRepairFlow(f, h.r.issues, domain, issueID), nil
}

func (h repairsHooks) FinishFlow(f *flow.Flow, res *flow.Result) (*flow.Result, error) {
	if res.Type != flow.Abort {
		domain := pyval.Str(f.Handler)
		if v, ok := f.ContextValue("issue_id"); ok {
			h.r.issues.Delete(domain, pyval.Str(v))
		}
	}
	return res, nil
}

func (repairsHooks) Removed(*flow.Flow) {}

// ConfirmRepairFlow is ConfirmRepairFlow: init -> confirm form -> create_entry.
func ConfirmRepairFlow(f *flow.Flow, issues *registry.IssueRegistry, domain, issueID string) flow.Handler {
	confirm := func(input *pyval.Dict) (*flow.Result, error) {
		if input != nil {
			return f.CreateEntry(flow.EntryOpts{Data: pyval.NewDict()}), nil
		}
		var placeholders *pyval.Dict
		if is := issues.Get(domain, issueID); is != nil {
			placeholders = is.TranslationPlaceholders
		}
		return f.ShowForm(flow.FormOpts{
			StepID:       "confirm",
			Schema:       form.New(),
			Placeholders: placeholders,
		}), nil
	}
	return flow.Steps{
		"init": func(_ *pyval.Dict) (*flow.Result, error) {
			return confirm(nil)
		},
		"confirm": confirm,
	}
}

var repairsInitSchema = schema.NewDict(schema.AllowExtra,
	schema.F(schema.Required("handler"), schema.Str),
	schema.F(schema.Required("issue_id"), schema.Str),
)

var repairsStepSchema = schema.NewDict(schema.AllowExtra)

func requireAdmin(r *http.Request) error {
	if u, _ := httpapi.Info(r).User.(*auth.User); u == nil || !u.IsAdmin() {
		return &core.Unauthorized{PermCategory: auth.CatConfigEntries, Permission: auth.PolicyEdit}
	}
	return nil
}

func (r *Repairs) registerViews(srv *httpapi.Server) {
	if srv == nil {
		return
	}
	reply := func(w http.ResponseWriter, req *http.Request, res *flow.Result, err error) error {
		if uf, ok := errors.AsType[*flow.UnknownFlow](err); ok {
			msg := "Unknown flow"
			if uf.Msg != "" {
				msg += ": " + uf.Msg
			}
			return httpapi.JSONMessage(w, req, http.StatusNotFound, msg, "")
		}
		if us, ok := errors.AsType[*flow.UnknownStep](err); ok {
			return httpapi.JSONMessage(w, req, http.StatusBadRequest, us.Msg, "")
		}
		if inv, ok := errors.AsType[*flow.InvalidData](err); ok {
			return httpapi.JSON(w, req, http.StatusBadRequest, pyval.DictOf("errors", inv.SchemaErrors))
		}
		if err != nil {
			return err
		}
		return httpapi.JSON(w, req, http.StatusOK, res.JSON())
	}

	_ = srv.RegisterView(&httpapi.View{
		URL:  "/api/repairs/issues/fix",
		Name: "api:repairs:issues:fix",
		Methods: map[string]httpapi.HandlerFunc{
			http.MethodPost: func(w http.ResponseWriter, req *http.Request) error {
				if err := requireAdmin(req); err != nil {
					return err
				}
				data, err := httpapi.ReadJSON(w, req, r.log, repairsInitSchema, false)
				if data == nil {
					return err
				}
				handlerV, _ := data.GetStr("handler")
				issueV, _ := data.GetStr("issue_id")
				issueID := pyval.Str(issueV)
				res, err := r.fm.Init(pyval.Str(handlerV), pyval.DictOf("issue_id", issueID), pyval.DictOf("issue_id", issueID))
				return reply(w, req, res, err)
			},
		},
	})

	_ = srv.RegisterView(&httpapi.View{
		URL:  "/api/repairs/issues/fix/{flow_id}",
		Name: "api:repairs:issues:fix:resource",
		Methods: map[string]httpapi.HandlerFunc{
			http.MethodGet: func(w http.ResponseWriter, req *http.Request) error {
				if err := requireAdmin(req); err != nil {
					return err
				}
				res, err := r.fm.Configure(req.PathValue("flow_id"), nil)
				return reply(w, req, res, err)
			},
			http.MethodPost: func(w http.ResponseWriter, req *http.Request) error {
				if err := requireAdmin(req); err != nil {
					return err
				}
				data, err := httpapi.ReadJSON(w, req, r.log, repairsStepSchema, true)
				if err != nil {
					return err
				}
				if data == nil {
					data = pyval.NewDict()
				}
				res, err := r.fm.Configure(req.PathValue("flow_id"), data)
				return reply(w, req, res, err)
			},
			http.MethodDelete: func(w http.ResponseWriter, req *http.Request) error {
				if err := requireAdmin(req); err != nil {
					return err
				}
				if err := r.fm.Abort(req.PathValue("flow_id")); err != nil {
					return reply(w, req, nil, err)
				}
				return httpapi.JSON(w, req, http.StatusOK, nil)
			},
		},
	})
}
