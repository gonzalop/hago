package jwt

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
	"time"
)

// TestGolden replays testdata/golden/http/jwt.json (tools/golden/run.sh
// http): PyJWT through HA's jwt_wrapper at a frozen time.
func TestGolden(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/golden/http/jwt.json")
	if err != nil {
		t.Fatal(err)
	}
	var g struct {
		Now    time.Time
		Decode []struct {
			Name, Token, Key string
			Issuer           string
			Leeway           float64
			Claims           map[string]any
			ErrorType        string `json:"error_type"`
			ErrorMsg         string `json:"error"`
		}
	}
	if err := json.Unmarshal(raw, &g); err != nil {
		t.Fatal(err)
	}
	for _, c := range g.Decode {
		claims, err := Decode(c.Token, c.Key, g.Now, Options{
			Leeway: time.Duration(c.Leeway * float64(time.Second)), Issuer: c.Issuer,
		})
		switch {
		case c.ErrorType == "" && err != nil:
			t.Errorf("%s: unexpected error %v", c.Name, err)
		case c.ErrorType != "" && err == nil:
			t.Errorf("%s: no error, want %s", c.Name, c.ErrorMsg)
		case c.ErrorType != "" && c.ErrorType != "DecodeError" && err.Error() != c.ErrorMsg:
			// PyJWT's DecodeError wording depends on its base64 decoder;
			// HA treats every decode error alike.
			t.Errorf("%s: error %q, want %q", c.Name, err, c.ErrorMsg)
		case err == nil:
			got, _ := json.Marshal(claims)
			want, _ := json.Marshal(c.Claims)
			var a, b any
			_ = json.Unmarshal(got, &a)
			_ = json.Unmarshal(want, &b)
			if !reflect.DeepEqual(a, b) {
				t.Errorf("%s: claims %s, want %s", c.Name, got, want)
			}
		}
	}
}

func TestRoundTrip(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	tok := Encode([]byte(`{"iss":"x","iat":1800000000,"exp":1800000030}`), "k")
	if _, err := Decode(tok, "k", now, Options{Issuer: "x"}); err != nil {
		t.Fatal(err)
	}
	if _, err := Decode(tok, "k", now.Add(30*time.Second), Options{}); err == nil {
		t.Fatal("expired token accepted")
	}
	if _, err := Decode(tok+"x", "k", now, Options{}); err == nil {
		t.Fatal("tampered token accepted")
	}
}
