package recorder

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTestCertPair(t *testing.T, dir, prefix string) (certPath, keyPath string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "db.example.local"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		DNSNames:              []string{"db.example.local"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certPath = filepath.Join(dir, prefix+".crt")
	keyPath = filepath.Join(dir, prefix+".key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}

func TestNewMySQLTLSOptions(t *testing.T) {
	dir := t.TempDir()
	caPath, _ := writeTestCertPair(t, dir, "ca")
	certPath, keyPath := writeTestCertPair(t, dir, "client")

	mustParse := func(raw string) *URL {
		t.Helper()
		u, err := ParseURL(raw)
		if err != nil {
			t.Fatalf("ParseURL(%q): %v", raw, err)
		}
		return u
	}

	// Default: no TLS configured.
	d := newMySQL(mustParse("mysql://user:pass@db.example.local/ha?charset=utf8mb4"))
	if d.tlsErr != nil || d.cfg.TLS != nil {
		t.Fatalf("default: tlsErr=%v TLS=%v", d.tlsErr, d.cfg.TLS)
	}

	// ssl_ca + ssl_cert + ssl_key -> VERIFY_CA (VerifyConnection set) + client cert.
	q := url.Values{}
	q.Set("ssl_ca", caPath)
	q.Set("ssl_cert", certPath)
	q.Set("ssl_key", keyPath)
	d = newMySQL(mustParse("mysql://user:pass@db.example.local/ha?" + q.Encode()))
	if d.tlsErr != nil {
		t.Fatalf("ssl_ca+client: %v", d.tlsErr)
	}
	if d.cfg.TLS == nil || d.cfg.TLS.RootCAs == nil || len(d.cfg.TLS.Certificates) != 1 || d.cfg.TLS.VerifyConnection == nil {
		t.Fatalf("ssl_ca+client: unexpected TLS config %+v", d.cfg.TLS)
	}

	// ssl_ca + ssl_verify_identity=true -> standard hostname+CA verification.
	q.Set("ssl_verify_identity", "true")
	d = newMySQL(mustParse("mariadb://user:pass@db.example.local/ha?" + q.Encode()))
	if d.tlsErr != nil {
		t.Fatalf("verify_identity: %v", d.tlsErr)
	}
	if d.cfg.TLS == nil || d.cfg.TLS.InsecureSkipVerify || d.cfg.TLS.VerifyConnection != nil || d.cfg.TLS.ServerName != "db.example.local" {
		t.Fatalf("verify_identity: unexpected TLS config %+v", d.cfg.TLS)
	}

	// ssl_mode=PREFERRED sets AllowFallbackToPlaintext.
	d = newMySQL(mustParse("mysql://user:pass@db.example.local/ha?ssl_mode=PREFERRED"))
	if d.tlsErr != nil || d.cfg.TLS == nil || !d.cfg.AllowFallbackToPlaintext || !d.cfg.TLS.InsecureSkipVerify {
		t.Fatalf("preferred: tlsErr=%v fallback=%v tls=%+v", d.tlsErr, d.cfg.AllowFallbackToPlaintext, d.cfg.TLS)
	}

	// ssl_disabled=true disables TLS even if ssl_ca is present.
	d = newMySQL(mustParse("mysql://user:pass@db.example.local/ha?ssl_disabled=true&ssl_ca=" + url.QueryEscape(caPath)))
	if d.tlsErr != nil || d.cfg.TLS != nil || d.cfg.TLSConfig != "false" {
		t.Fatalf("ssl_disabled: tlsErr=%v TLS=%v TLSConfig=%q", d.tlsErr, d.cfg.TLS, d.cfg.TLSConfig)
	}

	// tls=skip-verify (go-sql-driver native).
	d = newMySQL(mustParse("mysql://user:pass@db.example.local/ha?tls=skip-verify"))
	if d.tlsErr != nil || d.cfg.TLS == nil || !d.cfg.TLS.InsecureSkipVerify {
		t.Fatalf("tls=skip-verify: tlsErr=%v TLS=%+v", d.tlsErr, d.cfg.TLS)
	}

	// ssl=true verifies server certificate and hostname by default.
	d = newMySQL(mustParse("mysql://user:pass@db.example.local/ha?ssl=true"))
	if d.tlsErr != nil || d.cfg.TLS == nil || d.cfg.TLS.InsecureSkipVerify || d.cfg.TLS.VerifyConnection != nil {
		t.Fatalf("ssl=true: tlsErr=%v TLS=%+v", d.tlsErr, d.cfg.TLS)
	}

	// ssl=true&ssl_verify_cert=false explicitly opts out of verification.
	d = newMySQL(mustParse("mysql://user:pass@db.example.local/ha?ssl=true&ssl_verify_cert=false"))
	if d.tlsErr != nil || d.cfg.TLS == nil || !d.cfg.TLS.InsecureSkipVerify {
		t.Fatalf("ssl=true&ssl_verify_cert=false: tlsErr=%v TLS=%+v", d.tlsErr, d.cfg.TLS)
	}

	// Missing ssl_key when ssl_cert is given -> error returned on open().
	d = newMySQL(mustParse("mysql://user:pass@db.example.local/ha?ssl_cert=" + url.QueryEscape(certPath)))
	if d.tlsErr == nil {
		t.Fatal("expected error when ssl_cert set without ssl_key")
	}
	if _, err := d.open(); err == nil {
		t.Fatal("expected open() to return tlsErr")
	}

	// Nonexistent ssl_ca -> error returned on open().
	d = newMySQL(mustParse("mysql://user:pass@db.example.local/ha?ssl_ca=/nonexistent/ca.pem"))
	if d.tlsErr == nil {
		t.Fatal("expected error for missing ssl_ca")
	}
}
