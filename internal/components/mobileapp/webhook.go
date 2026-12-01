package mobileapp

import (
	"context"
	"io"
	"net/http"
	"sort"

	"github.com/gonzalop/hago/internal/components/binarysensor"
	"github.com/gonzalop/hago/internal/components/sensor"
	"github.com/gonzalop/hago/internal/components/tag"
	"github.com/gonzalop/hago/internal/components/zone"
	"github.com/gonzalop/hago/internal/configentries"
	"github.com/gonzalop/hago/internal/core"
	"github.com/gonzalop/hago/internal/entity"
	"github.com/gonzalop/hago/internal/pyval"
	"github.com/gonzalop/hago/internal/registry"
	"github.com/gonzalop/hago/internal/schema"
	"github.com/gonzalop/hago/internal/template"
)

var (
	webhookPlainSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required(attrWebhookType), schema.String),
		schema.F(schema.Optional(attrWebhookData), schema.Any(schema.Mapping, func(v any) (any, error) {
			if _, ok := v.(*pyval.List); ok {
				return v, nil
			}
			return nil, schema.Errorf("expected dict or list")
		})),
	).Validate

	webhookEncryptedSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required(attrWebhookType), schema.String),
		schema.F(schema.Required(attrWebhookEncrypted), schema.Literal(true)),
		schema.F(schema.Optional(attrWebhookEncryptedData), schema.String),
	).Validate

	webhookPayloadSchema = schema.Any(webhookPlainSchema, webhookEncryptedSchema)

	callServiceSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("domain"), schema.String),
		schema.F(schema.Required("service"), schema.String),
		schema.F(schema.Default("service_data", pyval.NewDict()), schema.Mapping),
	)

	fireEventSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("event_type"), schema.String),
		schema.F(schema.Default("event_data", pyval.NewDict()), schema.Mapping),
	)

	streamCameraSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("camera_entity_id"), schema.String),
	)

	renderTemplateItemSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("template"), schema.String),
		schema.F(schema.Default("variables", pyval.NewDict()), schema.Mapping),
	).Validate

	renderTemplateSchema = schema.StrKeyed(renderTemplateItemSchema)

	updateRegistrationSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Optional(attrAppData), appDataSchema),
		schema.F(schema.Required(attrAppVersion), schema.String),
		schema.F(schema.Required(attrDeviceName), schema.String),
		schema.F(schema.Required(attrManufacturer), schema.String),
		schema.F(schema.Required(attrModel), schema.String),
		schema.F(schema.Optional(attrOSVersion), schema.String),
	)

	sensorStateValueValidator = func(v any) (any, error) {
		switch v.(type) {
		case nil, bool, int64, int, float64, string:
			return v, nil
		default:
			return nil, schema.Errorf("expected bool, int, float, str, or null")
		}
	}

	sensorIconValidator = schema.Any(schema.Literal(nil), schema.Icon)

	entityCategoryValidator = schema.Any(schema.Literal(nil), schema.CoerceEnum("EntityCategory", "config", "diagnostic"))

	registerSensorSchema = schema.All(
		schema.NewDict(schema.PreventExtra,
			schema.F(schema.Default(attrSensorAttributes, pyval.NewDict()), schema.Mapping),
			schema.F(schema.Optional(attrSensorDeviceClass), schema.Any(
				schema.Literal(nil),
				binarysensor.DeviceClassesSchema,
				sensor.DeviceClassesSchema,
			)),
			schema.F(schema.Required(attrSensorName), schema.String),
			schema.F(schema.Required(attrSensorType), schema.InStr(attrSensorTypeBinary, attrSensorTypeSensor)),
			schema.F(schema.Required(attrSensorUniqueID), schema.String),
			schema.F(schema.Optional(attrSensorUOM), schema.Any(schema.Literal(nil), schema.String)),
			schema.F(schema.Default(attrSensorState, nil), sensorStateValueValidator),
			schema.F(schema.Optional(attrSensorEntityCategory), entityCategoryValidator),
			schema.F(schema.Default(attrSensorIcon, defaultSensorIcon), sensorIconValidator),
			schema.F(schema.Optional(attrSensorStateClass), schema.Any(schema.Literal(nil), sensor.StateClassesSchema)),
			schema.F(schema.Optional(attrSensorDisabled), schema.Bool),
		).Validate,
		func(v any) (any, error) {
			d, ok := v.(*pyval.Dict)
			if !ok {
				return nil, schema.Errorf("expected dict")
			}
			if _, hasSC := d.GetStr(attrSensorStateClass); hasSC && strField(d, attrSensorType) != attrSensorTypeSensor {
				return nil, schema.Errorf("state_class only allowed for sensors")
			}
			return d, nil
		},
	)

	updateSensorPartialSchema = schema.All(
		schema.EnsureList,
		schema.ListOf(schema.NewDict(schema.AllowExtra,
			schema.F(schema.Required(attrSensorType), schema.InStr(attrSensorTypeBinary, attrSensorTypeSensor)),
			schema.F(schema.Required(attrSensorUniqueID), schema.String),
		).Validate),
	)

	sensorFullSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Default(attrSensorAttributes, pyval.NewDict()), schema.Mapping),
		schema.F(schema.Default(attrSensorIcon, defaultSensorIcon), sensorIconValidator),
		schema.F(schema.Required(attrSensorState), sensorStateValueValidator),
		schema.F(schema.Required(attrSensorType), schema.InStr(attrSensorTypeBinary, attrSensorTypeSensor)),
		schema.F(schema.Required(attrSensorUniqueID), schema.String),
	)

	scanTagSchema = schema.NewDict(schema.PreventExtra,
		schema.F(schema.Required("tag_id"), schema.String),
	)
)

func writeJSON(w http.ResponseWriter, status int, v any) error {
	b, err := pyval.Orjson(v)
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, err = w.Write(b)
	return err
}

func emptyOkayResponse(w http.ResponseWriter, status int) error {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, err := w.Write([]byte("{}"))
	return err
}

func webhookErrorResponse(w http.ResponseWriter, code, message string, status int) error {
	return writeJSON(w, status, pyval.DictOf(
		"success", false,
		"error", pyval.DictOf("code", code, "message", message),
	))
}

func webhookResponse(w http.ResponseWriter, reg *pyval.Dict, status int, data any) error {
	if !reg.BoolOr(attrSupportsEncryption, false) {
		return writeJSON(w, status, data)
	}
	_, noLegacy := reg.GetStr(attrNoLegacyEncryption)
	encData, err := EncryptPayload(strField(reg, confSecret), !noLegacy, data)
	if err != nil {
		return err
	}
	return writeJSON(w, status, pyval.DictOf(
		attrWebhookEncrypted, true,
		attrWebhookEncryptedData, encData,
	))
}

func (m *MobileApp) handleWebhook(w http.ResponseWriter, r *http.Request, webhookID string) error {
	if m.isDeletedWebhook(webhookID) {
		w.WriteHeader(http.StatusGone)
		return nil
	}
	rt := m.runtimeForWebhook(webhookID)
	if rt == nil {
		w.WriteHeader(http.StatusNotFound)
		return nil
	}
	entry := rt.entry
	reg := entry.Data()
	deviceName := strField(reg, attrDeviceName)

	body, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		return emptyOkayResponse(w, http.StatusBadRequest)
	}
	raw, err := pyval.FromJSON(body)
	if err != nil {
		m.log.Warn("Received invalid JSON from mobile_app device", "device", deviceName)
		return emptyOkayResponse(w, http.StatusBadRequest)
	}
	reqDict, ok := raw.(*pyval.Dict)
	if !ok {
		return emptyOkayResponse(w, http.StatusBadRequest)
	}

	if strField(reg, confWebhook) != webhookID {
		w.WriteHeader(http.StatusGone)
		return nil
	}

	_, hasEncrypted := reqDict.GetStr(attrWebhookEncrypted)
	if !hasEncrypted && reg.BoolOr(attrSupportsEncryption, false) {
		m.log.Warn("Refusing to accept unencrypted webhook", "device", deviceName)
		return webhookErrorResponse(w, errEncryptionRequired, "Encryption required", http.StatusBadRequest)
	}

	validated, err := webhookPayloadSchema(reqDict)
	if err != nil {
		m.log.Error("Received invalid webhook payload", "device", deviceName, "err", err)
		return emptyOkayResponse(w, http.StatusOK)
	}
	validDict := validated.(*pyval.Dict)
	whType := strField(validDict, attrWebhookType)

	var payload any
	if _, enc := validDict.GetStr(attrWebhookEncrypted); enc {
		encData := strField(validDict, attrWebhookEncryptedData)
		secret := strField(reg, confSecret)
		decrypted, derr := DecryptPayload(secret, encData)
		if derr == nil {
			payload = decrypted
			if _, hasNoLegacy := reg.GetStr(attrNoLegacyEncryption); !hasNoLegacy {
				m.regMu.Lock()
				curReg := entry.Data()
				if _, hasNoLegacy := curReg.GetStr(attrNoLegacyEncryption); !hasNoLegacy {
					upd := curReg.Copy()
					_ = upd.Set(attrNoLegacyEncryption, true)
					_, _ = m.o.ConfigEntries.Update(entry, configentries.Update{Data: upd})
				}
				m.regMu.Unlock()
			}
		} else if _, hasNoLegacy := reg.GetStr(attrNoLegacyEncryption); !hasNoLegacy {
			decryptedLegacy, lerr := DecryptPayloadLegacy(secret, encData)
			if lerr != nil {
				m.log.Warn("Ignoring encrypted payload because unable to decrypt", "device", deviceName)
			} else {
				payload = decryptedLegacy
			}
		} else {
			m.log.Warn("Ignoring encrypted payload because unable to decrypt", "device", deviceName)
		}
	} else {
		if d, ok := validDict.GetStr(attrWebhookData); ok {
			payload = d
		} else {
			payload = pyval.NewDict()
		}
	}

	if payload == nil {
		return emptyOkayResponse(w, http.StatusOK)
	}

	switch whType {
	case "call_service":
		return m.whCallService(r.Context(), w, entry, payload)
	case "fire_event":
		return m.whFireEvent(w, entry, payload)
	case "stream_camera":
		return m.whStreamCamera(w, entry, payload)
	case "render_template":
		return m.whRenderTemplate(w, entry, payload)
	case "update_location":
		return m.whUpdateLocation(w, rt, payload)
	case "update_registration":
		return m.whUpdateRegistration(w, entry, payload)
	case "enable_encryption":
		return m.whEnableEncryption(w, entry)
	case "register_sensor":
		return m.whRegisterSensor(w, rt, entry, payload)
	case "update_sensor_states":
		return m.whUpdateSensorStates(w, rt, entry, payload)
	case "get_zones":
		return m.whGetZones(w, entry)
	case "get_config":
		return m.whGetConfig(w, rt, entry)
	case "scan_tag":
		return m.whScanTag(w, rt, payload)
	default:
		m.log.Error("Received invalid webhook command", "device", deviceName, "type", whType)
		return emptyOkayResponse(w, http.StatusOK)
	}
}

func (m *MobileApp) whCallService(ctx context.Context, w http.ResponseWriter, entry *configentries.Entry, payload any) error {
	val, err := callServiceSchema.Validate(payload)
	if err != nil {
		m.log.Error("Invalid call_service webhook payload", "err", err)
		return emptyOkayResponse(w, http.StatusOK)
	}
	d := val.(*pyval.Dict)
	sdVal, _ := d.GetStr("service_data")
	sd, _ := sdVal.(*pyval.Dict)
	_, err = m.o.Hass.Services.Call(
		ctx,
		strField(d, "domain"),
		strField(d, "service"),
		sd,
		core.CallOptions{Blocking: true, Context: registrationContext(entry.Data())},
	)
	if err != nil {
		m.log.Error("Error when calling service during mobile_app webhook", "device", strField(entry.Data(), attrDeviceName), "err", err)
		w.WriteHeader(http.StatusBadRequest)
		return nil
	}
	return emptyOkayResponse(w, http.StatusOK)
}

func (m *MobileApp) whFireEvent(w http.ResponseWriter, entry *configentries.Entry, payload any) error {
	val, err := fireEventSchema.Validate(payload)
	if err != nil {
		m.log.Error("Invalid fire_event webhook payload", "err", err)
		return emptyOkayResponse(w, http.StatusOK)
	}
	d := val.(*pyval.Dict)
	edVal, _ := d.GetStr("event_data")
	ed, _ := edVal.(*pyval.Dict)
	if err := m.o.Hass.Bus.Fire(strField(d, "event_type"), ed, core.OriginRemote, registrationContext(entry.Data())); err != nil {
		return err
	}
	return emptyOkayResponse(w, http.StatusOK)
}

func (m *MobileApp) whStreamCamera(w http.ResponseWriter, entry *configentries.Entry, payload any) error {
	val, err := streamCameraSchema.Validate(payload)
	if err != nil {
		m.log.Error("Invalid stream_camera webhook payload", "err", err)
		return emptyOkayResponse(w, http.StatusOK)
	}
	d := val.(*pyval.Dict)
	camID := strField(d, "camera_entity_id")
	st := m.o.Hass.States.Get(camID)
	if st == nil {
		return webhookResponse(w, entry.Data(), http.StatusBadRequest, pyval.DictOf("success", false))
	}
	// shortcut: stream/HLS component is deferred to go2rtc/Stage 11; hls_path is always null.
	return webhookResponse(w, entry.Data(), http.StatusOK, pyval.DictOf(
		"mjpeg_path", "/api/camera_proxy_stream/"+st.EntityID,
		"hls_path", nil,
	))
}

func (m *MobileApp) whRenderTemplate(w http.ResponseWriter, entry *configentries.Entry, payload any) error {
	val, err := renderTemplateSchema(payload)
	if err != nil {
		m.log.Error("Invalid render_template webhook payload", "err", err)
		return emptyOkayResponse(w, http.StatusOK)
	}
	d := val.(*pyval.Dict)
	resp := pyval.NewDict()
	for i := range d.Len() {
		k, itemRaw := d.At(i)
		key := pyval.Str(k)
		item, _ := itemRaw.(*pyval.Dict)
		tplSrc := strField(item, "template")
		var vars map[string]any
		if vdVal, ok := item.GetStr("variables"); ok {
			if vd, ok := vdVal.(*pyval.Dict); ok {
				vars = make(map[string]any, vd.Len())
				for j := range vd.Len() {
					vk, vv := vd.At(j)
					vars[pyval.Str(vk)] = vv
				}
			}
		}
		if m.o.Templates == nil {
			_ = resp.Set(key, pyval.DictOf("error", "template engine unavailable"))
			continue
		}
		rendered, _, rerr := m.o.Templates.RenderHA(tplSrc, vars, template.RenderOptions{ParseResult: true})
		if rerr != nil {
			_ = resp.Set(key, pyval.DictOf("error", rerr.Error()))
		} else {
			_ = resp.Set(key, rendered)
		}
	}
	return webhookResponse(w, entry.Data(), http.StatusOK, resp)
}

func (m *MobileApp) whUpdateLocation(w http.ResponseWriter, rt *entryRuntime, payload any) error {
	val, err := locationUpdateSchema(payload)
	if err != nil {
		m.log.Error("Invalid update_location webhook payload", "err", err)
		return emptyOkayResponse(w, http.StatusOK)
	}
	d := val.(*pyval.Dict)
	if tr := rt.getTracker(); tr != nil {
		tr.updateData(d)
	}
	return emptyOkayResponse(w, http.StatusOK)
}

func (m *MobileApp) whUpdateRegistration(w http.ResponseWriter, entry *configentries.Entry, payload any) error {
	val, err := updateRegistrationSchema.Validate(payload)
	if err != nil {
		m.log.Error("Invalid update_registration webhook payload", "err", err)
		return emptyOkayResponse(w, http.StatusOK)
	}
	upd := val.(*pyval.Dict)
	m.regMu.Lock()
	newReg := entry.Data().Copy()
	for i := range upd.Len() {
		k, v := upd.At(i)
		_ = newReg.Set(k, v)
	}
	if m.o.Registries != nil && m.o.Registries.Devices != nil {
		if info := deviceInfoFromRegistration(newReg); info != nil {
			_, _ = m.o.Registries.Devices.GetOrCreate(entry.EntryID, *info)
		}
	}
	_, _ = m.o.ConfigEntries.Update(entry, configentries.Update{Data: newReg})
	m.regMu.Unlock()
	if m.NotifyReload != nil {
		m.NotifyReload()
	}
	return webhookResponse(w, newReg, http.StatusOK, safeRegistration(newReg))
}

func (m *MobileApp) whEnableEncryption(w http.ResponseWriter, entry *configentries.Entry) error {
	m.regMu.Lock()
	reg := entry.Data()
	if reg.BoolOr(attrSupportsEncryption, false) {
		m.regMu.Unlock()
		m.log.Warn("Refusing to enable encryption because it is already enabled", "device", strField(reg, attrDeviceName))
		return webhookErrorResponse(w, errEncryptionAlreadyEnabled, "Encryption already enabled", http.StatusBadRequest)
	}
	secret, err := generateHexSecret()
	if err != nil {
		m.regMu.Unlock()
		return err
	}
	upd := reg.Copy()
	_ = upd.Set(attrSupportsEncryption, true)
	_ = upd.Set(confSecret, secret)
	_, _ = m.o.ConfigEntries.Update(entry, configentries.Update{Data: upd})
	m.regMu.Unlock()
	return writeJSON(w, http.StatusOK, pyval.DictOf(confSecret, secret))
}

func (m *MobileApp) whRegisterSensor(w http.ResponseWriter, rt *entryRuntime, entry *configentries.Entry, payload any) error {
	val, err := registerSensorSchema(payload)
	if err != nil {
		m.log.Error("Invalid register_sensor webhook payload", "err", err)
		return emptyOkayResponse(w, http.StatusOK)
	}
	data := val.(*pyval.Dict).Copy()
	entityType := strField(data, attrSensorType)
	uniqueID := strField(data, attrSensorUniqueID)
	reg := entry.Data()
	webhookID := strField(reg, confWebhook)
	deviceName := strField(reg, attrDeviceName)
	uniqueStoreKey := genSensorUniqueID(webhookID, uniqueID)

	_ = data.Set(confWebhook, webhookID)

	var existingID string
	if m.o.Registries != nil && m.o.Registries.Entities != nil {
		existingID = m.o.Registries.Entities.GetEntityID(entityType, Domain, uniqueStoreKey)
	}
	if existingID != "" {
		er := m.o.Registries.Entities
		if regEnt := er.Get(existingID); regEnt != nil {
			var u registry.EntityUpdate
			changed := false
			newName := deviceName + " " + strField(data, attrSensorName)
			if regEnt.OriginalName == nil || newName != *regEnt.OriginalName {
				u.OriginalName = registry.Set(&newName)
				changed = true
			}
			if dVal, hasDis := data.GetStr(attrSensorDisabled); hasDis {
				if shouldDis, ok := dVal.(bool); ok && shouldDis != regEnt.Disabled() {
					if shouldDis {
						dis := registry.EntityDisabledIntegration
						u.DisabledBy = registry.Set(&dis)
					} else {
						u.DisabledBy = registry.Set[*string](nil)
					}
					changed = true
				}
			}
			if v, ok := data.GetStr(attrSensorDeviceClass); ok {
				s := optStrVal(v)
				if !pyval.PtrEqual(regEnt.DeviceClass, s) {
					u.DeviceClass = registry.Set(s)
					changed = true
				}
			}
			if v, ok := data.GetStr(attrSensorUOM); ok {
				s := optStrVal(v)
				if !pyval.PtrEqual(regEnt.UnitOfMeasurement, s) {
					u.UnitOfMeasurement = registry.Set(s)
					changed = true
				}
			}
			if v, ok := data.GetStr(attrSensorEntityCategory); ok {
				s := optStrVal(v)
				if !pyval.PtrEqual(regEnt.EntityCategory, s) {
					u.EntityCategory = registry.Set(s)
					changed = true
				}
			}
			if v, ok := data.GetStr(attrSensorIcon); ok {
				s := optStrVal(v)
				if !pyval.PtrEqual(regEnt.OriginalIcon, s) {
					u.OriginalIcon = registry.Set(s)
					changed = true
				}
			}
			if changed {
				_, _ = er.UpdateEntity(existingID, u)
			}
		}
		m.updateSensorEntity(rt, entityType, uniqueStoreKey, data)
	} else {
		_ = data.Set(attrSensorUniqueID, uniqueStoreKey)
		_ = data.Set(attrSensorName, deviceName+" "+strField(data, attrSensorName))
		if p := rt.platform(entityType); p != nil {
			var ent entity.Entity
			if entityType == attrSensorTypeSensor {
				ent = newMobileSensor(m, rt, entry, data)
			} else {
				ent = newMobileBinarySensor(m, rt, entry, data)
			}
			_ = p.AddEntities(context.Background(), []entity.Entity{ent}, false, nil)
		}
	}
	return webhookResponse(w, entry.Data(), http.StatusCreated, pyval.DictOf("success", true))
}

func (m *MobileApp) whUpdateSensorStates(w http.ResponseWriter, rt *entryRuntime, entry *configentries.Entry, payload any) error {
	val, err := updateSensorPartialSchema(payload)
	if err != nil {
		m.log.Error("Invalid update_sensor_states webhook payload", "err", err)
		return emptyOkayResponse(w, http.StatusOK)
	}
	list := val.(*pyval.List)
	resp := pyval.NewDict()
	webhookID := strField(entry.Data(), confWebhook)
	var er *registry.EntityRegistry
	if m.o.Registries != nil {
		er = m.o.Registries.Entities
	}

	for _, item := range list.Items {
		rawSensor, _ := item.(*pyval.Dict)
		entityType := strField(rawSensor, attrSensorType)
		uniqueID := strField(rawSensor, attrSensorUniqueID)
		uniqueStoreKey := genSensorUniqueID(webhookID, uniqueID)

		var entityID string
		if er != nil {
			entityID = er.GetEntityID(entityType, Domain, uniqueStoreKey)
		}
		if entityID == "" {
			errMsg := entityType + " " + uniqueID + " is not registered"
			_ = resp.Set(uniqueID, pyval.DictOf(
				"success", false,
				"error", pyval.DictOf("code", errSensorNotRegistered, "message", errMsg),
			))
			continue
		}

		fullVal, ferr := sensorFullSchema.Validate(rawSensor)
		if ferr != nil {
			_ = resp.Set(uniqueID, pyval.DictOf(
				"success", false,
				"error", pyval.DictOf("code", errInvalidFormat, "message", ferr.Error()),
			))
			continue
		}
		validated := fullVal.(*pyval.Dict).Copy()
		_ = validated.Set(confWebhook, webhookID)

		m.updateSensorEntity(rt, entityType, uniqueStoreKey, validated)

		entryResp := pyval.DictOf("success", true)
		if regEnt := er.Get(entityID); regEnt != nil && regEnt.Disabled() {
			_ = entryResp.Set("is_disabled", true)
		}
		_ = resp.Set(uniqueID, entryResp)
	}

	return webhookResponse(w, entry.Data(), http.StatusOK, resp)
}

func (m *MobileApp) whGetZones(w http.ResponseWriter, entry *configentries.Entry) error {
	states := m.o.Hass.States.All(zone.Domain)
	sort.Slice(states, func(i, j int) bool { return states[i].EntityID < states[j].EntityID })
	out := pyval.NewList()
	for _, st := range states {
		out.Items = append(out.Items, st.AsDict())
	}
	return webhookResponse(w, entry.Data(), http.StatusOK, out)
}

func (m *MobileApp) whGetConfig(w http.ResponseWriter, rt *entryRuntime, entry *configentries.Entry) error {
	reg := entry.Data()
	cfgDict := m.o.Config.AsDict()

	var hassDeviceID string
	if rt.device != nil {
		hassDeviceID = rt.device.ID
	}
	themeColor := "#2980b9"
	if m.o.ThemeColor != nil {
		themeColor = m.o.ThemeColor()
	}

	var unitSystem, components, latitude, longitude, elevation, locationName, timeZone, version any
	if cfgDict != nil {
		latitude, _ = cfgDict.GetStr("latitude")
		longitude, _ = cfgDict.GetStr("longitude")
		elevation, _ = cfgDict.GetStr("elevation")
		unitSystem, _ = cfgDict.GetStr("unit_system")
		locationName, _ = cfgDict.GetStr("location_name")
		timeZone, _ = cfgDict.GetStr("time_zone")
		components, _ = cfgDict.GetStr("components")
		version, _ = cfgDict.GetStr("version")
	}

	webhookID := strField(reg, confWebhook)
	entitiesDict := pyval.NewDict()
	if m.o.Registries != nil && m.o.Registries.Entities != nil {
		for _, regEnt := range m.o.Registries.Entities.ForConfigEntry(entry.EntryID) {
			uid := regEnt.UniqueID
			if regEnt.Domain() == attrSensorTypeBinary || regEnt.Domain() == attrSensorTypeSensor {
				uid = extractSensorUniqueID(webhookID, uid)
			}
			_ = entitiesDict.Set(uid, pyval.DictOf("disabled", regEnt.Disabled()))
		}
	}

	resp := pyval.DictOf(
		"latitude", latitude,
		"longitude", longitude,
		"elevation", elevation,
		"hass_device_id", hassDeviceID,
		"instance_id", m.o.InstanceID,
		"unit_system", unitSystem,
		"location_name", locationName,
		"time_zone", timeZone,
		"components", components,
		"version", version,
		"theme_color", themeColor,
		"entities", entitiesDict,
	)
	return webhookResponse(w, reg, http.StatusOK, resp)
}

func (m *MobileApp) whScanTag(w http.ResponseWriter, rt *entryRuntime, payload any) error {
	val, err := scanTagSchema.Validate(payload)
	if err != nil {
		m.log.Error("Invalid scan_tag webhook payload", "err", err)
		return emptyOkayResponse(w, http.StatusOK)
	}
	d := val.(*pyval.Dict)
	var deviceID string
	if rt.device != nil {
		deviceID = rt.device.ID
	}
	if err := tag.ScanTag(m.o.Hass, strField(d, "tag_id"), deviceID); err != nil {
		return err
	}
	return emptyOkayResponse(w, http.StatusOK)
}
