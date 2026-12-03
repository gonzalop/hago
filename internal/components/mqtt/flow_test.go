package mqtt

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/pyval"
)

func generateTestCertAndKey(t *testing.T, cn string) (certPEMBytes, keyPEMBytes []byte) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: cn},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	certPEMBytes = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEMBytes = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	return certPEMBytes, keyPEMBytes
}

func TestConfigFlowValidateCertFiles(t *testing.T) {
	origHook := TryConnectionHook
	TryConnectionHook = func(*pyval.Dict) bool { return true }
	t.Cleanup(func() { TryConnectionHook = origHook })

	dir := t.TempDir()
	caCert, _ := generateTestCertAndKey(t, "test-ca")
	clientCert, clientKey := generateTestCertAndKey(t, "test-client")
	_, otherKey := generateTestCertAndKey(t, "other-client")

	caPath := filepath.Join(dir, "ca.pem")
	certPath := filepath.Join(dir, "client.pem")
	keyPath := filepath.Join(dir, "client.key")
	otherKeyPath := filepath.Join(dir, "other.key")
	badPath := filepath.Join(dir, "bad.pem")
	missingPath := filepath.Join(dir, "does-not-exist.pem")

	for path, data := range map[string][]byte{
		caPath:       caCert,
		certPath:     clientCert,
		keyPath:      clientKey,
		otherKeyPath: otherKey,
		badPath:      []byte("not valid pem"),
	} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	f := &configFlow{m: &MQTT{}}
	mkInput := func(other *pyval.Dict) *pyval.Dict {
		return pyval.DictOf(
			"broker", "127.0.0.1",
			"port", int64(1883),
			otherSettings, other,
		)
	}

	cases := []struct {
		name     string
		other    *pyval.Dict
		wantCode string
	}{
		{
			name: "upload_and_file_path on CA",
			other: pyval.DictOf(
				setCACert, "custom",
				"certificate", "upload-id",
				"certificate_file", caPath,
			),
			wantCode: "upload_and_file_path",
		},
		{
			name: "upload_and_file_path on client cert",
			other: pyval.DictOf(
				setCACert, "off",
				setClientCert, true,
				"client_cert", "upload-id",
				"client_cert_file", certPath,
				"client_key_file", keyPath,
			),
			wantCode: "upload_and_file_path",
		},
		{
			name: "file_path_not_absolute",
			other: pyval.DictOf(
				setCACert, "custom",
				"certificate_file", "relative/ca.pem",
			),
			wantCode: "file_path_not_absolute",
		},
		{
			name: "client_key_password_with_file",
			other: pyval.DictOf(
				setCACert, "off",
				setClientCert, true,
				"client_cert_file", certPath,
				"client_key_file", keyPath,
				clientKeyPassword, "secret",
			),
			wantCode: "client_key_password_with_file",
		},
		{
			name: "ca_certificate_missing",
			other: pyval.DictOf(
				setCACert, "custom",
			),
			wantCode: "ca_certificate_missing",
		},
		{
			name: "client_certificate_missing",
			other: pyval.DictOf(
				setCACert, "off",
				setClientCert, true,
			),
			wantCode: "client_certificate_missing",
		},
		{
			name: "cannot_read_certificate_file",
			other: pyval.DictOf(
				setCACert, "custom",
				"certificate_file", missingPath,
			),
			wantCode: "cannot_read_certificate_file",
		},
		{
			name: "cannot_read_client_cert_file",
			other: pyval.DictOf(
				setCACert, "off",
				setClientCert, true,
				"client_cert_file", missingPath,
				"client_key_file", keyPath,
			),
			wantCode: "cannot_read_client_cert_file",
		},
		{
			name: "cannot_read_client_key_file",
			other: pyval.DictOf(
				setCACert, "off",
				setClientCert, true,
				"client_cert_file", certPath,
				"client_key_file", missingPath,
			),
			wantCode: "cannot_read_client_key_file",
		},
		{
			name: "valid cert and key files",
			other: pyval.DictOf(
				setCACert, "custom",
				"certificate_file", caPath,
				setClientCert, true,
				"client_cert_file", certPath,
				"client_key_file", keyPath,
			),
			wantCode: "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, code := f.validate(nil, mkInput(tc.other))
			if code != tc.wantCode {
				t.Fatalf("validate() code = %q, want %q", code, tc.wantCode)
			}
			if tc.wantCode == "" {
				if data == nil {
					t.Fatal("expected non-nil validated data")
				}
				if got := getStr(data, "certificate_file", ""); got != caPath {
					t.Errorf("certificate_file = %q, want %q", got, caPath)
				}
				if got := getStr(data, "client_cert_file", ""); got != certPath {
					t.Errorf("client_cert_file = %q, want %q", got, certPath)
				}
				if got := getStr(data, "client_key_file", ""); got != keyPath {
					t.Errorf("client_key_file = %q, want %q", got, keyPath)
				}
			}
		})
	}

	t.Run("checkCertificateChain error cases", func(t *testing.T) {
		chainCases := []struct {
			name     string
			data     *pyval.Dict
			wantCode string
		}{
			{"bad CA file", pyval.DictOf("certificate_file", badPath), "bad_certificate"},
			{"bad client cert file", pyval.DictOf("client_cert_file", badPath, "client_key_file", keyPath), "bad_client_cert"},
			{"bad client key file", pyval.DictOf("client_cert_file", certPath, "client_key_file", badPath), "client_key_error"},
			{"mismatched cert and key", pyval.DictOf("client_cert_file", certPath, "client_key_file", otherKeyPath), "bad_client_cert_key"},
			{"valid files", pyval.DictOf("certificate_file", caPath, "client_cert_file", certPath, "client_key_file", keyPath), ""},
		}
		for _, tc := range chainCases {
			t.Run(tc.name, func(t *testing.T) {
				if got := checkCertificateChain(tc.data); got != tc.wantCode {
					t.Errorf("checkCertificateChain() = %q, want %q", got, tc.wantCode)
				}
			})
		}
	})
}
