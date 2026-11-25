package wyze

import (
	"errors"
	"fmt"
)

var (
	// ErrActionNotSupported is returned when an action is unsupported for a device type.
	ErrActionNotSupported = errors.New("wyze: action not supported")
	// ErrParameter is returned when the API rejects request parameters.
	ErrParameter = errors.New("wyze: parameter error")
	// ErrAccessToken is returned when the access token is invalid or expired.
	ErrAccessToken = errors.New("wyze: access token error")
	// ErrLogin is returned when authentication fails.
	ErrLogin = errors.New("wyze: login error")
	// ErrUnknownAPI is returned for unexpected API errors.
	ErrUnknownAPI = errors.New("wyze: unknown api error")
	// ErrTwoFactorRequired is returned when 2FA verification is required to complete login.
	ErrTwoFactorRequired = errors.New("wyze: two-factor authentication required")
	// ErrNotImplemented is returned for unsupported device models or capability types.
	ErrNotImplemented = errors.New("wyze: not implemented")
)

// APIError wraps a sentinel Wyze error with API response details.
type APIError struct {
	Kind    error
	Code    string
	Message string
}

func (e *APIError) Error() string {
	switch {
	case e.Code != "" && e.Message != "":
		return fmt.Sprintf("%s (code %s): %s", e.Kind, e.Code, e.Message)
	case e.Message != "":
		return fmt.Sprintf("%s: %s", e.Kind, e.Message)
	case e.Code != "":
		return fmt.Sprintf("%s (code %s)", e.Kind, e.Code)
	default:
		return e.Kind.Error()
	}
}

func (e *APIError) Unwrap() error {
	return e.Kind
}
