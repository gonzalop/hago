// Package restcommand implements Home Assistant's rest_command integration
// (homeassistant/components/rest_command): exposes configured HTTP requests as
// services with Jinja templating for URL, payload, and headers, basic and
// digest auth, optional structured response data, and rest_command.reload.
//
// shortcut: HTTP Digest Auth uses rest.BuildDigestAuth (MD5 and SHA-256 auth
// qop; auth-int is not implemented).
// shortcut: response bodies are capped at maxResponseBytes (10 MiB) to bound
// memory usage on untrusted endpoints.
package restcommand

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/components/rest"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

// Domain and default constants matching homeassistant/components/rest_command.
const (
	Domain           = "rest_command"
	ServiceReload    = "reload"
	DefaultTimeout   = 10
	DefaultMethod    = "get"
	DefaultVerifySSL = true

	maxResponseBytes = 10 << 20 // 10 MiB
)

var (
	supportedMethods = []any{"get", "patch", "post", "put", "delete"}
	authMethods      = []any{"basic", "digest"}
	noColonRe        = regexp.MustCompile(`^[^:]*$`)
)

// HasConfig reports whether c contains a rest_command: section.
func HasConfig(c *config.Config) bool {
	if c == nil || c.Data == nil {
		return false
	}
	_, ok := c.Data.GetStr(Domain)
	return ok
}

func templateValidator(env *template.Env) schema.Validator {
	return func(v any) (any, error) {
		switch v.(type) {
		case nil:
			return nil, schema.Errorf("template value is None")
		case *pyval.List, *pyval.Dict:
			return nil, schema.Errorf("template value should be a string")
		}
		s := pyval.Str(v)
		if env != nil && template.IsTemplateString(s) {
			if _, err := env.Compile(s); err != nil {
				return nil, schema.Errorf("invalid template (" + template.AsError(err).Error() + ")")
			}
		}
		return s, nil
	}
}

func noColon(v any) (any, error) {
	s, ok := v.(string)
	if !ok {
		return nil, schema.Errorf("expected string")
	}
	if !noColonRe.MatchString(s) {
		return nil, schema.Errorf("does not match regular expression ^[^:]*$")
	}
	return s, nil
}

// CommandSchema validates a single rest_command entry.
func CommandSchema(env *template.Env) schema.Validator {
	tmpl := templateValidator(env)
	return schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("url"), tmpl),
		schema.F(schema.Default("method", DefaultMethod), schema.All(schema.Lower, schema.In(supportedMethods...))),
		schema.F(schema.Optional("headers"), schema.StrKeyed(tmpl)),
		schema.F(schema.Optional("authentication"), schema.In(authMethods...)),
		schema.F(schema.Inclusive("username", "authentication"), schema.All(schema.String, noColon)),
		schema.F(schema.Inclusive("password", "authentication"), schema.String),
		schema.F(schema.Optional("payload"), tmpl),
		schema.F(schema.Default("timeout", int64(DefaultTimeout)), schema.CoerceInt),
		schema.F(schema.Optional("content_type"), schema.String),
		schema.F(schema.Default("verify_ssl", DefaultVerifySSL), schema.Boolean),
		schema.F(schema.Default("insecure_cipher", false), schema.Boolean),
		schema.F(schema.Default("skip_url_encoding", false), schema.Boolean),
	).Schema()
}

// ConfigSchema mirrors rest_command's CONFIG_SCHEMA.
func ConfigSchema(env *template.Env) schema.Validator {
	return schema.NewDict(schema.AllowExtra,
		schema.F(schema.Optional(Domain), schema.SlugKeys(CommandSchema(env))),
	).Schema()
}

// Check validates the rest_command: section for internal/checkconfig.
func Check(env *template.Env, c *config.Config) (any, error) {
	if c == nil || c.Data == nil {
		return nil, nil
	}
	v, err := ConfigSchema(env)(c.Data)
	if err != nil {
		return nil, err
	}
	d, _ := v.(*pyval.Dict)
	if d == nil {
		return nil, nil
	}
	sec, _ := d.GetStr(Domain)
	return sec, nil
}

// Options configures Setup.
type Options struct {
	Hass      *core.Hass
	Config    *config.Config
	Templates *template.Env
	Load      func() (*config.Config, error)
	Offline   bool
	Log       *slog.Logger
}

// Integration manages registered rest_command services.
type Integration struct {
	o        Options
	reloadMu sync.Mutex
	mu       sync.Mutex
	commands []string
	clients  []*http.Client
}

type commandSpec struct {
	name            string
	urlTmpl         string
	method          string
	headersTmpl     map[string]string
	authentication  string
	username        string
	password        string
	hasAuth         bool
	payloadTmpl     string
	hasPayload      bool
	timeout         time.Duration
	contentType     string
	verifySSL       bool
	insecureCipher  bool
	skipURLEncoding bool
	client          *http.Client
}

// Setup validates rest_command: from YAML, registers command services and
// rest_command.reload.
func Setup(o Options) (*Integration, error) {
	if o.Log == nil {
		o.Log = slog.Default()
	}
	in := &Integration{o: o}

	if HasConfig(o.Config) {
		specs, err := in.parseConfig(o.Config)
		if err != nil {
			return nil, fmt.Errorf("rest_command: invalid config: %w", err)
		}
		in.registerCommands(specs)
	}

	if o.Hass != nil {
		emptySchema := schema.NewDict(schema.PreventExtra)
		o.Hass.Services.Register(Domain, ServiceReload, &core.Service{
			Schema: func(data *pyval.Dict) (*pyval.Dict, error) {
				v, err := emptySchema.Validate(data)
				if err != nil {
					return nil, err
				}
				return v.(*pyval.Dict), nil
			},
			Handler: func(_ context.Context, _ *core.ServiceCall) (*pyval.Dict, error) {
				in.Reload()
				return nil, nil
			},
		})
	}
	return in, nil
}

// Reload re-reads configuration.yaml and replaces all registered rest_command
// services (keeping rest_command.reload).
func (in *Integration) Reload() {
	if in.o.Load == nil {
		return
	}
	in.reloadMu.Lock()
	defer in.reloadMu.Unlock()

	cfg, err := in.o.Load()
	if err != nil {
		in.o.Log.Error("rest_command: reload failed to load config", "error", err)
		return
	}
	var specs []commandSpec
	if HasConfig(cfg) {
		specs, err = in.parseConfig(cfg)
		if err != nil {
			in.o.Log.Error("rest_command: reload invalid config", "error", err)
			return
		}
	}

	in.mu.Lock()
	old := in.commands
	oldClients := in.clients
	in.commands = nil
	in.clients = nil
	in.mu.Unlock()

	if in.o.Hass != nil {
		for _, name := range old {
			if name == ServiceReload {
				continue
			}
			in.o.Hass.Services.Remove(Domain, name)
		}
	}
	for _, c := range oldClients {
		c.CloseIdleConnections()
	}
	in.registerCommands(specs)
}

func (in *Integration) parseConfig(cfg *config.Config) ([]commandSpec, error) {
	v, err := ConfigSchema(in.o.Templates)(cfg.Data)
	if err != nil {
		return nil, err
	}
	d, _ := v.(*pyval.Dict)
	if d == nil {
		return nil, nil
	}
	raw, ok := d.GetStr(Domain)
	if !ok || raw == nil {
		return nil, nil
	}
	sec, ok := raw.(*pyval.Dict)
	if !ok {
		return nil, nil
	}
	specs := make([]commandSpec, 0, sec.Len())
	for i := range sec.Len() {
		k, val := sec.At(i)
		name := pyval.Str(k)
		cd, ok := val.(*pyval.Dict)
		if !ok {
			continue
		}
		specs = append(specs, buildSpec(name, cd))
	}
	return specs, nil
}

func buildSpec(name string, cd *pyval.Dict) commandSpec {
	spec := commandSpec{
		name:            name,
		urlTmpl:         strField(cd, "url"),
		method:          strings.ToUpper(strField(cd, "method")),
		authentication:  strField(cd, "authentication"),
		contentType:     strField(cd, "content_type"),
		verifySSL:       cd.BoolOr("verify_ssl", DefaultVerifySSL),
		insecureCipher:  cd.BoolOr("insecure_cipher", false),
		skipURLEncoding: cd.BoolOr("skip_url_encoding", false),
	}
	if spec.method == "" {
		spec.method = http.MethodGet
	}
	timeoutSec := int64(DefaultTimeout)
	if tv, ok := cd.GetStr("timeout"); ok {
		if n, ok := tv.(int64); ok {
			timeoutSec = n
		}
	}
	if timeoutSec > 0 {
		spec.timeout = time.Duration(timeoutSec) * time.Second
	} else {
		spec.timeout = DefaultTimeout * time.Second
	}
	if uv, ok := cd.GetStr("username"); ok && uv != nil {
		spec.hasAuth = true
		spec.username = pyval.Str(uv)
		spec.password = strField(cd, "password")
	}
	if pv, ok := cd.GetStr("payload"); ok && pv != nil {
		spec.hasPayload = true
		spec.payloadTmpl = pyval.Str(pv)
	}
	if hv, ok := cd.GetStr("headers"); ok && hv != nil {
		if hd, ok := hv.(*pyval.Dict); ok && hd.Len() > 0 {
			spec.headersTmpl = make(map[string]string, hd.Len())
			for i := range hd.Len() {
				hk, hv := hd.At(i)
				spec.headersTmpl[pyval.Str(hk)] = pyval.Str(hv)
			}
		}
	}
	spec.client = newHTTPClient(spec.verifySSL, spec.insecureCipher)
	return spec
}

func newHTTPClient(verifySSL, insecureCipher bool) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if !verifySSL || insecureCipher {
		cfg := &tls.Config{} //nolint:gosec // user-configured verify_ssl / insecure_cipher
		if !verifySSL {
			cfg.InsecureSkipVerify = true
		}
		if insecureCipher {
			suites := tls.CipherSuites()
			insec := tls.InsecureCipherSuites()
			ids := make([]uint16, 0, len(suites)+len(insec))
			for _, s := range suites {
				ids = append(ids, s.ID)
			}
			for _, s := range insec {
				ids = append(ids, s.ID)
			}
			cfg.CipherSuites = ids
		}
		tr.TLSClientConfig = cfg
	}
	return &http.Client{Transport: tr}
}

func (in *Integration) registerCommands(specs []commandSpec) {
	if in.o.Hass == nil {
		return
	}
	var names []string
	var clients []*http.Client
	for _, spec := range specs {
		if spec.name == ServiceReload {
			in.o.Log.Warn("rest_command: ignoring reserved service name", "name", spec.name)
			continue
		}
		s := spec
		in.o.Hass.Services.Register(Domain, s.name, &core.Service{
			SupportsResponse: core.ResponseOptional,
			Handler: func(ctx context.Context, call *core.ServiceCall) (*pyval.Dict, error) {
				return in.execute(ctx, s, call)
			},
		})
		names = append(names, s.name)
		clients = append(clients, s.client)
	}
	in.mu.Lock()
	in.commands = append(in.commands, names...)
	in.clients = append(in.clients, clients...)
	in.mu.Unlock()
}

func (in *Integration) execute(ctx context.Context, spec commandSpec, call *core.ServiceCall) (*pyval.Dict, error) {
	if in.o.Offline {
		return nil, nil
	}
	vars := serviceDataVars(call.Data)

	var payload []byte
	if spec.hasPayload {
		rendered, err := in.renderString(spec.payloadTmpl, vars)
		if err != nil {
			return nil, fmt.Errorf("rest_command.%s: payload template error: %w", spec.name, err)
		}
		payload = []byte(rendered)
	}

	reqURL, err := in.renderString(spec.urlTmpl, vars)
	if err != nil {
		return nil, fmt.Errorf("rest_command.%s: url template error: %w", spec.name, err)
	}

	headers := make(http.Header, len(spec.headersTmpl)+2)
	for k, tmpl := range spec.headersTmpl {
		val, err := in.renderString(tmpl, vars)
		if err != nil {
			return nil, fmt.Errorf("rest_command.%s: header %q template error: %w", spec.name, k, err)
		}
		headers.Set(k, val)
	}
	if spec.contentType != "" {
		headers.Set("Content-Type", spec.contentType)
	}
	if spec.hasAuth && spec.authentication != "digest" && headers.Get("Authorization") == "" {
		headers.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(spec.username+":"+spec.password)))
	}

	reqCtx, cancel := context.WithTimeout(ctx, spec.timeout)
	defer cancel()

	resp, err := in.doRequest(reqCtx, spec, reqURL, headers, payload)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
			return nil, fmt.Errorf("timeout call %s", reqURL)
		}
		in.o.Log.Error("rest_command: error fetching data", "service", spec.name, "error", err)
		return nil, fmt.Errorf("client error calling %s: %w", reqURL, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode < http.StatusBadRequest {
		in.o.Log.Debug("rest_command: success", "service", spec.name, "status", resp.StatusCode)
	} else {
		in.o.Log.Warn("rest_command: non-success status", "service", spec.name, "status", resp.StatusCode)
	}

	if !call.ReturnResponse {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
		return nil, nil
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, fmt.Errorf("client error reading %s: %w", reqURL, err)
	}
	if len(body) > maxResponseBytes {
		return nil, fmt.Errorf("response body from %s exceeded %d bytes", reqURL, maxResponseBytes)
	}

	mediaType, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	var content any
	if strings.EqualFold(mediaType, "application/json") {
		parsed, err := pyval.FromJSON(body)
		if err != nil {
			return nil, fmt.Errorf("rest_command.%s: JSON decoding error for %s: %w", spec.name, reqURL, err)
		}
		content = parsed
	} else {
		if !utf8.Valid(body) {
			return nil, fmt.Errorf("rest_command.%s: text decoding error for %s: invalid UTF-8", spec.name, reqURL)
		}
		content = string(body)
	}

	respHeaders := pyval.NewDict()
	for k, vals := range resp.Header {
		if len(vals) == 1 {
			respHeaders.Set(k, vals[0])
		} else if len(vals) > 1 {
			items := make([]any, len(vals))
			for i, v := range vals {
				items[i] = v
			}
			respHeaders.Set(k, &pyval.List{Items: items})
		}
	}

	out := pyval.NewDict()
	out.Set("content", content)
	out.Set("status", int64(resp.StatusCode))
	out.Set("headers", respHeaders)
	return out, nil
}

func (in *Integration) doRequest(ctx context.Context, spec commandSpec, rawURL string, headers http.Header, payload []byte) (*http.Response, error) {
	buildReq := func(authHeader string) (*http.Request, error) {
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, spec.method, rawURL, body)
		if err != nil {
			return nil, err
		}
		if spec.skipURLEncoding {
			applyRawURL(req.URL, rawURL)
		}
		for k, vals := range headers {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
		if authHeader != "" {
			req.Header.Set("Authorization", authHeader)
		}
		return req, nil
	}

	req, err := buildReq("")
	if err != nil {
		return nil, err
	}
	resp, err := spec.client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized && spec.hasAuth && spec.authentication == "digest" {
		challenge := resp.Header.Get("WWW-Authenticate")
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxResponseBytes))
		_ = resp.Body.Close()
		if authHdr, ok := rest.BuildDigestAuth(challenge, spec.method, req.URL.RequestURI(), spec.username, spec.password); ok {
			req2, err := buildReq(authHdr)
			if err != nil {
				return nil, err
			}
			return spec.client.Do(req2)
		}
		return nil, fmt.Errorf("unsupported digest challenge from %s", rawURL)
	}
	return resp, nil
}

// applyRawURL preserves the raw path/query portion of rawURL when
// skip_url_encoding is true so Go's http.Client sends the exact bytes via
// u.Opaque without re-encoding non-RFC-3986 path characters.
func applyRawURL(u *url.URL, rawURL string) {
	if frag := strings.IndexByte(rawURL, '#'); frag >= 0 {
		rawURL = rawURL[:frag]
	}
	idx := strings.Index(rawURL, "://")
	if idx < 0 {
		return
	}
	restStr := rawURL[idx+3:]
	slash := strings.IndexByte(restStr, '/')
	if slash < 0 {
		return
	}
	pathAndQuery := restStr[slash:]
	if before, after, ok := strings.Cut(pathAndQuery, "?"); ok {
		u.Opaque = before
		u.RawQuery = after
	} else {
		u.Opaque = pathAndQuery
		u.RawQuery = ""
	}
}

func (in *Integration) renderString(src string, vars map[string]any) (string, error) {
	if in.o.Templates == nil || !template.IsTemplateString(src) {
		return src, nil
	}
	_, rendered, err := in.o.Templates.RenderHA(src, vars, template.RenderOptions{ParseResult: false})
	return rendered, err
}

func serviceDataVars(d *pyval.Dict) map[string]any {
	if d == nil || d.Len() == 0 {
		return nil
	}
	vars := make(map[string]any, d.Len())
	for i := range d.Len() {
		k, v := d.At(i)
		vars[pyval.Str(k)] = v
	}
	return vars
}

func strField(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	return pyval.Str(v)
}
