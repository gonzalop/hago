package zwavejs

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/wsapi"
)

// NVM backup and invoke_cc_api of HA's zwave_js WebSocket API (api.py).

// commandClassEnum is probatio.All(Coerce(int), Coerce(CommandClass)).
//
// shortcut: the error lists the values in numeric order; probatio lists
// them in the enum's declaration order.
var commandClassEnum = func() schema.Validator {
	ids := client.KnownCommandClasses()
	parts := make([]string, len(ids))
	for i, id := range ids {
		parts[i] = fmt.Sprint(id)
	}
	msg := "expected CommandClass or one of " + strings.Join(parts, ", ")
	return func(v any) (any, error) {
		n, err := schema.CoerceInt(v)
		if err != nil {
			return nil, err
		}
		if !client.KnownCommandClass(int(n.(int64))) {
			return nil, schema.Errorf(msg)
		}
		return n, nil
	}
}()

// listType is probatio's bare list type check.
func listType(v any) (any, error) {
	if _, ok := v.(*pyval.List); !ok {
		return nil, schema.Errorf("expected list")
	}
	return v, nil
}

func (z *ZWaveJS) registerToolsWS(reg func(typ string, admin bool, h wsapi.Handler, fields ...schema.Field)) {
	reg("zwave_js/backup_nvm", true, z.wsBackupNVM, entryIDField)
	reg("zwave_js/invoke_cc_api", true, z.wsInvokeCCAPI, deviceIDField,
		schema.F(schema.Required("command_class"), commandClassEnum),
		schema.F(schema.Optional("endpoint"), schema.CoerceInt),
		schema.F(schema.Required("method_name"), schema.String),
		schema.F(schema.Required("parameters"), listType),
		schema.F(schema.Optional("wait_for_result"), schema.Boolean))
}

// wsBackupNVM forwards the backup progress, then sends the backup (base64)
// as the "finished" event before the result.
func (z *ZWaveJS) wsBackupNVM(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, ok := z.entryOf(c, msg)
	if !ok {
		return nil
	}
	id := msg.ID
	c.Subscribe(id, rt.Driver().Controller.On("nvm backup progress", func(ev client.Event) {
		c.SendEvent(id, pyval.DictOf("event", ev.Type,
			"bytesRead", goToPyval(ev.Raw["bytesRead"]), "total", goToPyval(ev.Raw["total"])))
	}))
	data, err := rt.client.BackupNVMRaw(bg())
	if err != nil {
		return failed(c, id, err)
	}
	c.SendEvent(id, pyval.DictOf("event", "finished", "data", data))
	c.SendResult(id, nil)
	return nil
}

// ccAPIError is invoke_cc_api's error for a BaseZwaveJSServerError: the
// exception's class name and message.
func ccAPIError(err error) (code, message string, ok bool) {
	if fc, isFC := errors.AsType[*client.FailedCommandError](err); isFC {
		code = "FailedCommand"
		if fc.IsZWaveError() && fc.ZWaveErrorCode != nil {
			code = "FailedZWaveCommand"
		}
		return code, fc.HAMessage(), true
	}
	if errors.Is(err, client.ErrNotConnected) || errors.Is(err, client.ErrConnectionClosed) {
		return "FailedCommand", "failed_command: The client is not connected", true
	}
	return "", "", false
}

func (z *ZWaveJS) wsInvokeCCAPI(c *wsapi.Conn, msg *wsapi.Msg) error {
	rt, node, ok := z.wsResolveNode(c, msg)
	if !ok {
		return nil
	}
	cc, _ := msg.Get("command_class").(int64)
	index := 0
	if v, has := msg.Data.GetStr("endpoint"); has {
		n, _ := v.(int64)
		index = int(n)
	}
	ep, found := node.Endpoints[index]
	if !found {
		// node.endpoints[endpoint] raises KeyError.
		return fmt.Errorf("endpoint %d not found", index)
	}
	if !slices.ContainsFunc(ep.CommandClasses, func(i client.CommandClassInfo) bool { return int(i.ID) == int(cc) }) {
		c.SendError(msg.ID, "NotFoundError", fmt.Sprintf("Command class %d not found on endpoint Endpoint(node_id=%d, index=%d)", cc, node.NodeID, index))
		return nil
	}
	var args []any
	if l, isList := msg.Get("parameters").(*pyval.List); isList {
		for _, it := range l.Items {
			args = append(args, pyvalToGo(it))
		}
	}
	method := msg.Str("method_name")
	invoke := func() (any, error) {
		raw, err := rt.client.InvokeCCAPI(bg(), node.NodeID, index, client.CommandClass(cc), method, args)
		return fromJSON(raw), err
	}
	// wait_for_result defaults to False here: the command is sent without
	// waiting and the result is None.
	if wait, _ := msg.Get("wait_for_result").(bool); !wait {
		go func() {
			if _, err := invoke(); err != nil {
				z.log.Debug("invoke_cc_api failed", "node_id", node.NodeID, "err", err)
			}
		}()
		c.SendResult(msg.ID, nil)
		return nil
	}
	res, err := invoke()
	if err != nil {
		if code, m, isServer := ccAPIError(err); isServer {
			c.SendError(msg.ID, code, m)
			return nil
		}
		return err
	}
	c.SendResult(msg.ID, res)
	return nil
}
