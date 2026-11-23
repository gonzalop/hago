package esphome

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/gonzalop/hago/internal/components/esphome/api"
	"github.com/gonzalop/hago/internal/components/esphome/api/pb"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/flow"
	"github.com/gonzalop/hago/internal/form"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/schema"
)

const (
	errProvisioningClosed    = "provisioning_closed"
	errRequiresEncryptionKey = "requires_encryption_key"
	errInvalidEncryptionKey  = "invalid_psk"
	errInvalidPasswordAuth   = "invalid_auth"
	errConnectionError       = "connection_error"
	errResolveError          = "resolve_error"

	// probeNoisePSK is a deliberately wrong key (base64 of 32 ASCII '0' chars)
	// used only to elicit the server hello so device name/MAC can be read.
	probeNoisePSK = "MDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDA="
	defaultName   = "ESPHome"
	dialTimeout   = 10 * time.Second
)

type configFlow struct {
	e  *ESPHome
	cf *configentries.ConfigFlow

	host             string
	port             int
	name             string
	password         string
	noiseRequired    bool
	noisePSK         string
	deviceInfo       *pb.DeviceInfoResponse
	deviceName       string
	deviceMAC        string
	conflictEntry    *configentries.Entry
	reauthEntry      *configentries.Entry
	reconfigEntry    *configentries.Entry
	connectedAddress string
}

func newConfigFlow(e *ESPHome, cf *configentries.ConfigFlow) *configFlow {
	return &configFlow{
		e:    e,
		cf:   cf,
		port: DefaultPort,
	}
}

func (f *configFlow) ClassName() string { return "EsphomeFlowHandler" }

func (f *configFlow) Step(id string) flow.StepFunc {
	return map[string]flow.StepFunc{
		"user":                              f.stepUser,
		"zeroconf":                          f.stepZeroconf,
		"mqtt":                              f.stepMQTT,
		"discovery_confirm":                 f.stepDiscoveryConfirm,
		"encryption_key":                    f.stepEncryptionKey,
		"authenticate":                      func(in *pyval.Dict) (*flow.Result, error) { return f.stepAuthenticate(in, "") },
		"reauth":                            f.stepReauth,
		"reauth_confirm":                    f.stepReauthConfirm,
		"reauth_encryption_removed_confirm": f.stepReauthEncryptionRemovedConfirm,
		"reconfigure":                       f.stepReconfigure,
		"name_conflict":                     f.stepNameConflict,
		"name_conflict_migrate":             f.stepNameConflictMigrate,
		"name_conflict_overwrite":           f.stepNameConflictOverwrite,
	}[id]
}

func (f *configFlow) displayName() string {
	if f.name != "" {
		return f.name
	}
	return defaultName
}

func (f *configFlow) setName(name string) {
	f.name = name
	_ = f.cf.Context().Set("title_placeholders", pyval.DictOf("name", f.humanReadableName()))
}

func (f *configFlow) humanReadableName() string {
	var entry *configentries.Entry
	switch f.cf.Source() {
	case configentries.SourceReauth:
		entry = f.reauthEntry
	case configentries.SourceReconfigure:
		entry = f.reconfigEntry
	}
	friendly := f.displayName()
	if f.deviceName != "" && (friendly == defaultName || friendly == f.deviceName) && entry != nil && entry.Title() != friendly {
		friendly = entry.Title()
	}
	if f.deviceName == "" || friendly == f.deviceName {
		return friendly
	}
	return fmt.Sprintf("%s (%s)", friendly, f.deviceName)
}

func (f *configFlow) stepUser(in *pyval.Dict) (*flow.Result, error) {
	return f.stepUserBase(in, "")
}

func (f *configFlow) stepUserBase(in *pyval.Dict, errCode string) (*flow.Result, error) {
	if in != nil {
		f.host = strFromDict(in, ConfHost)
		f.port = intFromDict(in, ConfPort, DefaultPort)
		return f.tryFetchDeviceInfo()
	}
	portDefault := f.port
	if portDefault == 0 {
		portDefault = DefaultPort
	}
	var hostField form.Field
	if f.host != "" {
		hostField = form.F(schema.RequiredDefault(ConfHost, f.host), form.Str)
	} else {
		hostField = form.F(schema.Required(ConfHost), form.Str)
	}
	s := form.New(
		hostField,
		form.F(schema.Default(ConfPort, int64(portDefault)), form.CoerceInt),
	)
	errs := pyval.NewDict()
	if errCode != "" {
		_ = errs.Set("base", errCode)
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID: "user",
		Schema: s,
		Errors: errs,
	}), nil
}

func (f *configFlow) stepZeroconf(in *pyval.Dict) (*flow.Result, error) {
	if in == nil {
		return f.cf.Abort("mdns_missing_mac", nil, nil), nil
	}
	var props *pyval.Dict
	if p, ok := in.GetStr("properties"); ok {
		props, _ = p.(*pyval.Dict)
	}
	mac := ""
	if props != nil {
		mac = strFromDict(props, "mac")
	}
	if mac == "" {
		return f.cf.Abort("mdns_missing_mac", nil, nil), nil
	}
	mac = FormatMAC(mac)
	hostname := strFromDict(in, "hostname")
	deviceName := strings.TrimSuffix(hostname, ".local.")
	friendly := ""
	if props != nil {
		friendly = strFromDict(props, "friendly_name")
	}
	if friendly == "" {
		friendly = deviceName
	}
	f.deviceName = deviceName
	f.setName(friendly)
	f.host = strFromDict(in, "host")
	f.port = intFromDict(in, "port", DefaultPort)
	f.deviceMAC = mac
	if props != nil && strFromDict(props, "api_encryption") != "" {
		f.noiseRequired = true
	}

	if _, err := f.cf.SetUniqueID(&mac, true); err != nil {
		return nil, err
	}
	// shortcut: improv_ble next-flow registration omitted (BLE deferred).
	if err := f.validateMACAbortConfigured(mac, f.host, f.port); err != nil {
		return nil, err
	}
	return f.stepDiscoveryConfirm(nil)
}

func (f *configFlow) stepMQTT(in *pyval.Dict) (*flow.Result, error) {
	if in == nil {
		return f.cf.Abort("mqtt_missing_payload", nil, nil), nil
	}
	payload := strFromDict(in, "payload")
	if payload == "" {
		return f.cf.Abort("mqtt_missing_payload", nil, nil), nil
	}
	var info map[string]any
	if err := json.Unmarshal([]byte(payload), &info); err != nil {
		return f.cf.Abort("mqtt_missing_payload", nil, nil), nil
	}
	rawMAC, _ := info["mac"].(string)
	if rawMAC == "" {
		return f.cf.Abort("mqtt_missing_mac", nil, nil), nil
	}
	rawPort, hasPort := info["port"].(float64)
	if !hasPort {
		return f.cf.Abort("mqtt_missing_api", nil, nil), nil
	}
	rawIP, _ := info["ip"].(string)
	if rawIP == "" {
		return f.cf.Abort("mqtt_missing_ip", nil, nil), nil
	}
	mac := FormatMAC(rawMAC)
	devName, _ := info["name"].(string)
	friendly, _ := info["friendly_name"].(string)
	if friendly == "" {
		friendly = devName
	}
	f.deviceName = devName
	f.setName(friendly)
	f.host = rawIP
	f.port = int(rawPort)
	_, f.noiseRequired = info["api_encryption"]

	if _, err := f.cf.SetUniqueID(&mac, true); err != nil {
		return nil, err
	}
	if err := f.abortUniqueIDConfiguredWithDetails(pyval.DictOf(ConfHost, f.host, ConfPort, int64(f.port))); err != nil {
		return nil, err
	}
	return f.stepDiscoveryConfirm(nil)
}

func (f *configFlow) stepDiscoveryConfirm(in *pyval.Dict) (*flow.Result, error) {
	if in != nil {
		return f.tryFetchDeviceInfo()
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID:       "discovery_confirm",
		Placeholders: pyval.DictOf("name", f.humanReadableName()),
	}), nil
}

func (f *configFlow) validateMACAbortConfigured(formattedMAC, host string, port int) error {
	entry := f.cf.ConfigEntries().EntryForUniqueID(Domain, formattedMAC)
	if entry == nil {
		return nil
	}
	if entry.Source() == configentries.SourceIgnore {
		return &flow.AbortFlow{Reason: "already_configured"}
	}
	cfgHost := strFromDict(entry.Data(), ConfHost)
	cfgPort := intFromDict(entry.Data(), ConfPort, DefaultPort)
	if cfgHost == host && (port == 0 || cfgPort == port) {
		return &flow.AbortFlow{Reason: "already_configured"}
	}
	if st, _ := entry.State(); st == configentries.Loaded && f.e.isEntryAvailable(entry.EntryID) {
		return &flow.AbortFlow{Reason: "already_configured"}
	}
	cfgPSK := strFromDict(entry.Data(), ConfNoisePSK)
	usePort := port
	if usePort == 0 {
		usePort = cfgPort
	}
	_ = f.fetchDeviceInfoRaw(host, usePort, cfgPSK)
	updates := pyval.NewDict()
	if f.deviceMAC == formattedMAC {
		_ = updates.Set(ConfHost, host)
		if port != 0 {
			_ = updates.Set(ConfPort, int64(port))
		}
	}
	return f.abortUniqueIDConfiguredWithDetails(updates)
}

func (f *configFlow) abortUniqueIDConfiguredWithDetails(updates *pyval.Dict) error {
	uid, ok := f.cf.UniqueID()
	if !ok {
		return nil
	}
	conflict := f.cf.ConfigEntries().EntryForUniqueID(Domain, uid)
	if conflict == nil {
		return nil
	}
	errReason := "already_configured_detailed"
	if f.cf.Source() == configentries.SourceReconfigure {
		errReason = "reconfigure_already_configured"
	} else if updates != nil && updates.Len() > 0 {
		errReason = "already_configured_updates"
	}
	if err := f.cf.AbortIfUniqueIDConfigured(updates, false); err != nil {
		if af, ok := errors.AsType[*flow.AbortFlow](err); ok {
			cUID := strAny(conflict.UniqueID())
			devName := strFromDict(conflict.Data(), ConfDeviceName)
			if devName == "" {
				devName = "unknown"
			}
			af.Reason = errReason
			af.Placeholders = pyval.DictOf(
				"title", conflict.Title(),
				"name", devName,
				"mac", FormatMAC(cUID),
			)
		}
		return err
	}
	return nil
}

func (f *configFlow) stepReauth(_ *pyval.Dict) (*flow.Result, error) {
	entry, err := f.cf.ReauthEntry()
	if err != nil {
		return nil, err
	}
	f.reauthEntry = entry
	data := entry.Data()
	f.host = strFromDict(data, ConfHost)
	f.port = intFromDict(data, ConfPort, DefaultPort)
	f.password = strFromDict(data, ConfPassword)
	f.deviceName = strFromDict(data, ConfDeviceName)
	f.setName(entry.Title())

	errCode, err := f.fetchDeviceInfo()
	if err != nil {
		return nil, err
	}
	//lint:ignore SA1019 legacy ESPHome password support
	if errCode == "" && f.password != "" && f.deviceInfo != nil && !f.deviceInfo.UsesPassword {
		f.password = ""
		return f.authenticateOrAdd()
	}
	//lint:ignore SA1019 legacy ESPHome password support
	if errCode == errInvalidPasswordAuth || (errCode == "" && f.deviceInfo != nil && f.deviceInfo.UsesPassword) {
		return f.stepAuthenticate(nil, "")
	}
	if errCode == "" && strFromDict(data, ConfNoisePSK) != "" {
		if uid := strAny(entry.UniqueID()); uid != "" && f.deviceMAC != "" {
			expectedMAC := FormatMAC(uid)
			actualMAC := FormatMAC(f.deviceMAC)
			if expectedMAC != actualMAC {
				return f.abortWrongDevice(entry, expectedMAC, actualMAC), nil
			}
		}
		return f.stepReauthEncryptionRemovedConfirm(nil)
	}
	return f.stepReauthConfirm(nil)
}

func (f *configFlow) stepReauthEncryptionRemovedConfirm(in *pyval.Dict) (*flow.Result, error) {
	if in != nil {
		f.noisePSK = ""
		return f.validatedConnection()
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID:       "reauth_encryption_removed_confirm",
		Placeholders: pyval.DictOf("name", f.humanReadableName()),
	}), nil
}

func (f *configFlow) stepReauthConfirm(in *pyval.Dict) (*flow.Result, error) {
	errs := pyval.NewDict()
	if in == nil {
		for _, cand := range f.encryptionKeyCandidates() {
			f.noisePSK = cand
			errCode, err := f.fetchDeviceInfo()
			if err != nil {
				return nil, err
			}
			if errCode == "" {
				f.repairStoredKey(cand)
				return f.authenticateOrAdd()
			}
			if errCode != errInvalidEncryptionKey {
				_ = errs.Set("base", errCode)
				break
			}
		}
		f.noisePSK = ""
	} else {
		f.noisePSK = strFromDict(in, ConfNoisePSK)
		errCode, err := f.fetchDeviceInfo()
		if err != nil {
			return nil, err
		}
		if errCode == "" {
			f.repairStoredKey(f.noisePSK)
			return f.authenticateOrAdd()
		}
		_ = errs.Set("base", errCode)
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID:       "reauth_confirm",
		Schema:       form.New(form.F(schema.Required(ConfNoisePSK), form.Str)),
		Errors:       errs,
		Placeholders: pyval.DictOf("name", f.humanReadableName()),
	}), nil
}

func (f *configFlow) stepReconfigure(_ *pyval.Dict) (*flow.Result, error) {
	entry, err := f.cf.ReconfigureEntry()
	if err != nil {
		return nil, err
	}
	f.reconfigEntry = entry
	data := entry.Data()
	f.host = strFromDict(data, ConfHost)
	f.port = intFromDict(data, ConfPort, DefaultPort)
	f.noisePSK = strFromDict(data, ConfNoisePSK)
	f.deviceName = strFromDict(data, ConfDeviceName)
	return f.stepUserBase(nil, "")
}

func (f *configFlow) tryFetchDeviceInfo() (*flow.Result, error) {
	var errCode string
	var err error
	if f.noiseRequired && f.noisePSK == "" {
		errCode = errRequiresEncryptionKey
	} else {
		errCode, err = f.fetchDeviceInfo()
		if err != nil {
			return nil, err
		}
	}

	if errCode == errRequiresEncryptionKey {
		if f.deviceName == "" && f.noisePSK == "" {
			f.noisePSK = probeNoisePSK
			errCode, err = f.fetchDeviceInfo()
			f.noisePSK = ""
			if err != nil {
				return nil, err
			}
		}
		for _, cand := range f.encryptionKeyCandidates() {
			f.noisePSK = cand
			errCode, err = f.fetchDeviceInfo()
			if err != nil {
				return nil, err
			}
			if errCode == "" {
				f.repairStoredKey(cand)
				break
			}
			if errCode != errInvalidEncryptionKey {
				f.noisePSK = ""
				break
			}
		}
		if errCode == errInvalidEncryptionKey {
			f.noisePSK = ""
			errCode = errRequiresEncryptionKey
		}
	}

	if errCode == errRequiresEncryptionKey {
		return f.stepEncryptionKey(nil)
	}
	if errCode != "" {
		return f.stepUserBase(nil, errCode)
	}
	return f.authenticateOrAdd()
}

func (f *configFlow) stepEncryptionKey(in *pyval.Dict) (*flow.Result, error) {
	errs := pyval.NewDict()
	if in != nil {
		f.noisePSK = strFromDict(in, ConfNoisePSK)
		errCode, err := f.fetchDeviceInfo()
		if err != nil {
			return nil, err
		}
		if errCode == "" {
			f.repairStoredKey(f.noisePSK)
			return f.authenticateOrAdd()
		}
		_ = errs.Set("base", errCode)
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID:       "encryption_key",
		Schema:       form.New(form.F(schema.Required(ConfNoisePSK), form.Str)),
		Errors:       errs,
		Placeholders: pyval.DictOf("name", f.humanReadableName()),
	}), nil
}

func (f *configFlow) authenticateOrAdd() (*flow.Result, error) {
	//lint:ignore SA1019 legacy ESPHome password support
	if f.deviceInfo != nil && f.deviceInfo.UsesPassword {
		return f.stepAuthenticate(nil, "")
	}
	f.password = ""
	return f.validatedConnection()
}

func (f *configFlow) stepAuthenticate(in *pyval.Dict, errCode string) (*flow.Result, error) {
	if in != nil {
		f.password = strFromDict(in, ConfPassword)
		if err := f.tryLogin(); err != "" {
			return f.stepAuthenticate(nil, err)
		}
		return f.validatedConnection()
	}
	errs := pyval.NewDict()
	if errCode != "" {
		_ = errs.Set("base", errCode)
	}
	return f.cf.ShowForm(flow.FormOpts{
		StepID:       "authenticate",
		Schema:       form.New(form.Field{Key: schema.Required(ConfPassword), Value: form.Str, Secret: true}),
		Placeholders: pyval.DictOf("name", f.humanReadableName()),
		Errors:       errs,
	}), nil
}

func (f *configFlow) validatedConnection() (*flow.Result, error) {
	switch f.cf.Source() {
	case configentries.SourceReconfigure:
		return f.reconfigValidatedConnection()
	case configentries.SourceReauth:
		return f.reauthValidatedConnection()
	}
	includeIgnore := false
	for _, entry := range f.cf.CurrentEntries(&includeIgnore) {
		if strFromDict(entry.Data(), ConfDeviceName) == f.deviceName {
			f.conflictEntry = entry
			return f.stepNameConflict(nil)
		}
	}
	return f.createEntry()
}

func (f *configFlow) reauthValidatedConnection() (*flow.Result, error) {
	uid := strAny(f.reauthEntry.UniqueID())
	curUID, _ := f.cf.UniqueID()
	if curUID == uid {
		return f.cf.UpdateReloadAndAbort(f.reauthEntry, configentries.EntryChanges{
			Data: mergeDict(f.reauthEntry.Data(), f.makeConfigData()),
		}, false)
	}
	if err := f.abortUniqueIDConfiguredWithDetails(pyval.DictOf(
		ConfHost, f.host,
		ConfPort, int64(f.port),
		ConfNoisePSK, f.noisePSK,
	)); err != nil {
		return nil, err
	}
	return f.abortWrongDevice(f.reauthEntry, FormatMAC(uid), FormatMAC(curUID)), nil
}

func (f *configFlow) reconfigValidatedConnection() (*flow.Result, error) {
	uid := strAny(f.reconfigEntry.UniqueID())
	curUID, _ := f.cf.UniqueID()
	uniqueMatches := curUID == uid
	if !uniqueMatches {
		if err := f.abortUniqueIDConfiguredWithDetails(pyval.DictOf(
			ConfHost, f.host,
			ConfPort, int64(f.port),
			ConfNoisePSK, f.noisePSK,
		)); err != nil {
			return nil, err
		}
	}
	includeIgnore := false
	for _, entry := range f.cf.CurrentEntries(&includeIgnore) {
		if entry.EntryID != f.reconfigEntry.EntryID && strFromDict(entry.Data(), ConfDeviceName) == f.deviceName {
			return f.cf.Abort("reconfigure_name_conflict", pyval.DictOf(
				"name", strFromDict(f.reconfigEntry.Data(), ConfDeviceName),
				"host", f.host,
				"expected_mac", FormatMAC(uid),
				"existing_title", entry.Title(),
			), nil), nil
		}
	}
	if uniqueMatches {
		return f.cf.UpdateReloadAndAbort(f.reconfigEntry, configentries.EntryChanges{
			Data: mergeDict(f.reconfigEntry.Data(), f.makeConfigData()),
		}, false)
	}
	if strFromDict(f.reconfigEntry.Data(), ConfDeviceName) == f.deviceName {
		f.conflictEntry = f.reconfigEntry
		return f.stepNameConflict(nil)
	}
	return f.abortWrongDevice(f.reconfigEntry, FormatMAC(uid), FormatMAC(curUID)), nil
}

func (f *configFlow) stepNameConflict(_ *pyval.Dict) (*flow.Result, error) {
	oldUID := strAny(f.conflictEntry.UniqueID())
	newUID, _ := f.cf.UniqueID()
	return f.cf.ShowMenu(flow.MenuOpts{
		StepID:  "name_conflict",
		Options: []string{"name_conflict_migrate", "name_conflict_overwrite"},
		Placeholders: pyval.DictOf(
			"existing_mac", FormatMAC(oldUID),
			"existing_title", f.conflictEntry.Title(),
			"mac", FormatMAC(newUID),
			"name", f.deviceName,
		),
	}), nil
}

func (f *configFlow) stepNameConflictMigrate(_ *pyval.Dict) (*flow.Result, error) {
	oldUID := strAny(f.conflictEntry.UniqueID())
	newUID, _ := f.cf.UniqueID()
	oldMAC := FormatMAC(oldUID)
	newMAC := FormatMAC(newUID)
	entryID := f.conflictEntry.EntryID
	port := f.port
	if port == 0 {
		port = DefaultPort
	}
	updated := mergeDict(f.conflictEntry.Data(), pyval.DictOf(
		ConfHost, f.host,
		ConfPort, int64(port),
		ConfPassword, f.password,
		ConfNoisePSK, f.noisePSK,
	))
	if _, err := f.cf.ConfigEntries().Update(f.conflictEntry, configentries.Update{Data: updated}); err != nil {
		return nil, err
	}
	if err := f.e.replaceDevice(entryID, oldMAC, newMAC); err != nil {
		return nil, err
	}
	_ = f.cf.ConfigEntries().ScheduleReload(entryID)
	return f.cf.Abort("name_conflict_migrated", pyval.DictOf(
		"existing_mac", oldMAC,
		"mac", newMAC,
		"name", f.deviceName,
	), nil), nil
}

func (f *configFlow) stepNameConflictOverwrite(_ *pyval.Dict) (*flow.Result, error) {
	src := f.cf.Source()
	if src == configentries.SourceReauth || src == configentries.SourceReconfigure {
		uid, _ := f.cf.UniqueID()
		var uidAny any = uid
		title := f.displayName()
		return f.cf.UpdateReloadAndAbort(f.conflictEntry, configentries.EntryChanges{
			Title:    &title,
			UniqueID: &uidAny,
			Data:     f.makeConfigData(),
			Options:  pyval.DictOf(ConfAllowServiceCalls, DefaultNewConfigAllowServiceCalls),
		}, false)
	}
	if _, err := f.cf.ConfigEntries().Remove(context.Background(), f.conflictEntry.EntryID); err != nil {
		return nil, err
	}
	return f.createEntry()
}

func (f *configFlow) createEntry() (*flow.Result, error) {
	// shortcut: Z-Wave proxy discovery flow handoff deferred until zwave_js integration exists.
	return f.cf.CreateEntry(configentries.ConfigEntryOpts{
		Title:   f.displayName(),
		Data:    f.makeConfigData(),
		Options: pyval.DictOf(ConfAllowServiceCalls, DefaultNewConfigAllowServiceCalls),
	})
}

func (f *configFlow) makeConfigData() *pyval.Dict {
	return pyval.DictOf(
		ConfHost, f.host,
		ConfPort, int64(f.port),
		ConfPassword, f.password,
		ConfNoisePSK, f.noisePSK,
		ConfDeviceName, f.deviceName,
	)
}

func (f *configFlow) abortWrongDevice(entry *configentries.Entry, expectedMAC, actualMAC string) *flow.Result {
	reason := "reauth_unique_id_changed"
	if f.cf.Source() == configentries.SourceReconfigure {
		reason = "reconfigure_unique_id_changed"
	}
	devName := strFromDict(entry.Data(), ConfDeviceName)
	if devName == "" {
		devName = entry.Title()
	}
	return f.cf.Abort(reason, pyval.DictOf(
		"name", devName,
		"host", f.host,
		"expected_mac", expectedMAC,
		"unexpected_mac", actualMAC,
		"unexpected_device_name", f.deviceName,
	), nil)
}

func (f *configFlow) resolveAddress(host string, port int) string {
	if f.e.o.Zeroconf != nil && (strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".local.")) {
		if addrs := f.e.o.Zeroconf.LookupHost(host); len(addrs) > 0 {
			return hostPort(addrs[0].String(), port)
		}
	}
	return hostPort(host, port)
}

func (f *configFlow) fetchDeviceInfoRaw(host string, port int, noisePSK string) string {
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()

	addr := f.resolveAddress(host, port)
	conn, err := api.Dial(ctx, api.Config{
		Address:     addr,
		NoisePSK:    noisePSK,
		Password:    f.password,
		SkipAuth:    f.password == "",
		ClientInfo:  ClientInfo,
		DialTimeout: dialTimeout,
		Logger:      f.e.log,
	})
	if err != nil {
		return f.mapDialError(err)
	}
	defer func() { _ = conn.Close() }()

	di, err := conn.DeviceInfo(ctx)
	if err != nil {
		return f.mapDialError(err)
	}
	f.deviceInfo = di
	f.connectedAddress = addr
	f.deviceMAC = FormatMAC(di.MacAddress)
	f.deviceName = di.Name
	title := di.FriendlyName
	if title == "" {
		title = di.Name
	}
	f.setName(title)
	return ""
}

func (f *configFlow) mapDialError(err error) string {
	if pskErr, ok := errors.AsType[*api.InvalidPSKError](err); ok {
		if pskErr.ReceivedName != "" {
			changed := f.deviceName != pskErr.ReceivedName
			f.deviceName = pskErr.ReceivedName
			if pskErr.ReceivedMAC != "" {
				f.deviceMAC = FormatMAC(pskErr.ReceivedMAC)
			}
			if f.name == "" || changed {
				f.setName(pskErr.ReceivedName)
			}
		}
	}
	switch {
	case errors.Is(err, api.ErrInvalidAuth):
		return errInvalidPasswordAuth
	case errors.Is(err, api.ErrRequiresEncryption):
		return errRequiresEncryptionKey
	case errors.Is(err, api.ErrInvalidPSK):
		return errInvalidEncryptionKey
	case isDNSNotFound(err):
		return errResolveError
	default:
		return errConnectionError
	}
}

func (f *configFlow) fetchDeviceInfo() (string, error) {
	port := f.port
	if port == 0 {
		port = DefaultPort
	}
	if errCode := f.fetchDeviceInfoRaw(f.host, port, f.noisePSK); errCode != "" {
		return errCode, nil
	}
	mac := FormatMAC(f.deviceInfo.MacAddress)
	_, _ = f.cf.SetUniqueID(&mac, false)
	src := f.cf.Source()
	if src != configentries.SourceReauth && src != configentries.SourceReconfigure {
		if err := f.abortUniqueIDConfiguredWithDetails(pyval.DictOf(
			ConfHost, f.host,
			ConfPort, int64(port),
			ConfNoisePSK, f.noisePSK,
		)); err != nil {
			return "", err
		}
	}
	return "", nil
}

func (f *configFlow) tryLogin() string {
	ctx, cancel := context.WithTimeout(context.Background(), dialTimeout)
	defer cancel()

	port := f.port
	if port == 0 {
		port = DefaultPort
	}
	conn, err := api.Dial(ctx, api.Config{
		Address:     f.resolveAddress(f.host, port),
		NoisePSK:    f.noisePSK,
		Password:    f.password,
		ClientInfo:  ClientInfo,
		DialTimeout: dialTimeout,
		Logger:      f.e.log,
	})
	if err != nil {
		return f.mapDialError(err)
	}
	_ = conn.Close()
	return ""
}

func (f *configFlow) encryptionKeyCandidates() []string {
	// shortcut: dashboard encryption key lookup omitted (dashboard integration deferred).
	mac := f.deviceMAC
	if mac == "" && f.cf.Source() == configentries.SourceReauth && f.reauthEntry != nil {
		mac = strAny(f.reauthEntry.UniqueID())
	}
	if mac == "" {
		return nil
	}
	k, err := f.e.encKeys.GetKey(mac)
	if err != nil || k == "" {
		return nil
	}
	return []string{k}
}

func (f *configFlow) repairStoredKey(key string) {
	if f.deviceMAC == "" || key == "" {
		return
	}
	stored, err := f.e.encKeys.GetKey(f.deviceMAC)
	if err == nil && stored != "" && stored != key {
		_ = f.e.encKeys.StoreKey(f.deviceMAC, key)
	}
}

type optionsFlow struct {
	of *configentries.OptionsFlow
}

func (o *optionsFlow) ClassName() string { return "OptionsFlowHandler" }

func (o *optionsFlow) Step(id string) flow.StepFunc {
	if id == "init" {
		return o.stepInit
	}
	return nil
}

func (o *optionsFlow) stepInit(in *pyval.Dict) (*flow.Result, error) {
	if in != nil {
		return o.of.CreateEntry(flow.EntryOpts{Data: in}), nil
	}
	entry, err := o.of.Entry()
	if err != nil {
		return nil, err
	}
	opts := entry.Options()
	allowCalls := boolFromDict(opts, ConfAllowServiceCalls, DefaultAllowServiceCalls)
	subLogs := boolFromDict(opts, ConfSubscribeLogs, false)

	// shortcut: bluetooth_scanning_mode option omitted until bluetooth proxy is implemented.
	s := form.New(
		form.F(schema.RequiredDefault(ConfAllowServiceCalls, allowCalls), form.Bool),
		form.F(schema.RequiredDefault(ConfSubscribeLogs, subLogs), form.Bool),
	)
	return o.of.ShowForm(flow.FormOpts{
		StepID: "init",
		Schema: s,
	}), nil
}

func isDNSNotFound(err error) bool {
	var dnsErr *net.DNSError
	return errors.As(err, &dnsErr) && dnsErr.IsNotFound
}

func strAny(v any) string {
	s, _ := v.(string)
	return s
}

func hostPort(host string, port int) string {
	if port == 0 {
		port = DefaultPort
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func strFromDict(d *pyval.Dict, key string) string {
	if d == nil {
		return ""
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func intFromDict(d *pyval.Dict, key string, def int) int {
	if d == nil {
		return def
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return def
	}
	switch n := v.(type) {
	case int64:
		return int(n)
	case int:
		return n
	case float64:
		return int(n)
	default:
		return def
	}
}

func boolFromDict(d *pyval.Dict, key string, def bool) bool {
	if d == nil {
		return def
	}
	v, ok := d.GetStr(key)
	if !ok || v == nil {
		return def
	}
	b, ok := v.(bool)
	if !ok {
		return def
	}
	return b
}

func mergeDict(base, overlay *pyval.Dict) *pyval.Dict {
	out := pyval.NewDict()
	if base != nil {
		out = base.Copy()
	}
	if overlay != nil {
		for i := range overlay.Len() {
			k, v := overlay.At(i)
			_ = out.Set(k, v)
		}
	}
	return out
}
