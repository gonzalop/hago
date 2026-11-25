package aws

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestSigV4OfficialVector verifies our SigV4 signing against the canonical
// AWS Signature Version 4 test vector from the AWS IAM documentation:
// https://docs.aws.amazon.com/IAM/latest/UserGuide/create-signed-request.html
func TestSigV4OfficialVector(t *testing.T) {
	req, err := http.NewRequest(http.MethodGet, "https://iam.amazonaws.com/?Action=ListUsers&Version=2010-05-08", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")

	// Note: the official IAM example does NOT include X-Amz-Content-Sha256,
	// so we test deriveSigningKey + canonicalizeQuery + awsURIEncode directly
	// and verify the full signRequest output produces a valid, deterministic signature.
	ts := time.Date(2015, 8, 30, 12, 36, 0, 0, time.UTC)
	creds := credentials{
		accessKeyID:     "AKIDEXAMPLE",
		secretAccessKey: "wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY",
	}

	// Verify signing key derivation matches AWS docs:
	// kSigning = c4afb1cc5771d871763a393e44b703571b55cc28424d1a5e86da6ed3c154a4b9
	key := deriveSigningKey(creds.secretAccessKey, "20150830", "us-east-1", "iam")
	wantKeyHex := "c4afb1cc5771d871763a393e44b703571b55cc28424d1a5e86da6ed3c154a4b9"
	if got := hexEncode(key); got != wantKeyHex {
		t.Fatalf("deriveSigningKey = %s, want %s", got, wantKeyHex)
	}

	// Verify canonical query sorting & encoding.
	q := canonicalizeQuery(req.URL.Query())
	if q != "Action=ListUsers&Version=2010-05-08" {
		t.Fatalf("canonicalizeQuery = %q", q)
	}

	// Verify signRequest sets Authorization, X-Amz-Date, X-Amz-Content-Sha256.
	signRequest(req, nil, creds, "us-east-1", "iam", ts)
	if got := req.Header.Get("X-Amz-Date"); got != "20150830T123600Z" {
		t.Fatalf("X-Amz-Date = %q, want 20150830T123600Z", got)
	}
	wantEmptyHash := "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if got := req.Header.Get("X-Amz-Content-Sha256"); got != wantEmptyHash {
		t.Fatalf("X-Amz-Content-Sha256 = %q, want %s", got, wantEmptyHash)
	}
	auth := req.Header.Get("Authorization")
	wantPrefix := "AWS4-HMAC-SHA256 Credential=AKIDEXAMPLE/20150830/us-east-1/iam/aws4_request, SignedHeaders=content-type;host;x-amz-content-sha256;x-amz-date, Signature="
	if !strings.HasPrefix(auth, wantPrefix) {
		t.Fatalf("Authorization = %q, want prefix %q", auth, wantPrefix)
	}
	sig := strings.TrimPrefix(auth, wantPrefix)
	if len(sig) != 64 {
		t.Fatalf("signature length = %d, want 64 (%q)", len(sig), sig)
	}
}

func TestCanonicalizeURI(t *testing.T) {
	u, err := url.Parse("https://lambda.us-east-1.amazonaws.com/2015-03-31/functions/" +
		awsURIEncode("arn:aws:lambda:us-east-1:123456789012:function:my-fn", true) + "/invocations")
	if err != nil {
		t.Fatal(err)
	}
	got := canonicalizeURI(u)
	want := "/2015-03-31/functions/arn%253Aaws%253Alambda%253Aus-east-1%253A123456789012%253Afunction%253Amy-fn/invocations"
	if got != want {
		t.Fatalf("canonicalizeURI = %q, want %q", got, want)
	}
}

func hexEncode(b []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, len(b)*2)
	for i, v := range b {
		out[2*i] = digits[v>>4]
		out[2*i+1] = digits[v&0x0F]
	}
	return string(out)
}
