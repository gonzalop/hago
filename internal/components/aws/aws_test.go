package aws

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gonzalop/hago/internal/components/notify"
	"github.com/gonzalop/hago/internal/config"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

func loadTestConfig(t *testing.T, yamlText string) *config.Config {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "configuration.yaml"), []byte(yamlText), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(dir, nil)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	return cfg
}

func TestCheckConfig(t *testing.T) {
	valid := `
aws:
  credentials:
    - name: default_cred
      aws_access_key_id: AKIAEXAMPLE
      aws_secret_access_key: SECRETEXAMPLE
      validate: false
  notify:
    - name: sns_ha_alerts
      service: sns
      aws_access_key_id: AKIAINLINE
      aws_secret_access_key: SECRETINLINE
      region_name: us-east-1
    - name: sqs_alerts
      service: SQS
      credential_name: default_cred
      region_name: US-WEST-2
    - name: lambda_hook
      service: lambda
      region_name: eu-west-1
      context:
        env: prod
    - name: eb_alerts
      service: events
      region_name: us-east-1
`
	cfg := loadTestConfig(t, valid)
	sec, err := Check(cfg)
	if err != nil {
		t.Fatalf("Check valid config: %v", err)
	}
	if sec == nil {
		t.Fatal("Check returned nil section")
	}

	invalidCases := []struct {
		name string
		yaml string
	}{
		{
			name: "unsupported service",
			yaml: "aws:\n  notify:\n    - name: bad\n      service: s3\n      region_name: us-east-1\n",
		},
		{
			name: "missing secret key",
			yaml: "aws:\n  notify:\n    - name: bad\n      service: sns\n      aws_access_key_id: AKIA\n      region_name: us-east-1\n",
		},
		{
			name: "profile and credential_name mutually exclusive",
			yaml: "aws:\n  notify:\n    - name: bad\n      service: sns\n      profile_name: p\n      credential_name: c\n      region_name: us-east-1\n",
		},
		{
			name: "missing region",
			yaml: "aws:\n  notify:\n    - name: bad\n      service: sns\n",
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Check(loadTestConfig(t, tc.yaml)); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}

type capturedReq struct {
	method  string
	path    string
	headers http.Header
	body    string
}

func TestSNSNotify(t *testing.T) {
	var mu sync.Mutex
	var reqs []capturedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, capturedReq{
			method:  r.Method,
			path:    r.URL.Path,
			headers: r.Header.Clone(),
			body:    string(b),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`<PublishResponse><PublishResult><MessageId>123</MessageId></PublishResult></PublishResponse>`))
	}))
	defer srv.Close()

	cfg := loadTestConfig(t, `
aws:
  notify:
    - name: sns_ha_alerts
      service: sns
      aws_access_key_id: AKIAEXAMPLE
      aws_secret_access_key: SECRETEXAMPLE
      region_name: us-east-1
`)
	h := core.New(core.Options{})
	fixedNow := func() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }
	in, err := Setup(Options{
		Hass:        h,
		Config:      cfg,
		HTTPClient:  srv.Client(),
		EndpointURL: func(_, _ string) string { return srv.URL },
		Now:         fixedNow,
	})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer in.Stop()

	if !h.Services.Has(notify.Domain, "sns_ha_alerts") {
		t.Fatal("notify.sns_ha_alerts not registered")
	}

	// Call with message, custom title, target, and data attributes.
	_, err = h.Services.Call(context.Background(), notify.Domain, "sns_ha_alerts", pyval.DictOf(
		"message", "Water leak detected",
		"title", "Leak Alert",
		"target", "arn:aws:sns:us-east-1:123456789012:alerts",
		"data", pyval.DictOf("severity", "high", "zone", "basement"),
	), core.CallOptions{Blocking: true})
	if err != nil {
		t.Fatalf("SNS call: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 1 {
		t.Fatalf("got %d requests, want 1", len(reqs))
	}
	req := reqs[0]
	if req.method != http.MethodPost {
		t.Errorf("method = %s, want POST", req.method)
	}
	if !strings.HasPrefix(req.headers.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE/20260102/us-east-1/sns/aws4_request,") {
		t.Errorf("unexpected Authorization header: %q", req.headers.Get("Authorization"))
	}
	form, err := url.ParseQuery(req.body)
	if err != nil {
		t.Fatalf("ParseQuery: %v", err)
	}
	if form.Get("Action") != "Publish" || form.Get("Version") != "2010-03-31" {
		t.Errorf("Action/Version = %s/%s", form.Get("Action"), form.Get("Version"))
	}
	if form.Get("TargetArn") != "arn:aws:sns:us-east-1:123456789012:alerts" {
		t.Errorf("TargetArn = %q", form.Get("TargetArn"))
	}
	if form.Get("Message") != "Water leak detected" {
		t.Errorf("Message = %q", form.Get("Message"))
	}
	if form.Get("Subject") != "Leak Alert" {
		t.Errorf("Subject = %q", form.Get("Subject"))
	}
	if form.Get("MessageAttributes.entry.1.Name") != "severity" ||
		form.Get("MessageAttributes.entry.1.Value.StringValue") != "high" ||
		form.Get("MessageAttributes.entry.2.Name") != "zone" ||
		form.Get("MessageAttributes.entry.2.Value.StringValue") != "basement" {
		t.Errorf("unexpected MessageAttributes: %v", form)
	}
}

func TestSQSLambdaEventsAndCredentials(t *testing.T) {
	var mu sync.Mutex
	var reqs []capturedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		reqs = append(reqs, capturedReq{
			method:  r.Method,
			path:    r.URL.EscapedPath(),
			headers: r.Header.Clone(),
			body:    string(b),
		})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		if r.Header.Get("X-Amz-Target") == "AWSEvents.PutEvents" {
			_, _ = w.Write([]byte(`{"Entries":[{"EventId":"evt-1"},{"ErrorCode":"InternalFailure","ErrorMessage":"boom"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	cfg := loadTestConfig(t, `
aws:
  credentials:
    - name: shared
      aws_access_key_id: AKIASHARED
      aws_secret_access_key: SECRETSHARED
      validate: false
  notify:
    - name: sqs_q
      service: sqs
      credential_name: shared
      region_name: us-east-1
    - name: lam_fn
      service: lambda
      region_name: us-west-2
      context:
        app: hago
    - name: eb_bus
      service: events
      region_name: eu-central-1
`)
	h := core.New(core.Options{})
	in, err := Setup(Options{
		Hass:        h,
		Config:      cfg,
		HTTPClient:  srv.Client(),
		EndpointURL: func(_, _ string) string { return srv.URL },
	})
	if err != nil {
		t.Fatalf("Setup: %v", err)
	}
	defer in.Stop()

	// 1. SQS
	_, err = h.Services.Call(context.Background(), notify.Domain, "sqs_q", pyval.DictOf(
		"message", "hello sqs",
		"title", "T",
		"target", "https://sqs.us-east-1.amazonaws.com/123/my-q",
	), core.CallOptions{Blocking: true})
	if err != nil {
		t.Fatalf("SQS call: %v", err)
	}

	// 2. Lambda (uses fallback to first credential "shared")
	_, err = h.Services.Call(context.Background(), notify.Domain, "lam_fn", pyval.DictOf(
		"message", "hello lambda",
		"target", "arn:aws:lambda:us-west-2:123:function:fn1",
	), core.CallOptions{Blocking: true})
	if err != nil {
		t.Fatalf("Lambda call: %v", err)
	}

	// 3. EventBridge with 12 targets (tests batching 10 + 2)
	targets := make([]any, 12)
	for i := range targets {
		targets[i] = "bus-" + string(rune('a'+i))
	}
	_, err = h.Services.Call(context.Background(), notify.Domain, "eb_bus", pyval.DictOf(
		"message", "hello eb",
		"target", &pyval.List{Items: targets},
		"data", pyval.DictOf(
			"source", "hago.test",
			"detail_type", "alert",
			"resources", &pyval.List{Items: []any{"arn:1"}},
			"detail", pyval.DictOf("k", "v"),
		),
	), core.CallOptions{Blocking: true})
	if err != nil {
		t.Fatalf("EventBridge call: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(reqs) != 4 {
		t.Fatalf("got %d requests, want 4 (1 SQS + 1 Lambda + 2 EventBridge batches)", len(reqs))
	}

	// Verify SQS request
	sqsReq := reqs[0]
	if sqsReq.headers.Get("X-Amz-Target") != "AmazonSQS.SendMessage" {
		t.Errorf("SQS X-Amz-Target = %q", sqsReq.headers.Get("X-Amz-Target"))
	}
	var sqsBody map[string]any
	if err := json.Unmarshal([]byte(sqsReq.body), &sqsBody); err != nil {
		t.Fatalf("SQS body JSON: %v", err)
	}
	if sqsBody["QueueUrl"] != "https://sqs.us-east-1.amazonaws.com/123/my-q" {
		t.Errorf("SQS QueueUrl = %v", sqsBody["QueueUrl"])
	}

	// Verify Lambda request
	lamReq := reqs[1]
	if !strings.Contains(lamReq.path, "/2015-03-31/functions/arn%3Aaws%3Alambda%3Aus-west-2%3A123%3Afunction%3Afn1/invocations") {
		t.Errorf("Lambda path = %q", lamReq.path)
	}
	ctxRaw, err := base64.StdEncoding.DecodeString(lamReq.headers.Get("X-Amz-Client-Context"))
	if err != nil {
		t.Fatalf("decode X-Amz-Client-Context: %v", err)
	}
	if string(ctxRaw) != `{"custom":{"app":"hago"}}` {
		t.Errorf("Lambda context = %s", ctxRaw)
	}

	// Verify EventBridge batching (10 + 2 = 12)
	totalEntries := 0
	for _, r := range reqs[2:] {
		if r.headers.Get("X-Amz-Target") != "AWSEvents.PutEvents" {
			t.Errorf("Events X-Amz-Target = %q", r.headers.Get("X-Amz-Target"))
		}
		var ebBody struct {
			Entries []putEventsEntry `json:"Entries"`
		}
		if err := json.Unmarshal([]byte(r.body), &ebBody); err != nil {
			t.Fatalf("Events body JSON: %v", err)
		}
		totalEntries += len(ebBody.Entries)
		if len(ebBody.Entries) > 10 {
			t.Errorf("batch size %d > 10", len(ebBody.Entries))
		}
		for _, e := range ebBody.Entries {
			if e.Source != "hago.test" || e.DetailType != "alert" || e.Detail != `{"k":"v"}` {
				t.Errorf("unexpected EventBridge entry: %+v", e)
			}
		}
	}
	if totalEntries != 12 {
		t.Errorf("total EventBridge entries = %d, want 12", totalEntries)
	}
}

func TestOfflineAndHTTPError(t *testing.T) {
	called := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called++
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`<ErrorResponse><Error><Code>InvalidClientTokenId</Code></Error></ErrorResponse>`))
	}))
	defer srv.Close()

	cfg := loadTestConfig(t, `
aws:
  notify:
    - name: sns_test
      service: sns
      aws_access_key_id: AKIA
      aws_secret_access_key: SECRET
      region_name: us-east-1
`)

	// Offline mode: no HTTP call.
	h1 := core.New(core.Options{})
	in1, err := Setup(Options{
		Hass:        h1,
		Config:      cfg,
		HTTPClient:  srv.Client(),
		EndpointURL: func(_, _ string) string { return srv.URL },
		Offline:     true,
	})
	if err != nil {
		t.Fatalf("Setup offline: %v", err)
	}
	defer in1.Stop()
	if _, err := h1.Services.Call(context.Background(), notify.Domain, "sns_test", pyval.DictOf(
		"message", "hi", "target", "arn:aws:sns:us-east-1:123:t",
	), core.CallOptions{Blocking: true}); err != nil {
		t.Fatalf("offline call failed: %v", err)
	}
	if called != 0 {
		t.Fatalf("offline made %d HTTP calls, want 0", called)
	}

	// Online mode: 403 propagates as error.
	h2 := core.New(core.Options{})
	in2, err := Setup(Options{
		Hass:        h2,
		Config:      cfg,
		HTTPClient:  srv.Client(),
		EndpointURL: func(_, _ string) string { return srv.URL },
	})
	if err != nil {
		t.Fatalf("Setup online: %v", err)
	}
	defer in2.Stop()
	if _, err := h2.Services.Call(context.Background(), notify.Domain, "sns_test", pyval.DictOf(
		"message", "hi", "target", "arn:aws:sns:us-east-1:123:t",
	), core.CallOptions{Blocking: true}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("expected HTTP 403 error, got: %v", err)
	}
}
