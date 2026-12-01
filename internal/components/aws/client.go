package aws

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	attrTitleDefault = "Home Assistant"
	defaultTimeout   = 30 * time.Second
	maxErrBodyBytes  = 512
)

// notifyCall holds the parsed arguments of a notify.<name> service call.
type notifyCall struct {
	message string
	title   *string
	targets []string
	data    map[string]any
}

// serviceSender dispatches a notification to a single AWS service.
type serviceSender struct {
	service     string
	region      string
	creds       credentials
	contextB64  string // lambda only
	httpClient  *http.Client
	endpointURL func(service, region string) string
	now         func() time.Time
	log         *slog.Logger
	offline     bool
}

func defaultEndpointURL(service, region string) string {
	suffix := "amazonaws.com"
	if strings.HasPrefix(region, "cn-") {
		suffix = "amazonaws.com.cn"
	}
	return fmt.Sprintf("https://%s.%s.%s", service, region, suffix)
}

func (s *serviceSender) endpoint(service string) string {
	if s.endpointURL != nil {
		return strings.TrimRight(s.endpointURL(service, s.region), "/")
	}
	return defaultEndpointURL(service, s.region)
}

func (s *serviceSender) currentTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

func (s *serviceSender) send(ctx context.Context, call notifyCall) error {
	if s.offline {
		return nil
	}
	switch s.service {
	case ServiceSNS:
		return s.sendSNS(ctx, call)
	case ServiceSQS:
		return s.sendSQS(ctx, call)
	case ServiceLambda:
		return s.sendLambda(ctx, call)
	case ServiceEvents:
		return s.sendEvents(ctx, call)
	default:
		return fmt.Errorf("aws: unsupported service %q", s.service)
	}
}

func (s *serviceSender) sendSNS(ctx context.Context, call notifyCall) error {
	if len(call.targets) == 0 {
		s.log.Error("aws: at least one target is required", "service", ServiceSNS)
		return nil
	}
	subject := attrTitleDefault
	if call.title != nil {
		subject = *call.title
	}

	var attrKeys []string
	for k, v := range call.data {
		if v != nil {
			attrKeys = append(attrKeys, k)
		}
	}
	sort.Strings(attrKeys)

	baseURL := s.endpoint(ServiceSNS) + "/"
	return runConcurrent(ctx, call.targets, func(ctx context.Context, target string) error {
		form := url.Values{}
		form.Set("Action", "Publish")
		form.Set("Version", "2010-03-31")
		form.Set("TargetArn", target)
		form.Set("Message", call.message)
		form.Set("Subject", subject)
		for i, k := range attrKeys {
			prefix := "MessageAttributes.entry." + strconv.Itoa(i+1)
			form.Set(prefix+".Name", k)
			form.Set(prefix+".Value.DataType", "String")
			form.Set(prefix+".Value.StringValue", fmt.Sprint(call.data[k]))
		}
		body := []byte(form.Encode())
		_, err := s.doSignedPost(ctx, baseURL, ServiceSNS, "application/x-www-form-urlencoded; charset=utf-8", nil, body)
		return err
	})
}

func (s *serviceSender) sendSQS(ctx context.Context, call notifyCall) error {
	if len(call.targets) == 0 {
		s.log.Error("aws: at least one target is required", "service", ServiceSQS)
		return nil
	}
	cleaned := cleanedKwargs(call)
	msgBodyMap := map[string]any{"message": call.message}
	maps.Copy(msgBodyMap, cleaned)
	msgBodyBytes, err := json.Marshal(msgBodyMap)
	if err != nil {
		return fmt.Errorf("aws sqs: marshal message body: %w", err)
	}

	msgAttrs := make(map[string]map[string]string, len(cleaned))
	for k, v := range cleaned {
		encoded, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("aws sqs: marshal attribute %q: %w", k, err)
		}
		msgAttrs[k] = map[string]string{
			"DataType":    "String",
			"StringValue": string(encoded),
		}
	}

	postURL := s.endpoint(ServiceSQS) + "/"
	headers := map[string]string{"X-Amz-Target": "AmazonSQS.SendMessage"}
	return runConcurrent(ctx, call.targets, func(ctx context.Context, target string) error {
		if s.endpointURL == nil {
			u, err := url.Parse(target)
			if err != nil || u.Scheme != "https" || !isAWSSQSHost(u.Hostname()) {
				return fmt.Errorf("aws sqs: invalid queue URL host %q", target)
			}
		}
		reqPayload := map[string]any{
			"QueueUrl":    target,
			"MessageBody": string(msgBodyBytes),
		}
		if len(msgAttrs) > 0 {
			reqPayload["MessageAttributes"] = msgAttrs
		}
		body, err := json.Marshal(reqPayload)
		if err != nil {
			return fmt.Errorf("aws sqs: marshal request: %w", err)
		}
		_, err = s.doSignedPost(ctx, postURL, ServiceSQS, "application/x-amz-json-1.0", headers, body)
		return err
	})
}

func isAWSSQSHost(host string) bool {
	h := strings.ToLower(host)
	return strings.HasPrefix(h, "sqs.") && (strings.HasSuffix(h, ".amazonaws.com") || strings.HasSuffix(h, ".amazonaws.com.cn"))
}

func (s *serviceSender) sendLambda(ctx context.Context, call notifyCall) error {
	if len(call.targets) == 0 {
		s.log.Error("aws: at least one target is required", "service", ServiceLambda)
		return nil
	}
	payload := map[string]any{"message": call.message}
	maps.Copy(payload, cleanedKwargs(call))
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("aws lambda: marshal payload: %w", err)
	}

	headers := map[string]string{}
	if s.contextB64 != "" {
		headers["X-Amz-Client-Context"] = s.contextB64
	}
	baseURL := s.endpoint(ServiceLambda)
	return runConcurrent(ctx, call.targets, func(ctx context.Context, target string) error {
		invokeURL := baseURL + "/2015-03-31/functions/" + awsURIEncode(target, true) + "/invocations"
		_, err := s.doSignedPost(ctx, invokeURL, ServiceLambda, "application/json", headers, body)
		return err
	})
}

type putEventsEntry struct {
	Source       string   `json:"Source"`
	Resources    []string `json:"Resources"`
	Detail       string   `json:"Detail"`
	DetailType   string   `json:"DetailType"`
	EventBusName string   `json:"EventBusName,omitempty"`
}

type putEventsResponse struct {
	Entries []struct {
		EventID      string `json:"EventId"`
		ErrorCode    string `json:"ErrorCode"`
		ErrorMessage string `json:"ErrorMessage"`
	} `json:"Entries"`
}

func (s *serviceSender) sendEvents(ctx context.Context, call notifyCall) error {
	var detail string
	if d, ok := call.data["detail"]; ok {
		b, err := json.Marshal(d)
		if err != nil {
			return fmt.Errorf("aws events: marshal detail: %w", err)
		}
		detail = string(b)
	} else {
		b, err := json.Marshal(map[string]string{"message": call.message})
		if err != nil {
			return fmt.Errorf("aws events: marshal message detail: %w", err)
		}
		detail = string(b)
	}

	source := "homeassistant"
	if v, ok := call.data["source"].(string); ok {
		source = v
	}
	detailType := ""
	if v, ok := call.data["detail_type"].(string); ok {
		detailType = v
	}
	resources := []string{}
	if rawRes, ok := call.data["resources"]; ok {
		if list, ok := rawRes.([]any); ok {
			for _, item := range list {
				resources = append(resources, fmt.Sprint(item))
			}
		} else if list, ok := rawRes.([]string); ok {
			resources = append(resources, list...)
		}
	}

	targets := call.targets
	if len(targets) == 0 {
		targets = []string{""}
	}

	entries := make([]putEventsEntry, 0, len(targets))
	for _, target := range targets {
		entries = append(entries, putEventsEntry{
			Source:       source,
			Resources:    resources,
			Detail:       detail,
			DetailType:   detailType,
			EventBusName: target,
		})
	}

	var batches [][]putEventsEntry
	for i := 0; i < len(entries); i += 10 {
		end := min(i+10, len(entries))
		batches = append(batches, entries[i:end])
	}

	baseURL := s.endpoint(ServiceEvents) + "/"
	headers := map[string]string{"X-Amz-Target": "AWSEvents.PutEvents"}
	return runConcurrent(ctx, batches, func(ctx context.Context, batch []putEventsEntry) error {
		body, err := json.Marshal(map[string]any{"Entries": batch})
		if err != nil {
			return fmt.Errorf("aws events: marshal entries: %w", err)
		}
		respBody, err := s.doSignedPost(ctx, baseURL, ServiceEvents, "application/x-amz-json-1.1", headers, body)
		if err != nil {
			return err
		}
		var parsed putEventsResponse
		if err := json.Unmarshal(respBody, &parsed); err == nil {
			for _, e := range parsed.Entries {
				if e.EventID == "" {
					s.log.Error("aws events: failed to send event",
						"error_code", e.ErrorCode, "error_message", e.ErrorMessage)
				}
			}
		}
		return nil
	})
}

func (s *serviceSender) doSignedPost(ctx context.Context, rawURL, service, contentType string, extraHeaders map[string]string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rawURL, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("aws %s: build request: %w", service, err)
	}
	req.Header.Set("Content-Type", contentType)
	for k, v := range extraHeaders {
		req.Header.Set(k, v)
	}
	signRequest(req, body, s.creds, s.region, service, s.currentTime())

	resp, err := s.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("aws %s: request failed: %w", service, err)
	}
	defer func() { _ = resp.Body.Close() }()

	respBody, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("aws %s: read response: %w", service, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet := string(respBody)
		if len(snippet) > maxErrBodyBytes {
			snippet = snippet[:maxErrBodyBytes]
		}
		return nil, fmt.Errorf("aws %s: HTTP %d: %s", service, resp.StatusCode, strings.TrimSpace(snippet))
	}
	return respBody, nil
}

func cleanedKwargs(call notifyCall) map[string]any {
	out := map[string]any{}
	if call.title != nil {
		out["title"] = *call.title
	}
	if len(call.targets) > 0 {
		out["target"] = call.targets
	}
	if call.data != nil {
		out["data"] = call.data
	}
	return out
}

func encodeLambdaContext(custom map[string]any) (string, error) {
	if custom == nil {
		custom = map[string]any{}
	}
	b, err := json.Marshal(map[string]any{"custom": custom})
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

const maxAWSConcurrency = 16

func runConcurrent[T any](ctx context.Context, items []T, fn func(context.Context, T) error) error {
	if len(items) == 1 {
		return fn(ctx, items[0])
	}
	errs := make([]error, len(items))
	sem := make(chan struct{}, min(len(items), maxAWSConcurrency))
	var wg sync.WaitGroup
	for i, item := range items {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			errs[i] = ctx.Err()
			continue
		}
		wg.Add(1)
		go func(idx int, it T) {
			defer wg.Done()
			defer func() { <-sem }()
			errs[idx] = fn(ctx, it)
		}(i, item)
	}
	wg.Wait()
	return errors.Join(errs...)
}
