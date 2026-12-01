package core

import (
	"context"
	"errors"
	"log/slog"
	"sort"
	"strings"
	"sync"

	"github.com/gonzalop/hago/internal/metadata"
	"github.com/gonzalop/hago/internal/pyval"
)

// SupportsResponse says whether a service returns response data.
type SupportsResponse string

// SupportsResponse values.
const (
	ResponseNone     SupportsResponse = "none"
	ResponseOptional SupportsResponse = "optional"
	ResponseOnly     SupportsResponse = "only"
)

// ServiceCall is one invocation of a service.
type ServiceCall struct {
	Domain         string
	Service        string
	Data           *pyval.Dict // validated data; read-only
	Context        *Context
	ReturnResponse bool
}

// ServiceHandler runs a service. The response is only used when the caller
// asked for one.
type ServiceHandler func(ctx context.Context, call *ServiceCall) (*pyval.Dict, error)

// ServiceSchema validates and coerces service data.
type ServiceSchema func(data *pyval.Dict) (*pyval.Dict, error)

// Service is a registered service.
type Service struct {
	Handler          ServiceHandler
	Schema           ServiceSchema
	SupportsResponse SupportsResponse
}

// ServiceRegistry holds the registered services.
type ServiceRegistry struct {
	bus *Bus
	log *slog.Logger

	mu       sync.RWMutex
	services map[string]map[string]*Service
	// order keeps registration order of domains ("light") and services
	// ("light.turn_on"), as HA's dicts do.
	order map[string]uint64
	seq   uint64
	// descriptions are SERVICE_DESCRIPTION_CACHE's set entries, by
	// "domain.service".
	descriptions map[string]*pyval.Dict
}

// NewServiceRegistry returns an empty registry firing on bus.
func NewServiceRegistry(bus *Bus, log *slog.Logger) *ServiceRegistry {
	if log == nil {
		log = slog.Default()
	}
	return &ServiceRegistry{bus: bus, log: log, services: map[string]map[string]*Service{}, order: map[string]uint64{}}
}

// Register adds or replaces a service and fires service_registered.
func (r *ServiceRegistry) Register(domain, service string, s *Service) {
	domain, service = strings.ToLower(domain), strings.ToLower(service)
	if s.SupportsResponse == "" {
		s.SupportsResponse = ResponseNone
	}
	r.mu.Lock()
	if r.services[domain] == nil {
		r.services[domain] = map[string]*Service{}
		r.seq++
		r.order[domain] = r.seq
	}
	if _, ok := r.services[domain][service]; !ok {
		r.seq++
		r.order[domain+"."+service] = r.seq
	} else {
		delete(r.descriptions, domain+"."+service)
	}
	r.services[domain][service] = s
	r.mu.Unlock()
	_ = r.bus.Fire(EventServiceRegistered, pyval.DictOf("domain", domain, "service", service), OriginLocal, nil)
}

// Remove removes a service and fires service_removed.
func (r *ServiceRegistry) Remove(domain, service string) {
	domain, service = strings.ToLower(domain), strings.ToLower(service)
	r.mu.Lock()
	if _, ok := r.services[domain][service]; !ok {
		r.mu.Unlock()
		r.log.Warn("Unable to remove unknown service", "domain", domain, "service", service)
		return
	}
	r.removeLocked(domain, service)
	r.mu.Unlock()
	_ = r.bus.Fire(EventServiceRemoved, pyval.DictOf("domain", domain, "service", service), OriginLocal, nil)
}

// RemoveIfMatch removes the service only if it is still registered with target.
// Returns true if the service was removed.
func (r *ServiceRegistry) RemoveIfMatch(domain, service string, target *Service) bool {
	domain, service = strings.ToLower(domain), strings.ToLower(service)
	r.mu.Lock()
	if r.services[domain][service] != target {
		r.mu.Unlock()
		return false
	}
	r.removeLocked(domain, service)
	r.mu.Unlock()
	_ = r.bus.Fire(EventServiceRemoved, pyval.DictOf("domain", domain, "service", service), OriginLocal, nil)
	return true
}

func (r *ServiceRegistry) removeLocked(domain, service string) {
	delete(r.services[domain], service)
	delete(r.order, domain+"."+service)
	delete(r.descriptions, domain+"."+service)
	if len(r.services[domain]) == 0 {
		delete(r.services, domain)
		delete(r.order, domain)
	}
}

// SetDescription is async_set_service_schema: desc (name, description,
// fields, target) replaces the services.yaml description of the service. The
// response key comes from the registered service.
func (r *ServiceRegistry) SetDescription(domain, service string, desc *pyval.Dict) {
	domain, service = strings.ToLower(domain), strings.ToLower(service)
	if desc == nil {
		desc = pyval.NewDict()
	}
	out := pyval.NewDict()
	for _, k := range []string{"name", "description"} {
		v, ok := desc.GetStr(k)
		if !ok {
			v = ""
		}
		_ = out.Set(k, v)
	}
	fields, ok := desc.GetStr("fields")
	if !ok {
		fields = pyval.NewDict()
	}
	_ = out.Set("fields", fields)
	if target, ok := desc.GetStr("target"); ok && target != nil {
		_ = out.Set("target", target)
	}
	if resp := r.SupportsResponseOf(domain, service); resp != ResponseNone {
		_ = out.Set("response", pyval.DictOf("optional", resp == ResponseOptional))
	}
	r.mu.Lock()
	if r.descriptions == nil {
		r.descriptions = map[string]*pyval.Dict{}
	}
	r.descriptions[domain+"."+service] = out
	r.mu.Unlock()
}

// Description returns the description SetDescription set, nil if none.
func (r *ServiceRegistry) Description(domain, service string) *pyval.Dict {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.descriptions[domain+"."+service]
}

// Has reports whether a service exists.
func (r *ServiceRegistry) Has(domain, service string) bool {
	return r.lookup(domain, service) != nil
}

func (r *ServiceRegistry) lookup(domain, service string) *Service {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if s := r.services[domain][service]; s != nil {
		return s
	}
	return r.services[strings.ToLower(domain)][strings.ToLower(service)]
}

// SupportsResponseOf returns a service's response support, none if unknown.
func (r *ServiceRegistry) SupportsResponseOf(domain, service string) SupportsResponse {
	if s := r.lookup(domain, service); s != nil {
		return s.SupportsResponse
	}
	return ResponseNone
}

// Domains returns the registered services per domain, sorted.
func (r *ServiceRegistry) Domains() map[string][]string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make(map[string][]string, len(r.services))
	for d, svcs := range r.services {
		names := make([]string, 0, len(svcs))
		for n := range svcs {
			names = append(names, n)
		}
		sort.Strings(names)
		out[d] = names
	}
	return out
}

// DomainServices is one domain's services in registration order.
type DomainServices struct {
	Domain   string
	Names    []string
	Services []*Service
}

// Ordered returns the services by domain, both in registration order
// (async_services_internal).
func (r *ServiceRegistry) Ordered() []DomainServices {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]DomainServices, 0, len(r.services))
	for d, svcs := range r.services {
		ds := DomainServices{Domain: d}
		for n := range svcs {
			ds.Names = append(ds.Names, n)
		}
		sort.Slice(ds.Names, func(i, j int) bool { return r.order[d+"."+ds.Names[i]] < r.order[d+"."+ds.Names[j]] })
		for _, n := range ds.Names {
			ds.Services = append(ds.Services, svcs[n])
		}
		out = append(out, ds)
	}
	sort.Slice(out, func(i, j int) bool { return r.order[out[i].Domain] < r.order[out[j].Domain] })
	return out
}

// CallOptions are the optional arguments of Call.
type CallOptions struct {
	Blocking       bool
	Context        *Context
	Target         *pyval.Dict
	ReturnResponse bool
}

// ServiceValidationError is a translatable validation error (HA's
// ServiceValidationError with a translation key), or a plain one with
// Message when TranslationKey is empty.
type ServiceValidationError struct {
	TranslationDomain string
	TranslationKey    string
	Placeholders      map[string]string
	// Order is the placeholders' order (HA's dict order); nil sorts them.
	Order []string
	// Message is str(err): the message when there is no translation, or
	// what overrides __str__.
	Message string
}

func (e *ServiceValidationError) Error() string {
	if e.TranslationKey == "" || e.Message != "" {
		return e.Message
	}
	return Translate(e.TranslationDomain, "exceptions", e.TranslationKey, e.Placeholders)
}

// ServiceNotFound is raised when calling an unknown service.
type ServiceNotFound struct{ Domain, Service string }

func (e *ServiceNotFound) Error() string {
	return Translate("homeassistant", "exceptions", "service_not_found", map[string]string{"domain": e.Domain, "service": e.Service})
}

// ErrServiceNotFound matches ServiceNotFound with errors.Is.
var ErrServiceNotFound = errors.New("service not found")

// Is supports errors.Is(err, ErrServiceNotFound).
func (e *ServiceNotFound) Is(target error) bool { return target == ErrServiceNotFound }

// Call invokes a service. With Blocking it runs the handler in the calling
// goroutine and returns its response (when ReturnResponse); otherwise it
// starts the handler in a new goroutine and returns immediately.
func (r *ServiceRegistry) Call(ctx context.Context, domain, service string, data *pyval.Dict, o CallOptions) (*pyval.Dict, error) {
	callCtx := o.Context
	if callCtx == nil {
		callCtx = NewContext("", "")
	}
	if data == nil {
		data = pyval.NewDict()
	}
	h := r.lookup(domain, service)
	if h == nil {
		return nil, &ServiceNotFound{Domain: strings.ToLower(domain), Service: strings.ToLower(service)}
	}
	domain, service = strings.ToLower(domain), strings.ToLower(service)
	switch {
	case o.ReturnResponse && !o.Blocking:
		return nil, &ServiceValidationError{"homeassistant", "service_should_be_blocking",
			map[string]string{"return_response": "return_response=True", "non_blocking_argument": "blocking=False"}, nil, ""}
	case o.ReturnResponse && h.SupportsResponse == ResponseNone:
		return nil, &ServiceValidationError{"homeassistant", "service_does_not_support_response",
			map[string]string{"return_response": "return_response=True"}, nil, ""}
	case !o.ReturnResponse && h.SupportsResponse == ResponseOnly:
		return nil, &ServiceValidationError{"homeassistant", "service_lacks_response_request",
			map[string]string{"return_response": "return_response=True"}, nil, ""}
	}
	if o.Target != nil {
		data = data.Copy()
		for i := range o.Target.Len() {
			k, v := o.Target.At(i)
			_ = data.Set(k, v)
		}
	}
	processed := data
	if h.Schema != nil {
		var err error
		if processed, err = h.Schema(data); err != nil {
			return nil, err
		}
	}
	call := &ServiceCall{Domain: domain, Service: service, Data: processed, Context: callCtx, ReturnResponse: o.ReturnResponse}
	_ = r.bus.Fire(EventCallService, pyval.DictOf("domain", domain, "service", service, "service_data", data), OriginLocal, callCtx)
	if !o.Blocking {
		go func() {
			defer func() {
				if p := recover(); p != nil {
					r.log.Error("Error executing service", "service", domain+"."+service, "panic", p)
				}
			}()
			if _, err := h.Handler(context.WithoutCancel(ctx), call); err != nil {
				r.log.Error("Error executing service", "service", domain+"."+service, "err", err)
			}
		}()
		return nil, nil
	}
	resp, err := h.Handler(ctx, call)
	if err != nil || !o.ReturnResponse {
		return nil, err
	}
	if resp == nil {
		return nil, &ServiceValidationError{"homeassistant", "service_reponse_invalid",
			map[string]string{"response_data_type": "<class 'NoneType'>"}, nil, ""}
	}
	return resp, nil
}

// Translate renders an English message from embedded strings.json:
// <domain>.<category>.<key>.message with {placeholders} substituted; as
// in async_get_exception_message, the message loses its trailing periods.
func Translate(domain, category, key string, placeholders map[string]string) string {
	msg := key
	if b, ok := metadata.File(domain, "strings.json"); ok {
		if v, err := pyval.FromJSON(b); err == nil {
			if m, ok := lookupPath(v, category, key, "message"); ok {
				msg = strings.TrimRight(m, ".")
			}
		}
	}
	for k, v := range placeholders {
		msg = strings.ReplaceAll(msg, "{"+k+"}", v)
	}
	return msg
}

func lookupPath(v any, path ...string) (string, bool) {
	for _, p := range path {
		d, ok := v.(*pyval.Dict)
		if !ok {
			return "", false
		}
		if v, ok = d.GetStr(p); !ok {
			return "", false
		}
	}
	s, ok := v.(string)
	return s, ok
}
