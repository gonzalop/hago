// Package jwt signs and verifies HS256 JSON Web Tokens the way Home
// Assistant does with PyJWT (homeassistant.auth.jwt_wrapper): compact JWS,
// header {"alg":"HS256","typ":"JWT"}, "exp" and "iat" required.
package jwt

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"
)

// MaxTokenSize is the largest token accepted (jwt_wrapper.MAX_TOKEN_SIZE).
const MaxTokenSize = 8192

// header is PyJWT's default header with sorted keys.
var header = b64([]byte(`{"alg":"HS256","typ":"JWT"}`))

// ErrInvalid is returned for every token that does not verify; Reason
// carries PyJWT's message for logs and tests.
type ErrInvalid struct{ Reason string }

func (e *ErrInvalid) Error() string { return e.Reason }

func invalid(reason string) error { return &ErrInvalid{Reason: reason} }

func b64(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func sign(signingInput, key string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(signingInput))
	return b64(m.Sum(nil))
}

// Encode signs payload (already JSON) with key.
func Encode(payload []byte, key string) string {
	in := header + "." + b64(payload)
	return in + "." + sign(in, key)
}

// Options are the verification options HA passes to PyJWT.
type Options struct {
	// Leeway is subtracted from exp and added to iat/nbf checks.
	Leeway time.Duration
	// Issuer, when set, must equal the "iss" claim.
	Issuer string
}

// Decode verifies token's signature with key and its registered claims at
// now and returns the claims, in PyJWT's order: required exp and iat, iat,
// nbf, exp, iss.
func Decode(token, key string, now time.Time, o Options) (map[string]any, error) {
	if len(token) > MaxTokenSize {
		return nil, invalid("Token too large")
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, invalid("Not enough segments")
	}
	hb, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, invalid("Invalid header padding")
	}
	var h struct {
		Alg string `json:"alg"`
	}
	if json.Unmarshal(hb, &h) != nil {
		return nil, invalid("Invalid header string")
	}
	if h.Alg != "HS256" {
		return nil, invalid("The specified alg value is not allowed")
	}
	want := sign(parts[0]+"."+parts[1], key)
	if !hmac.Equal([]byte(want), []byte(parts[2])) {
		return nil, invalid("Signature verification failed")
	}
	pb, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, invalid("Invalid payload padding")
	}
	d := json.NewDecoder(bytes.NewReader(pb))
	d.UseNumber()
	var claims map[string]any
	if d.Decode(&claims) != nil || claims == nil {
		return nil, invalid("Invalid payload string: must be a json object")
	}
	for _, k := range []string{"exp", "iat"} {
		if claims[k] == nil {
			return nil, invalid(`Token is missing the "` + k + `" claim`)
		}
	}
	ts := float64(now.UnixNano()) / 1e9
	leeway := o.Leeway.Seconds()
	iat, ok := pyInt(claims["iat"])
	if !ok {
		return nil, invalid("Issued At claim (iat) must be an integer.")
	}
	if iat > ts+leeway {
		return nil, invalid("The token is not yet valid (iat)")
	}
	if v, present := claims["nbf"]; present {
		nbf, ok := pyInt(v)
		if !ok {
			return nil, invalid("Not Before claim (nbf) must be an integer.")
		}
		if nbf > ts+leeway {
			return nil, invalid("The token is not yet valid (nbf)")
		}
	}
	exp, ok := pyInt(claims["exp"])
	if !ok {
		return nil, invalid("Expiration Time claim (exp) must be an integer.")
	}
	if exp <= ts-leeway {
		return nil, invalid("Signature has expired")
	}
	if o.Issuer != "" {
		iss, present := claims["iss"]
		if !present {
			return nil, invalid(`Token is missing the "iss" claim`)
		}
		if s, _ := iss.(string); s != o.Issuer {
			return nil, invalid("Invalid issuer")
		}
	}
	return claims, nil
}

// pyInt is Python's int() of a JSON value: numbers truncate, strings must
// hold an integer, booleans are 0 and 1.
func pyInt(v any) (float64, bool) {
	switch x := v.(type) {
	case json.Number:
		if i, err := strconv.ParseInt(string(x), 10, 64); err == nil {
			return float64(i), true
		}
		f, err := x.Float64()
		if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
			return 0, false
		}
		return math.Trunc(f), true
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(x), 10, 64)
		return float64(i), err == nil
	case bool:
		if x {
			return 1, true
		}
		return 0, true
	}
	return 0, false
}
