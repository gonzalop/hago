package wyze

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/md5" //nolint:gosec // MD5 is mandated by Wyze's API protocol.
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/url"
	"sort"
	"strings"
)

const wyzePaddingByte = 0x05

// CreatePassword derives the Wyze API password hash using triple MD5.
func CreatePassword(password string) string {
	h1 := md5Hex(password)
	h2 := md5Hex(h1)
	return md5Hex(h2)
}

func md5Hex(s string) string {
	sum := md5.Sum([]byte(s)) //nolint:gosec // MD5 is mandated by Wyze's API protocol.
	return hex.EncodeToString(sum[:])
}

func hmacMD5Hex(secret, body string) string {
	mac := hmac.New(md5.New, []byte(secret)) //nolint:gosec // HMAC-MD5 is mandated by Wyze's API protocol.
	_, _ = mac.Write([]byte(body))
	return hex.EncodeToString(mac.Sum(nil))
}

func formatSignedBody(payload any) string {
	switch p := payload.(type) {
	case string:
		return p
	case map[string]string:
		if len(p) == 0 {
			return ""
		}
		keys := make([]string, 0, len(p))
		for k := range p {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		for i, k := range keys {
			if i > 0 {
				b.WriteByte('&')
			}
			b.WriteString(k)
			b.WriteByte('=')
			b.WriteString(p[k])
		}
		return b.String()
	case map[string]any:
		if len(p) == 0 {
			return ""
		}
		keys := make([]string, 0, len(p))
		for k := range p {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var b strings.Builder
		for i, k := range keys {
			if i > 0 {
				b.WriteByte('&')
			}
			b.WriteString(k)
			b.WriteByte('=')
			fmt.Fprint(&b, p[k])
		}
		return b.String()
	default:
		return fmt.Sprint(payload)
	}
}

// OliveCreateSignature computes the Olive API HMAC-MD5 request signature.
// payload may be a raw JSON string, map[string]string, or map[string]any.
func OliveCreateSignature(payload any, accessToken string) string {
	body := formatSignedBody(payload)
	secret := md5Hex(accessToken + OliveSigningSecret)
	return hmacMD5Hex(secret, body)
}

// WebCreateSignature computes the my.wyze.com web API HMAC-MD5 request signature.
func WebCreateSignature(payload any, accessToken string) string {
	body := formatSignedBody(payload)
	secret := md5Hex(accessToken + WebSigningSecret)
	return hmacMD5Hex(secret, body)
}

// FordCreateSignature computes the Ford (Lock) API request signature.
func FordCreateSignature(urlPath, requestMethod string, payload map[string]string) string {
	keys := make([]string, 0, len(payload))
	for k := range payload {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	b.WriteString(requestMethod)
	b.WriteString(urlPath)
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('&')
		}
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(payload[k])
	}
	b.WriteString(FordAppSecret)

	// url.QueryEscape matches Python's urllib.parse.quote_plus for ASCII strings.
	encoded := url.QueryEscape(b.String())
	return md5Hex(encoded)
}

// Pad appends 0x05 bytes to align plainText to an AES block boundary (16 bytes).
func Pad(plainText string) []byte {
	raw := []byte(plainText)
	padNum := aes.BlockSize - (len(raw) % aes.BlockSize)
	return append(raw, bytes.Repeat([]byte{wyzePaddingByte}, padNum)...)
}

// Encrypt encrypts text using Wyze's local-control AES-CBC scheme (IV == key).
func Encrypt(key, text string) (string, error) {
	keyBytes := []byte(key)
	if len(keyBytes) != aes.BlockSize {
		return "", fmt.Errorf("wyze: invalid key length %d, want %d", len(keyBytes), aes.BlockSize)
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return "", err
	}
	raw := Pad(text)
	out := make([]byte, len(raw))
	cipher.NewCBCEncrypter(block, keyBytes).CryptBlocks(out, raw)
	b64 := base64.StdEncoding.EncodeToString(out)
	return strings.ReplaceAll(b64, "/", `\/`), nil
}

// Decrypt decrypts a base64 string produced by Encrypt.
func Decrypt(key, enc string) (string, error) {
	cleaned := strings.ReplaceAll(enc, `\/`, "/")
	raw, err := base64.StdEncoding.DecodeString(cleaned)
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || len(raw)%aes.BlockSize != 0 {
		return "", fmt.Errorf("wyze: invalid ciphertext length %d", len(raw))
	}
	keyBytes := []byte(key)
	if len(keyBytes) != aes.BlockSize {
		return "", fmt.Errorf("wyze: invalid key length %d, want %d", len(keyBytes), aes.BlockSize)
	}
	block, err := aes.NewCipher(keyBytes)
	if err != nil {
		return "", err
	}
	out := make([]byte, len(raw))
	cipher.NewCBCDecrypter(block, keyBytes).CryptBlocks(out, raw)
	return string(out), nil
}

// DecryptCBC decrypts a hex-encoded string using MD5(key), fixed IV "0123456789ABCDEF",
// and PKCS5 unpadding.
func DecryptCBC(key, encHex string) (string, error) {
	keyHash := md5.Sum([]byte(key)) //nolint:gosec // MD5 is mandated by Wyze's API protocol.
	iv := []byte("0123456789ABCDEF")
	block, err := aes.NewCipher(keyHash[:])
	if err != nil {
		return "", err
	}
	encrypted, err := hex.DecodeString(encHex)
	if err != nil {
		return "", err
	}
	if len(encrypted) == 0 || len(encrypted)%aes.BlockSize != 0 {
		return "", fmt.Errorf("wyze: invalid ciphertext length %d", len(encrypted))
	}
	out := make([]byte, len(encrypted))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, encrypted)

	padLen := int(out[len(out)-1])
	if padLen == 0 || padLen > aes.BlockSize || padLen > len(out) {
		return "", fmt.Errorf("wyze: invalid pkcs5 padding length %d", padLen)
	}
	return string(out[:len(out)-padLen]), nil
}
