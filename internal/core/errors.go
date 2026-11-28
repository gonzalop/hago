package core

import (
	"strconv"
	"time"
)

// HomeAssistantError is HA's generic HomeAssistantError with a plain
// (untranslated) message.
type HomeAssistantError struct {
	Msg string
}

func (e *HomeAssistantError) Error() string { return e.Msg }

// Translation is the translation key of a HomeAssistantError
// (translation_domain, translation_key, translation_placeholders).
type Translation struct {
	Domain       string
	Key          string
	Placeholders map[string]string
	// Order lists placeholder keys in HA's dict order; keys not listed
	// follow, sorted.
	Order []string
}

// TranslatedError is a HomeAssistantError with a translation key; its
// message is the translated exception text.
type TranslatedError struct{ Tr Translation }

func (e *TranslatedError) Error() string {
	return Translate(e.Tr.Domain, "exceptions", e.Tr.Key, e.Tr.Placeholders)
}

// Translation implements the websocket API's translated errors.
func (e *TranslatedError) Translation() *Translation { return &e.Tr }

// ConfigEntryNotReady is raised when a config entry cannot be set up yet;
// setup is retried, after RetryAfter when set.
type ConfigEntryNotReady struct {
	Msg         string
	Translation Translation
	RetryAfter  *time.Duration
	Err         error // the cause
}

func (e *ConfigEntryNotReady) Error() string { return msgOr(e.Msg, e.Err) }
func (e *ConfigEntryNotReady) Unwrap() error { return e.Err }

// ConfigEntryError is raised when a config entry cannot be set up and
// retrying will not help.
type ConfigEntryError struct {
	Msg         string
	Translation Translation
	Err         error
}

func (e *ConfigEntryError) Error() string { return msgOr(e.Msg, e.Err) }
func (e *ConfigEntryError) Unwrap() error { return e.Err }

// ConfigEntryAuthFailed is raised when the credentials of a config entry
// are no longer valid (it starts a reauth flow).
type ConfigEntryAuthFailed struct {
	Msg         string
	Translation Translation
	Err         error
}

func (e *ConfigEntryAuthFailed) Error() string { return msgOr(e.Msg, e.Err) }
func (e *ConfigEntryAuthFailed) Unwrap() error { return e.Err }

// msgOr returns msg, or the cause's message when msg is empty (str() of
// an HA exception raised from a cause with no message is empty; the cause
// is more useful in logs).
func msgOr(msg string, cause error) string {
	if msg == "" && cause != nil {
		return cause.Error()
	}
	return msg
}

// Unauthorized is raised when an action is not permitted
// (homeassistant.exceptions.Unauthorized).
type Unauthorized struct {
	Context       *Context
	UserID        string
	EntityID      string
	ConfigEntryID string
	PermCategory  string
	Permission    string
}

func (e *Unauthorized) Error() string { return "Unauthorized" }

// MaxLengthExceeded is raised when a property value is too long.
type MaxLengthExceeded struct {
	Value, Property string
	Max             int
}

func (e *MaxLengthExceeded) Error() string {
	t := e.Translation()
	return Translate(t.Domain, "exceptions", t.Key, t.Placeholders)
}

// Translation returns the translation key and its placeholders, in HA's
// order.
func (e *MaxLengthExceeded) Translation() *Translation {
	return &Translation{Domain: "homeassistant", Key: "max_length_exceeded", Placeholders: map[string]string{
		"value": e.Value, "property_name": e.Property, "max_length": strconv.Itoa(e.Max)},
		Order: []string{"value", "property_name", "max_length"}}
}

// InvalidDeviceAutomationConfig is device_automation.exceptions.InvalidDeviceAutomationConfig,
// a HomeAssistantError raised when a device automation config is invalid.
type InvalidDeviceAutomationConfig struct {
	Msg string
}

func (e *InvalidDeviceAutomationConfig) Error() string { return e.Msg }
func (e *InvalidDeviceAutomationConfig) Unwrap() error { return &HomeAssistantError{Msg: e.Msg} }
