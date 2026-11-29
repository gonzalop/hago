package securetar

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"testing"
)

func TestAESDecryptRejectsCorruptedPKCS7Padding(t *testing.T) {
	var raw bytes.Buffer
	tw := tar.NewWriter(&raw)
	body := []byte("hello world")
	if err := tw.WriteHeader(&tar.Header{
		Name: "hello.txt",
		Mode: 0o644,
		Size: int64(len(body)),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	var enc bytes.Buffer
	key := v2RootKey("secret-v2")
	iv := v2IV(key, []byte("0123456789abcdef"))
	w, err := newAESEncryptWriter(&enc, key, iv)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(raw.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	// Flip a byte in the final ciphertext block to corrupt PKCS#7 padding.
	corrupted := append([]byte(nil), enc.Bytes()...)
	corrupted[len(corrupted)-1] ^= 0xff

	r, err := newAESDecryptReader(bytes.NewReader(corrupted), key, iv, int64(len(corrupted)), true)
	if err != nil {
		t.Fatal(err)
	}
	_, err = io.ReadAll(r)
	if !errors.Is(err, ErrRead) {
		t.Fatalf("expected ErrRead on corrupted PKCS#7 padding, got %v", err)
	}
}
