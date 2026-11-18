package httpapi

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// selfSigned writes a self-signed certificate and key for 127.0.0.1 and
// returns their paths and the parsed pair.
func selfSigned(t *testing.T, dir, name string) (certPath, keyPath string, pair tls.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		IsCA:        true, BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kder, _ := x509.MarshalECPrivateKey(key)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kder})
	certPath, keyPath = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	_ = os.WriteFile(certPath, certPEM, 0o600)
	_ = os.WriteFile(keyPath, keyPEM, 0o600)
	pair, err = tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath, pair
}

func startTLS(t *testing.T, conf *ServerConfig) *Server {
	t.Helper()
	conf.ServerHost = []string{"127.0.0.1"}
	h, _ := newHass(t)
	s := NewServer(h, conf, Options{})
	if err := s.RegisterView(&View{URL: "/ping", NoAuth: true, Methods: map[string]HandlerFunc{
		"GET": func(w http.ResponseWriter, r *http.Request) error { return JSON(w, r, 200, "pong") },
	}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Bind(); err != nil {
		t.Fatal(err)
	}
	s.Start()
	t.Cleanup(func() { _ = s.Stop(t.Context()) })
	return s
}

func get(s *Server, cfg *tls.Config) error {
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}, Timeout: 5 * time.Second}
	resp, err := c.Get("https://" + s.Addrs()[0].String() + "/ping")
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func TestTLS(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath, serverPair := selfSigned(t, dir, "server")
	roots := x509.NewCertPool()
	roots.AddCert(serverPair.Leaf)

	// intermediate_v6: TLS 1.2 and up.
	s := startTLS(t, &ServerConfig{SSLCertificate: certPath, SSLKey: keyPath, SSLProfile: SSLIntermediateV6})
	if !s.UseSSL() {
		t.Error("UseSSL false")
	}
	if err := get(s, &tls.Config{RootCAs: roots, MaxVersion: tls.VersionTLS12}); err != nil {
		t.Errorf("intermediate_v6 over TLS 1.2: %v", err)
	}
	if err := get(s, &tls.Config{RootCAs: roots, MaxVersion: tls.VersionTLS11}); err == nil {
		t.Error("intermediate_v6 accepted TLS 1.1")
	}

	// modern_v6: TLS 1.3 only.
	s = startTLS(t, &ServerConfig{SSLCertificate: certPath, SSLKey: keyPath, SSLProfile: SSLModernV6})
	if err := get(s, &tls.Config{RootCAs: roots}); err != nil {
		t.Errorf("modern_v6 over TLS 1.3: %v", err)
	}
	if err := get(s, &tls.Config{RootCAs: roots, MaxVersion: tls.VersionTLS12}); err == nil {
		t.Error("modern_v6 accepted TLS 1.2")
	}

	// A peer certificate makes client certificates mandatory.
	clientCert, _, clientPair := selfSigned(t, dir, "client")
	s = startTLS(t, &ServerConfig{SSLCertificate: certPath, SSLKey: keyPath, SSLPeerCertificate: clientCert, SSLProfile: SSLIntermediateV6})
	if err := get(s, &tls.Config{RootCAs: roots}); err == nil {
		t.Error("accepted a client without a certificate")
	}
	if err := get(s, &tls.Config{RootCAs: roots, Certificates: []tls.Certificate{clientPair}}); err != nil {
		t.Errorf("client certificate refused: %v", err)
	}

	// Unusable files are HomeAssistantErrors with HA's messages.
	h, _ := newHass(t)
	bad := NewServer(h, &ServerConfig{ServerHost: []string{"127.0.0.1"}, SSLCertificate: filepath.Join(dir, "missing.crt"), SSLProfile: SSLIntermediateV6}, Options{})
	if err := bad.Bind(); err == nil || err.Error()[:len("Could not use SSL certificate from ")] != "Could not use SSL certificate from " {
		t.Errorf("missing certificate: %v", err)
	}
}
