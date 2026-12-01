package script

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/gonzalop/hago/internal/automation/condition"
	"github.com/gonzalop/hago/internal/automation/trace"

	"github.com/gonzalop/hago/internal/automation/cv"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// ServiceParams is ServiceParams: a service call prepared from a config.
type ServiceParams struct {
	Domain, Service string
	Data, Target    *pyval.Dict
}

// Dict is the params as a dict (domain, service, service_data, target).
func (p *ServiceParams) Dict() *pyval.Dict {
	return pyval.DictOf("domain", p.Domain, "service", p.Service, "service_data", p.Data, "target", p.Target)
}

func haErr(format string, args ...any) error {
	return &core.HomeAssistantError{Msg: fmt.Sprintf(format, args...)}
}

// PrepareCall is service.async_prepare_call_from_config on a validated
// config.
func (e *Engine) PrepareCall(config *pyval.Dict, vars map[string]any) (*ServiceParams, error) {
	ds, ok := config.GetStr("action")
	if !ok {
		ds, _ = config.GetStr("service_template")
	}
	if t, isTpl := ds.(*cv.Template); isTpl {
		out, err := t.Render(vars)
		if err != nil {
			return nil, haErr("Error rendering service name template: %s", err)
		}
		if ds, err = cv.Service(out); err != nil {
			return nil, haErr("Template rendered invalid service: %s", pyval.Str(out))
		}
	}
	domain, service, _ := strings.Cut(pyval.Str(ds), ".")
	target := pyval.NewDict()
	if conf, ok := config.GetStr("target"); ok {
		if err := e.renderTarget(conf, vars, target); err != nil {
			return nil, err
		}
	}
	data := pyval.NewDict()
	for _, key := range []string{"data", "data_template"} {
		conf, ok := config.GetStr(key)
		if !ok {
			continue
		}
		out, err := cv.RenderComplex(conf, vars, false)
		if err != nil {
			return nil, &core.TranslatedError{Tr: core.Translation{Domain: "homeassistant", Key: "service_data_template_error",
				Placeholders: map[string]string{"error": err.Error()}}}
		}
		d, isDict := out.(*pyval.Dict)
		if !isDict {
			return nil, &core.TranslatedError{Tr: core.Translation{Domain: "homeassistant", Key: "service_data_template_not_dict"}}
		}
		for i := range d.Len() {
			k, x := d.At(i)
			_ = data.Set(k, x)
		}
	}
	if ids, ok := config.GetStr("entity_id"); ok {
		_ = target.Set("entity_id", ids)
	}
	return &ServiceParams{Domain: domain, Service: service, Data: data, Target: target}, nil
}

func (e *Engine) renderTarget(conf any, vars map[string]any, target *pyval.Dict) error {
	var out any
	var err error
	if t, isTpl := conf.(*cv.Template); isTpl {
		out, err = t.Render(vars)
	} else {
		out, err = cv.RenderComplex(conf, vars, false)
	}
	if err != nil {
		return haErr("Error rendering service target template: %s", err)
	}
	d, ok := out.(*pyval.Dict)
	if !ok {
		// dict.update of a non-mapping.
		return &template.Error{Class: "TypeError", Msg: fmt.Sprintf("'%s' object is not iterable", pyval.TypeName(out))}
	}
	for i := range d.Len() {
		k, x := d.At(i)
		_ = target.Set(k, x)
	}
	if ids, ok := target.GetStr(entity.KeyEntityID); ok {
		v, err := cv.CompEntityIDsOrUUIDs(ids)
		if err == nil {
			if l, isList := v.(*pyval.List); isList {
				v, err = condition.ValidateEntityIDs(e.entities(), l)
			}
		}
		if err != nil {
			return haErr("Template rendered invalid entity IDs: %s", pyval.Str(ids))
		}
		_ = target.Set(entity.KeyEntityID, v)
	}
	if ex, ok := target.GetStr(entity.KeyExclude); ok && pyval.Truthy(ex) {
		v, err := entity.ExcludeBlock(ex)
		if err != nil {
			return haErr("Template rendered invalid exclude block: %s", pyval.Str(ex))
		}
		_ = target.Set(entity.KeyExclude, v)
	}
	return nil
}

// mergeTarget is the service_data.update(target) of ServiceRegistry.async_call,
// which the trace's params show: it happens once the action is found and
// the response request is valid.
func mergeTarget(p *ServiceParams, err error) {
	if p.Target.Len() == 0 {
		return
	}
	if errors.Is(err, ErrCancelled) {
		return
	}
	if _, ok := errors.AsType[*core.ServiceNotFound](err); ok {
		return
	}
	if _, ok := errors.AsType[*core.ServiceValidationError](err); ok {
		return
	}
	for i := range p.Target.Len() {
		k, v := p.Target.At(i)
		_ = p.Data.Set(k, v)
	}
}

// callService is _async_step_call_service.
func (r *run) callService(ctx context.Context) error {
	r.stepLog("call service", nil)
	h := r.s.e.Hass
	p, err := r.s.e.PrepareCall(r.action, r.vars.Map())
	if err != nil {
		return err
	}
	rv, hasRV := r.action.GetStr("response_variable")
	if h.Services.Has(p.Domain, p.Service) {
		switch h.Services.SupportsResponseOf(p.Domain, p.Service) {
		case core.ResponseOnly:
			if !hasRV {
				return schema.Errorf(fmt.Sprintf("Script requires 'response_variable' for response data for service call %s.%s", p.Domain, p.Service))
			}
		case core.ResponseNone:
			if hasRV {
				return schema.Errorf(fmt.Sprintf("Script does not support 'response_variable' for service '%s.%s' which does not support response data.", p.Domain, p.Service))
			}
		}
	}
	running := (p.Domain == "automation" && p.Service == "trigger") || p.Domain == "python_script" || p.Domain == "script"
	trace.SetResult(ctx, "params", p.Dict(), "running_script", running)
	var resp *pyval.Dict
	err = r.long(ctx, func(ctx context.Context) error {
		var err error
		resp, err = h.Services.Call(ctx, p.Domain, p.Service, p.Data,
			core.CallOptions{Blocking: true, Context: r.hctx, Target: p.Target, ReturnResponse: hasRV})
		return err
	})
	mergeTarget(p, err)
	if err != nil {
		if err == ErrCancelled || isConfigurationError(err) || isHomeAssistantError(err) {
			return err
		}
		if cont, _ := r.action.GetStr("continue_on_error"); !pyval.Truthy(cont) {
			return err
		}
		return &core.HomeAssistantError{Msg: err.Error()}
	}
	if hasRV && pyval.Truthy(rv) {
		var v any = resp
		if resp == nil {
			v = nil
		}
		r.vars.Set(rv.(string), v)
	}
	return nil
}
