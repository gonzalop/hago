package rest

import (
	"crypto/md5" //nolint:gosec // RFC 7616 HTTP Digest Auth MD5 test vector
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestBuildDigestAuthWhitespaceAndHashes(t *testing.T) {
	md5Hex := func(s string) string {
		sum := md5.Sum([]byte(s)) //nolint:gosec // test vector
		return hex.EncodeToString(sum[:])
	}
	sha256Hex := func(s string) string {
		sum := sha256.Sum256([]byte(s))
		return hex.EncodeToString(sum[:])
	}

	cases := []struct {
		name      string
		challenge string
		hash      func(string) string
		wantQop   bool
	}{
		{
			name:      "leading whitespace MD5 qop=auth",
			challenge: `   Digest realm="testrealm", nonce="dcd98b7102dd2f0e8b11d0f600bfb0c093", qop="auth", opaque="op1"`,
			hash:      md5Hex,
			wantQop:   true,
		},
		{
			name:      "SHA-256 without qop",
			challenge: `Digest realm="sha-realm", nonce="abc123", algorithm=SHA-256`,
			hash:      sha256Hex,
			wantQop:   false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := &Data{}
			hdr, ok := d.buildDigestAuth(tc.challenge, "GET", "/api/data", "alice", "secret")
			if !ok {
				t.Fatalf("buildDigestAuth returned ok=false for %q", tc.challenge)
			}
			if !strings.HasPrefix(hdr, "Digest ") {
				t.Fatalf("header = %q, want Digest prefix", hdr)
			}
			params := parseDigestChallenge(hdr[7:])
			if params["username"] != "alice" || params["uri"] != "/api/data" {
				t.Fatalf("unexpected params: %+v", params)
			}
			ha1 := tc.hash("alice:" + params["realm"] + ":secret")
			ha2 := tc.hash("GET:/api/data")
			var wantResp string
			if tc.wantQop {
				wantResp = tc.hash(ha1 + ":" + params["nonce"] + ":" + params["nc"] + ":" + params["cnonce"] + ":auth:" + ha2)
			} else {
				wantResp = tc.hash(ha1 + ":" + params["nonce"] + ":" + ha2)
			}
			if params["response"] != wantResp {
				t.Fatalf("response = %q, want %q (params=%+v)", params["response"], wantResp, params)
			}
		})
	}
}
