package wyze

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"encoding/hex"
	"strings"
	"testing"
)

func TestCreatePassword(t *testing.T) {
	got := CreatePassword("mysecretpassword")
	if len(got) != 32 {
		t.Fatalf("len(CreatePassword) = %d, want 32", len(got))
	}
	// Verify triple MD5 matches manual calculation.
	h1 := md5Hex("mysecretpassword")
	h2 := md5Hex(h1)
	want := md5Hex(h2)
	if got != want {
		t.Fatalf("CreatePassword = %q, want %q", got, want)
	}
}

func TestSignaturesMatchWyzeapy(t *testing.T) {
	if got := OliveCreateSignature(map[string]any{
		"did":   "ABC",
		"keys":  "k1,k2",
		"nonce": int64(1234567890123),
	}, "tok123"); got != "5b1606d00bc9a6fe716d7896775fea61" {
		t.Errorf("OliveCreateSignature(dict) = %q, want 5b1606d00bc9a6fe716d7896775fea61", got)
	}

	if got := OliveCreateSignature("test_string_payload", "test_access_token"); got != "f14ce1f2153c7b3d955f1f0423816032" {
		t.Errorf("OliveCreateSignature(str) = %q, want f14ce1f2153c7b3d955f1f0423816032", got)
	}

	if got := WebCreateSignature(`{"nonce":"123"}`, "tok123"); got != "f57e8e942dfe637cb8696150796209e7" {
		t.Errorf("WebCreateSignature(str) = %q, want f57e8e942dfe637cb8696150796209e7", got)
	}

	if got := FordCreateSignature("/openapi/lock/v1/info", "get", map[string]string{
		"access_token": "tok123",
		"key":          FordAppKey,
		"timestamp":    "1234567890123",
		"uuid":         "abc-123",
		"with_keypad":  "1",
	}); got != "7b8e577a572fd8792f27bc313bc5ff3c" {
		t.Errorf("FordCreateSignature = %q, want 7b8e577a572fd8792f27bc313bc5ff3c", got)
	}
}

func TestPad(t *testing.T) {
	for _, s := range []string{"short", "eightchr", "morethan8"} {
		if got := len(Pad(s)); got != 16 {
			t.Errorf("len(Pad(%q)) = %d, want 16", s, got)
		}
	}
	if got := len(Pad("0123456789abcdef")); got != 32 {
		t.Errorf("len(Pad(16-byte)) = %d, want 32", got)
	}
}

func TestEncryptDecryptRoundtrip(t *testing.T) {
	key := "abcdefghijklmnop"
	text := "Hello, Wyze!"
	enc, err := Encrypt(key, text)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	dec, err := Decrypt(key, enc)
	if err != nil {
		t.Fatalf("Decrypt: %v", err)
	}
	if got := strings.TrimRight(dec, "\x05"); got != text {
		t.Fatalf("Decrypt = %q, want %q", got, text)
	}
}

func TestDecryptCBC(t *testing.T) {
	key := "testkey"
	plain := "Hello, CBC Wyze!"
	// Encrypt with PKCS5 padding, key = MD5(key), iv = "0123456789ABCDEF".
	keyHash := md5.Sum([]byte(key))
	block, err := aes.NewCipher(keyHash[:])
	if err != nil {
		t.Fatal(err)
	}
	padLen := aes.BlockSize - (len(plain) % aes.BlockSize)
	padded := append([]byte(plain), make([]byte, padLen)...)
	for i := len(plain); i < len(padded); i++ {
		padded[i] = byte(padLen)
	}
	ct := make([]byte, len(padded))
	cipher.NewCBCEncrypter(block, []byte("0123456789ABCDEF")).CryptBlocks(ct, padded)

	got, err := DecryptCBC(key, hex.EncodeToString(ct))
	if err != nil {
		t.Fatalf("DecryptCBC: %v", err)
	}
	if got != plain {
		t.Fatalf("DecryptCBC = %q, want %q", got, plain)
	}
}
