package api

import (
	"errors"
	"fmt"
)

var (
	// ErrRequiresEncryption is returned when connecting plaintext to an encrypted device.
	ErrRequiresEncryption = errors.New("esphome/api: device requires encryption")
	// ErrPlaintextDevice is returned when connecting encrypted to a plaintext device.
	ErrPlaintextDevice = errors.New("esphome/api: device is using plaintext protocol")
	// ErrInvalidPSK is returned when the Noise PSK is malformed or rejected by the device.
	ErrInvalidPSK = errors.New("esphome/api: invalid encryption key")
	// ErrInvalidAuth is returned when password authentication fails.
	ErrInvalidAuth = errors.New("esphome/api: invalid password")
	// ErrBadName is returned when the device reports a different name than expected.
	ErrBadName = errors.New("esphome/api: server sent a different name")
	// ErrBadMAC is returned when the device reports a different MAC address than expected.
	ErrBadMAC = errors.New("esphome/api: server sent a different MAC address")
	// ErrClosed is returned when operating on a closed connection.
	ErrClosed = errors.New("esphome/api: connection closed")
	// ErrIncompatibleVersion is returned when the server API major version is unsupported.
	ErrIncompatibleVersion = errors.New("esphome/api: incompatible API version")
)

// BadIdentityError wraps ErrBadName or ErrBadMAC with the reported identity.
type BadIdentityError struct {
	Err      error
	Expected string
	Got      string
}

func (e *BadIdentityError) Error() string {
	return fmt.Sprintf("%s: expected %q, got %q", e.Err, e.Expected, e.Got)
}

func (e *BadIdentityError) Unwrap() error {
	return e.Err
}

// InvalidPSKError wraps ErrInvalidPSK with the server's advertised name and MAC
// from the Noise ServerHello (available even when the PSK handshake fails).
type InvalidPSKError struct {
	ReceivedName string
	ReceivedMAC  string
	Cause        error
}

func (e *InvalidPSKError) Error() string {
	if e.Cause != nil {
		return fmt.Sprintf("%s: %v", ErrInvalidPSK, e.Cause)
	}
	return ErrInvalidPSK.Error()
}

func (e *InvalidPSKError) Unwrap() error {
	return ErrInvalidPSK
}
