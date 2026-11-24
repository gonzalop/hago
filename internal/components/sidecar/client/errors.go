package client

import (
	"errors"
	"fmt"

	"github.com/gonzalop/hago/internal/core"
)

// Sentinel errors for connection lifecycle and authentication.
var (
	ErrCannotConnect    = errors.New("sidecar: cannot connect to Home Assistant")
	ErrConnectionClosed = errors.New("sidecar: connection closed")
	ErrNotConnected     = errors.New("sidecar: client not connected")
	ErrAuthFailed       = errors.New("sidecar: authentication failed")
)

// AuthError is returned when the sidecar rejects the configured access token
// during WebSocket auth or REST requests.
type AuthError struct {
	Message string
}

func (e *AuthError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("sidecar: authentication failed: %s", e.Message)
	}
	return ErrAuthFailed.Error()
}

func (e *AuthError) Unwrap() error {
	return ErrAuthFailed
}

// HAError is returned when a Home Assistant WebSocket command returns success=false.
type HAError struct {
	ID                      int64
	Code                    string
	Message                 string
	TranslationDomain       string
	TranslationKey          string
	TranslationPlaceholders map[string]string
}

func (e *HAError) Error() string {
	if e.Message != "" {
		if e.Code != "" {
			return fmt.Sprintf("sidecar: %s (%s)", e.Message, e.Code)
		}
		return fmt.Sprintf("sidecar: %s", e.Message)
	}
	if e.Code != "" {
		return fmt.Sprintf("sidecar: command %d failed (%s)", e.ID, e.Code)
	}
	return fmt.Sprintf("sidecar: command %d failed", e.ID)
}

// Translation exposes sidecar translation metadata to hago's wsapi error mapper.
func (e *HAError) Translation() *core.Translation {
	if e.TranslationKey == "" {
		return nil
	}
	return &core.Translation{
		Domain:       e.TranslationDomain,
		Key:          e.TranslationKey,
		Placeholders: e.TranslationPlaceholders,
	}
}

// HTTPStatusError is returned when a REST request to the sidecar fails with a
// non-2xx HTTP status code.
type HTTPStatusError struct {
	Method     string
	Path       string
	StatusCode int
	Body       string
}

func (e *HTTPStatusError) Error() string {
	if e.Body != "" {
		return fmt.Sprintf("sidecar: HTTP %s %s returned %d: %s", e.Method, e.Path, e.StatusCode, e.Body)
	}
	return fmt.Sprintf("sidecar: HTTP %s %s returned %d", e.Method, e.Path, e.StatusCode)
}
