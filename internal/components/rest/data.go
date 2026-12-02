package rest

import (
	"bytes"
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/template"
)

const (
	maxRestResponseBytes = 16 << 20
	maxRestDrainBytes    = 1 << 20
)

var xmlMIMETypes = []string{
	"application/rss+xml",
	"application/xhtml+xml",
	"application/xml",
	"text/xml",
}

// Data manages HTTP requests and stores the latest fetched payload.
type Data struct {
	mu sync.RWMutex

	method         string
	resource       string
	resourceTmpl   string
	encoding       string
	authType       string // "", "basic", "digest"
	username       string
	password       string
	headers        map[string]string
	params         map[string]string
	payload        *string
	payloadTmpl    string
	verifySSL      bool
	timeout        time.Duration
	client         *http.Client
	forceSetEnc    bool
	digestNonceCnt uint32

	data    *string
	respHdr http.Header
	lastErr error
}

// DataConfig configures a RestData instance from validated YAML.
type DataConfig struct {
	Method           string
	Resource         string
	ResourceTemplate string
	Encoding         string
	Authentication   string
	Username         string
	Password         string
	Headers          map[string]string
	Params           map[string]string
	Payload          *string
	PayloadTemplate  string
	VerifySSL        *bool // nil defaults to DefaultVerifySSL (true)
	Timeout          time.Duration
}

// NewData constructs a Data from cfg.
func NewData(cfg DataConfig) *Data {
	if cfg.Method == "" {
		cfg.Method = DefaultMethod
	}
	if cfg.Encoding == "" {
		cfg.Encoding = DefaultEncoding
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = DefaultTimeout * time.Second
	}
	verifySSL := DefaultVerifySSL
	if cfg.VerifySSL != nil {
		verifySSL = *cfg.VerifySSL
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if !verifySSL {
		transport.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // user-configured verify_ssl: false
	}
	return &Data{
		method:       cfg.Method,
		resource:     cfg.Resource,
		resourceTmpl: cfg.ResourceTemplate,
		encoding:     cfg.Encoding,
		authType:     cfg.Authentication,
		username:     cfg.Username,
		password:     cfg.Password,
		headers:      cfg.Headers,
		params:       cfg.Params,
		payload:      cfg.Payload,
		payloadTmpl:  cfg.PayloadTemplate,
		verifySSL:    verifySSL,
		timeout:      cfg.Timeout,
		client:       &http.Client{Transport: transport, Timeout: cfg.Timeout},
	}
}

func dataConfigFromDict(d *pyval.Dict) DataConfig {
	defaultVerify := DefaultVerifySSL
	cfg := DataConfig{
		Method:    DefaultMethod,
		Encoding:  DefaultEncoding,
		VerifySSL: &defaultVerify,
		Timeout:   DefaultTimeout * time.Second,
	}
	if v, ok := d.GetStr("method"); ok && v != nil {
		cfg.Method = strings.ToUpper(pyval.Str(v))
	}
	if v, ok := d.GetStr("resource"); ok && v != nil {
		cfg.Resource = pyval.Str(v)
	}
	if v, ok := d.GetStr("resource_template"); ok && v != nil {
		cfg.ResourceTemplate = pyval.Str(v)
	}
	if v, ok := d.GetStr("encoding"); ok && v != nil {
		cfg.Encoding = pyval.Str(v)
	}
	if v, ok := d.GetStr("authentication"); ok && v != nil {
		cfg.Authentication = pyval.Str(v)
	}
	if v, ok := d.GetStr("username"); ok && v != nil {
		cfg.Username = pyval.Str(v)
	}
	if v, ok := d.GetStr("password"); ok && v != nil {
		cfg.Password = pyval.Str(v)
	}
	if v, ok := d.GetStr("payload"); ok && v != nil {
		s := pyval.Str(v)
		cfg.Payload = &s
	}
	if v, ok := d.GetStr("payload_template"); ok && v != nil {
		cfg.PayloadTemplate = pyval.Str(v)
	}
	if v, ok := d.GetStr("verify_ssl"); ok {
		if b, ok := v.(bool); ok {
			cfg.VerifySSL = &b
		}
	}
	if v, ok := d.GetStr("timeout"); ok {
		if n, ok := v.(int64); ok && n > 0 {
			cfg.Timeout = time.Duration(n) * time.Second
		}
	}
	if v, ok := d.GetStr("headers"); ok {
		if hd, ok := v.(*pyval.Dict); ok {
			cfg.Headers = dictToStringMap(hd)
		}
	}
	if v, ok := d.GetStr("params"); ok {
		if pd, ok := v.(*pyval.Dict); ok {
			cfg.Params = dictToStringMap(pd)
		}
	}
	return cfg
}

func dictToStringMap(d *pyval.Dict) map[string]string {
	out := make(map[string]string, d.Len())
	for i := range d.Len() {
		k, val := d.At(i)
		out[pyval.Str(k)] = pyval.Str(val)
	}
	return out
}

// URL returns the last resolved resource URL.
func (r *Data) URL() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.resource
}

// Data returns a copy of the latest fetched response body, or nil.
func (r *Data) Data() *string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if r.data == nil {
		return nil
	}
	s := *r.data
	return &s
}

// LastErr returns the error from the last Update call, if any.
func (r *Data) LastErr() error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lastErr
}

// DataWithoutXML returns Data(), converting XML responses to JSON when
// Content-Type is an XML MIME type (matching HA's RestData.data_without_xml).
func (r *Data) DataWithoutXML() (*string, error) {
	r.mu.RLock()
	data := r.data
	var ct string
	if r.respHdr != nil {
		ct = r.respHdr.Get("Content-Type")
	}
	r.mu.RUnlock()
	if data == nil {
		return nil, nil
	}
	if isXMLContentType(ct) {
		js, err := xmlToJSON(*data)
		if err != nil {
			return data, err
		}
		return &js, nil
	}
	s := *data
	return &s, nil
}

func isXMLContentType(ct string) bool {
	ct = strings.ToLower(strings.TrimSpace(ct))
	for _, prefix := range xmlMIMETypes {
		if strings.HasPrefix(ct, prefix) {
			return true
		}
	}
	return false
}

// Update fetches the resource and stores Data/Headers/LastErr.
func (r *Data) Update(ctx context.Context, env *template.Env, log *slog.Logger) error {
	r.mu.Lock()
	resource := r.resource
	resTmpl := r.resourceTmpl
	payload := r.payload
	payTmpl := r.payloadTmpl
	headers := r.headers
	params := r.params
	method := r.method
	encoding := r.encoding
	authType := r.authType
	username := r.username
	password := r.password
	r.mu.Unlock()

	if resTmpl != "" {
		rendered, err := renderString(env, resTmpl, nil)
		if err != nil {
			return r.setFailure(fmt.Errorf("rendering resource_template: %w", err))
		}
		resource = rendered
		r.mu.Lock()
		r.resource = resource
		r.mu.Unlock()
	}
	if resource == "" {
		return r.setFailure(fmt.Errorf("resource URL is empty"))
	}

	var bodyStr string
	if payTmpl != "" {
		rendered, err := renderString(env, payTmpl, nil)
		if err != nil {
			return r.setFailure(fmt.Errorf("rendering payload_template: %w", err))
		}
		bodyStr = rendered
	} else if payload != nil {
		bodyStr = *payload
	}

	reqURL, err := url.Parse(resource)
	if err != nil {
		return r.setFailure(fmt.Errorf("invalid resource URL: %w", sanitizeURLError(err)))
	}
	safeResource := sanitizeURL(resource)
	if len(params) > 0 {
		q := reqURL.Query()
		for k, tmpl := range params {
			val, err := renderParam(env, tmpl)
			if err != nil {
				return r.setFailure(fmt.Errorf("rendering param %q: %w", k, err))
			}
			if val != nil {
				q.Set(k, *val)
			}
		}
		reqURL.RawQuery = q.Encode()
	}

	hdr := make(http.Header)
	for k, tmpl := range headers {
		val, err := renderString(env, tmpl, nil)
		if err != nil {
			return r.setFailure(fmt.Errorf("rendering header %q: %w", k, err))
		}
		hdr.Set(k, val)
	}

	// Configured Authorization header wins over basic auth.
	if username != "" && password != "" && authType != "digest" && hdr.Get("Authorization") == "" {
		hdr.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(username+":"+password)))
	}

	doReq := func(extraAuth string) (*http.Response, error) {
		var bodyReader io.Reader
		if bodyStr != "" {
			bodyReader = strings.NewReader(bodyStr)
		}
		req, err := http.NewRequestWithContext(ctx, method, reqURL.String(), bodyReader)
		if err != nil {
			return nil, err
		}
		for k, vals := range hdr {
			for _, v := range vals {
				req.Header.Add(k, v)
			}
		}
		if extraAuth != "" {
			req.Header.Set("Authorization", extraAuth)
		}
		return r.client.Do(req)
	}

	resp, err := doReq("")
	if err != nil {
		err = sanitizeURLError(err)
		if log != nil {
			log.Error("Error fetching data", "resource", safeResource, "error", err)
		}
		return r.setFailure(err)
	}
	if resp.StatusCode == http.StatusUnauthorized && authType == "digest" && username != "" && password != "" {
		challenge := resp.Header.Get("WWW-Authenticate")
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxRestDrainBytes))
		_ = resp.Body.Close()
		if authHdr, ok := r.buildDigestAuth(challenge, method, reqURL.RequestURI(), username, password); ok {
			resp, err = doReq(authHdr)
			if err != nil {
				err = sanitizeURLError(err)
				if log != nil {
					log.Error("Error fetching data", "resource", safeResource, "error", err)
				}
				return r.setFailure(err)
			}
		} else {
			return r.setFailure(fmt.Errorf("digest authentication challenge failed"))
		}
	}
	defer func() { _ = resp.Body.Close() }()

	rawBytes, err := io.ReadAll(io.LimitReader(resp.Body, maxRestResponseBytes+1))
	if err != nil {
		if log != nil {
			log.Error("Error reading response", "resource", safeResource, "error", err)
		}
		return r.setFailure(err)
	}
	if len(rawBytes) > maxRestResponseBytes {
		err := fmt.Errorf("response body exceeds %d bytes", maxRestResponseBytes)
		if log != nil {
			log.Error("Error reading response", "resource", safeResource, "error", err)
		}
		return r.setFailure(err)
	}
	r.mu.Lock()
	forceSet := r.forceSetEnc
	r.mu.Unlock()
	text := decodeBody(rawBytes, resp.Header.Get("Content-Type"), encoding, &forceSet)

	r.mu.Lock()
	r.forceSetEnc = forceSet
	r.data = &text
	r.respHdr = resp.Header.Clone()
	r.lastErr = nil
	r.mu.Unlock()
	return nil
}

func (r *Data) setFailure(err error) error {
	r.mu.Lock()
	r.data = nil
	r.respHdr = nil
	r.lastErr = err
	r.mu.Unlock()
	return err
}

func decodeBody(b []byte, contentType, configuredEncoding string, forceSet *bool) string {
	charset := ""
	if !*forceSet && contentType != "" {
		if _, params, err := mime.ParseMediaType(contentType); err == nil {
			charset = strings.ToLower(strings.TrimSpace(params["charset"]))
		}
	}
	if charset == "" {
		charset = strings.ToLower(strings.TrimSpace(configuredEncoding))
	}
	switch charset {
	case "", "utf-8", "utf8":
		if !utf8.Valid(b) && isLatin1(configuredEncoding) {
			*forceSet = true
			return decodeLatin1(b)
		}
		return string(b)
	case "iso-8859-1", "latin-1", "latin1", "windows-1252":
		return decodeLatin1(b)
	default:
		return string(b)
	}
}

func isLatin1(enc string) bool {
	switch strings.ToLower(strings.TrimSpace(enc)) {
	case "iso-8859-1", "latin-1", "latin1", "windows-1252":
		return true
	}
	return false
}

func decodeLatin1(b []byte) string {
	var sb strings.Builder
	sb.Grow(len(b))
	for _, c := range b {
		sb.WriteRune(rune(c))
	}
	return sb.String()
}

// BuildDigestAuth builds an RFC 7616 HTTP Digest Authorization header from a
// WWW-Authenticate challenge.
func BuildDigestAuth(challenge, method, uri, user, pass string) (string, bool) {
	return (&Data{}).buildDigestAuth(challenge, method, uri, user, pass)
}

func (r *Data) buildDigestAuth(challenge, method, uri, user, pass string) (string, bool) {
	challenge = strings.TrimSpace(challenge)
	if !strings.HasPrefix(strings.ToLower(challenge), "digest ") {
		return "", false
	}
	params := parseDigestChallenge(challenge[7:])
	realm := params["realm"]
	nonce := params["nonce"]
	if realm == "" || nonce == "" {
		return "", false
	}
	alg := strings.ToUpper(params["algorithm"])
	if alg == "" {
		alg = "MD5"
	}
	hashFn := func(s string) string {
		switch alg {
		case "SHA-256", "SHA256":
			sum := sha256.Sum256([]byte(s))
			return hex.EncodeToString(sum[:])
		default:
			sum := md5.Sum([]byte(s)) //nolint:gosec // RFC 7616 HTTP Digest Auth MD5
			return hex.EncodeToString(sum[:])
		}
	}
	ha1 := hashFn(user + ":" + realm + ":" + pass)
	ha2 := hashFn(method + ":" + uri)

	r.mu.Lock()
	r.digestNonceCnt++
	nc := fmt.Sprintf("%08x", r.digestNonceCnt)
	r.mu.Unlock()

	var cnonceBytes [8]byte
	_, _ = rand.Read(cnonceBytes[:])
	cnonce := hex.EncodeToString(cnonceBytes[:])

	qop := ""
	for part := range strings.SplitSeq(params["qop"], ",") {
		if strings.TrimSpace(part) == "auth" {
			qop = "auth"
			break
		}
	}
	var response string
	if qop != "" {
		response = hashFn(ha1 + ":" + nonce + ":" + nc + ":" + cnonce + ":" + qop + ":" + ha2)
	} else {
		response = hashFn(ha1 + ":" + nonce + ":" + ha2)
	}
	var parts []string
	parts = append(parts,
		fmt.Sprintf(`username=%q`, user),
		fmt.Sprintf(`realm=%q`, realm),
		fmt.Sprintf(`nonce=%q`, nonce),
		fmt.Sprintf(`uri=%q`, uri),
		fmt.Sprintf(`response=%q`, response),
	)
	if params["opaque"] != "" {
		parts = append(parts, fmt.Sprintf(`opaque=%q`, params["opaque"]))
	}
	if params["algorithm"] != "" {
		parts = append(parts, "algorithm="+alg)
	}
	if qop != "" {
		parts = append(parts, "qop="+qop, "nc="+nc, fmt.Sprintf(`cnonce=%q`, cnonce))
	}
	return "Digest " + strings.Join(parts, ", "), true
}

func parseDigestChallenge(s string) map[string]string {
	out := map[string]string{}
	for len(s) > 0 {
		s = strings.TrimLeft(s, " \t,")
		if s == "" {
			break
		}
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			break
		}
		key := strings.ToLower(strings.TrimSpace(s[:eq]))
		s = strings.TrimLeft(s[eq+1:], " \t")
		var val string
		if len(s) > 0 && s[0] == '"' {
			s = s[1:]
			var sb strings.Builder
			for i := 0; i < len(s); i++ {
				if s[i] == '\\' && i+1 < len(s) {
					i++
					sb.WriteByte(s[i])
					continue
				}
				if s[i] == '"' {
					val = sb.String()
					s = s[i+1:]
					break
				}
				sb.WriteByte(s[i])
			}
		} else {
			comma := strings.IndexByte(s, ',')
			if comma < 0 {
				val = strings.TrimSpace(s)
				s = ""
			} else {
				val = strings.TrimSpace(s[:comma])
				s = s[comma+1:]
			}
		}
		out[key] = val
	}
	return out
}

func renderString(env *template.Env, src string, vars map[string]any) (string, error) {
	if !template.IsTemplateString(src) {
		return src, nil
	}
	_, rendered, err := env.RenderHA(src, vars, template.RenderOptions{ParseResult: false})
	if err != nil {
		return "", err
	}
	return rendered, nil
}

func renderParam(env *template.Env, src string) (*string, error) {
	if !template.IsTemplateString(src) {
		return &src, nil
	}
	val, _, err := env.RenderHA(src, nil, template.RenderOptions{ParseResult: true})
	if err != nil {
		return nil, err
	}
	if val == nil {
		return nil, nil
	}
	if b, ok := val.(bool); ok {
		s := strconv.FormatBool(b)
		return &s, nil
	}
	s := pyval.Str(val)
	return &s, nil
}

// ParseJSONAttributes extracts json_attrs from raw JSON, optionally applying
// json_attrs_path (JSONPath). Matches HA's parse_json_attributes.
func ParseJSONAttributes(raw *string, attrs []string, path string, log *slog.Logger) map[string]any {
	if raw == nil || *raw == "" {
		if log != nil {
			log.Warn("Empty reply found when expecting JSON data")
		}
		return map[string]any{}
	}
	var root any
	if err := json.Unmarshal([]byte(*raw), &root); err != nil {
		if log != nil {
			log.Warn("REST result could not be parsed as JSON", "error", err)
		}
		return map[string]any{}
	}
	target := root
	if path != "" {
		res, ok := evalJSONPath(path, root)
		if !ok {
			if log != nil {
				log.Warn("JSONPath did not match any element", "path", path)
			}
			return map[string]any{}
		}
		target = res
	}
	if list, ok := target.([]any); ok && len(list) > 0 {
		target = list[0]
	}
	m, ok := target.(map[string]any)
	if !ok {
		if log != nil {
			log.Warn("JSON result was not a dictionary or list with 0th element a dictionary")
		}
		return map[string]any{}
	}
	out := make(map[string]any, len(attrs))
	for _, k := range attrs {
		if v, exists := m[k]; exists {
			out[k] = v
		}
	}
	return out
}

// evalJSONPath evaluates common JSONPath expressions ($.a.b, $.a[0],
// $['a']['b'], $.a[*], $..key) and returns the matched value (or slice of
// values when wildcards/recursive descent match multiple nodes).
func evalJSONPath(expr string, root any) (any, bool) {
	expr = strings.TrimSpace(expr)
	if expr == "" || expr == "$" {
		return root, true
	}
	expr = strings.TrimPrefix(expr, "$")
	nodes := []any{root}
	for len(expr) > 0 {
		switch {
		case strings.HasPrefix(expr, ".."):
			expr = expr[2:]
			key, rest := readPathIdent(expr)
			expr = rest
			var next []any
			for _, n := range nodes {
				collectRecursive(n, key, &next)
			}
			nodes = next
		case expr[0] == '.':
			expr = expr[1:]
			if strings.HasPrefix(expr, "*") {
				expr = expr[1:]
				nodes = expandWildcard(nodes)
				continue
			}
			key, rest := readPathIdent(expr)
			expr = rest
			nodes = stepKey(nodes, key)
		case expr[0] == '[':
			closeIdx := strings.IndexByte(expr, ']')
			if closeIdx < 0 {
				return nil, false
			}
			inside := strings.TrimSpace(expr[1:closeIdx])
			expr = expr[closeIdx+1:]
			switch {
			case inside == "*":
				nodes = expandWildcard(nodes)
			case len(inside) >= 2 && ((inside[0] == '\'' && inside[len(inside)-1] == '\'') || (inside[0] == '"' && inside[len(inside)-1] == '"')):
				nodes = stepKey(nodes, inside[1:len(inside)-1])
			default:
				idx, err := strconv.Atoi(inside)
				if err != nil {
					nodes = stepKey(nodes, inside)
				} else {
					nodes = stepIndex(nodes, idx)
				}
			}
		default:
			key, rest := readPathIdent(expr)
			if key == "" {
				return nil, false
			}
			expr = rest
			nodes = stepKey(nodes, key)
		}
		if len(nodes) == 0 {
			return nil, false
		}
	}
	if len(nodes) == 1 {
		return nodes[0], true
	}
	return nodes, true
}

func readPathIdent(s string) (string, string) {
	i := 0
	for i < len(s) && s[i] != '.' && s[i] != '[' {
		i++
	}
	return s[:i], s[i:]
}

func stepKey(nodes []any, key string) []any {
	var out []any
	for _, n := range nodes {
		if m, ok := n.(map[string]any); ok {
			if v, exists := m[key]; exists {
				out = append(out, v)
			}
		}
	}
	return out
}

func stepIndex(nodes []any, idx int) []any {
	var out []any
	for _, n := range nodes {
		if list, ok := n.([]any); ok {
			i := idx
			if i < 0 {
				i += len(list)
			}
			if i >= 0 && i < len(list) {
				out = append(out, list[i])
			}
		}
	}
	return out
}

func expandWildcard(nodes []any) []any {
	var out []any
	for _, n := range nodes {
		switch x := n.(type) {
		case []any:
			out = append(out, x...)
		case map[string]any:
			for _, v := range x {
				out = append(out, v)
			}
		}
	}
	return out
}

func collectRecursive(node any, key string, out *[]any) {
	switch x := node.(type) {
	case map[string]any:
		if v, exists := x[key]; exists {
			*out = append(*out, v)
		}
		for _, v := range x {
			collectRecursive(v, key, out)
		}
	case []any:
		for _, v := range x {
			collectRecursive(v, key, out)
		}
	}
}

// xmlToJSON converts an XML document into an xmltodict-compatible JSON string.
func xmlToJSON(raw string) (string, error) {
	dec := xml.NewDecoder(bytes.NewBufferString(raw))
	type frame struct {
		name  string
		attrs map[string]any
		child map[string]any
		text  strings.Builder
	}
	var stack []*frame
	var rootName string
	var rootVal any
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(stack) >= 512 {
				return "", errors.New("xml nesting depth exceeds limit")
			}
			f := &frame{name: t.Name.Local, attrs: map[string]any{}, child: map[string]any{}}
			for _, a := range t.Attr {
				f.attrs["@"+a.Name.Local] = a.Value
			}
			stack = append(stack, f)
		case xml.CharData:
			if len(stack) > 0 {
				stack[len(stack)-1].text.Write(t)
			}
		case xml.EndElement:
			if len(stack) == 0 {
				continue
			}
			f := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			txt := strings.TrimSpace(f.text.String())
			var val any
			if len(f.attrs) == 0 && len(f.child) == 0 {
				if txt == "" {
					val = nil
				} else {
					val = txt
				}
			} else {
				m := make(map[string]any, len(f.attrs)+len(f.child)+1)
				maps.Copy(m, f.attrs)
				maps.Copy(m, f.child)
				if txt != "" {
					m["#text"] = txt
				}
				val = m
			}
			if len(stack) == 0 {
				rootName = f.name
				rootVal = val
			} else {
				parent := stack[len(stack)-1]
				if existing, exists := parent.child[f.name]; exists {
					if list, ok := existing.([]any); ok {
						parent.child[f.name] = append(list, val)
					} else {
						parent.child[f.name] = []any{existing, val}
					}
				} else {
					parent.child[f.name] = val
				}
			}
		}
	}
	if rootName == "" {
		return "{}", nil
	}
	b, err := json.Marshal(map[string]any{rootName: rootVal})
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// sanitizeURL strips userinfo, query parameters, and fragments from raw URLs
// before logging or returning them in error messages.
func sanitizeURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "<invalid URL>"
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return u.String()
}

// sanitizeURLError redacts credentials and query strings embedded in *url.Error.
func sanitizeURLError(err error) error {
	if err == nil {
		return nil
	}
	if ue, ok := errors.AsType[*url.Error](err); ok {
		return &url.Error{
			Op:  ue.Op,
			URL: sanitizeURL(ue.URL),
			Err: ue.Err,
		}
	}
	return err
}
