package mobileapp

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"

	"golang.org/x/crypto/nacl/secretbox"

	"github.com/gonzalop/hago/internal/pyval"
)

const secretBoxKeySize = 32

var errDecrypt = errors.New("unable to decrypt mobile_app payload")

func generateHexSecret() (string, error) {
	var b [secretBoxKeySize]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func decodeHexKey(secret string) ([secretBoxKeySize]byte, error) {
	var key [secretBoxKeySize]byte
	raw, err := hex.DecodeString(secret)
	if err != nil || len(raw) != secretBoxKeySize {
		return key, errDecrypt
	}
	copy(key[:], raw)
	return key, nil
}

func legacyKey(secret string) [secretBoxKeySize]byte {
	var key [secretBoxKeySize]byte
	copy(key[:], []byte(secret))
	return key
}

// DecryptPayload decrypts a base64-encoded NaCl SecretBox payload using a hex-encoded 32-byte key.
func DecryptPayload(secret, ciphertextB64 string) (any, error) {
	key, err := decodeHexKey(secret)
	if err != nil {
		return nil, err
	}
	return decryptWithKey(key, ciphertextB64)
}

// DecryptPayloadLegacy decrypts a base64-encoded NaCl SecretBox payload using HA's legacy raw UTF-8 key derivation.
func DecryptPayloadLegacy(secret, ciphertextB64 string) (any, error) {
	return decryptWithKey(legacyKey(secret), ciphertextB64)
}

func decryptWithKey(key [secretBoxKeySize]byte, ciphertextB64 string) (any, error) {
	raw, err := base64.StdEncoding.DecodeString(ciphertextB64)
	if err != nil || len(raw) < 24+secretbox.Overhead {
		return nil, errDecrypt
	}
	var nonce [24]byte
	copy(nonce[:], raw[:24])
	plain, ok := secretbox.Open(nil, raw[24:], &nonce, &key)
	if !ok {
		return nil, errDecrypt
	}
	return pyval.FromJSON(plain)
}

// EncryptPayload JSON-encodes data and seals it with NaCl SecretBox (base64 encoded).
func EncryptPayload(secret string, legacy bool, data any) (string, error) {
	var key [secretBoxKeySize]byte
	if legacy {
		key = legacyKey(secret)
	} else {
		var err error
		key, err = decodeHexKey(secret)
		if err != nil {
			return "", err
		}
	}
	plain, err := pyval.Orjson(data)
	if err != nil {
		return "", err
	}
	var nonce [24]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	sealed := secretbox.Seal(nonce[:], plain, &nonce, &key)
	return base64.StdEncoding.EncodeToString(sealed), nil
}
