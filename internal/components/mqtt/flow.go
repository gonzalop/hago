package mqtt

// This file is HA's components/mqtt/config_flow.py without the add-on
// (hassio) steps and the device subentry flow.

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	otherSettings = "other_settings"
	setCACert     = "set_ca_cert"
	setClientCert = "set_client_cert"
	// pwdNotChanged is PWD_NOT_CHANGED, shown instead of the stored
	// password.
	pwdNotChanged = "__**password_not_changed**__"
	// clientKeyPassword is CONF_CLIENT_KEY_PASSWORD.
	clientKeyPassword = "client_key_password"
)

// TryConnectionHook replaces try_connection when set (tests; HA's are
// patched the same way): it gets the entry data to try.
var TryConnectionHook func(d *pyval.Dict) bool

// try is try_connection.
func (m *MQTT) try(d *pyval.Dict) bool {
	if TryConnectionHook != nil {
		return TryConnectionHook(d)
	}
	cc, err := clientConfig(d)
	return err == nil && TryConnection(cc, nil)
}

func textSel(typ string) form.Value { return form.Sel("text", pyval.DictOf("type", typ)) }

var (
	boolSel  = form.Sel("boolean", nil)
	qosSel   = form.Sel("number", pyval.DictOf("mode", "box", "min", int64(0), "max", int64(2)))
	fileSel  = func(accept string) form.Value { return form.Sel("file", pyval.DictOf("accept", accept)) }
	portSel  = form.All(form.Sel("number", pyval.DictOf("mode", "box", "min", int64(1), "max", int64(65535))), form.CoerceInt)
	protoSel = form.Sel("select", pyval.DictOf("options", pyval.NewList(Protocol5, Protocol311, "3.1"), "mode", "dropdown"))

	otherSettingsSchema = form.New(
		form.F(schema.Optional("client_id"), textSel("text")),
		form.F(schema.Optional("keepalive"), form.All(form.Sel("number", pyval.DictOf("mode", "box", "min", int64(15),
			"step", "any", "unit_of_measurement", "sec")), form.CoerceInt)),
		form.F(schema.Required(setClientCert), boolSel),
		form.F(schema.Optional("client_cert"), fileSel(".pem,.crt,.cer,.der,application/x-x509-user-cert")),
		form.F(schema.Optional("client_cert_file"), textSel("text")),
		form.Field{Key: schema.Optional("client_key"), Value: fileSel(".pem,.key,.der,.pk8,application/pkcs8"), Secret: true},
		form.F(schema.Optional("client_key_file"), textSel("text")),
		form.Field{Key: schema.Optional(clientKeyPassword), Value: textSel("password"), Secret: true},
		form.F(schema.Required(setCACert), form.Sel("select", pyval.DictOf("options", pyval.NewList("off", "auto", "custom"),
			"mode", "dropdown", "translation_key", setCACert))),
		form.F(schema.Optional("certificate"), fileSel(".pem,.crt,.cer,.der,application/x-x509-ca-cert")),
		form.F(schema.Optional("certificate_file"), textSel("text")),
		form.F(schema.Optional("tls_insecure"), boolSel),
		form.F(schema.RequiredDefault("transport", TransportTCP), form.Sel("select", pyval.DictOf("options", pyval.NewList(
			pyval.DictOf("value", TransportTCP, "label", "TCP"), pyval.DictOf("value", TransportWebsockets, "label", "WebSocket")),
			"mode", "dropdown"))),
		form.F(schema.Optional("ws_path"), textSel("text")),
		form.F(schema.Optional("ws_headers"), form.Sel("text", pyval.DictOf("type", "text", "multiline", true))),
	)
	brokerSchema = form.New(
		form.F(schema.Required("broker"), textSel("text")),
		form.F(schema.RequiredDefault("port", int64(defaultPort)), portSel),
		form.F(schema.RequiredDefault("protocol", Protocol5), protoSel),
		form.F(schema.Optional("username"), textSel("text")),
		form.Field{Key: schema.Optional("password"), Value: textSel("password"), Secret: true},
		form.F(schema.Required(otherSettings), form.Section(otherSettingsSchema, true)),
	)
	reauthSchema = form.New(
		form.F(schema.Required("username"), textSel("text")),
		form.Field{Key: schema.Required("password"), Value: textSel("password"), Secret: true},
	)
	wsHeadersSchema = schema.StrMap
)

// configFlow is FlowHandler.
type configFlow struct {
	m  *MQTT
	cf *configentries.ConfigFlow
	// lastUploaded keeps the uploads already read, for a form shown again
	// after an error.
	lastUploaded map[string][]byte
}

func (f *configFlow) ClassName() string { return "FlowHandler" }

func (f *configFlow) Step(id string) flow.StepFunc {
	return map[string]flow.StepFunc{"user": f.broker, "broker": f.broker, "reconfigure": f.broker,
		"reauth": f.reauth, "reauth_confirm": f.reauthConfirm}[id]
}

func (f *configFlow) reauth(*pyval.Dict) (*flow.Result, error) { return f.reauthConfirm(nil) }

func (f *configFlow) reauthConfirm(in *pyval.Dict) (*flow.Result, error) {
	e, err := f.cf.ReauthEntry()
	if err != nil {
		return nil, err
	}
	errs := pyval.NewDict()
	if in != nil && in.Len() > 0 {
		next := e.Data().Copy()
		update := in.Copy()
		updatePassword(e.Data(), update)
		for i := range update.Len() {
			k, v := update.At(i)
			_ = next.Set(k, v)
		}
		if f.m.try(next) {
			return f.cf.UpdateAndAbort(e, configentries.EntryChanges{Data: next})
		}
		_ = errs.Set("base", "invalid_auth")
	}
	user, _ := e.Data().GetStr("username")
	return f.cf.ShowForm(flow.FormOpts{StepID: "reauth_confirm", Errors: errs,
		Schema: reauthSchema.WithSuggested(pyval.DictOf("username", user, "password", pwdNotChanged))}), nil
}

// updatePassword is update_password_from_user_input: the sentinel (or
// no password) keeps the entry's.
func updatePassword(entry, in *pyval.Dict) {
	v, _ := in.GetStr("password")
	in.Delete("password")
	if v == nil || v == pwdNotChanged {
		v, _ = entry.GetStr("password")
	}
	if v != nil {
		_ = in.Set("password", v)
	}
}

// entryDefaults is async_get_entry_defaults: the form's suggested values
// for a reconfigure.
func entryDefaults(data *pyval.Dict) *pyval.Dict {
	other := pyval.NewDict()
	for _, fl := range otherSettingsSchema.Fields {
		if v, ok := data.GetStr(fl.Key.Name); ok {
			_ = other.Set(fl.Key.Name, v)
		}
	}
	_, hasCert := other.GetStr("client_cert")
	_, hasCertFile := other.GetStr("client_cert_file")
	_, hasKey := other.GetStr("client_key")
	_, hasKeyFile := other.GetStr("client_key_file")
	_ = other.Set(setClientCert, (hasCert || hasCertFile) && (hasKey || hasKeyFile))
	other.Delete("client_cert")
	other.Delete("client_key")
	cert, hasCA := other.GetStr("certificate")
	other.Delete("certificate")
	_, hasCAFile := other.GetStr("certificate_file")
	mode := "off"
	if cert == "auto" {
		mode = "auto"
	} else if (hasCA && cert != nil) || hasCAFile {
		mode = "custom"
	}
	_ = other.Set(setCACert, mode)
	if h, ok := other.GetStr("ws_headers"); ok {
		other.Delete("ws_headers")
		b, _ := pyval.Orjson(h)
		_ = other.Set("ws_headers", string(b))
	}
	out := pyval.NewDict()
	for _, fl := range brokerSchema.Fields {
		if v, ok := data.GetStr(fl.Key.Name); ok {
			_ = out.Set(fl.Key.Name, v)
		}
	}
	_ = out.Set(otherSettings, other)
	if _, ok := out.GetStr("password"); ok {
		_ = out.Set("password", pwdNotChanged)
	}
	return out
}

// broker is async_step_broker (and user and reconfigure, which start it).
func (f *configFlow) broker(in *pyval.Dict) (*flow.Result, error) {
	var entry *configentries.Entry
	var suggested *pyval.Dict
	if f.cf.Source() == configentries.SourceReconfigure {
		e, err := f.cf.ReconfigureEntry()
		if err != nil {
			return nil, err
		}
		entry, suggested = e, entryDefaults(e.Data())
	}
	errs := pyval.NewDict()
	if in != nil {
		var current *pyval.Dict
		if entry != nil {
			current = entry.Data()
		}
		data, code := f.validate(current, in)
		if code == "" {
			if entry != nil {
				return f.cf.UpdateAndAbort(entry, configentries.EntryChanges{Data: data})
			}
			title, _ := data.GetStr("broker")
			return f.cf.CreateEntry(configentries.ConfigEntryOpts{Title: pyval.Str(title), Data: data})
		}
		_ = errs.Set("base", code)
		if suggested == nil {
			suggested = pyval.NewDict()
		}
		for i := range in.Len() {
			k, v := in.At(i)
			_ = suggested.Set(k, v)
		}
	}
	sch := brokerSchema
	if suggested != nil {
		sch = sch.WithSuggested(suggested)
	}
	return f.cf.ShowForm(flow.FormOpts{StepID: "broker", Schema: sch, Errors: errs}), nil
}

// validate is async_validate_broker_settings: the entry data, or the
// error code.
func (f *configFlow) validate(current, in *pyval.Dict) (*pyval.Dict, string) {
	ov, _ := in.GetStr(otherSettings)
	other, _ := ov.(*pyval.Dict)
	if other == nil {
		other = pyval.NewDict()
	}
	get := func(k string) any { v, _ := other.GetStr(k); return v }
	data := in.Copy()
	data.Delete(otherSettings)
	for i := range other.Len() {
		k, v := other.At(i)
		_ = data.Set(k, v)
	}
	for _, k := range []string{setCACert, setClientCert, "certificate", "client_cert", "client_key", clientKeyPassword,
		"certificate_file", "client_cert_file", "client_key_file"} {
		data.Delete(k)
	}
	caMode, _ := get(setCACert).(string)
	setClient := pyval.Truthy(get(setClientCert))
	filePaths := map[string]string{}
	for _, fp := range []struct {
		key     string
		enabled bool
	}{
		{"certificate_file", caMode == "custom"},
		{"client_cert_file", setClient},
		{"client_key_file", setClient},
	} {
		if fp.enabled {
			if p, _ := get(fp.key).(string); p != "" {
				filePaths[fp.key] = p
			}
		}
	}
	newCert, newKey := pyval.Truthy(get("client_cert")), pyval.Truthy(get("client_key"))
	for _, pair := range [][2]string{{"certificate", "certificate_file"}, {"client_cert", "client_cert_file"}, {"client_key", "client_key_file"}} {
		if pyval.Truthy(get(pair[0])) && filePaths[pair[1]] != "" {
			return nil, "upload_and_file_path"
		}
	}
	for _, p := range filePaths {
		if !filepath.IsAbs(p) {
			return nil, "file_path_not_absolute"
		}
	}
	if filePaths["client_key_file"] != "" && pyval.Truthy(get(clientKeyPassword)) {
		return nil, "client_key_password_with_file"
	}
	if newCert != newKey || (filePaths["client_cert_file"] != "") != (filePaths["client_key_file"] != "") {
		return nil, "invalid_inclusion"
	}
	for _, k := range []string{"certificate_file", "client_cert_file", "client_key_file"} {
		if p := filePaths[k]; p != "" {
			_ = data.Set(k, p)
		}
	}
	keep := func(k string) {
		if current == nil {
			return
		}
		if v, _ := current.GetStr(k); pyval.Truthy(v) {
			_ = data.Set(k, v)
		}
	}
	switch caMode {
	case "auto":
		_ = data.Set("certificate", "auto")
	case "custom":
		if filePaths["certificate_file"] == "" {
			keep("certificate")
		}
	}
	// shortcut: an unknown upload id is the field's error code; HA's
	// ValueError is a 500.
	upload := func(field string, key bool) bool {
		id, _ := get(field).(string)
		raw, ok := f.uploaded(id)
		if !ok {
			return false
		}
		var pemData string
		if key {
			pw, _ := get(clientKeyPassword).(string)
			pemData, ok = keyPEM(raw, pw)
		} else {
			pemData, ok = certPEM(raw)
		}
		if !ok {
			f.m.log.Error("Error converting " + map[bool]string{false: "CERTIFICATE", true: "PRIVATE_KEY"}[key] +
				" file data to PEM format")
			return false
		}
		_ = data.Set(field, pemData)
		return true
	}
	if pyval.Truthy(get("certificate")) && !upload("certificate", false) {
		return nil, "bad_certificate"
	}
	if newCert {
		if !upload("client_cert", false) {
			return nil, "bad_client_cert"
		}
	} else if filePaths["client_cert_file"] == "" && setClient {
		keep("client_cert")
	}
	if newKey {
		if !upload("client_key", true) {
			return nil, "client_key_error"
		}
	} else if filePaths["client_key_file"] == "" && setClient {
		keep("client_key")
	}
	if caMode == "custom" {
		_, hasCA := data.GetStr("certificate")
		_, hasCAFile := data.GetStr("certificate_file")
		if !hasCA && !hasCAFile {
			return nil, "ca_certificate_missing"
		}
	}
	if setClient {
		_, hasCC := data.GetStr("client_cert")
		_, hasCCFile := data.GetStr("client_cert_file")
		if !hasCC && !hasCCFile {
			return nil, "client_certificate_missing"
		}
	}
	if code := checkCertificateChain(data); code != "" {
		return nil, code
	}
	if t, _ := get("transport").(string); t == "" || t == TransportTCP {
		data.Delete("ws_path")
		data.Delete("ws_headers")
	} else {
		raw, _ := get("ws_headers").(string)
		if raw == "" && get("ws_headers") == nil {
			raw = "{}"
		}
		h, err := pyval.FromJSON([]byte(raw))
		if err == nil {
			_, err = wsHeadersSchema(h)
		}
		if err != nil {
			return nil, "bad_ws_headers"
		}
		_ = data.Set("ws_headers", h)
	}
	if current != nil {
		updatePassword(current, data)
	}
	if !f.m.try(data) {
		return nil, "cannot_connect"
	}
	return data, ""
}

// uploaded is _get_uploaded_file with the flow's preserved copies.
func (f *configFlow) uploaded(id string) ([]byte, bool) {
	if f.m.o.Uploads != nil {
		if b, err := f.m.o.Uploads.Take(id); err == nil {
			f.lastUploaded[id] = b
			return b, true
		}
	}
	b, ok := f.lastUploaded[id]
	return b, ok
}

// pemMarkers are async_is_pem_data's.
var pemMarkers = []string{"-----BEGIN CERTIFICATE-----", "-----BEGIN PRIVATE KEY-----", "-----BEGIN EC PRIVATE KEY-----",
	"-----BEGIN RSA PRIVATE KEY-----", "-----BEGIN ENCRYPTED PRIVATE KEY-----"}

func isPEM(b []byte) bool {
	for _, m := range pemMarkers {
		if strings.Contains(string(b), m) {
			return true
		}
	}
	return false
}

// certPEM is async_convert_to_pem for a certificate: PEM text as is, DER
// re-encoded.
func certPEM(b []byte) (string, bool) {
	if isPEM(b) {
		return string(b), utf8.Valid(b)
	}
	c, err := x509.ParseCertificate(b)
	if err != nil {
		return "", false
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.Raw})), true
}

// keyPEM is async_convert_to_pem for a private key: unencrypted PEM as
// is, DER as TraditionalOpenSSL PEM.
//
// shortcut: keys with a password are refused (client_key_error); Go's
// standard library has no PKCS#8 decryption.
func keyPEM(b []byte, password string) (string, bool) {
	if password != "" {
		return "", false
	}
	if isPEM(b) {
		return string(b), utf8.Valid(b)
	}
	k, err := x509.ParsePKCS8PrivateKey(b)
	if err != nil {
		if k, err = x509.ParsePKCS1PrivateKey(b); err != nil {
			if k, err = x509.ParseECPrivateKey(b); err != nil {
				return "", false
			}
		}
	}
	var blk *pem.Block
	switch key := k.(type) {
	case *rsa.PrivateKey:
		blk = &pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}
	case *ecdsa.PrivateKey:
		der, err := x509.MarshalECPrivateKey(key)
		if err != nil {
			return "", false
		}
		blk = &pem.Block{Type: "EC PRIVATE KEY", Bytes: der}
	case ed25519.PrivateKey:
		return "", false // TraditionalOpenSSL has no Ed25519 form
	default:
		return "", false
	}
	return string(pem.EncodeToMemory(blk)), true
}

// checkCertificateChain is check_certicate_chain on the entry data.
func checkCertificateChain(d *pyval.Dict) string {
	ca := getStr(d, "certificate", "")
	if caFile := getStr(d, "certificate_file", ""); caFile != "" {
		b, err := os.ReadFile(caFile)
		if err != nil {
			return "cannot_read_certificate_file"
		}
		ca = string(b)
	}
	cert, key := getStr(d, "client_cert", ""), getStr(d, "client_key", "")
	if certFile := getStr(d, "client_cert_file", ""); certFile != "" {
		b, err := os.ReadFile(certFile)
		if err != nil {
			return "cannot_read_client_cert_file"
		}
		cert = string(b)
	}
	if cert != "" {
		blk, _ := pem.Decode([]byte(cert))
		if blk == nil || blk.Type != "CERTIFICATE" {
			return "bad_client_cert"
		}
		if _, err := x509.ParseCertificate(blk.Bytes); err != nil {
			return "bad_client_cert"
		}
	}
	if keyFile := getStr(d, "client_key_file", ""); keyFile != "" {
		b, err := os.ReadFile(keyFile)
		if err != nil {
			return "cannot_read_client_key_file"
		}
		key = string(b)
	}
	if key != "" && !validKey([]byte(key)) {
		return "client_key_error"
	}
	if cert != "" && key != "" {
		if _, err := tls.X509KeyPair([]byte(cert), []byte(key)); err != nil {
			return "bad_client_cert_key"
		}
	}
	if ca != "" && ca != "auto" {
		if !x509.NewCertPool().AppendCertsFromPEM([]byte(ca)) {
			return "bad_certificate"
		}
	}
	return ""
}

// validKey is load_pem_private_key without a password.
func validKey(b []byte) bool {
	for {
		blk, rest := pem.Decode(b)
		if blk == nil {
			return false
		}
		switch blk.Type {
		case "PRIVATE KEY":
			_, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
			return err == nil
		case "RSA PRIVATE KEY":
			_, err := x509.ParsePKCS1PrivateKey(blk.Bytes)
			return err == nil
		case "EC PRIVATE KEY":
			_, err := x509.ParseECPrivateKey(blk.Bytes)
			return err == nil
		}
		b = rest
	}
}

// optionsFlow is MQTTOptionsFlowHandler.
func (m *MQTT) optionsFlow(of *configentries.OptionsFlow) flow.Handler {
	return flow.Steps{
		"init":    func(*pyval.Dict) (*flow.Result, error) { return m.optionsStep(of, nil) },
		"options": func(in *pyval.Dict) (*flow.Result, error) { return m.optionsStep(of, in) },
	}
}

var birthWillSchema = schema.NewDict(schema.PreventExtra,
	schema.F(schema.Required("topic"), validPublishTopic),
	schema.F(schema.Required("payload"), schema.String),
	schema.F(schema.Default("qos", int64(0)), validQoS),
	schema.F(schema.Default("retain", false), schema.Boolean),
)

func (m *MQTT) optionsStep(of *configentries.OptionsFlow, in *pyval.Dict) (*flow.Result, error) {
	e, err := of.Entry()
	if err != nil {
		return nil, err
	}
	opts := e.Options().Copy()
	errs := pyval.NewDict()
	if in != nil {
		get := func(k string) any { v, _ := in.GetStr(k); return v }
		bad := false
		check := func(field string, v any, code string, sch func(any) (any, error)) {
			out, err := sch(v)
			if err != nil {
				_ = errs.Set("base", code)
				bad = true
				return
			}
			_ = opts.Set(field, out)
		}
		_ = opts.Set("discovery", get("discovery"))
		check("discovery_prefix", get("discovery_prefix"), "bad_discovery_prefix", validPublishTopic)
		_ = opts.Set("discovery_qos", int64(getInt(in, "discovery_qos", 0)))
		for _, bw := range []string{"birth", "will"} {
			if _, ok := in.GetStr(bw + "_topic"); ok {
				payload, ok := in.GetStr(bw + "_payload")
				if !ok {
					payload = ""
				}
				msg := pyval.DictOf("topic", get(bw+"_topic"), "payload", payload, "qos", get(bw+"_qos"),
					"retain", get(bw+"_retain"))
				check(bw+"_message", msg, "bad_"+bw, func(v any) (any, error) {
					if d := v.(*pyval.Dict); d.Len() == 0 {
						return d, nil
					}
					return birthWillSchema.Validate(v)
				})
			}
			if !pyval.Truthy(get(bw + "_enable")) {
				_ = opts.Set(bw+"_message", pyval.NewDict())
			}
		}
		if !bad {
			return of.CreateEntry(flow.EntryOpts{Data: opts}), nil
		}
	}
	fields := []form.Field{
		form.F(schema.Default("discovery", orDefault(opts, "discovery", true)), boolSel),
		form.F(schema.Default("discovery_prefix", orDefault(opts, "discovery_prefix", defaultPrefix)), textSel("text")),
		form.F(schema.Default("discovery_qos", orDefault(opts, "discovery_qos", int64(0))), qosSel),
	}
	for _, bw := range []struct{ name, payload string }{{"birth", "online"}, {"will", "offline"}} {
		msg := pyval.DictOf("topic", birthWillTopic, "payload", bw.payload, "qos", int64(0), "retain", false)
		cur, set := opts.GetStr(bw.name + "_message")
		if d, ok := cur.(*pyval.Dict); ok {
			for i := range d.Len() {
				k, v := d.At(i)
				_ = msg.Set(k, v)
			}
		}
		enabled := !set
		if d, ok := cur.(*pyval.Dict); set && (!ok || d.Len() > 0) {
			enabled = true
		}
		get := func(k string) any { v, _ := msg.GetStr(k); return v }
		fields = append(fields,
			form.F(schema.Default(bw.name+"_enable", enabled), boolSel),
			form.Field{Key: schema.Optional(bw.name + "_topic"), Value: textSel("text"),
				Description: pyval.DictOf("suggested_value", get("topic"))},
			form.Field{Key: schema.Optional(bw.name + "_payload"), Value: textSel("text"),
				Description: pyval.DictOf("suggested_value", get("payload"))},
			form.F(schema.Default(bw.name+"_qos", get("qos")), qosSel),
			form.F(schema.Default(bw.name+"_retain", get("retain")), boolSel),
		)
	}
	last := true
	return of.ShowForm(flow.FormOpts{StepID: "options", Schema: form.New(fields...), Errors: errs, LastStep: &last}), nil
}

func orDefault(d *pyval.Dict, k string, def any) any {
	if v, ok := d.GetStr(k); ok {
		return v
	}
	return def
}
