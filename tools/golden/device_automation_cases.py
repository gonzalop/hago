"""Record real Home Assistant behavior for device_automation (Stage 5j).

Tests:
- WS device_automation/{trigger,condition,action}/{list,capabilities}
- Device trigger validation & attachment (with platform == "device" check)
- Device condition validation & evaluation (including with `for`)
- Device action validation & execution (recording service calls)
- Composite device ID resolution & metadata.secondary flags
"""

from __future__ import annotations

import asyncio
from datetime import UTC, datetime, timedelta
import json
import logging
import os
import sys
import tempfile
from types import SimpleNamespace
from typing import Any

sys.path.insert(0, ".")

import pytest_homeassistant.patch_time  # noqa: E402, F401

from freezegun import freeze_time  # noqa: E402
from pytest_homeassistant.common import (  # noqa: E402
    MockConfigEntry,
    async_fire_time_changed,
    async_test_home_assistant,
)

from homeassistant.components import device_automation
from homeassistant.components.device_automation import (
    action as device_action,
    trigger as device_trigger,
)
from homeassistant.components.websocket_api.connection import ActiveConnection
from homeassistant.core import Context, CoreState
from homeassistant.helpers import (
    condition as cond_util,
    config_validation as cv,
    device_registry as dr,
    entity_registry as er,
    frame,
    trigger as trig_util,
)
from homeassistant.helpers.entity_registry import RegistryEntryDisabler, RegistryEntryHider
from homeassistant.const import EntityCategory
from homeassistant.setup import async_setup_component
from homeassistant.util.json import json_loads

START = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)


def plain(v: Any) -> Any:
    if isinstance(v, dict):
        return {str(k): plain(x) for k, x in v.items()}
    if isinstance(v, (list, tuple, set)):
        return [plain(x) for x in v]
    if isinstance(v, timedelta):
        return {
            "days": v.days,
            "seconds": v.seconds,
            "microseconds": v.microseconds,
        }
    if hasattr(v, "as_dict"):
        return plain(v.as_dict())
    if hasattr(v, "isoformat"):
        return v.isoformat()
    if isinstance(v, (str, int, float, bool)) or v is None:
        return v
    return str(v)


def err_str(err: Exception) -> str:
    cls = type(err).__name__
    if cls in ("MultipleInvalid", "Invalid", "RequiredFieldInvalid"):
        return str(err)
    return f"{cls}: {err}"


async def settle() -> None:
    for _ in range(50):
        await asyncio.sleep(0)


async def setup_fixture(hass) -> tuple[dict[str, str], dict[str, str], list[dict[str, Any]]]:
    """Populate registries, states, and mock action services."""
    dev_reg = dr.async_get(hass)
    ent_reg = er.async_get(hass)

    entry = MockConfigEntry(domain="demo", title="Demo", entry_id="entry_demo")
    entry.add_to_hass(hass)
    entry2 = MockConfigEntry(domain="test_other", title="Other", entry_id="entry_other")
    entry2.add_to_hass(hass)

    dev_specs = [
        ("main", entry, "Main Device"),
        ("secondary", entry, "Secondary Device"),
        ("sensors", entry, "Sensors Device"),
    ]
    devs: dict[str, str] = {}
    for key, ce, name in dev_specs:
        d = dev_reg.async_get_or_create(
            config_entry_id=ce.entry_id,
            identifiers={("demo", key)},
            name=name,
        )
        devs[key] = d.id

    entity_defs = [
        # (domain, object_id, dev_key, state, attrs, extra_reg)
        ("switch", "s1", "main", "off", {}, {}),
        ("light", "l1", "main", "off", {"supported_color_modes": ["brightness"], "supported_features": 8}, {}),
        ("light", "l_onoff", "secondary", "off", {"supported_color_modes": ["onoff"], "supported_features": 0}, {"entity_category": EntityCategory.DIAGNOSTIC}),
        ("fan", "f1", "main", "off", {}, {}),
        ("button", "b1", "main", "unknown", {}, {}),
        ("update", "u1", "main", "off", {}, {"hidden_by": RegistryEntryHider.USER}),
        ("number", "n1", "main", "5", {}, {}),
        ("text", "t1", "main", "hi", {}, {}),
        ("water_heater", "wh1", "main", "off", {}, {}),
        ("lock", "lk1", "main", "unlocked", {"supported_features": 1}, {}),
        ("vacuum", "vac1", "main", "docked", {}, {}),
        ("select", "sel1", "main", "a", {"options": ["a", "b", "c"]}, {}),
        ("alarm_control_panel", "acp1", "main", "disarmed", {"supported_features": 15, "code_arm_required": True}, {}),
        ("climate", "cl1", "main", "off", {
            "hvac_modes": ["off", "heat", "cool"],
            "preset_modes": ["none", "eco"],
            "temperature_unit": "°C",
            "current_temperature": 20.5,
            "current_humidity": 45,
            "supported_features": 16,
        }, {}),
        ("cover", "cov1", "main", "closed", {"current_position": 0, "current_tilt_position": 50, "supported_features": 143}, {}),
        ("humidifier", "hum1", "main", "off", {"available_modes": ["normal", "boost"], "current_humidity": 40, "humidity": 50, "supported_features": 1}, {}),
        ("device_tracker", "dt1", "main", "not_home", {"latitude": 32.0, "longitude": -117.0}, {}),
        ("binary_sensor", "bs_door", "sensors", "off", {"device_class": "door"}, {}),
        ("binary_sensor", "bs_lock", "sensors", "off", {"device_class": "lock"}, {}),
        ("binary_sensor", "bs_none", "sensors", "off", {}, {}),
        ("sensor", "temp", "sensors", "21.5", {"device_class": "temperature", "unit_of_measurement": "°C", "state_class": "measurement"}, {}),
        ("sensor", "bat", "sensors", "80", {"device_class": "battery", "unit_of_measurement": "%"}, {}),
        ("sensor", "no_unit", "sensors", "ok", {"state_class": "measurement"}, {}),
        ("sensor", "plain_text", "sensors", "ok", {}, {}),
        ("switch", "disabled_sw", "secondary", "off", {}, {"disabled_by": RegistryEntryDisabler.USER}),
    ]

    ents: dict[str, str] = {}
    for domain, obj_id, dev_key, st, attrs, reg_kw in entity_defs:
        e = ent_reg.async_get_or_create(
            domain, "demo", f"{domain}_{obj_id}",
            suggested_object_id=obj_id,
            device_id=devs[dev_key],
            config_entry=entry,
            **reg_kw,
        )
        ents[e.entity_id] = e.id
        if reg_kw.get("disabled_by") is None:
            hass.states.async_set(e.entity_id, st, attrs)

    hass.states.async_set("zone.home", "0", {"friendly_name": "Home", "latitude": 32.87336, "longitude": -117.22743, "radius": 100})
    hass.states.async_set("zone.work", "0", {"friendly_name": "Work", "latitude": 33.0, "longitude": -117.0, "radius": 100})

    calls: list[dict[str, Any]] = []
    service_map = {
        "switch": ["turn_on", "turn_off", "toggle"],
        "light": ["turn_on", "turn_off", "toggle"],
        "fan": ["turn_on", "turn_off", "toggle"],
        "button": ["press"],
        "number": ["set_value"],
        "text": ["set_value"],
        "water_heater": ["turn_on", "turn_off"],
        "lock": ["lock", "unlock", "open"],
        "vacuum": ["start", "return_to_base"],
        "select": ["select_first", "select_last", "select_next", "select_previous", "select_option"],
        "alarm_control_panel": ["alarm_arm_away", "alarm_arm_home", "alarm_arm_night", "alarm_arm_vacation", "alarm_disarm", "alarm_trigger"],
        "climate": ["set_hvac_mode", "set_preset_mode"],
        "cover": ["open_cover", "close_cover", "stop_cover", "open_cover_tilt", "close_cover_tilt", "set_cover_position", "set_cover_tilt_position"],
        "humidifier": ["turn_on", "turn_off", "toggle", "set_humidity", "set_mode"],
    }
    for domain, svcs in service_map.items():
        for svc in svcs:
            async def _handler(call, _d=domain, _s=svc):
                calls.append({"domain": _d, "service": _s, "data": plain(dict(call.data))})
            hass.services.async_register(domain, svc, _handler)

    return devs, ents, calls


async def record_all() -> dict[str, Any]:
    with tempfile.TemporaryDirectory() as cfg, freeze_time(START) as frozen:
        with open(os.path.join(cfg, "configuration.yaml"), "w") as f:
            f.write("homeassistant:\n  name: Test\n")
        async with async_test_home_assistant(config_dir=cfg, initial_state=CoreState.not_running) as hass:
            frame.async_setup(hass)
            await async_setup_component(hass, "device_automation", {})
            await async_setup_component(hass, "zone", {})
            await hass.async_block_till_done()
            await hass.async_start()
            await hass.async_block_till_done()

            devs, ents, calls = await setup_fixture(hass)
            sent: list[dict[str, Any]] = []
            conn = ActiveConnection(
                logging.getLogger("golden.ws"), hass,
                lambda msg: sent.append(json_loads(msg) if isinstance(msg, (bytes, str)) else json_loads(json.dumps(msg, default=str))),
                SimpleNamespace(is_admin=True, id="u1", name="Admin"), None, None,
            )
            msg_id = [0]

            async def ws(msg: dict[str, Any]) -> dict[str, Any]:
                msg_id[0] += 1
                conn.async_handle({"id": msg_id[0], **msg})
                for _ in range(200):
                    await settle()
                    if any(m.get("id") == msg_id[0] and m.get("type") == "result" for m in sent):
                        break
                    await hass.async_add_executor_job(lambda: None)
                res = sent.pop(0)
                sent.clear()
                return res

            # 1. WS list commands
            ws_lists = {}
            for dev_key in ("main", "secondary", "sensors", "missing"):
                did = devs.get(dev_key, "missing_dev_id")
                ws_lists[dev_key] = {
                    kind: await ws({"type": f"device_automation/{kind}/list", "device_id": did})
                    for kind in ("trigger", "condition", "action")
                }

            # 2. WS capability commands
            ws_caps = []
            cap_queries = [
                ("switch_trig", "trigger", {"platform": "device", "domain": "switch", "device_id": devs["main"], "entity_id": ents["switch.s1"], "type": "turned_on"}),
                ("button_trig_no_caps", "trigger", {"trigger": "device", "domain": "button", "device_id": devs["main"], "entity_id": ents["button.b1"], "type": "pressed"}),
                ("sensor_trig_temp", "trigger", {"platform": "device", "domain": "sensor", "device_id": devs["sensors"], "entity_id": ents["sensor.temp"], "type": "temperature"}),
                ("sensor_trig_no_unit", "trigger", {"platform": "device", "domain": "sensor", "device_id": devs["sensors"], "entity_id": ents["sensor.no_unit"], "type": "value"}),
                ("climate_trig_hvac", "trigger", {"platform": "device", "domain": "climate", "device_id": devs["main"], "entity_id": ents["climate.cl1"], "type": "hvac_mode_changed"}),
                ("climate_trig_temp", "trigger", {"platform": "device", "domain": "climate", "device_id": devs["main"], "entity_id": ents["climate.cl1"], "type": "current_temperature_changed"}),
                ("climate_trig_hum", "trigger", {"platform": "device", "domain": "climate", "device_id": devs["main"], "entity_id": ents["climate.cl1"], "type": "current_humidity_changed"}),
                ("cover_trig_pos", "trigger", {"platform": "device", "domain": "cover", "device_id": devs["main"], "entity_id": ents["cover.cov1"], "type": "position"}),
                ("cover_trig_open", "trigger", {"platform": "device", "domain": "cover", "device_id": devs["main"], "entity_id": ents["cover.cov1"], "type": "opened"}),
                ("humidifier_trig", "trigger", {"platform": "device", "domain": "humidifier", "device_id": devs["main"], "entity_id": ents["humidifier.hum1"], "type": "target_humidity_changed"}),
                ("select_trig", "trigger", {"platform": "device", "domain": "select", "device_id": devs["main"], "entity_id": ents["select.sel1"], "type": "current_option_changed"}),
                ("dt_trig", "trigger", {"platform": "device", "domain": "device_tracker", "device_id": devs["main"], "entity_id": ents["device_tracker.dt1"], "type": "enters"}),
                ("sensor_cond_temp", "condition", {"condition": "device", "domain": "sensor", "device_id": devs["sensors"], "entity_id": ents["sensor.temp"], "type": "is_temperature"}),
                ("climate_cond_preset", "condition", {"condition": "device", "domain": "climate", "device_id": devs["main"], "entity_id": ents["climate.cl1"], "type": "is_preset_mode"}),
                ("cover_cond_pos", "condition", {"condition": "device", "domain": "cover", "device_id": devs["main"], "entity_id": ents["cover.cov1"], "type": "is_position"}),
                ("cover_cond_open", "condition", {"condition": "device", "domain": "cover", "device_id": devs["main"], "entity_id": ents["cover.cov1"], "type": "is_open"}),
                ("humidifier_cond_mode", "condition", {"condition": "device", "domain": "humidifier", "device_id": devs["main"], "entity_id": ents["humidifier.hum1"], "type": "is_mode"}),
                ("select_cond", "condition", {"condition": "device", "domain": "select", "device_id": devs["main"], "entity_id": ents["select.sel1"], "type": "selected_option"}),
                ("light_act_on", "action", {"domain": "light", "device_id": devs["main"], "entity_id": ents["light.l1"], "type": "turn_on"}),
                ("light_act_off", "action", {"domain": "light", "device_id": devs["main"], "entity_id": ents["light.l1"], "type": "turn_off"}),
                ("acp_act_arm", "action", {"domain": "alarm_control_panel", "device_id": devs["main"], "entity_id": ents["alarm_control_panel.acp1"], "type": "arm_away"}),
                ("acp_act_trig", "action", {"domain": "alarm_control_panel", "device_id": devs["main"], "entity_id": ents["alarm_control_panel.acp1"], "type": "trigger"}),
                ("number_act", "action", {"domain": "number", "device_id": devs["main"], "entity_id": ents["number.n1"], "type": "set_value"}),
                ("text_act", "action", {"domain": "text", "device_id": devs["main"], "entity_id": ents["text.t1"], "type": "set_value"}),
                ("select_act_next", "action", {"domain": "select", "device_id": devs["main"], "entity_id": ents["select.sel1"], "type": "select_next"}),
                ("select_act_opt", "action", {"domain": "select", "device_id": devs["main"], "entity_id": ents["select.sel1"], "type": "select_option"}),
                ("cover_act_pos", "action", {"domain": "cover", "device_id": devs["main"], "entity_id": ents["cover.cov1"], "type": "set_position"}),
                ("cover_act_open", "action", {"domain": "cover", "device_id": devs["main"], "entity_id": ents["cover.cov1"], "type": "open"}),
                ("unknown_domain", "action", {"domain": "nope", "device_id": devs["main"], "entity_id": ents["switch.s1"], "type": "turn_on"}),
            ]
            for name, kind, payload in cap_queries:
                ws_caps.append({
                    "name": name,
                    "kind": kind,
                    "payload": payload,
                    "response": await ws({"type": f"device_automation/{kind}/capabilities", kind: payload}),
                })

            # 3. Validation cases (trigger, condition, action)
            validation = []
            val_cases = [
                ("trig_valid_uuid_meta", "trigger", {"platform": "device", "domain": "switch", "device_id": devs["main"], "entity_id": ents["switch.s1"], "type": "turned_on", "metadata": {"secondary": False}}),
                ("trig_unknown_domain", "trigger", {"platform": "device", "domain": "nope", "device_id": devs["main"]}),
                ("trig_unsupported_domain", "trigger", {"platform": "device", "domain": "zone", "device_id": devs["main"]}),
                ("trig_unknown_device", "trigger", {"platform": "device", "domain": "switch", "device_id": "bad_dev"}),
                ("trig_unknown_entity", "trigger", {"platform": "device", "domain": "switch", "device_id": devs["main"], "entity_id": "bad_ent", "type": "turned_on"}),
                ("trig_empty_device", "trigger", {"platform": "device", "domain": "switch", "device_id": ""}),
                ("trig_sensor_missing_bounds", "trigger", {"platform": "device", "domain": "sensor", "device_id": devs["sensors"], "entity_id": ents["sensor.temp"], "type": "temperature"}),
                ("cond_valid", "condition", {"condition": "device", "domain": "lock", "device_id": devs["main"], "entity_id": ents["lock.lk1"], "type": "is_locked"}),
                ("cond_unknown_device", "condition", {"condition": "device", "domain": "switch", "device_id": "bad_dev", "entity_id": ents["switch.s1"], "type": "is_on"}),
                ("act_uuid_and_default", "action", {"device_id": devs["main"], "domain": "cover", "entity_id": ents["cover.cov1"], "type": "set_position"}),
                ("act_select_next_default", "action", {"device_id": devs["main"], "domain": "select", "entity_id": ents["select.sel1"], "type": "select_next"}),
                ("act_unknown_entity", "action", {"device_id": devs["main"], "domain": "switch", "entity_id": "bad_ent", "type": "turn_on"}),
            ]
            for name, kind, cfg_in in val_cases:
                rec = {"name": name, "kind": kind, "config": cfg_in}
                try:
                    if kind == "trigger":
                        v = cv.TRIGGER_SCHEMA([cfg_in])[0]
                        v = await device_trigger.async_validate_trigger_config(hass, v)
                    elif kind == "condition":
                        v = cv.CONDITION_SCHEMA(cfg_in)
                        v = await cond_util.async_validate_condition_config(hass, v)
                    else:
                        v = cv.DEVICE_ACTION_SCHEMA(cfg_in)
                        v = await device_action.async_validate_action_config(hass, v)
                    rec["value"] = plain(v)
                except Exception as err:  # noqa: BLE001
                    rec["error"] = err_str(err)
                validation.append(rec)

            # 4. Trigger runs
            fired: list[dict[str, Any]] = []
            trig_configs = [
                ("sw_on", {"platform": "device", "domain": "switch", "device_id": devs["main"], "entity_id": ents["switch.s1"], "type": "turned_on"}),
                ("sw_for", {"platform": "device", "domain": "switch", "device_id": devs["main"], "entity_id": ents["switch.s1"], "type": "turned_on", "for": {"seconds": 5}}),
                ("bs_door", {"platform": "device", "domain": "binary_sensor", "device_id": devs["sensors"], "entity_id": ents["binary_sensor.bs_door"], "type": "opened"}),
                ("sensor_above", {"platform": "device", "domain": "sensor", "device_id": devs["sensors"], "entity_id": ents["sensor.temp"], "type": "temperature", "above": 25}),
                ("button_press", {"platform": "device", "domain": "button", "device_id": devs["main"], "entity_id": ents["button.b1"], "type": "pressed"}),
                ("climate_hvac", {"platform": "device", "domain": "climate", "device_id": devs["main"], "entity_id": ents["climate.cl1"], "type": "hvac_mode_changed", "to": "heat"}),
                ("climate_temp", {"platform": "device", "domain": "climate", "device_id": devs["main"], "entity_id": ents["climate.cl1"], "type": "current_temperature_changed", "above": 22}),
                ("cover_pos", {"platform": "device", "domain": "cover", "device_id": devs["main"], "entity_id": ents["cover.cov1"], "type": "position", "above": 50}),
                ("dt_enter", {"platform": "device", "domain": "device_tracker", "device_id": devs["main"], "entity_id": ents["device_tracker.dt1"], "type": "enters", "zone": "zone.home"}),
                ("select_opt", {"platform": "device", "domain": "select", "device_id": devs["main"], "entity_id": ents["select.sel1"], "type": "current_option_changed", "from": "a", "to": "b"}),
            ]
            validated_trigs = []
            for name, tc in trig_configs:
                vt = cv.TRIGGER_SCHEMA([{"id": name, **tc}])[0]
                vt = await device_trigger.async_validate_trigger_config(hass, vt)
                validated_trigs.append(vt)

            async def _on_trig(run_vars, _ctx=None):
                t = run_vars.get("trigger", {})
                fired.append({"id": t.get("id"), "platform": t.get("platform"), "entity_id": t.get("entity_id"), "event": t.get("event")})

            unsub_trigs = await trig_util.async_initialize_triggers(
                hass, validated_trigs, _on_trig, "automation", "test", lambda _lvl, _msg: None
            )
            trigger_steps = [
                ("set", "switch.s1", "on", {}),
                ("advance", 6),
                ("set", "binary_sensor.bs_door", "on", {"device_class": "door"}),
                ("set", "sensor.temp", "26.0", {"device_class": "temperature", "unit_of_measurement": "°C", "state_class": "measurement"}),
                ("set", "button.b1", "2026-06-15T12:00:06+00:00", {}),
                ("set", "climate.cl1", "heat", {"hvac_modes": ["off", "heat", "cool"], "current_temperature": 23.0}),
                ("set", "cover.cov1", "open", {"current_position": 80, "current_tilt_position": 50, "supported_features": 143}),
                ("set", "device_tracker.dt1", "home", {"latitude": 32.87336, "longitude": -117.22743}),
                ("set", "select.sel1", "b", {"options": ["a", "b", "c"]}),
            ]
            trig_results = []
            for step in trigger_steps:
                fired.clear()
                if step[0] == "set":
                    hass.states.async_set(step[1], step[2], step[3])
                else:
                    frozen.tick(timedelta(seconds=step[1]))
                    async_fire_time_changed(hass)
                await hass.async_block_till_done()
                trig_results.append({"step": list(step), "fired": list(fired)})
            if unsub_trigs:
                unsub_trigs()

            # 5. Condition evaluations
            cond_cases = [
                ("sw_on_for", {"condition": "device", "domain": "switch", "device_id": devs["main"], "entity_id": ents["switch.s1"], "type": "is_on", "for": {"seconds": 3}}),
                ("fan_off", {"condition": "device", "domain": "fan", "device_id": devs["main"], "entity_id": ents["fan.f1"], "type": "is_off"}),
                ("lock_unlocked", {"condition": "device", "domain": "lock", "device_id": devs["main"], "entity_id": ents["lock.lk1"], "type": "is_unlocked"}),
                ("vac_docked", {"condition": "device", "domain": "vacuum", "device_id": devs["main"], "entity_id": ents["vacuum.vac1"], "type": "is_docked"}),
                ("acp_disarmed", {"condition": "device", "domain": "alarm_control_panel", "device_id": devs["main"], "entity_id": ents["alarm_control_panel.acp1"], "type": "is_disarmed"}),
                ("bs_door_open", {"condition": "device", "domain": "binary_sensor", "device_id": devs["sensors"], "entity_id": ents["binary_sensor.bs_door"], "type": "is_open"}),
                ("sensor_above", {"condition": "device", "domain": "sensor", "device_id": devs["sensors"], "entity_id": ents["sensor.temp"], "type": "is_temperature", "above": 25}),
                ("climate_hvac", {"condition": "device", "domain": "climate", "device_id": devs["main"], "entity_id": ents["climate.cl1"], "type": "is_hvac_mode", "hvac_mode": "heat"}),
                ("cover_pos", {"condition": "device", "domain": "cover", "device_id": devs["main"], "entity_id": ents["cover.cov1"], "type": "is_position", "above": 70}),
                ("humidifier_mode", {"condition": "device", "domain": "humidifier", "device_id": devs["main"], "entity_id": ents["humidifier.hum1"], "type": "is_mode", "mode": "normal"}),
                ("select_b", {"condition": "device", "domain": "select", "device_id": devs["main"], "entity_id": ents["select.sel1"], "type": "selected_option", "option": "b"}),
                ("dt_home", {"condition": "device", "domain": "device_tracker", "device_id": devs["main"], "entity_id": ents["device_tracker.dt1"], "type": "is_home"}),
            ]
            # Set humidifier mode attr on state
            hass.states.async_set("humidifier.hum1", "off", {"available_modes": ["normal", "boost"], "mode": "normal", "supported_features": 1})
            cond_results = []
            for name, cc in cond_cases:
                vc = await cond_util.async_validate_condition_config(hass, cv.CONDITION_SCHEMA(cc))
                chk = await cond_util.async_from_config(hass, vc)
                cond_results.append({"name": name, "config": cc, "result": chk(hass, {})})

            # 6. Action calls
            action_cases = [
                {"device_id": devs["main"], "domain": "switch", "entity_id": ents["switch.s1"], "type": "turn_on"},
                {"device_id": devs["main"], "domain": "light", "entity_id": ents["light.l1"], "type": "turn_on", "brightness_pct": 50},
                {"device_id": devs["main"], "domain": "light", "entity_id": ents["light.l1"], "type": "brightness_increase"},
                {"device_id": devs["main"], "domain": "light", "entity_id": ents["light.l1"], "type": "flash"},
                {"device_id": devs["main"], "domain": "fan", "entity_id": ents["fan.f1"], "type": "toggle"},
                {"device_id": devs["main"], "domain": "button", "entity_id": ents["button.b1"], "type": "press"},
                {"device_id": devs["main"], "domain": "number", "entity_id": ents["number.n1"], "type": "set_value", "value": 42},
                {"device_id": devs["main"], "domain": "text", "entity_id": ents["text.t1"], "type": "set_value", "value": "world"},
                {"device_id": devs["main"], "domain": "water_heater", "entity_id": ents["water_heater.wh1"], "type": "turn_on"},
                {"device_id": devs["main"], "domain": "lock", "entity_id": ents["lock.lk1"], "type": "open"},
                {"device_id": devs["main"], "domain": "vacuum", "entity_id": ents["vacuum.vac1"], "type": "clean"},
                {"device_id": devs["main"], "domain": "select", "entity_id": ents["select.sel1"], "type": "select_next"},
                {"device_id": devs["main"], "domain": "select", "entity_id": ents["select.sel1"], "type": "select_option", "option": "c"},
                {"device_id": devs["main"], "domain": "alarm_control_panel", "entity_id": ents["alarm_control_panel.acp1"], "type": "arm_away", "code": "1234"},
                {"device_id": devs["main"], "domain": "climate", "entity_id": ents["climate.cl1"], "type": "set_hvac_mode", "hvac_mode": "cool"},
                {"device_id": devs["main"], "domain": "cover", "entity_id": ents["cover.cov1"], "type": "set_position"},
                {"device_id": devs["main"], "domain": "humidifier", "entity_id": ents["humidifier.hum1"], "type": "set_humidity", "humidity": 55},
                {"device_id": devs["main"], "domain": "humidifier", "entity_id": ents["humidifier.hum1"], "type": "set_mode", "mode": "boost"},
            ]
            calls.clear()
            for ac in action_cases:
                va = await device_action.async_validate_action_config(hass, cv.DEVICE_ACTION_SCHEMA(ac))
                await device_action.async_call_action_from_config(hass, va, {}, Context())
            await hass.async_block_till_done()

            await hass.async_stop(force=True)
            return {
                "devices": devs,
                "entities": ents,
                "ws_lists": ws_lists,
                "ws_caps": ws_caps,
                "validation": validation,
                "triggers": trig_configs,
                "trigger_steps": trig_results,
                "conditions": cond_results,
                "actions": action_cases,
                "action_calls": list(calls),
            }


def main() -> None:
    out = asyncio.run(record_all())
    with open(sys.argv[1], "w") as f:
        json.dump(out, f, indent=1, ensure_ascii=False)
        f.write("\n")


if __name__ == "__main__":
    main()
