package auth

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/auth"
	"github.com/gonzalop/hago/internal/httpapi"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

// maxLength is probatio.Length(max=n) for strings.
func maxLength(n int) schema.Validator {
	return func(v any) (any, error) {
		if s, ok := v.(string); ok && utf8.RuneCountInString(s) > n {
			return nil, schema.Errorf(fmt.Sprintf("length of value must be at most %d", n))
		}
		return v, nil
	}
}

// match is probatio.Match(pattern).
func match(pattern string) schema.Validator {
	re := regexp.MustCompile(pattern)
	return func(v any) (any, error) {
		s, ok := v.(string)
		if !ok || !re.MatchString(s) {
			return nil, schema.Errorf("does not match the expected pattern")
		}
		return v, nil
	}
}

// handlerPair is [Any(str, None)] with Length(2, 2), coerced to a tuple.
func handlerPair(v any) (any, error) {
	l, ok := v.(*pyval.List)
	if !ok {
		return nil, schema.Errorf("expected list")
	}
	for i, it := range l.Items {
		if _, ok := it.(string); !ok && it != nil {
			return nil, &schema.Invalid{Msg: "expected str or None", Path: []any{i}}
		}
	}
	if len(l.Items) != 2 {
		if len(l.Items) < 2 {
			return nil, schema.Errorf("length of value must be at least 2")
		}
		return nil, schema.Errorf("length of value must be at most 2")
	}
	return l, nil
}

var (
	loginFlowSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("client_id"), schema.All(schema.Str, maxLength(maxURLLength))),
		schema.F(schema.Required("handler"), handlerPair),
		schema.F(schema.Required("redirect_uri"), schema.All(schema.Str, maxLength(maxURLLength))),
		schema.F(schema.Optional("code_challenge"), match(`^[A-Za-z0-9_-]{43}\z`)),
		schema.F(schema.Optional("code_challenge_method"), schema.Str),
		schema.F(schema.Optional("response_type"), schema.Str),
		schema.F(schema.Default("type", "authorize"), schema.Str),
	)
	loginStepSchema = schema.NewDict(schema.AllowExtra, schema.F(schema.Required("client_id"), schema.Str))
	linkUserSchema  = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional("code"), schema.Str),
		schema.F(schema.Optional("client_id"), schema.Str),
	)
)

// readJSON is RequestDataValidator: on failure it writes the 400 and
// returns (nil, the write's error).
func (c *Component) readJSON(w http.ResponseWriter, r *http.Request, s *schema.Dict) (*pyval.Dict, error) {
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	raw, err := pyval.FromJSON(b)
	if err != nil {
		c.log.Error("Invalid JSON received")
		return nil, httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid JSON.", "")
	}
	v, err := s.Validate(raw)
	if err != nil {
		c.log.Error(fmt.Sprintf("Data does not match schema: %v", err))
		return nil, httpapi.JSONMessage(w, r, http.StatusBadRequest, "Message format incorrect: "+err.Error(), "")
	}
	d, _ := v.(*pyval.Dict)
	return d, nil
}

// providers is AuthProvidersView.get.
func (c *Component) providers(w http.ResponseWriter, r *http.Request) error {
	if c.onboard != nil && !c.onboard() {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Onboarding not finished", "onboarding_required")
	}
	remote := httpapi.Info(r).Remote
	if !remote.IsValid() {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid remote IP", "invalid_remote_ip")
	}
	ctx := &auth.FlowContext{IPAddress: remote}
	list := &pyval.List{}
	for _, p := range c.auth.Providers() {
		if p.CanStartLogin(ctx) {
			k := p.Key()
			list.Items = append(list.Items, pyval.DictOf("name", p.Name(), "id", k.Py().(*pyval.List).Items[1], "type", k.Type))
		}
	}
	return httpapi.JSON(w, r, http.StatusOK, pyval.DictOf(
		"providers", list, "preselect_remember_me", httpapi.IsLocal(remote),
	))
}

func (c *Component) loginFlowIndexGet(w http.ResponseWriter, _ *http.Request) error {
	w.WriteHeader(http.StatusMethodNotAllowed)
	return nil
}

// loginFlowCreate is LoginFlowIndexView.post.
func (c *Component) loginFlowCreate(w http.ResponseWriter, r *http.Request) error {
	data, err := c.readJSON(w, r, loginFlowSchema)
	if data == nil {
		return err
	}
	return c.logInvalidAuth(func(w http.ResponseWriter, r *http.Request) error {
		return c.createFlow(w, r, data)
	})(w, r)
}

func (c *Component) createFlow(w http.ResponseWriter, r *http.Request, data *pyval.Dict) error {
	clientID, _ := dictStr(data, "client_id")
	redirectURI, _ := dictStr(data, "redirect_uri")
	if !VerifyClientID(clientID, reqScheme(r), reqHost(r)) {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid client id", "")
	}
	if rt, ok := dictStr(data, "response_type"); ok && rt != "code" {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Response type not supported", "")
	}
	challenge, hasChallenge := dictStr(data, "code_challenge")
	method, hasMethod := dictStr(data, "code_challenge_method")
	if hasMethod && challenge == "" {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "code_challenge required when code_challenge_method is provided", "")
	}
	if hasChallenge && method != "S256" {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Transform algorithm not supported", "")
	}
	hv, _ := data.GetStr("handler")
	items := hv.(*pyval.List).Items
	key := auth.ProviderKey{}
	key.Type, _ = items[0].(string)
	if s, ok := items[1].(string); ok {
		key.ID = &s
	}
	remote := httpapi.Info(r).Remote
	if !remote.IsValid() {
		return errors.New("ValueError: invalid remote address")
	}
	ctx := &auth.FlowContext{IPAddress: remote, RedirectURI: redirectURI}
	if challenge != "" && method != "" {
		ctx.CodeChallenge, ctx.CodeChallengeMethod = challenge, method
	}
	res, err := c.auth.LoginFlow.Init(key, ctx)
	switch {
	case errors.Is(err, auth.ErrUnknownHandler):
		return httpapi.JSONMessage(w, r, http.StatusNotFound, "Invalid handler specified", "")
	case errors.Is(err, auth.ErrUnknownStep):
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Handler does not support init", "")
	case err != nil:
		return err
	}
	return c.flowResultResponse(w, r, clientID, res)
}

// loginFlowGet: HA's get() does not take the flow_id route argument, so
// the call raises TypeError and aiohttp answers 500.
func (c *Component) loginFlowGet(http.ResponseWriter, *http.Request) error {
	return errors.New("TypeError: LoginFlowResourceView.get() got an unexpected keyword argument 'flow_id'")
}

func (c *Component) loginFlowDelete(w http.ResponseWriter, r *http.Request) error {
	if err := c.auth.LoginFlow.Abort(r.PathValue("flow_id")); err != nil {
		return httpapi.JSONMessage(w, r, http.StatusNotFound, "Invalid flow specified", "")
	}
	return httpapi.JSONMessage(w, r, http.StatusOK, "Flow aborted", "")
}

// loginFlowStep is LoginFlowResourceView.post.
func (c *Component) loginFlowStep(w http.ResponseWriter, r *http.Request) error {
	id := r.PathValue("flow_id")
	c.flowsMu.Lock()
	if c.flowsInProgress[id] {
		c.flowsMu.Unlock()
		return httpapi.JSONMessage(w, r, http.StatusConflict, "Flow request already in progress", "")
	}
	c.flowsInProgress[id] = true
	c.flowsMu.Unlock()
	defer func() {
		c.flowsMu.Lock()
		delete(c.flowsInProgress, id)
		c.flowsMu.Unlock()
	}()
	data, err := c.readJSON(w, r, loginStepSchema)
	if data == nil {
		return err
	}
	return c.logInvalidAuth(func(w http.ResponseWriter, r *http.Request) error {
		return c.stepFlow(w, r, id, data)
	})(w, r)
}

func (c *Component) stepFlow(w http.ResponseWriter, r *http.Request, id string, data *pyval.Dict) error {
	clientID, _ := dictStr(data, "client_id")
	data.Delete("client_id")
	if !VerifyClientID(clientID, reqScheme(r), reqHost(r)) {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "Invalid client id", "")
	}
	f, err := c.auth.LoginFlow.Get(id)
	if errors.Is(err, auth.ErrUnknownFlow) {
		return httpapi.JSONMessage(w, r, http.StatusNotFound, "Invalid flow specified", "")
	}
	if err != nil {
		return err
	}
	if f.Context.IPAddress != httpapi.Info(r).Remote {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "IP address changed", "")
	}
	res, err := c.auth.LoginFlow.Configure(id, data)
	if errors.Is(err, auth.ErrUnknownFlow) {
		return httpapi.JSONMessage(w, r, http.StatusNotFound, "Invalid flow specified", "")
	}
	if _, ok := errors.AsType[*auth.InvalidData](err); ok {
		return httpapi.JSONMessage(w, r, http.StatusBadRequest, "User input malformed", "")
	}
	if err != nil {
		return err
	}
	return c.flowResultResponse(w, r, clientID, res)
}

// flowResultResponse is _async_flow_result_to_response.
func (c *Component) flowResultResponse(w http.ResponseWriter, r *http.Request, clientID string, res *auth.FlowResult) error {
	if res.Type != auth.ResultCreateEntry {
		if res.Type == auth.ResultForm && res.Errors != nil {
			if b, _ := res.Errors.GetStr("base"); b == "invalid_auth" || b == "invalid_code" {
				c.http.ProcessWrongLogin(r)
			}
		}
		return httpapi.JSON(w, r, http.StatusOK, res.Py())
	}
	ctx := res.Context
	allowLoopback := ctx.CodeChallenge != "" && ctx.CodeChallengeMethod == "S256"
	if !c.verifier.VerifyRedirectURI(r.Context(), clientID, ctx.RedirectURI, allowLoopback, reqScheme(r), reqHost(r)) {
		return httpapi.JSONMessage(w, r, http.StatusForbidden, "Invalid redirect URI", "")
	}
	if user := c.auth.UserByCredentials(res.Result); user != nil {
		if msg := httpapi.UserNotAllowedDoAuth(user, r); msg != "" {
			return httpapi.JSONMessage(w, r, http.StatusForbidden, "Login blocked: "+msg, "")
		}
	}
	c.http.ProcessSuccessLogin(r)
	var challenge, method *string
	if ctx.CodeChallenge != "" {
		challenge, method = &ctx.CodeChallenge, &ctx.CodeChallengeMethod
	}
	out := res.Py()
	_ = out.Set("result", c.storeResult(clientID, res.Result, challenge, method))
	return httpapi.JSON(w, r, http.StatusOK, out)
}
