package client

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

const (
	maxErrorBodyBytes   = 64 * 1024
	maxSidecarJSONBytes = 32 << 20 // 32 MiB
)

// Get performs an authenticated HTTP GET request to a sidecar REST path (e.g. "/api/states").
func (c *Client) Get(ctx context.Context, path string) ([]byte, error) {
	return c.doJSON(ctx, http.MethodGet, path, nil)
}

// Post performs an authenticated HTTP POST request to a sidecar REST path.
// If body is non-nil ([]byte or JSON-marshalable value), it is sent as JSON.
func (c *Client) Post(ctx context.Context, path string, body any) ([]byte, error) {
	return c.doJSON(ctx, http.MethodPost, path, body)
}

// Delete performs an authenticated HTTP DELETE request to a sidecar REST path.
func (c *Client) Delete(ctx context.Context, path string) ([]byte, error) {
	return c.doJSON(ctx, http.MethodDelete, path, nil)
}

// DoRaw sends an authenticated HTTP request to path and returns the open response.
// Callers are responsible for closing resp.Body. Non-2xx status codes return an
// error (*AuthError on 401 or *HTTPStatusError) with resp.Body already closed.
func (c *Client) DoRaw(ctx context.Context, method, path string, headers http.Header, body io.Reader) (*http.Response, error) {
	reqURL := c.resolveURL(path)
	req, err := http.NewRequestWithContext(ctx, method, reqURL, body)
	if err != nil {
		return nil, err
	}
	for k, vals := range headers {
		for _, v := range vals {
			req.Header.Add(k, v)
		}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	if (resp.StatusCode >= 200 && resp.StatusCode < 300) || resp.StatusCode == http.StatusNotModified {
		return resp, nil
	}

	errBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBodyBytes))
	_ = resp.Body.Close()
	msg := strings.TrimSpace(string(errBody))
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, &AuthError{Message: msg}
	}
	return nil, &HTTPStatusError{
		Method:     method,
		Path:       path,
		StatusCode: resp.StatusCode,
		Body:       msg,
	}
}

func (c *Client) doJSON(ctx context.Context, method, path string, body any) ([]byte, error) {
	var bodyReader io.Reader
	var headers http.Header
	if body != nil {
		var raw []byte
		switch v := body.(type) {
		case []byte:
			raw = v
		case json.RawMessage:
			raw = v
		default:
			var err error
			raw, err = json.Marshal(v)
			if err != nil {
				return nil, err
			}
		}
		bodyReader = bytes.NewReader(raw)
		headers = http.Header{"Content-Type": {"application/json"}}
	}

	resp, err := c.DoRaw(ctx, method, path, headers, bodyReader)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = resp.Body.Close()
	}()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSidecarJSONBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxSidecarJSONBytes {
		return nil, fmt.Errorf("sidecar JSON response exceeds %d bytes", maxSidecarJSONBytes)
	}
	return raw, nil
}

func (c *Client) resolveURL(path string) string {
	if path == "" {
		return c.httpBase
	}
	if strings.HasPrefix(path, "/") {
		return c.httpBase + path
	}
	return c.httpBase + "/" + path
}
