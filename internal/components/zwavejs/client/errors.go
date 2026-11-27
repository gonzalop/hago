package client

import (
	"errors"
	"fmt"
)

// Sentinel errors for connection lifecycle and validation.
var (
	ErrCannotConnect    = errors.New("zwave_js: cannot connect to server")
	ErrConnectionClosed = errors.New("zwave_js: connection closed")
	ErrNotConnected     = errors.New("zwave_js: client not connected")
)

// FailedCommandError is returned when zwave-js-server responds with success=false.
type FailedCommandError struct {
	MessageID         string
	ErrorCode         string
	ZWaveErrorCode    *int
	ZWaveErrorMessage string
	Message           string
}

func (e *FailedCommandError) Error() string {
	if e.ZWaveErrorMessage != "" {
		if e.ZWaveErrorCode != nil {
			return fmt.Sprintf("zwave_js: command %s failed (%s, zwave %d): %s", e.MessageID, e.ErrorCode, *e.ZWaveErrorCode, e.ZWaveErrorMessage)
		}
		return fmt.Sprintf("zwave_js: command %s failed (%s): %s", e.MessageID, e.ErrorCode, e.ZWaveErrorMessage)
	}
	if e.Message != "" {
		return fmt.Sprintf("zwave_js: command %s failed (%s): %s", e.MessageID, e.ErrorCode, e.Message)
	}
	return fmt.Sprintf("zwave_js: command %s failed (%s)", e.MessageID, e.ErrorCode)
}

// IsZWaveError reports whether the failure originated from the Z-Wave driver layer.
func (e *FailedCommandError) IsZWaveError() bool {
	return e.ErrorCode == "zwave_error" || e.ZWaveErrorCode != nil
}

// InvalidNewValueError is returned when a new value fails client-side validation
// (e.g., out-of-range or unknown state label for a configuration parameter).
type InvalidNewValueError struct {
	Message string
}

func (e *InvalidNewValueError) Error() string {
	return fmt.Sprintf("zwave_js: invalid new value: %s", e.Message)
}

// NotFoundError is returned when a requested node, endpoint, or value does not exist.
type NotFoundError struct {
	Message string
}

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("zwave_js: not found: %s", e.Message)
}

// SetValueFailedError is returned when node.set_value returns a non-success status.
type SetValueFailedError struct {
	Status  SetValueStatus
	Message string
}

func (e *SetValueFailedError) Error() string {
	if e.Message != "" {
		return fmt.Sprintf("zwave_js: set_value failed (status %d): %s", e.Status, e.Message)
	}
	return fmt.Sprintf("zwave_js: set_value failed (status %d)", e.Status)
}

// InvalidServerVersionError is returned when the server's supported schema range
// does not overlap with this client's supported schema range.
type InvalidServerVersionError struct {
	ServerVersion    string
	MinSchemaVersion int
	MaxSchemaVersion int
	ClientMinSchema  int
	ClientMaxSchema  int
}

func (e *InvalidServerVersionError) Error() string {
	return fmt.Sprintf(
		"zwave_js: incompatible server %s schema range [%d, %d] (client supports [%d, %d])",
		e.ServerVersion, e.MinSchemaVersion, e.MaxSchemaVersion, e.ClientMinSchema, e.ClientMaxSchema,
	)
}

// HAMessage is the Python client's FailedCommand message (args[0]), which
// HA's zwave_js API sends as the WebSocket error message.
func (e *FailedCommandError) HAMessage() string {
	if e.ErrorCode == "zwave_error" {
		code := 0
		if e.ZWaveErrorCode != nil {
			code = *e.ZWaveErrorCode
		}
		return fmt.Sprintf("zwave_error: Z-Wave error %d - %s", code, e.ZWaveErrorMessage)
	}
	if e.Message != "" {
		return e.ErrorCode + ": " + e.Message
	}
	return "Command failed: " + e.ErrorCode
}
