package mqtt

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"strings"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

// TestValidTopics follows HA's test_util.py topic checks.
func TestValidTopics(t *testing.T) {
	for _, c := range []struct {
		topic          string
		sub, pub, base string // "" passes, else the error
	}{
		{topic: "a/b"},
		{topic: "#", pub: "Wildcards cannot be used in topic names"},
		{topic: "a/+/b", pub: "Wildcards cannot be used in topic names"},
		{topic: "+", pub: "Wildcards cannot be used in topic names"},
		{topic: "a/#/b", sub: "Multi-level wildcard must be the last character in the topic filter.",
			pub: "Wildcards cannot be used in topic names"},
		{topic: "a#", sub: "Multi-level wildcard must be after a topic level separator.",
			pub: "Wildcards cannot be used in topic names"},
		{topic: "a/b+", sub: "Single-level wildcard must occupy an entire level of the filter",
			pub: "Wildcards cannot be used in topic names"},
		{topic: "", base: "MQTT topic name/filter must not be empty."},
		{topic: "a\x00b", base: "MQTT topic name/filter must not contain null character."},
		{topic: "a\x1fb", base: "MQTT topic name/filter must not contain control characters."},
		{topic: "a\u0085b", base: "MQTT topic name/filter must not contain control characters."},
		{topic: "a﷐b", base: "MQTT topic name/filter must not contain non-characters."},
		{topic: "a\U0001fffeb", base: "MQTT topic name/filter must not contain non-characters."},
		{topic: strings.Repeat("a", 65536), base: "MQTT topic name/filter must not be longer than 65535 encoded bytes."},
	} {
		sub, pub := c.sub, c.pub
		if c.base != "" {
			sub, pub = c.base, c.base
		}
		for _, v := range []struct {
			name string
			fn   func(any) (any, error)
			want string
		}{{"subscribe", validSubscribeTopic, sub}, {"publish", validPublishTopic, pub}} {
			_, err := v.fn(c.topic)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != v.want {
				t.Errorf("%s %.20q: got %q, want %q", v.name, c.topic, got, v.want)
			}
		}
	}
}

// TestClientConfig maps a merged entry to the client's config.
func TestClientConfig(t *testing.T) {
	c, err := clientConfig(pyval.DictOf("broker", "b"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 1883 || c.Protocol != Protocol311 || c.Keepalive != 60*time.Second || c.Transport != TransportTCP ||
		c.Username != nil || c.TLS != nil || c.Birth == nil || string(c.Birth.Payload) != "online" ||
		c.Will == nil || c.Will.Topic != "homeassistant/status" || string(c.Will.Payload) != "offline" {
		t.Errorf("defaults %+v", c)
	}
	c, err = clientConfig(pyval.DictOf("broker", "b", "port", int64(8883), "username", "u", "password", "p",
		"protocol", "5", "keepalive", int64(30), "certificate", "auto", "tls_insecure", true,
		"transport", "websockets", "ws_path", "/mqtt", "ws_headers", pyval.DictOf("X", "y"),
		"birth_message", pyval.NewDict(),
		"will_message", pyval.DictOf("topic", "t", "payload", "bye", "qos", int64(1), "retain", true)))
	if err != nil {
		t.Fatal(err)
	}
	if c.Port != 8883 || *c.Username != "u" || c.Password != "p" || c.Keepalive != 30*time.Second ||
		c.TLS == nil || !c.TLS.InsecureSkipVerify || c.TLS.RootCAs != nil || c.WSPath != "/mqtt" ||
		c.WSHeaders["X"] != "y" || c.Birth != nil || c.Will.Topic != "t" || c.Will.QoS != 1 || !c.Will.Retain {
		t.Errorf("set %+v", c)
	}
	if _, err := clientConfig(pyval.DictOf("broker", "b", "certificate", "not pem")); err == nil {
		t.Error("bad certificate accepted")
	}
}

// TestOutgoingPayload is convert_outgoing_mqtt_payload.
func TestOutgoingPayload(t *testing.T) {
	for in, want := range map[string]string{
		`b'\xff\x00'`: "\xff\x00",
		`b"abc"`:      "abc",
		`b'unclosed`:  `b'unclosed`,
		`plain`:       "plain",
	} {
		if got := string(outgoingPayload(in)); got != want {
			t.Errorf("%s: got %q, want %q", in, got, want)
		}
	}
}

// TestKeyPEM is async_convert_to_pem and check_certicate_chain for keys.
func TestKeyPEM(t *testing.T) {
	rk, _ := rsa.GenerateKey(rand.Reader, 1024)
	der, _ := x509.MarshalPKCS8PrivateKey(rk)
	p, ok := keyPEM(der, "")
	if !ok || !strings.HasPrefix(p, "-----BEGIN RSA PRIVATE KEY-----") || !validKey([]byte(p)) {
		t.Errorf("rsa der: %v %.40q", ok, p)
	}
	if _, ok := keyPEM(der, "pw"); ok {
		t.Error("a key with a password was converted")
	}
	if _, ok := keyPEM([]byte("junk"), ""); ok {
		t.Error("junk converted")
	}
	if validKey([]byte("-----BEGIN PRIVATE KEY-----\nAAAA\n-----END PRIVATE KEY-----\n")) {
		t.Error("bad PEM key valid")
	}
	if got := checkCertificateChain(pyval.DictOf("client_cert", "x", "client_key", p)); got != "bad_client_cert" {
		t.Errorf("chain: %s", got)
	}
}
