package zwavejs

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/components/zwavejs/client"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const serverVersionTimeout = 10 * time.Second

type configFlow struct {
	z             *ZWaveJS
	cf            *configentries.ConfigFlow
	wsAddress     string
	reconfigEntry *configentries.Entry
}

func newConfigFlow(z *ZWaveJS, cf *configentries.ConfigFlow) *configFlow {
	return &configFlow{
		z:  z,
		cf: cf,
	}
}

func (f *configFlow) Step(id string) flow.StepFunc {
	switch id {
	case "user":
		return f.stepUser
	case "manual":
		return f.stepManual
	case "zeroconf":
		return f.stepZeroconf
	case "zeroconf_confirm":
		return f.stepZeroconfConfirm
	case "reconfigure":
		return f.stepReconfigure
	case "manual_reconfigure":
		return f.stepManualReconfigure
	default:
		return nil
	}
}

// shortcut: supervisor add-on, USB, and ESPHome Z-Wave proxy flows are omitted;
// user setup goes directly to manual external zwave-js-server URL configuration.
func (f *configFlow) stepUser(_ *pyval.Dict) (*flow.Result, error) {
	return f.stepManual(nil)
}

func (f *configFlow) stepManual(in *pyval.Dict) (*flow.Result, error) {
	if in == nil {
		return f.showManualForm("manual", DefaultURL, ""), nil
	}
	wsURL := strFromDict(in, ConfURL)
	ver, errCode := f.validateURL(wsURL)
	if errCode != "" {
		return f.showManualForm("manual", wsURL, errCode), nil
	}

	uid := strconv.FormatUint(uint64(ver.HomeID), 10)
	if _, err := f.cf.SetUniqueID(&uid, false); err != nil {
		return nil, err
	}
	updates := pyval.NewDict()
	_ = updates.Set(ConfURL, wsURL)
	_ = updates.Set(ConfUseAddon, false)
	_ = updates.Set(ConfIntegrationCreatedAddon, false)
	if err := f.cf.AbortIfUniqueIDConfigured(updates, true); err != nil {
		return nil, err
	}

	f.wsAddress = wsURL
	data := pyval.NewDict()
	_ = data.Set(ConfURL, wsURL)
	return f.cf.CreateEntry(configentries.ConfigEntryOpts{
		Title: Title,
		Data:  data,
	})
}

func (f *configFlow) stepZeroconf(in *pyval.Dict) (*flow.Result, error) {
	if in == nil {
		return f.cf.Abort("invalid_discovery_info", nil, nil), nil
	}
	var props *pyval.Dict
	if p, ok := in.GetStr("properties"); ok {
		props, _ = p.(*pyval.Dict)
	}
	homeIDStr := ""
	if props != nil {
		homeIDStr = strFromDict(props, "homeId")
	}
	homeID64, err := strconv.ParseUint(homeIDStr, 10, 32)
	if homeIDStr == "" || err != nil {
		return f.cf.Abort("invalid_discovery_info", nil, nil), nil
	}
	homeID := uint32(homeID64)
	uid := strconv.FormatUint(homeID64, 10)

	if _, err := f.cf.SetUniqueID(&uid, true); err != nil {
		return nil, err
	}
	if err := f.cf.AbortIfUniqueIDConfigured(nil, false); err != nil {
		return nil, err
	}

	host := strFromDict(in, "host")
	port := intFromDict(in, "port", 3000)
	if host == "" {
		return f.cf.Abort("invalid_discovery_info", nil, nil), nil
	}
	hostPort := net.JoinHostPort(host, strconv.Itoa(port))
	f.wsAddress = "ws://" + hostPort

	placeholders := pyval.NewDict()
	_ = placeholders.Set("name", fmt.Sprintf("Network %s at %s", FormatHomeID(homeID), hostPort))
	_ = f.cf.Context().Set("title_placeholders", placeholders)

	return f.stepZeroconfConfirm(nil)
}

func (f *configFlow) stepZeroconfConfirm(in *pyval.Dict) (*flow.Result, error) {
	if in != nil {
		if err := f.cf.AbortIfUniqueIDConfigured(nil, false); err != nil {
			return nil, err
		}
		manualIn := pyval.NewDict()
		_ = manualIn.Set(ConfURL, f.wsAddress)
		return f.stepManual(manualIn)
	}

	uid, _ := f.cf.UniqueID()
	homeID64, _ := strconv.ParseUint(uid, 10, 32)
	placeholders := pyval.NewDict()
	_ = placeholders.Set("home_id", FormatHomeID(uint32(homeID64)))
	_ = placeholders.Set("url", strings.TrimPrefix(f.wsAddress, "ws://"))
	return f.cf.ShowForm(flow.FormOpts{
		StepID:       "zeroconf_confirm",
		Placeholders: placeholders,
	}), nil
}

// shortcut: adapter migration menu omitted; reconfigure goes directly to manual URL update.
func (f *configFlow) stepReconfigure(_ *pyval.Dict) (*flow.Result, error) {
	entry, err := f.cf.ReconfigureEntry()
	if err != nil {
		return nil, err
	}
	f.reconfigEntry = entry
	return f.stepManualReconfigure(nil)
}

func (f *configFlow) stepManualReconfigure(in *pyval.Dict) (*flow.Result, error) {
	entry := f.reconfigEntry
	if entry == nil {
		var err error
		entry, err = f.cf.ReconfigureEntry()
		if err != nil {
			return nil, err
		}
		f.reconfigEntry = entry
	}

	if in == nil {
		curURL := strFromDict(entry.Data(), ConfURL)
		if curURL == "" {
			curURL = DefaultURL
		}
		return f.showManualForm("manual_reconfigure", curURL, ""), nil
	}

	wsURL := strFromDict(in, ConfURL)
	ver, errCode := f.validateURL(wsURL)
	if errCode != "" {
		return f.showManualForm("manual_reconfigure", wsURL, errCode), nil
	}

	homeIDStr := strconv.FormatUint(uint64(ver.HomeID), 10)
	if entryUID, ok := entry.UniqueID().(string); ok && entryUID != "" && entryUID != homeIDStr {
		return f.cf.Abort("different_device", nil, nil), nil
	}

	updates := pyval.NewDict()
	_ = updates.Set(ConfURL, wsURL)
	_ = updates.Set(ConfUseAddon, false)
	_ = updates.Set(ConfIntegrationCreatedAddon, false)
	return f.cf.UpdateReloadAndAbort(entry, configentries.EntryChanges{
		DataUpdates: updates,
		Reason:      "reconfigure_successful",
	}, false)
}

func (f *configFlow) showManualForm(stepID, defaultURL, errCode string) *flow.Result {
	if defaultURL == "" {
		defaultURL = DefaultURL
	}
	s := form.New(
		form.F(schema.RequiredDefault(ConfURL, defaultURL), form.Str),
	)
	placeholders := pyval.NewDict()
	_ = placeholders.Set("example_server_url", ExampleServerURL)
	_ = placeholders.Set("server_instructions", ServerInstructionsURL)

	errs := pyval.NewDict()
	if errCode != "" {
		_ = errs.Set("base", errCode)
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID:       stepID,
		Schema:       s,
		Errors:       errs,
		Placeholders: placeholders,
	})
}

func (f *configFlow) validateURL(wsURL string) (*client.VersionInfo, string) {
	if !client.IsValidURL(wsURL) {
		return nil, "invalid_ws_url"
	}
	ctx, cancel := context.WithTimeout(context.Background(), serverVersionTimeout)
	defer cancel()

	ver, err := f.z.getServerVersion(ctx, wsURL)
	if err != nil {
		if _, ok := errors.AsType[*client.InvalidServerVersionError](err); ok {
			return nil, "invalid_server_version"
		}
		return nil, "cannot_connect"
	}
	if ver.MaxSchemaVersion < client.DefaultMinSchemaVersion || ver.MinSchemaVersion > client.DefaultMaxSchemaVersion {
		return nil, "invalid_server_version"
	}
	return ver, ""
}

func strFromDict(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	switch x := v.(type) {
	case string:
		return x
	case int64:
		return strconv.FormatInt(x, 10)
	case int:
		return strconv.Itoa(x)
	default:
		return ""
	}
}

func intFromDict(d *pyval.Dict, key string, def int) int {
	if d == nil {
		return def
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return def
	}
	switch x := v.(type) {
	case int64:
		return int(x)
	case int:
		return x
	case float64:
		return int(x)
	case string:
		if n, err := strconv.Atoi(x); err == nil {
			return n
		}
	}
	return def
}
