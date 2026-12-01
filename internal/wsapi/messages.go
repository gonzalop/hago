package wsapi

import (
	"maps"
	"slices"
	"strconv"

	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/pyval"
)

// Error codes (websocket_api.const).
const (
	ErrIDReuse                = "id_reuse"
	ErrInvalidFormat          = "invalid_format"
	ErrNotAllowed             = "not_allowed"
	ErrNotFound               = "not_found"
	ErrNotSupported           = "not_supported"
	ErrHomeAssistantError     = "home_assistant_error"
	ErrServiceValidationError = "service_validation_error"
	ErrUnknownCommand         = "unknown_command"
	ErrUnknownError           = "unknown_error"
	ErrUnauthorized           = "unauthorized"
	ErrTimeout                = "timeout"
	ErrTemplateError          = "template_error"
)

// Domain is the websocket_api integration domain.
const Domain = "websocket_api"

// ResultMessage is result_message.
func ResultMessage(id int64, result any) *pyval.Dict {
	return pyval.DictOf("id", id, "type", "result", "success", true, "result", result)
}

// EventMessage is event_message.
func EventMessage(id int64, event any) *pyval.Dict {
	return pyval.DictOf("id", id, "type", "event", "event", event)
}

// ErrorMessage is error_message; the translation keys are only present
// when tr is non-nil.
func ErrorMessage(id any, code, message string, tr *core.Translation) *pyval.Dict {
	e := pyval.DictOf("code", code, "message", message)
	if tr != nil {
		var ph any
		if tr.Placeholders != nil {
			d := pyval.NewDict()
			for _, k := range tr.Order {
				if v, ok := tr.Placeholders[k]; ok {
					_ = d.Set(k, v)
				}
			}
			for _, k := range slices.Sorted(maps.Keys(tr.Placeholders)) {
				if _, ok := d.GetStr(k); !ok {
					_ = d.Set(k, tr.Placeholders[k])
				}
			}
			ph = d
		}
		_ = e.Set("translation_key", tr.Key)
		_ = e.Set("translation_placeholders", ph)
		_ = e.Set("translation_domain", tr.Domain)
	}
	return pyval.DictOf("id", id, "type", "result", "success", false, "error", e)
}

// resultJSON is construct_result_message.
func resultJSON(id int64, payload []byte) []byte {
	b := make([]byte, 0, len(payload)+64)
	b = append(b, `{"id":`...)
	b = strconv.AppendInt(b, id, 10)
	b = append(b, `,"type":"result","success":true,"result":`...)
	b = append(b, payload...)
	return append(b, '}')
}

// cachedEventJSON is cached_event_message: the event first, then the id.
func cachedEventJSON(id int64, ev *core.Event) []byte {
	body, err := ev.JSON()
	if err != nil {
		return invalidJSONMessage(id)
	}
	b := make([]byte, 0, len(body)+48)
	b = append(b, `{"type":"event","event":`...)
	b = append(b, body...)
	b = append(b, `,"id":`...)
	b = strconv.AppendInt(b, id, 10)
	return append(b, '}')
}

func invalidJSONMessage(id int64) []byte {
	b, _ := pyval.Orjson(ErrorMessage(id, ErrUnknownError, "Invalid JSON in response", nil))
	return b
}

// marshal is message_to_json_bytes.
func marshal(msg *pyval.Dict) []byte {
	b, err := pyval.Orjson(msg)
	if err != nil {
		id, _ := msg.GetStr("id")
		b, _ = pyval.Orjson(ErrorMessage(id, ErrUnknownError, "Invalid JSON in response", nil))
	}
	return b
}

// stateDiffEvent is _state_diff_event for a state_changed event.
func stateDiffEvent(ev *core.Event) *pyval.Dict {
	newState, _ := stateOf(ev.Data, "new_state")
	oldState, _ := stateOf(ev.Data, "old_state")
	if newState == nil {
		id, _ := ev.Data.GetStr("entity_id")
		return pyval.DictOf("r", pyval.NewList(id))
	}
	if oldState == nil {
		return pyval.DictOf("a", pyval.DictOf(newState.EntityID, newState.CompressedState()))
	}
	add := pyval.NewDict()
	diff := pyval.DictOf("+", add)
	if oldState.State != newState.State {
		_ = add.Set("s", newState.State)
	}
	if !oldState.LastChanged.Equal(newState.LastChanged) {
		_ = add.Set("lc", core.Timestamp(newState.LastChanged))
	} else if core.Timestamp(oldState.LastUpdated) != core.Timestamp(newState.LastUpdated) {
		_ = add.Set("lu", core.Timestamp(newState.LastUpdated))
	}
	oc, nc := oldState.Context, newState.Context
	var ctx *pyval.Dict
	if oc.ParentID != nc.ParentID {
		ctx = pyval.DictOf("parent_id", nullStr(nc.ParentID))
	}
	if oc.UserID != nc.UserID {
		if ctx == nil {
			ctx = pyval.NewDict()
		}
		_ = ctx.Set("user_id", nullStr(nc.UserID))
	}
	switch {
	case oc.ID != nc.ID && ctx != nil:
		_ = ctx.Set("id", nc.ID)
		_ = add.Set("c", ctx)
	case oc.ID != nc.ID:
		_ = add.Set("c", nc.ID)
	case ctx != nil:
		_ = add.Set("c", ctx)
	}
	oa, na := oldState.Attributes, newState.Attributes
	if !pyval.Equal(oa, na) {
		added := pyval.NewDict()
		for i := range na.Len() {
			k, v := na.At(i)
			if ov, ok := oa.Get(k); !ok || !pyval.Equal(ov, v) {
				_ = added.Set(k, v)
			}
		}
		if added.Len() > 0 {
			_ = add.Set("a", added)
		}
		removed := pyval.NewList()
		for i := range oa.Len() {
			k, _ := oa.At(i)
			if _, ok := na.Get(k); !ok {
				removed.Items = append(removed.Items, k)
			}
		}
		if len(removed.Items) > 0 {
			_ = diff.Set("-", pyval.DictOf("a", removed))
		}
	}
	return pyval.DictOf("c", pyval.DictOf(newState.EntityID, diff))
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func stateOf(d *pyval.Dict, key string) (*core.State, bool) {
	v, _ := d.GetStr(key)
	s, ok := v.(*core.State)
	return s, ok
}

// compressedStateJSON is State.as_compressed_state_json: "<entity_id>":{...}.
func compressedStateJSON(s *core.State) ([]byte, error) {
	b, err := pyval.Orjson(pyval.DictOf(s.EntityID, s.CompressedState()))
	if err != nil {
		return nil, err
	}
	return b[1 : len(b)-1], nil
}
