"""Record MQTT discovery and entity platform goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/mqtt_cases.py <out.json>

The real mqtt integration runs on a config dir with mqtt: YAML items and a
seeded mqtt config entry. The client never reaches a broker: async_connect
marks it connected, the broker subscriptions are not sent and publishing
records the message. Each step fires a message as the broker would deliver
it (async_fire_mqtt_message), removes a registry entity, removes a device
the way config/device_registry/remove does, changes the connection state
calls mqtt.reload (after rewriting configuration.yaml) or calls an entity
service; it then records the states of the PLATFORMS,
the mqtt entity and device registry entries (ids as {idN}), the published
messages, the mqtt issues and the mqtt log records at INFO and above.
internal/bootstrap's TestMQTTGolden replays them on a fake broker.
"""

import asyncio
import json
import logging
import os
import re
import sys
import tempfile
import types
from typing import Any

sys.path.insert(0, ".")
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import pytest_homeassistant.patch_time  # noqa: E402, F401
from pytest_homeassistant.common import async_fire_mqtt_message  # noqa: E402

from homeassistant import bootstrap, config as conf_util, config_entries, loader  # noqa: E402
# Imported before the log capture: img_util logs whether libturbojpeg loads.
from homeassistant.components import camera, image as ha_image  # noqa: E402
from homeassistant.components.mqtt import client as mqtt_client  # noqa: E402
from homeassistant.components.mqtt.const import MQTT_CONNECTION_STATE  # noqa: E402
from homeassistant.core import HomeAssistant  # noqa: E402
from homeassistant.helpers import (  # noqa: E402
    device_registry as dr,
    entity_registry as er,
    issue_registry as ir,
    translation,
)
from homeassistant.helpers.dispatcher import async_dispatcher_send  # noqa: E402
from homeassistant.core import callback  # noqa: E402
from homeassistant.helpers import config_validation as cv, trigger  # noqa: E402
from homeassistant.util.yaml import parse_yaml  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402
from onboarding_transcript import english_translations  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
FIXTURES = os.path.join(HERE, "..", "..", "testdata", "golden", "mqtt")
PUBLISHED: list[list[Any]] = []
TRIGGER_CALLS: list[Any] = []
TRIGGER_LOGS: list[str] = []
REMOVES: dict[str, Any] = {}
PLATFORMS = ("alarm_control_panel", "binary_sensor", "button", "camera", "climate", "cover", "date", "datetime", "device_tracker", "event", "fan", "humidifier", "image", "lawn_mower", "light", "lock", "notify", "number", "scene", "select", "sensor", "siren", "switch", "text", "time", "update", "vacuum", "valve", "water_heater")


async def fake_connect(self, client_available):
    self.connected = True
    if not client_available.done():
        client_available.set_result(True)
    async_dispatcher_send(self.hass, MQTT_CONNECTION_STATE, True)


async def fake_publish(self, topic, payload, qos, retain, *, message_expiry_interval=None):
    if payload is None:
        payload = ""
    elif isinstance(payload, bytes):
        payload = payload.decode()
    PUBLISHED.append([topic, payload, qos, retain])


async def fake_disconnect(self, disconnect_paho_client=False):
    self.connected = False


async def noop(self, *args, **kwargs):
    return None


class Capture(logging.Handler):
    def __init__(self):
        super().__init__(logging.INFO)
        self.records = []

    def emit(self, record):
        if record.name.startswith("homeassistant.components.mqtt"):
            # A logged exception keeps its message, not the traceback
            # (it holds local paths).
            msg = record.getMessage().split("\nTraceback (most recent call last):", 1)[0]
            self.records.append([record.levelname, record.name, msg])


ID = re.compile(r"[0-9A-HJKMNP-TV-Z]{26}|[0-9a-f]{32}")
CONFIG_DIR = [""]


def normalize(v, ids):
    if isinstance(v, str):
        if CONFIG_DIR[0]:
            v = v.replace(CONFIG_DIR[0], "{config_dir}")
        return ID.sub(lambda m: ids.setdefault(m.group(0), "{id%d}" % len(ids)), v)
    if isinstance(v, list | tuple):
        return [normalize(x, ids) for x in v]
    if isinstance(v, dict):
        return {k: normalize(x, ids) for k, x in v.items()}
    return v


def plain(v):
    return json.loads(json.dumps(v, default=str))


def records(hass, entry_id):
    states = []
    for s in sorted(hass.states.async_all(PLATFORMS), key=lambda s: s.entity_id):
        state = s.state
        if s.domain == "button" and state not in ("unknown", "unavailable"):
            state = "{pressed}"  # the press time
        if s.domain == "scene" and state not in ("unknown", "unavailable"):
            state = "{activated}"  # the activation time
        if s.domain == "event" and state not in ("unknown", "unavailable"):
            state = "{triggered}"  # the event time
        if s.domain == "notify" and state not in ("unknown", "unavailable"):
            state = "{notified}"  # the notification time
        if s.domain == "image" and state not in ("unknown", "unavailable"):
            state = "{updated}"  # image_last_updated
        attrs = plain(dict(s.attributes))
        if s.domain in ("camera", "image"):
            # The random access token.
            if "access_token" in attrs:
                attrs["access_token"] = "{token}"
            if "entity_picture" in attrs:
                attrs["entity_picture"] = re.sub(r"token=\w+", "token={token}", attrs["entity_picture"])
        states.append([s.entity_id, state, attrs])
    ents = []
    for e in sorted(er.async_get(hass).entities.values(), key=lambda e: e.entity_id):
        if e.platform != "mqtt":
            continue
        ents.append({"entity_id": e.entity_id, "unique_id": e.unique_id, "device_id": e.device_id,
                     "disabled_by": e.disabled_by, "hidden_by": e.hidden_by, "original_name": e.original_name,
                     "has_entity_name": e.has_entity_name, "entity_category": e.entity_category,
                     "original_icon": e.original_icon, "original_device_class": e.original_device_class,
                     "capabilities": e.capabilities})
    devs = []
    for d in sorted(dr.async_entries_for_config_entry(dr.async_get(hass), entry_id), key=lambda d: sorted(d.identifiers)):
        if d.config_entry_id != entry_id:
            continue
        devs.append({"id": d.id, "identifiers": sorted(list(i) for i in d.identifiers),
                     "connections": sorted(list(c) for c in d.connections), "name": d.name,
                     "manufacturer": d.manufacturer, "model": d.model, "model_id": d.model_id,
                     "sw_version": d.sw_version, "hw_version": d.hw_version, "serial_number": d.serial_number,
                     "configuration_url": d.configuration_url, "via_device_id": d.via_device_id})
    issues = sorted([i.issue_id, i.translation_key, i.issue_domain, i.severity and str(i.severity),
                     i.translation_placeholders]
                    for i in ir.async_get(hass).issues.values() if i.domain == "mqtt")
    return {"states": plain(states), "entities": plain(ents), "devices": plain(devs), "issues": plain(issues)}


async def run(steps):
    mqtt_client.MQTT.async_connect = fake_connect
    mqtt_client.MQTT.async_publish = fake_publish
    mqtt_client.MQTT.async_disconnect = fake_disconnect
    mqtt_client.MQTT._async_perform_subscriptions = noop
    mqtt_client.MQTT._async_perform_unsubscribes = noop
    with tempfile.TemporaryDirectory() as tmp:
        CONFIG_DIR[0] = tmp
        os.makedirs(os.path.join(tmp, ".storage"))
        for name in ("configuration.yaml",):
            with open(os.path.join(FIXTURES, name), encoding="utf-8") as src, \
                    open(os.path.join(tmp, name), "w", encoding="utf-8") as dst:
                dst.write(src.read())
        with open(os.path.join(FIXTURES, "core.config_entries"), encoding="utf-8") as src, \
                open(os.path.join(tmp, ".storage", "core.config_entries"), "w", encoding="utf-8") as dst:
            dst.write(src.read())
        hass = HomeAssistant(tmp)
        hass.config.skip_pip = True
        await hass.config.async_set_time_zone("UTC")
        loader.async_setup(hass)
        hass.config_entries = config_entries.ConfigEntries(hass, {})
        if not await bootstrap.async_load_base_functionality(hass):
            raise RuntimeError("base functionality failed")
        await hass.config_entries.async_initialize()
        # A real instance always has the homeassistant integration and its
        # exception messages (ServiceNotSupported, ...); only components
        # in hass.config.components get their messages.
        hass.config.components.add("homeassistant")
        await translation.async_load_integrations(hass, {"homeassistant"})
        capture = Capture()
        logging.getLogger().addHandler(capture)
        logging.getLogger().setLevel(logging.INFO)
        # mqtt's dependencies: the bare instance has no http server (camera
        # registers views on it).
        hass.config.components.update({"http", "file_upload"})
        hass.http = types.SimpleNamespace(register_view=lambda view: None)
        config = await conf_util.async_hass_config_yaml(hass)
        if not await async_setup_component(hass, "mqtt", config):
            raise RuntimeError("mqtt setup failed")
        await hass.async_start()
        await hass.async_block_till_done(wait_background_tasks=True)
        entry = hass.config_entries.async_entries("mqtt")[0]
        ids: dict[str, str] = {}
        PUBLISHED.clear()
        out = [{"step": {"op": "start"}, **normalize(records(hass, entry.entry_id), ids),
                "published": list(PUBLISHED), "logs": normalize(capture.records, ids)}]
        PUBLISHED.clear()
        capture.records.clear()
        for step in steps:
            op = step["op"]
            rec: dict[str, Any] = {}
            try:
                if op == "fire":
                    async_fire_mqtt_message(hass, step["topic"], step["payload"], step.get("qos", 0),
                                            step.get("retain", False))
                elif op == "remove_entity":
                    er.async_get(hass).async_remove(step["entity_id"])
                elif op == "remove_device":
                    reg = dr.async_get(hass)
                    dev = reg.async_get_device_by_identifier(("mqtt", step["identifier"]), entry.entry_id)
                    from homeassistant.components.mqtt import async_remove_config_entry_device  # noqa: PLC0415
                    if await async_remove_config_entry_device(hass, entry, dev) and reg.async_get(dev.id):
                        reg.async_remove_device(dev.id)
                elif op == "connection":
                    hass.data["mqtt"].client.connected = step["connected"]
                    async_dispatcher_send(hass, MQTT_CONNECTION_STATE, step["connected"])
                elif op == "yaml":
                    with open(os.path.join(FIXTURES, step["file"]), encoding="utf-8") as src, \
                            open(os.path.join(CONFIG_DIR[0], "configuration.yaml"), "w", encoding="utf-8") as dst:
                        dst.write(src.read())
                elif op == "reload":
                    await hass.services.async_call("mqtt", "reload", {}, blocking=True)
                elif op == "image":
                    if step["entity_id"].startswith("image."):
                        img = await ha_image.async_get_image(hass, step["entity_id"])
                    else:
                        img = await camera.async_get_image(hass, step["entity_id"])
                    rec["image"] = [img.content_type, img.content.decode("latin-1")]
                elif op == "call":
                    await hass.services.async_call(step["domain"], step["service"], step["data"], blocking=True)
                elif op == "trigger":
                    validated = await trigger.async_validate_trigger_config(
                        hass, cv.TRIGGER_SCHEMA(parse_yaml(step["yaml"])))

                    @callback
                    def action(run_variables, context=None):
                        TRIGGER_CALLS.append(run_variables)

                    def log_cb(level, msg, **kwargs):
                        TRIGGER_LOGS.append(f"{logging.getLevelName(level)} {msg}")

                    REMOVES[step["name"]] = await trigger.async_initialize_triggers(
                        hass, validated, action, "test", "Test Name", log_cb, variables=step["variables"])
                elif op == "untrigger":
                    REMOVES.pop(step["name"])()
                else:
                    raise ValueError(op)
            except Exception as err:  # noqa: BLE001
                rec["result"] = f"{type(err).__name__}: {err}"
            await hass.async_block_till_done(wait_background_tasks=True)
            rec.update(records(hass, entry.entry_id))
            rec["published"] = list(PUBLISHED)
            rec["logs"] = list(capture.records)
            if TRIGGER_CALLS or TRIGGER_LOGS:
                rec["triggers"] = plain({"calls": TRIGGER_CALLS, "logs": TRIGGER_LOGS})
            PUBLISHED.clear()
            capture.records.clear()
            TRIGGER_CALLS.clear()
            TRIGGER_LOGS.clear()
            out.append({"step": step, **normalize(rec, ids)})
        logging.getLogger().removeHandler(capture)
        await hass.async_stop(force=True)
    return out


def disc(component, object_id, payload, node=None):
    topic = f"homeassistant/{component}/{node + '/' if node else ''}{object_id}/config"
    return {"op": "fire", "topic": topic, "payload": payload if isinstance(payload, str) else json.dumps(payload)}


def call(domain, service, entity_id, **data):
    return {"op": "call", "domain": domain, "service": service, "data": {"entity_id": entity_id, **data}}


def image(entity_id):
    return {"op": "image", "entity_id": entity_id}


def trig(name, yaml, variables=None):
    return {"op": "trigger", "name": name, "yaml": yaml, "variables": variables}


def fire(topic, payload, retain=False):
    return {"op": "fire", "topic": topic, "payload": payload, "retain": retain}


DEV1 = {"ids": ["dev1"], "name": "Device 1", "mf": "Acme", "mdl": "M1", "sw": "1.0"}
TEMP = {"~": "dev1", "name": "Temp", "stat_t": "~/state", "unit_of_meas": "°C", "dev_cla": "temperature",
        "stat_cla": "measurement", "uniq_id": "dev1_temp", "dev": DEV1, "json_attr_t": "~/attrs",
        "avty_t": "~/avail", "o": {"name": "test-app", "sw": "0.1", "url": "https://example.com"}}
DEV2 = {"dev": {"ids": "dev2", "name": "Device 2", "via_device": "dev1", "cns": [["mac", "AA:BB:CC:DD:EE:FF"]]},
        "o": {"name": "test-app"},
        "cmps": {"motion": {"p": "binary_sensor", "uniq_id": "dev2_motion", "dev_cla": "motion", "stat_t": "dev2/motion"},
                 "lux": {"p": "sensor", "uniq_id": "dev2_lux", "stat_t": "dev2/lux", "unit_of_meas": "lx",
                         "dev_cla": "illuminance", "val_tpl": "{{ value | float * 2 }}"}},
        "avty": [{"t": "dev2/a1"}, {"t": "dev2/a2", "pl_avail": "up", "pl_not_avail": "down"}],
        "avty_mode": "all", "qos": 1}

STEPS = [
    fire("yaml/temp", '{"t": 21.5}'),
    fire("yaml/temp", "not json"),
    fire("yaml/door", "open"),
    fire("yaml/door/avail", "online"),
    fire("yaml/door", "closed"),
    fire("yaml/door", "ajar"),
    disc("sensor", "temp", TEMP, node="node1"),
    fire("dev1/avail", "online"),
    fire("dev1/state", "22"),
    fire("dev1/attrs", '{"a": 1, "friendly_name": "x", "nested": {"b": [1, 2]}}'),
    fire("dev1/attrs", "[1, 2]"),
    fire("dev1/attrs", "{oops"),
    disc("device", "dev2", DEV2),
    fire("dev2/motion", "ON"),
    fire("dev2/a1", "online"),
    fire("dev2/a2", "up"),
    fire("dev2/lux", "10"),
    fire("dev2/lux", "abc"),
    fire("dev2/a2", "down"),
    disc("sensor", "temp", {**TEMP, "name": "Temperature", "unit_of_meas": "°F"}, node="node1"),
    disc("sensor", "temp", {**TEMP, "name": "Temperature", "unit_of_meas": "°F"}, node="node1"),
    disc("sensor", "bad", {"name": "x"}),
    {"op": "fire", "topic": "homeassistant/sensor/bad!/config", "payload": "{}"},
    disc("sensor", "broken", "{not json"),
    disc("sensor", "ts", {"stat_t": "ts", "dev_cla": "timestamp", "uniq_id": "ts1", "name": "TS"}),
    fire("ts", "2026-01-01T00:00:00+00:00"),
    fire("ts", "garbage"),
    disc("sensor", "mode", {"stat_t": "mode", "dev_cla": "enum", "ops": ["a", "b"], "uniq_id": "mode1", "name": "Mode",
                            "ic": "mdi:tune", "ent_cat": "diagnostic"}),
    fire("mode", "b"),
    fire("mode", "c"),
    disc("binary_sensor", "plain", {"stat_t": "plain", "default_entity_id": "binary_sensor.custom_plain",
                                    "pl_on": "1", "pl_off": "0", "val_tpl": "{{ value_json.v }}"}),
    fire("plain", '{"v": "1"}'),
    fire("plain", '{"v": ""}'),
    fire("plain", '{"v": "None"}'),
    {"op": "connection", "connected": False},
    {"op": "connection", "connected": True},
    disc("device", "dev2", {**DEV2, "cmps": {"motion": DEV2["cmps"]["motion"], "lux": {"p": "sensor"}}}),
    {"op": "remove_entity", "entity_id": "sensor.ts"},
    disc("sensor", "temp", "", node="node1"),
    {"op": "remove_device", "identifier": "dev2"},
    disc("device", "dev3", {"dev": {"ids": "dev3", "name": "Device 3"}, "o": {"name": "test-app"},
                            "cmps": {"t": {"p": "sensor", "uniq_id": "dev3_t", "stat_t": "dev3/t"}}}),
    fire("dev3/t", "5"),
    disc("device", "dev3", ""),
    disc("device", "dev4", {"dev": {"ids": "dev4"}, "o": {"name": "test-app"}, "cmps": {"x": {"p": "sensor"}}}),
    disc("device", "dev5", {"dev": {"ids": "dev5"}, "cmps": {"x": {"p": "sensor", "uniq_id": "x", "stat_t": "x"}}}),
    {"op": "reload"},
    {"op": "yaml", "file": "configuration_reload.yaml"},
    {"op": "reload"},
    fire("yaml/new", "7"),
    # Command platforms.
    disc("switch", "plug", {"cmd_t": "plug/set", "uniq_id": "plug1", "name": "Plug", "dev_cla": "outlet"}),
    call("switch", "turn_on", "switch.plug"),
    call("switch", "toggle", "switch.plug"),
    disc("switch", "lamp", {"cmd_t": "lamp/set", "stat_t": "lamp", "stat_on": "1", "stat_off": "0", "qos": 1,
                            "ret": True, "cmd_tpl": "{{ {'v': value, 'id': entity_id} | tojson }}",
                            "uniq_id": "lamp1", "name": "Lamp"}),
    call("switch", "turn_on", "switch.lamp"),
    fire("lamp", "1"),
    fire("lamp", "ON"),
    fire("lamp", "None"),
    call("switch", "turn_off", "switch.lamp"),
    disc("switch", "raw", {"cmd_t": "raw/set", "e": "", "uniq_id": "raw1", "name": "Raw"}),
    call("switch", "turn_on", "switch.raw"),
    disc("switch", "bin", {"cmd_t": "bin/set", "cmd_tpl": "b'\\x41\\x42'", "uniq_id": "bin1", "name": "Bin"}),
    call("switch", "turn_on", "switch.bin"),
    disc("button", "bell", {"cmd_t": "bell", "pl_prs": "ring", "uniq_id": "bell1", "name": "Bell", "dev_cla": "restart"}),
    call("button", "press", "button.bell"),
    disc("button", "oops", {"cmd_t": "oops", "cmd_tpl": "{{ 1 / 0 }}", "uniq_id": "oops1", "name": "Oops"}),
    call("button", "press", "button.oops"),
    disc("number", "lvl", {"cmd_t": "lvl/set", "stat_t": "lvl", "min": 0, "max": 10, "step": 0.5, "uniq_id": "lvl1",
                           "name": "Level", "unit_of_meas": "%", "mode": "slider", "ent_cat": "config"}),
    call("number", "set_value", "number.level", value=3),
    call("number", "set_value", "number.level", value=2.5),
    call("number", "set_value", "number.level", value=11),
    fire("lvl", "7"),
    fire("lvl", "2.5"),
    fire("lvl", "11"),
    fire("lvl", "abc"),
    fire("lvl", " "),
    fire("lvl", "None"),
    disc("number", "opt", {"cmd_t": "nopt/set", "uniq_id": "nopt1", "name": "Num opt", "cmd_tpl": "{{ value * 2 }}"}),
    call("number", "set_value", "number.num_opt", value=4),
    # One abbreviated key: HA replaces them in set order (string hashes).
    disc("number", "bad", {"command_topic": "nbad", "min": 200}),
    disc("select", "sel", {"cmd_t": "sel/set", "stat_t": "sel", "ops": ["eco", "comfort"], "uniq_id": "sel1",
                           "name": "Preset"}),
    fire("sel", "eco"),
    fire("sel", "bogus"),
    call("select", "select_option", "select.preset", option="comfort"),
    fire("sel", "none"),
    disc("select", "sopt", {"cmd_t": "sopt/set", "opt": True, "ops": ["a", "b"], "uniq_id": "sopt1",
                            "name": "Sel opt", "e": "latin-1"}),
    call("select", "select_option", "select.sel_opt", option="b"),
    disc("select", "sopt", {"cmd_t": "sopt/set", "opt": True, "ops": ["a", "b", "c"], "uniq_id": "sopt1",
                            "name": "Sel opt", "e": "latin-1"}),
    disc("switch", "plug", ""),
    # Cover with state, position and tilt topics (not optimistic).
    disc("cover", "blind", {"command_topic": "blind/set", "state_topic": "blind", "position_topic": "blind/pos",
                            "set_position_topic": "blind/pos/set", "tilt_command_topic": "blind/tilt/set",
                            "tilt_status_topic": "blind/tilt", "tilt_min": 0, "tilt_max": 180,
                            "unique_id": "blind1", "name": "Blind", "device_class": "blind"}),
    fire("blind", "open"),
    fire("blind", "closing"),
    fire("blind", "stopped"),
    fire("blind", "bogus"),
    fire("blind", "None"),
    fire("blind", ""),
    fire("blind/pos", "50"),
    fire("blind/pos", "abc"),
    fire("blind/pos", '{"position": 30, "tilt_position": 90}'),
    fire("blind/pos", '{"tilt": 1}'),
    fire("blind/pos", "0"),
    fire("blind", "stopped"),
    fire("blind/tilt", "45"),
    fire("blind/tilt", "200"),
    fire("blind/tilt", "x"),
    fire("blind/tilt", "nan"),
    fire("blind/tilt", "44.5"),
    call("cover", "open_cover", "cover.blind"),
    call("cover", "close_cover", "cover.blind"),
    call("cover", "stop_cover", "cover.blind"),
    call("cover", "set_cover_position", "cover.blind", position=40),
    call("cover", "open_cover_tilt", "cover.blind"),
    call("cover", "set_cover_tilt_position", "cover.blind", tilt_position=50),
    call("cover", "toggle_cover_tilt", "cover.blind"),
    call("cover", "stop_cover_tilt", "cover.blind"),
    call("cover", "close_cover_tilt", "cover.blind"),
    # Optimistic cover with templates and a custom position range.
    disc("cover", "gate", {"command_topic": "gate/set", "position_topic": "gate/pos", "set_position_topic": "gate/pos/set",
                           "set_position_template": "{{ {'p': value, 'pct': position, 'open': position_open} | tojson }}",
                           "tilt_command_topic": "gate/tilt", "tilt_command_template": "{{ value }}-{{ tilt_position }}",
                           "position_closed": 10, "position_open": 90, "payload_stop": None, "optimistic": True,
                           "unique_id": "gate1", "name": "Gate"}),
    call("cover", "open_cover", "cover.gate"),
    call("cover", "set_cover_position", "cover.gate", position=5),
    call("cover", "set_cover_position", "cover.gate", position=60),
    call("cover", "toggle", "cover.gate"),
    call("cover", "open_cover_tilt", "cover.gate"),
    call("cover", "toggle_cover_tilt", "cover.gate"),
    call("cover", "set_cover_tilt_position", "cover.gate", tilt_position=33),
    fire("gate/pos", "50"),
    # Stopped without a position topic follows the current state.
    disc("cover", "door", {"command_topic": "door/set", "state_topic": "door", "unique_id": "door1", "name": "Door",
                           "value_template": "{{ value | lower }}"}),
    fire("door", "CLOSING"),
    fire("door", "STOPPED"),
    call("cover", "toggle", "cover.door"),
    disc("cover", "badc", {"command_topic": "badc", "value_template": "{{ value }}"}),
    disc("cover", "badp", {"set_position_topic": "badp"}),
    # Text.
    disc("text", "msg", {"command_topic": "text/set", "state_topic": "text", "min": 2, "max": 5, "pattern": "[a-z]+",
                         "mode": "password", "unique_id": "msg1", "name": "Msg"}),
    fire("text", "abc"),
    fire("text", "x" * 300),
    call("text", "set_value", "text.msg", value="hello"),
    call("text", "set_value", "text.msg", value="x"),
    call("text", "set_value", "text.msg", value="ABC"),
    disc("text", "note", {"command_topic": "note/set", "command_template": "{{ value | upper }}", "unique_id": "note1",
                          "name": "Note"}),
    call("text", "set_value", "text.note", value="hi"),
    disc("text", "badt", {"command_topic": "badt", "min": 5, "max": 2}),
    disc("text", "badr", {"command_topic": "badr", "pattern": "("}),
    disc("text", "badm", {"command_topic": "badm", "max": 300}),
    # Basic light with a state topic per attribute.
    disc("light", "lamp", {"command_topic": "lamp/set", "state_topic": "lamp", "brightness_command_topic": "lamp/bri/set",
                           "brightness_state_topic": "lamp/bri", "brightness_scale": 100,
                           "rgb_command_topic": "lamp/rgb/set", "rgb_state_topic": "lamp/rgb",
                           "color_temp_command_topic": "lamp/ct/set", "color_temp_state_topic": "lamp/ct",
                           "hs_command_topic": "lamp/hs/set", "hs_state_topic": "lamp/hs",
                           "xy_command_topic": "lamp/xy/set", "xy_state_topic": "lamp/xy",
                           "effect_command_topic": "lamp/fx/set", "effect_state_topic": "lamp/fx",
                           "effect_list": ["rainbow", "colorloop"], "color_mode_state_topic": "lamp/mode",
                           "hs_command_template": "{{ hue }}/{{ sat }}", "unique_id": "lamp1", "name": "Lamp"}),
    fire("lamp", "ON"),
    fire("lamp/bri", "50"),
    fire("lamp/bri", "0"),
    fire("lamp/bri", ""),
    fire("lamp/rgb", "255,128,0"),
    fire("lamp/mode", "rgb"),
    fire("lamp/ct", "300"),
    fire("lamp/mode", "color_temp"),
    fire("lamp/hs", "30,50"),
    fire("lamp/hs", "bad"),
    fire("lamp/mode", "hs"),
    fire("lamp/xy", "0.3,0.4"),
    fire("lamp/mode", "xy"),
    fire("lamp/fx", "rainbow"),
    fire("lamp", "OFF"),
    fire("lamp", "None"),
    fire("lamp", "ON"),
    call("light", "turn_on", "light.lamp", brightness=128),
    call("light", "turn_on", "light.lamp", hs_color=[30, 50]),
    call("light", "turn_on", "light.lamp", rgb_color=[255, 0, 0], brightness=100),
    call("light", "turn_on", "light.lamp", color_temp_kelvin=3000),
    call("light", "turn_on", "light.lamp", xy_color=[0.2, 0.3]),
    call("light", "turn_on", "light.lamp", effect="colorloop"),
    call("light", "turn_on", "light.lamp", effect="bogus"),
    call("light", "turn_off", "light.lamp"),
    # Optimistic RGB light with the on command first and a template.
    disc("light", "bulb", {"command_topic": "bulb/set", "rgb_command_topic": "bulb/rgb/set",
                           "rgb_command_template": "{{ red }}-{{ green }}-{{ blue }}", "on_command_type": "first",
                           "unique_id": "bulb1", "name": "Bulb"}),
    call("light", "turn_on", "light.bulb", rgb_color=[255, 128, 0], brightness=128),
    call("light", "turn_on", "light.bulb", brightness=64),
    call("light", "turn_on", "light.bulb"),
    call("light", "toggle", "light.bulb"),
    # RGB(W)(W) states give the brightness; white and on_command_type brightness.
    disc("light", "strip", {"command_topic": "strip/set", "state_topic": "strip", "rgb_command_topic": "strip/rgb/set",
                            "rgb_state_topic": "strip/rgb", "rgbw_command_topic": "strip/rgbw/set",
                            "rgbw_state_topic": "strip/rgbw", "rgbww_command_topic": "strip/rgbww/set",
                            "rgbww_state_topic": "strip/rgbww", "white_command_topic": "strip/w/set", "white_scale": 100,
                            "on_command_type": "brightness", "color_mode_state_topic": "strip/mode",
                            "unique_id": "strip1", "name": "Strip"}),
    fire("strip", "ON"),
    fire("strip/mode", "rgb"),
    fire("strip/rgb", "128,64,0"),
    fire("strip/rgb", "0,0,0"),
    fire("strip/mode", "rgbw"),
    fire("strip/rgbw", "10,20,30,40"),
    fire("strip/mode", "rgbww"),
    fire("strip/rgbww", "10,20,30,40,50"),
    call("light", "turn_on", "light.strip", white=128),
    call("light", "turn_on", "light.strip", brightness=100),
    call("light", "turn_on", "light.strip", rgbww_color=[255, 0, 0, 10, 20]),
    call("light", "turn_on", "light.strip"),
    # Brightness only, mireds and a brightness template.
    disc("light", "dim", {"command_topic": "dim/set", "brightness_command_topic": "dim/bri/set",
                          "brightness_command_template": "{{ value * 2 }}", "on_command_type": "brightness",
                          "unique_id": "dim1", "name": "Dim"}),
    call("light", "turn_on", "light.dim"),
    call("light", "turn_on", "light.dim", brightness=10),
    call("light", "toggle", "light.dim"),
    disc("light", "ct", {"command_topic": "ct/set", "color_temp_command_topic": "ct/ct/set",
                         "color_temp_state_topic": "ct/ct", "max_mireds": 400, "min_mireds": 200,
                         "unique_id": "ct1", "name": "CT"}),
    fire("ct/ct", "250"),
    call("light", "turn_on", "light.ct", color_temp_kelvin=3000),
    disc("light", "ctk", {"command_topic": "ctk/set", "color_temp_command_topic": "ctk/ct/set", "color_temp_kelvin": True,
                          "min_kelvin": 2500, "max_kelvin": 5000, "unique_id": "ctk1", "name": "CTK"}),
    call("light", "turn_on", "light.ctk", color_temp_kelvin=3000),
    disc("light", "bb", {"command_topic": "bb", "on_command_type": "bogus"}),
    # JSON light.
    disc("light", "jl", {"schema": "json", "command_topic": "jl/set", "state_topic": "jl", "brightness": True,
                         "brightness_scale": 100, "supported_color_modes": ["hs", "color_temp", "rgb"], "effect": True,
                         "effect_list": ["a", "b"], "flash_time_short": 3, "unique_id": "jl1", "name": "JL"}),
    fire("jl", '{"state": "ON", "brightness": 50, "color_mode": "hs", "color": {"h": 30, "s": 40}, "effect": "a"}'),
    fire("jl", '{"state": "ON", "color_mode": "rgb", "color": {"r": 255, "g": "x", "b": 0}}'),
    fire("jl", '{"state": "ON", "color_mode": "rgb", "color": {"r": 255, "g": 10.7, "b": 0}}'),
    fire("jl", '{"state": "ON", "color_mode": "xy", "color": {"x": 0.3, "y": 0.3}}'),
    fire("jl", '{"state": "ON", "color_mode": "color_temp", "color_temp": 250}'),
    fire("jl", '{"state": "ON", "brightness": "abc"}'),
    fire("jl", '{"state": "OFF", "brightness": 0}'),
    fire("jl", '{"state": null}'),
    fire("jl", '{"state": "ON"}'),
    call("light", "turn_on", "light.jl", brightness=128, transition=2, flash="short"),
    call("light", "turn_on", "light.jl", hs_color=[100, 50]),
    call("light", "turn_on", "light.jl", rgb_color=[255, 128, 0], brightness=128),
    call("light", "turn_on", "light.jl", color_temp_kelvin=4000, effect="b"),
    call("light", "turn_off", "light.jl", transition=1),
    disc("light", "jo", {"schema": "JSON", "command_topic": "jo/set", "supported_color_modes": ["rgbw", "white"],
                         "white_scale": 100, "unique_id": "jo1", "name": "JO"}),
    call("light", "turn_on", "light.jo", rgbw_color=[255, 0, 0, 128], brightness=128),
    call("light", "turn_on", "light.jo", white=100),
    call("light", "turn_on", "light.jo", brightness=50),
    call("light", "turn_off", "light.jo", flash="long"),
    disc("light", "jp", {"schema": "json", "command_topic": "jp/set", "unique_id": "jp1", "name": "JP"}),
    call("light", "turn_on", "light.jp", transition=1.5),
    disc("light", "bj", {"schema": "json", "command_topic": "bj", "supported_color_modes": ["hs", "hs"]}),
    disc("light", "bj2", {"schema": "json", "command_topic": "bj2", "supported_color_modes": ["onoff", "hs"]}),
    disc("light", "bj3", {"schema": "foo", "command_topic": "bj3"}),
    # Template light.
    disc("light", "tl", {"schema": "template", "command_topic": "tl/set", "state_topic": "tl",
                         "command_on_template": "on,{{ brightness|d }},{{ red|d }}-{{ green|d }}-{{ blue|d }},"
                                                "{{ hue|d }}/{{ sat|d }},{{ color_temp|d }},{{ transition|d }},"
                                                "{{ flash|d }},{{ effect|d }}",
                         "command_off_template": "off,{{ transition|d }}",
                         "state_template": "{{ value.split(',')[0] }}",
                         "brightness_template": "{{ value.split(',')[1] }}",
                         "red_template": "{{ value.split(',')[2].split('-')[0] }}",
                         "green_template": "{{ value.split(',')[2].split('-')[1] }}",
                         "blue_template": "{{ value.split(',')[2].split('-')[2] }}",
                         "color_temp_template": "{{ value.split(',')[3] }}",
                         "effect_template": "{{ value.split(',')[4] }}",
                         "effect_list": ["rainbow", "colorloop"], "unique_id": "tl1", "name": "TL"}),
    fire("tl", "on,128,255-0-0,300,rainbow"),
    fire("tl", "off,0,None-None-None,None,bogus"),
    fire("tl", "bad,x,a-b-c,y,colorloop"),
    fire("tl", "on,10,0-255-0,250,rainbow"),
    call("light", "turn_on", "light.tl", brightness=100, hs_color=[120, 100], effect="rainbow", transition=3, flash="long"),
    call("light", "turn_on", "light.tl", color_temp_kelvin=2500),
    call("light", "turn_off", "light.tl", transition=2),
    disc("light", "to", {"schema": "template", "command_topic": "to/set", "command_on_template": "ON {{ brightness|d }}",
                         "command_off_template": "OFF", "brightness_template": "{{ value }}", "unique_id": "to1",
                         "name": "TO"}),
    call("light", "turn_on", "light.to", brightness=30),
    call("light", "turn_on", "light.to"),
    call("light", "turn_off", "light.to"),
    disc("light", "bt", {"schema": "template", "command_topic": "bt", "command_off_template": "x"}),
    # Fan with every state topic (not optimistic) and a 1-3 speed range.
    disc("fan", "vent", {"command_topic": "vent/set", "state_topic": "vent",
                         "percentage_command_topic": "vent/pct/set", "percentage_state_topic": "vent/pct",
                         "preset_mode_command_topic": "vent/pr/set", "preset_mode_state_topic": "vent/pr",
                         "preset_modes": ["auto", "sleep"], "oscillation_command_topic": "vent/osc/set",
                         "oscillation_state_topic": "vent/osc", "direction_command_topic": "vent/dir/set",
                         "direction_state_topic": "vent/dir", "speed_range_min": 1, "speed_range_max": 3,
                         "unique_id": "vent1", "name": "Vent"}),
    fire("vent", "ON"),
    fire("vent", "bogus"),
    fire("vent", "None"),
    fire("vent", ""),
    fire("vent", "OFF"),
    fire("vent/pct", "2"),
    fire("vent/pct", "4"),
    fire("vent/pct", "x"),
    fire("vent/pct", "1.5"),
    fire("vent/pct", "None"),
    fire("vent/pct", "0"),
    fire("vent/pct", "3"),
    fire("vent/pr", "sleep"),
    fire("vent/pr", "turbo"),
    fire("vent/pr", ""),
    fire("vent/pr", "None"),
    fire("vent/osc", "oscillate_on"),
    fire("vent/osc", "sideways"),
    fire("vent/dir", "reverse"),
    fire("vent/dir", ""),
    call("fan", "turn_on", "fan.vent", percentage=66, preset_mode="auto"),
    call("fan", "turn_on", "fan.vent", percentage=0),
    call("fan", "turn_off", "fan.vent"),
    call("fan", "set_percentage", "fan.vent", percentage=100),
    call("fan", "set_percentage", "fan.vent", percentage=0),
    call("fan", "increase_speed", "fan.vent"),
    call("fan", "decrease_speed", "fan.vent", percentage_step=10),
    call("fan", "set_preset_mode", "fan.vent", preset_mode="sleep"),
    call("fan", "set_preset_mode", "fan.vent", preset_mode="bogus"),
    call("fan", "turn_on", "fan.vent", preset_mode="bogus"),
    call("fan", "oscillate", "fan.vent", oscillating=True),
    call("fan", "oscillate", "fan.vent", oscillating=False),
    call("fan", "set_direction", "fan.vent", direction="forward"),
    call("fan", "toggle", "fan.vent"),
    # Optimistic fan with command templates and a 10-20 speed range.
    disc("fan", "ceil", {"command_topic": "ceil/set", "command_template": "{{ value | lower }}",
                         "percentage_command_topic": "ceil/pct",
                         "percentage_command_template": '{"speed": {{ value }}}',
                         "preset_mode_command_topic": "ceil/pr", "preset_modes": "breeze",
                         "preset_mode_command_template": "mode-{{ value }}",
                         "oscillation_command_topic": "ceil/osc", "payload_oscillation_on": "SWING",
                         "speed_range_min": 10, "speed_range_max": 20, "unique_id": "ceil1", "name": "Ceil"}),
    call("fan", "turn_on", "fan.ceil", percentage=50),
    call("fan", "set_percentage", "fan.ceil", percentage=1),
    call("fan", "decrease_speed", "fan.ceil"),
    call("fan", "increase_speed", "fan.ceil", percentage_step=30),
    call("fan", "set_preset_mode", "fan.ceil", preset_mode="breeze"),
    call("fan", "oscillate", "fan.ceil", oscillating=True),
    call("fan", "toggle", "fan.ceil"),
    call("fan", "turn_off", "fan.ceil"),
    # Value templates on one JSON state topic.
    disc("fan", "tf", {"command_topic": "tf/set", "state_topic": "tf", "state_value_template": "{{ value_json.state }}",
                       "percentage_command_topic": "tf/pct", "percentage_state_topic": "tf",
                       "percentage_value_template": "{{ value_json.speed }}",
                       "preset_mode_command_topic": "tf/pr", "preset_mode_state_topic": "tf",
                       "preset_mode_value_template": "{{ value_json.mode }}", "preset_modes": ["eco"],
                       "oscillation_command_topic": "tf/osc", "oscillation_state_topic": "tf",
                       "oscillation_value_template": "{{ value_json.osc }}",
                       "direction_command_topic": "tf/dir", "direction_state_topic": "tf",
                       "direction_value_template": "{{ value_json.dir }}", "unique_id": "tf1", "name": "TF"}),
    fire("tf", '{"state": "ON", "speed": 50, "mode": "eco", "osc": "oscillate_on", "dir": "forward"}'),
    fire("tf", '{"state": "OFF", "speed": 0, "mode": "None", "osc": "oscillate_off", "dir": "reverse"}'),
    fire("tf", '{"state": "ON", "speed": 101}'),
    # A bare optimistic fan, and invalid configurations.
    disc("fan", "bare", {"command_topic": "bare/set"}),
    call("fan", "toggle", "fan.mqtt_fan"),
    call("fan", "set_percentage", "fan.mqtt_fan", percentage=20),
    disc("fan", "bf1", {"command_topic": "bf1", "speed_range_min": 0}),
    disc("fan", "bf2", {"command_topic": "bf2", "speed_range_min": 5, "speed_range_max": 5}),
    disc("fan", "bf3", {"command_topic": "bf3", "preset_mode_command_topic": "bf3/pr", "preset_modes": ["None"]}),
    disc("fan", "bf4", {"command_topic": "bf4", "preset_mode_command_topic": "bf4/pr"}),
    disc("fan", "bf5", {"command_topic": "bf5", "preset_modes": ["a"]}),
    disc("fan", "bf6", {"command_topic": "bf6", "speed_range_max": -1}),
    # Lock with a state topic, a code format, an open payload and a
    # command template using the code.
    disc("lock", "door", {"command_topic": "fdoor/set", "state_topic": "fdoor", "code_format": r"^\d{4}$",
                          "payload_open": "OPEN", "command_template": "{{ value }} {{ code }}",
                          "state_locked": "closed", "payload_reset": "reset",
                          "json_attributes_topic": "fdoor/attr", "unique_id": "door1", "name": "Door"}),
    fire("fdoor", "closed"),
    fire("fdoor", "UNLOCKING"),
    fire("fdoor", "JAMMED"),
    fire("fdoor", "OPEN"),
    fire("fdoor", "LOCKED"),
    fire("fdoor", "bogus"),
    fire("fdoor", "  "),
    fire("fdoor", "reset"),
    fire("fdoor", "OPENING"),
    fire("fdoor/attr", '{"changed_by": "x", "code_format": "y", "other": 1}'),
    call("lock", "lock", "lock.door", code="1234"),
    call("lock", "unlock", "lock.door", code="12"),
    call("lock", "unlock", "lock.door", code="4321"),
    call("lock", "open", "lock.door", code="0000"),
    # Optimistic lock without a code: a value template, no open.
    disc("lock", "gate", {"command_topic": "gate/set", "value_template": "{{ value_json.s }}",
                          "payload_lock": "L", "name": "Gate"}),
    call("lock", "lock", "lock.gate"),
    call("lock", "unlock", "lock.gate"),
    call("lock", "open", "lock.gate"),
    disc("lock", "tlock", {"command_topic": "tlock/set", "state_topic": "tlock",
                           "value_template": "{{ value_json.s }}", "optimistic": True, "payload_open": "O"}),
    fire("tlock", '{"s": "UNLOCKED"}'),
    call("lock", "open", "lock.mqtt_lock"),
    fire("tlock", '{"s": "LOCKING"}'),
    disc("lock", "bl1", {"command_topic": "bl1", "code_format": "(["}),
    # Binary valve with a state topic, custom states and a stop payload.
    disc("valve", "tap", {"command_topic": "tap/set", "state_topic": "tap", "state_open": "on",
                          "state_closed": "off", "payload_stop": "HALT", "device_class": "Water",
                          "command_template": "cmd-{{ value }}", "unique_id": "tap1", "name": "Tap"}),
    fire("tap", "on"),
    fire("tap", "opening"),
    fire("tap", "off"),
    fire("tap", "closing"),
    fire("tap", "bogus"),
    fire("tap", "None"),
    fire("tap", '{"state": "on"}'),
    fire("tap", '{"position": 3}'),
    fire("tap", ""),
    call("valve", "open_valve", "valve.tap"),
    call("valve", "close_valve", "valve.tap"),
    call("valve", "stop_valve", "valve.tap"),
    call("valve", "toggle", "valve.tap"),
    # Position valve with a 0-255 range and JSON states.
    disc("valve", "main", {"command_topic": "main/set", "state_topic": "main", "reports_position": True,
                           "position_closed": 0, "position_open": 255, "payload_stop": "STOP",
                           "command_template": '{"pos": {{ value }}, "pct": {{ position }}, '
                                               '"max": {{ position_open }}}',
                           "unique_id": "main1", "name": "Main"}),
    fire("main", "128"),
    fire("main", "0"),
    fire("main", "300"),
    fire("main", "opening"),
    fire("main", "x"),
    fire("main", '{"position": 64, "state": "closing"}'),
    fire("main", '{"position": 255}'),
    fire("main", '{"state": "opening"}'),
    fire("main", '{"position": "y", "state": "z"}'),
    fire("main", "None"),
    call("valve", "set_valve_position", "valve.main", position=50),
    call("valve", "open_valve", "valve.main"),
    call("valve", "close_valve", "valve.main"),
    call("valve", "toggle", "valve.main"),
    # Optimistic valves.
    disc("valve", "opt", {"command_topic": "opt/set", "payload_open": "O", "payload_close": None,
                          "value_template": "{{ value_json.v }}"}),
    call("valve", "open_valve", "valve.mqtt_valve"),
    call("valve", "toggle", "valve.mqtt_valve"),
    disc("valve", "optp", {"command_topic": "optp/set", "reports_position": True, "position_closed": 10,
                           "position_open": 20, "name": "OptP"}),
    call("valve", "set_valve_position", "valve.optp", position=10),
    call("valve", "set_valve_position", "valve.optp", position=60),
    call("valve", "close_valve", "valve.optp"),
    disc("valve", "bv1", {"command_topic": "bv1", "reports_position": True, "state_open": "on"}),
    disc("valve", "bv2", {"command_topic": "bv2", "device_class": "air"}),
    # Update with plain and JSON state payloads and a latest version topic.
    disc("update", "fw", {"state_topic": "fw/state", "command_topic": "fw/set", "payload_install": "INSTALL",
                          "latest_version_topic": "fw/latest", "name": "Fw", "unique_id": "fw1",
                          "title": "Firmware", "release_url": "https://example.com/notes",
                          "device_class": "Firmware", "display_precision": 1,
                          "entity_picture": "https://example.com/p.png"}),
    fire("fw/state", "1.0.0"),
    fire("fw/latest", "1.1.0"),
    fire("fw/state", '{"installed_version": "1.0.0", "latest_version": "1.2.0", "title": "T", '
                     '"release_summary": "S", "release_url": "https://example.com/r", '
                     '"entity_picture": "https://example.com/e.png"}'),
    fire("fw/state", '{"update_percentage": 30}'),
    fire("fw/state", '{"update_percentage": null}'),
    fire("fw/state", '{"in_progress": true}'),
    fire("fw/state", '{"in_progress": false, "update_percentage": 50}'),
    fire("fw/state", '{"bogus": 1}'),
    fire("fw/state", '{"release_url": "notaurl"}'),
    fire("fw/state", '{"update_percentage": 101}'),
    fire("fw/state", "{}"),
    fire("fw/state", ""),
    fire("fw/state", "[1, 2]"),
    fire("fw/state", "2.5"),
    fire("fw/state", "null"),
    fire("fw/latest", ""),
    call("update", "install", "update.fw"),
    call("update", "skip", "update.fw"),
    call("update", "clear_skipped", "update.fw"),
    # Templates, no command topic.
    disc("update", "tpl", {"state_topic": "tpl", "value_template": "{{ value_json.v }}",
                           "latest_version_template": "{{ value_json.l }}", "latest_version_topic": "tpl/l"}),
    fire("tpl", '{"v": "1.0"}'),
    fire("tpl", '{"x": 1}'),
    fire("tpl", "not json"),
    fire("tpl/l", '{"l": "2.0"}'),
    fire("tpl/l", '{"x": 1}'),
    call("update", "install", "update.mqtt_update"),
    # A command topic without payload_install, and invalid configs.
    disc("update", "np", {"state_topic": "np", "command_topic": "np/set", "name": "NP"}),
    fire("np", '{"installed_version": "1", "latest_version": "2"}'),
    call("update", "install", "update.np"),
    disc("update", "bu1", {"state_topic": "bu1", "display_precision": -1}),
    disc("update", "bu2", {"command_topic": "bu2"}),
    # Events from JSON payloads, through a template, and rejected payloads.
    disc("event", "bell", {"state_topic": "bell", "event_types": ["ring", "press"], "name": "Bell",
                           "device_class": "Doorbell", "json_attributes_topic": "bell/attr"}),
    fire("bell", '{"event_type": "ring", "duration": 2}'),
    fire("bell", '{"event_type": "press"}'),
    fire("bell", '{"event_type": "knock"}'),
    fire("bell", '{"duration": 2}'),
    fire("bell", "ring"),
    fire("bell", "[1]"),
    fire("bell", "{}"),
    fire("bell", "None"),
    fire("bell", ""),
    fire("bell", '{"event_type": "ring"}', retain=True),
    fire("bell/attr", '{"event_type": "x", "event_types": "y", "other": 1}'),
    disc("event", "tpl", {"state_topic": "evt", "event_types": "single",
                          "value_template": '{"event_type": "{{ value_json.t }}", "n": {{ value_json.n }} }'}),
    fire("evt", '{"t": "single", "n": 3}'),
    fire("evt", '{"x": 1}'),
    fire("evt", "not json"),
    # Camera images, raw and base64, served by async_get_image.
    disc("camera", "cam", {"topic": "cam/img", "name": "Cam", "uniq_id": "cam1",
                           "json_attributes_topic": "cam/attr"}),
    image("camera.cam"),
    fire("cam/img", "jpeg-bytes"),
    image("camera.cam"),
    fire("cam/attr", '{"access_token": "x", "brand": "b", "model_name": "m", "motion_detection": true, "o": 1}'),
    disc("camera", "b64", {"topic": "cam/b64", "image_encoding": "b64", "name": "B64"}),
    fire("cam/b64", "aGVs\nbG8=xx"),
    image("camera.b64"),
    fire("cam/b64", "aGVsbG8"),
    image("camera.b64"),
    fire("cam/img", ""),
    image("camera.cam"),
    call("camera", "turn_off", "camera.cam"),
    image("camera.nope"),
    disc("camera", "bc1", {"topic": "bc1", "image_encoding": "b32"}),
    disc("camera", "bc2", {"name": "No topic"}),
    # Climate with every state topic, value templates and a power topic.
    disc("climate", "therm", {"name": "Therm", "uniq_id": "therm1", "modes": ["off", "heat", "cool", "heat_cool"],
                              "mode_state_topic": "th/mode", "mode_command_topic": "th/mode/set",
                              "action_topic": "th/act", "current_temperature_topic": "th/cur",
                              "current_humidity_topic": "th/hum", "temperature_state_topic": "th/t",
                              "temperature_command_topic": "th/t/set", "temperature_low_state_topic": "th/lo",
                              "temperature_low_command_topic": "th/lo/set", "temperature_high_state_topic": "th/hi",
                              "temperature_high_command_topic": "th/hi/set",
                              "target_humidity_state_topic": "th/th", "target_humidity_command_topic": "th/th/set",
                              "fan_mode_state_topic": "th/fan", "fan_mode_command_topic": "th/fan/set",
                              "swing_mode_state_topic": "th/sw", "swing_mode_command_topic": "th/sw/set",
                              "swing_horizontal_mode_state_topic": "th/swh",
                              "swing_horizontal_mode_command_topic": "th/swh/set",
                              "preset_mode_state_topic": "th/pr", "preset_mode_command_topic": "th/pr/set",
                              "preset_modes": ["eco", "away"], "power_command_topic": "th/pow",
                              "current_temperature_template": "{{ value_json.t }}", "precision": 0.5,
                              "min_temp": 10, "max_temp": "30", "temp_step": 0.5}),
    fire("th/mode", "heat"),
    fire("th/mode", "dry"),
    fire("th/mode", "None"),
    fire("th/mode", "cool"),
    fire("th/act", "heating"),
    fire("th/act", "blasting"),
    fire("th/act", ""),
    fire("th/act", "None"),
    fire("th/cur", '{"t": 21.37}'),
    fire("th/cur", '{"t": ""}'),
    fire("th/cur", '{"t": "warm"}'),
    fire("th/cur", "nojson"),
    fire("th/hum", "41.5"),
    fire("th/hum", "None"),
    fire("th/t", "22"),
    fire("th/lo", "18"),
    fire("th/hi", "24.5"),
    fire("th/t", "21"),
    fire("th/t", "None"),
    fire("th/th", "55"),
    fire("th/fan", "high"),
    fire("th/fan", "turbo"),
    fire("th/sw", "on"),
    fire("th/swh", "off"),
    fire("th/pr", "eco"),
    fire("th/pr", "bogus"),
    fire("th/pr", ""),
    fire("th/pr", "None"),
    call("climate", "set_temperature", "climate.therm", temperature=23, hvac_mode="heat"),
    call("climate", "set_temperature", "climate.therm", target_temp_low=17, target_temp_high=26),
    call("climate", "set_temperature", "climate.therm", temperature=35),
    call("climate", "set_humidity", "climate.therm", humidity=60),
    call("climate", "set_hvac_mode", "climate.therm", hvac_mode="heat_cool"),
    call("climate", "set_fan_mode", "climate.therm", fan_mode="low"),
    call("climate", "set_swing_mode", "climate.therm", swing_mode="off"),
    call("climate", "set_swing_horizontal_mode", "climate.therm", swing_horizontal_mode="on"),
    call("climate", "set_preset_mode", "climate.therm", preset_mode="away"),
    call("climate", "set_preset_mode", "climate.therm", preset_mode="home"),
    call("climate", "turn_on", "climate.therm"),
    call("climate", "turn_off", "climate.therm"),
    call("climate", "toggle", "climate.therm"),
    # Optimistic Fahrenheit climate with command templates, no state topics.
    disc("climate", "opt", {"name": "Opt", "temperature_unit": "F", "mode_command_topic": "op/mode",
                            "mode_command_template": "{{ value | upper }}",
                            "temperature_command_topic": "op/t", "temperature_command_template": "{{ value | int }}",
                            "temperature_low_command_topic": "op/lo", "temperature_high_command_topic": "op/hi",
                            "target_humidity_command_topic": "op/h", "fan_mode_command_topic": "op/fan",
                            "swing_mode_command_topic": "op/sw", "preset_mode_command_topic": "op/pr",
                            "preset_modes": ["eco"], "min_humidity": 20, "max_humidity": 80}),
    call("climate", "set_temperature", "climate.opt", temperature=72.6),
    call("climate", "set_temperature", "climate.opt", target_temp_low=65, target_temp_high=75),
    call("climate", "set_humidity", "climate.opt", humidity=45),
    call("climate", "set_humidity", "climate.opt", humidity=90),
    call("climate", "set_fan_mode", "climate.opt", fan_mode="medium"),
    call("climate", "set_swing_mode", "climate.opt", swing_mode="on"),
    call("climate", "set_preset_mode", "climate.opt", preset_mode="eco"),
    call("climate", "set_preset_mode", "climate.opt", preset_mode="none"),
    call("climate", "turn_on", "climate.opt"),
    call("climate", "toggle", "climate.opt"),
    call("climate", "toggle", "climate.opt"),
    # Optimistic single and range setpoints swapped by the HVAC mode.
    disc("climate", "swap", {"name": "Swap", "modes": ["off", "heat", "cool", "heat_cool"], "optimistic": True,
                             "temperature_command_topic": "sw/t", "temperature_low_command_topic": "sw/lo",
                             "temperature_high_command_topic": "sw/hi", "initial": 20,
                             "power_command_topic": "sw/pow", "power_command_template": "{{ value | lower }}"}),
    call("climate", "set_temperature", "climate.swap", temperature=22),
    call("climate", "set_hvac_mode", "climate.swap", hvac_mode="heat_cool"),
    call("climate", "set_temperature", "climate.swap", target_temp_low=19, target_temp_high=25),
    call("climate", "set_hvac_mode", "climate.swap", hvac_mode="heat"),
    call("climate", "set_hvac_mode", "climate.swap", hvac_mode="heat_cool"),
    call("climate", "turn_off", "climate.swap"),
    call("climate", "turn_on", "climate.swap"),
    # A bare climate, and invalid configurations.
    disc("climate", "bare", {}),
    call("climate", "turn_on", "climate.mqtt_hvac"),
    disc("climate", "bcl1", {"preset_mode_command_topic": "b1", "preset_modes": ["none"]}),
    disc("climate", "bcl2", {"min_humidity": 50, "max_humidity": 50}),
    disc("climate", "bcl3", {"max_humidity": 101}),
    disc("climate", "bcl4", {"target_humidity_state_topic": "b4"}),
    disc("climate", "bcl5", {"temperature_unit": "K"}),
    disc("climate", "bcl6", {"precision": 0.3}),
    disc("climate", "bcl7", {"preset_modes": ["eco"]}),
    # Device trackers: location names from the state topic, coordinates from
    # the JSON attributes (zone.home is at 0, 0).
    disc("device_tracker", "dt1", {"name": "Phone", "uniq_id": "dt1", "stat_t": "dt1/state", "json_attr_t": "dt1/attr"}),
    fire("dt1/state", "home"),
    fire("dt1/state", "not_home"),
    fire("dt1/state", "office"),
    fire("dt1/state", "None"),
    fire("dt1/state", "  "),
    fire("dt1/attr", '{"latitude": 0.0, "longitude": 0.0, "gps_accuracy": 10, "battery": 50}'),
    fire("dt1/attr", '{"latitude": 10, "longitude": 10}'),
    fire("dt1/attr", '{"latitude": "x", "longitude": 1}'),
    fire("dt1/attr", '{"latitude": 0.0005, "longitude": 0.0, "gps_accuracy": "bad"}'),
    fire("dt1/attr", '{"foo": 1}'),
    fire("dt1/attr", '{"latitude": 0.0005, "longitude": 0.0, "gps_accuracy": 10, "foo": 1}'),
    fire("dt1/state", "home"),
    fire("dt1/state", "None"),
    disc("device_tracker", "dt2", {"name": "Car", "stat_t": "dt2", "val_tpl": "{{ value_json.loc }}", "pl_home": "in",
                                   "pl_not_home": "out", "pl_rst": "gone", "src_type": "router"}),
    fire("dt2", '{"loc": "in"}'),
    fire("dt2", '{"loc": "elsewhere"}'),
    fire("dt2", '{"loc": ""}'),
    fire("dt2", '{"loc": "out"}'),
    fire("dt2", '{"loc": "gone"}'),
    disc("device_tracker", "dt3", {"json_attr_t": "dt3/attr", "src_type": "bluetooth_le"}),
    fire("dt3/attr", '{"latitude": 0.0, "longitude": 0.0}'),
    disc("device_tracker", "bdt1", {"name": "Bad"}),
    disc("device_tracker", "bdt2", {"src_type": "car", "stat_t": "bdt2"}),
    # Sirens: JSON command payloads with the turn_on arguments, JSON state
    # payloads with the attributes; an optimistic one with a command
    # template and no duration; a "None" command template publishes nothing.
    disc("siren", "sr1", {"name": "Horn", "uniq_id": "sr1", "cmd_t": "sr1/set", "stat_t": "sr1",
                          "av_tones": ["ping", "pong"]}),
    call("siren", "turn_on", "siren.horn", tone="ping", duration=3, volume_level=0.4),
    fire("sr1", "ON"),
    fire("sr1", '{"state": "OFF", "tone": "pong", "duration": 5}'),
    fire("sr1", '{"duration": 5}'),
    fire("sr1", '{"volume_level": 2}'),
    fire("sr1", '{"tone": "nope"}'),
    fire("sr1", "[1]"),
    fire("sr1", "bogus"),
    fire("sr1", "{}"),
    fire("sr1", '{"state": "weird"}'),
    fire("sr1", "None"),
    call("siren", "turn_off", "siren.horn"),
    call("siren", "toggle", "siren.horn"),
    disc("siren", "sr2", {"name": "Bell", "cmd_t": "sr2/set", "sup_dur": False, "av_tones": "a",
                          "cmd_tpl": "{{ value }} {{ tone | default('x') }} {{ volume_level | default(0) }}"}),
    call("siren", "turn_on", "siren.bell", tone="a", volume_level=0.5, duration=9),
    call("siren", "turn_off", "siren.bell"),
    call("siren", "toggle", "siren.bell"),
    disc("siren", "sr3", {"cmd_t": "sr3/set", "cmd_tpl": "None", "cmd_off_tpl": "off {{ state }}", "stat_t": "sr3",
                          "stat_val_tpl": "{{ value_json.s }}", "stat_on": "wail", "stat_off": "quiet",
                          "sup_vol": False}),
    fire("sr3", '{"s": "wail"}'),
    fire("sr3", '{"s": "quiet"}'),
    fire("sr3", '{"s": ""}'),
    call("siren", "turn_on", "siren.mqtt_siren", volume_level=0.2),
    call("siren", "turn_off", "siren.mqtt_siren"),
    disc("siren", "bsr1", {"name": "Bad"}),
    # Scenes: the activation publishes payload_on; without one it raises
    # KeyError after the state is written.
    disc("scene", "sc1", {"name": "Movie", "uniq_id": "sc1", "cmd_t": "sc1/set", "pl_on": "go", "ret": True,
                          "icon": "mdi:movie"}),
    call("scene", "turn_on", "scene.movie", transition=2),
    disc("scene", "sc2", {"cmd_t": "sc2/set"}),
    call("scene", "turn_on", "scene.mqtt_scene"),
    disc("scene", "bsc1", {"name": "Bad"}),
    # Dates, times and date/times: payloads parsed by dateutil, "None"
    # clears, an empty payload is ignored; set_value publishes the ISO value
    # or the command template with value as a variable.
    disc("date", "dt1", {"name": "Day", "uniq_id": "dt1", "cmd_t": "dt1/set", "stat_t": "dt1"}),
    fire("dt1", "2026-01-02"),
    fire("dt1", "2026-03-04T23:30:00-05:00"),
    fire("dt1", "not a date"),
    fire("dt1", "2026-13-01"),
    fire("dt1", ""),
    fire("dt1", "None"),
    call("date", "set_value", "date.day", date="2026-05-06"),
    disc("date", "dt2", {"cmd_t": "dt2/set", "cmd_tpl": "{{ value.year }}/{{ value.month }}", "ret": True}),
    call("date", "set_value", "date.mqtt_date", date="2026-07-08"),
    disc("date", "dt3", {"cmd_t": "dt3/set", "stat_t": "dt3", "val_tpl": "{{ value_json.d }}", "name": None}),
    fire("dt3", '{"d": "2027-02-03"}'),
    fire("dt3", '{"x": 1}'),
    disc("date", "bdt1", {"name": "Bad"}),
    disc("time", "tm1", {"name": "Alarm", "uniq_id": "tm1", "cmd_t": "tm1/set", "stat_t": "tm1"}),
    fire("tm1", "10:30"),
    fire("tm1", "10:30:15.25"),
    fire("tm1", "2026-01-02T07:08:09+02:00"),
    fire("tm1", "25:00"),
    fire("tm1", "None"),
    call("time", "set_value", "time.alarm", time="06:45"),
    disc("time", "tm2", {"cmd_t": "tm2/set", "cmd_tpl": "{{ value.hour * 60 + value.minute }}", "opt": True,
                         "stat_t": "tm2"}),
    call("time", "set_value", "time.mqtt_time", time="01:02:03"),
    disc("datetime", "dtt1", {"name": "When", "uniq_id": "dtt1", "cmd_t": "dtt1/set", "stat_t": "dtt1"}),
    fire("dtt1", "2026-01-02T10:00:00+02:00"),
    fire("dtt1", "2026-01-02T10:00:00.5Z"),
    fire("dtt1", "2026-01-02T10:00:00"),
    fire("dtt1", "garbage"),
    fire("dtt1", "None"),
    call("datetime", "set_value", "datetime.when", datetime="2026-05-06T07:08:09"),
    call("datetime", "set_value", "datetime.when", datetime="2026-05-06T07:08:09+03:00"),
    disc("datetime", "dtt2", {"name": "Local", "cmd_t": "dtt2/set", "stat_t": "dtt2", "tz": "Europe/Madrid",
                              "cmd_tpl": "{{ value.isoformat() }} {{ value.tzinfo }}"}),
    fire("dtt2", "2026-07-01T12:00:00"),
    fire("dtt2", "2026-07-01T12:00:00+00:00"),
    call("datetime", "set_value", "datetime.local", datetime="2026-01-01T00:00:00"),
    disc("datetime", "dtt3", {"name": "Nowhere", "cmd_t": "dtt3/set", "stat_t": "dtt3", "tz": "Mars/Base"}),
    fire("dtt3", "2026-07-01T12:00:00"),
    disc("datetime", "bdtt1", {"name": "Bad", "command_topic": "x", "timezone": 5}),
    disc("event", "be1", {"state_topic": "be1"}),
    disc("event", "be2", {"state_topic": "be2", "event_types": ["a"], "device_class": "nope"}),
    # Alarm control panels: states, code formats, code validation, command templates and supported features.
    disc("alarm_control_panel", "al1", {"name": "Panel", "uniq_id": "al1", "cmd_t": "al1/set", "stat_t": "al1",
                                        "code": "1234", "cod_arm_req": True}),
    fire("al1", "disarmed"),
    fire("al1", "armed_home"),
    fire("al1", "armed_away"),
    fire("al1", "armed_night"),
    fire("al1", "armed_vacation"),
    fire("al1", "armed_custom_bypass"),
    fire("al1", "pending"),
    fire("al1", "arming"),
    fire("al1", "disarming"),
    fire("al1", "triggered"),
    fire("al1", "   "),
    fire("al1", "bogus"),
    fire("al1", "None"),
    call("alarm_control_panel", "alarm_arm_home", "alarm_control_panel.panel", code="9999"),
    call("alarm_control_panel", "alarm_arm_home", "alarm_control_panel.panel", code="1234"),
    call("alarm_control_panel", "alarm_arm_away", "alarm_control_panel.panel", code="1234"),
    call("alarm_control_panel", "alarm_arm_night", "alarm_control_panel.panel", code="1234"),
    call("alarm_control_panel", "alarm_arm_vacation", "alarm_control_panel.panel", code="1234"),
    call("alarm_control_panel", "alarm_arm_custom_bypass", "alarm_control_panel.panel", code="1234"),
    call("alarm_control_panel", "alarm_disarm", "alarm_control_panel.panel"),
    call("alarm_control_panel", "alarm_disarm", "alarm_control_panel.panel", code="1234"),
    call("alarm_control_panel", "alarm_trigger", "alarm_control_panel.panel"),
    call("alarm_control_panel", "alarm_trigger", "alarm_control_panel.panel", code="1234"),
    disc("alarm_control_panel", "al2", {"cmd_t": "al2/set", "stat_t": "al2", "code": "REMOTE_CODE",
                                        "cod_arm_req": False, "code_disarm_required": False,
                                        "code_trigger_required": False,
                                        "supported_features": ["arm_home", "trigger"],
                                        "cmd_tpl": "{{action}}:{{code}}", "val_tpl": "{{value_json.s}}",
                                        "pl_arm_home": "HOME", "pl_disarm": "OFF", "pl_trigger": "PANIC",
                                        "ret": True}),
    fire("al2", '{"s": "armed_home"}'),
    fire("al2", '{"s": ""}'),
    call("alarm_control_panel", "alarm_arm_home", "alarm_control_panel.mqtt_alarm"),
    call("alarm_control_panel", "alarm_arm_home", "alarm_control_panel.mqtt_alarm", code="55"),
    call("alarm_control_panel", "alarm_disarm", "alarm_control_panel.mqtt_alarm"),
    call("alarm_control_panel", "alarm_trigger", "alarm_control_panel.mqtt_alarm"),
    call("alarm_control_panel", "alarm_arm_away", "alarm_control_panel.mqtt_alarm"),
    disc("alarm_control_panel", "al3", {"name": "RemoteText", "cmd_t": "al3/set", "stat_t": "al3",
                                        "code": "REMOTE_CODE_TEXT"}),
    call("alarm_control_panel", "alarm_arm_home", "alarm_control_panel.remotetext", code="secret"),
    call("alarm_control_panel", "alarm_disarm", "alarm_control_panel.remotetext", code=""),
    disc("alarm_control_panel", "al4", {"name": "NoCode", "cmd_t": "al4/set", "stat_t": "al4",
                                        "cod_arm_req": False}),
    call("alarm_control_panel", "alarm_arm_away", "alarm_control_panel.nocode"),
    disc("alarm_control_panel", "al1", {"name": "Panel", "uniq_id": "al1", "cmd_t": "al1/set", "stat_t": "al1",
                                        "supported_features": ["arm_home"]}),
    disc("alarm_control_panel", "bal1", {"cmd_t": "x"}),
    # Humidifiers: states, actions, current/target humidity, modes, templates, device classes and validation.
    disc("humidifier", "hm1", {"name": "Mist", "uniq_id": "hm1", "cmd_t": "hm1/cmd", "stat_t": "hm1/state",
                               "hum_cmd_t": "hm1/hum_cmd", "hum_stat_t": "hm1/hum_state",
                               "curr_hum_t": "hm1/curr", "act_t": "hm1/act",
                               "mode_cmd_t": "hm1/mode_cmd", "mode_stat_t": "hm1/mode_state",
                               "modes": ["normal", "eco", "away"], "min_hum": 20, "max_hum": 80}),
    fire("hm1/act", "humidifying"),
    fire("hm1/state", "ON"),
    fire("hm1/act", "idle"),
    fire("hm1/act", "drying"),
    fire("hm1/act", "None"),
    fire("hm1/act", ""),
    fire("hm1/act", "bogus"),
    fire("hm1/state", "OFF"),
    fire("hm1/state", "None"),
    fire("hm1/state", ""),
    fire("hm1/curr", "45"),
    fire("hm1/curr", "45.6"),
    fire("hm1/curr", "44.5"),
    fire("hm1/curr", "101"),
    fire("hm1/curr", "-1"),
    fire("hm1/curr", "bad"),
    fire("hm1/curr", ""),
    fire("hm1/curr", "None"),
    fire("hm1/hum_state", "50"),
    fire("hm1/hum_state", "50.4"),
    fire("hm1/hum_state", "19"),
    fire("hm1/hum_state", "81"),
    fire("hm1/hum_state", "bad"),
    fire("hm1/hum_state", ""),
    fire("hm1/hum_state", "None"),
    fire("hm1/mode_state", "eco"),
    fire("hm1/mode_state", "invalid"),
    fire("hm1/mode_state", ""),
    fire("hm1/mode_state", "None"),
    call("humidifier", "turn_on", "humidifier.mist"),
    call("humidifier", "turn_off", "humidifier.mist"),
    call("humidifier", "set_humidity", "humidifier.mist", humidity=55),
    call("humidifier", "set_humidity", "humidifier.mist", humidity=15),
    call("humidifier", "set_mode", "humidifier.mist", mode="away"),
    call("humidifier", "set_mode", "humidifier.mist", mode="bogus"),
    disc("humidifier", "hm2", {"name": "Dry", "cmd_t": "hm2/cmd", "cmd_tpl": "s={{value}}",
                               "hum_cmd_t": "hm2/hum_cmd", "hum_cmd_tpl": "{{ value + 1 }}",
                               "pl_on": "1", "pl_off": "0",
                               "mode_cmd_t": "hm2/mode_cmd", "mode_cmd_tpl": "{{ value | upper }}",
                               "modes": ["normal", "boost"], "dev_cla": "dehumidifier",
                               "pl_rst_hum": "reset", "pl_rst_mode": "clr",
                               "curr_hum_t": "hm2/curr", "curr_hum_tpl": "{{ value_json.h }}",
                               "act_t": "hm2/act", "act_tpl": "{{ value_json.a }}",
                               "stat_t": "hm2/state", "val_tpl": "{{ value_json.s }}",
                               "opt": True}),
    call("humidifier", "turn_on", "humidifier.dry"),
    fire("hm2/state", '{"s": "0"}'),
    call("humidifier", "set_humidity", "humidifier.dry", humidity=40),
    call("humidifier", "set_mode", "humidifier.dry", mode="boost"),
    fire("hm2/curr", '{"h": 55}'),
    fire("hm2/curr", '{"h": "reset"}'),
    fire("hm2/act", '{"a": "drying"}'),
    disc("humidifier", "hm3", {"cmd_t": "hm3/cmd", "hum_cmd_t": "hm3/hum_cmd", "dev_cla": None}),
    call("humidifier", "turn_on", "humidifier.mqtt_humidifier"),
    call("humidifier", "set_humidity", "humidifier.mqtt_humidifier", humidity=0),
    call("humidifier", "set_humidity", "humidifier.mqtt_humidifier", humidity=100),
    disc("humidifier", "bhm1", {"command_topic": "x", "target_humidity_command_topic": "y", "min_humidity": 50,
                                "max_humidity": 50}),
    disc("humidifier", "bhm2", {"command_topic": "x", "target_humidity_command_topic": "y", "max_humidity": 101}),
    disc("humidifier", "bhm3", {"command_topic": "x", "target_humidity_command_topic": "y",
                                "modes": ["normal", "None"], "mode_command_topic": "m"}),
    disc("humidifier", "bhm4", {"command_topic": "x", "target_humidity_command_topic": "y", "modes": ["normal"]}),
    disc("humidifier", "bhm5", {"command_topic": "x", "target_humidity_command_topic": "y", "device_class": "fan"}),
    # Lawn mowers: activity state/templates, None/empty/invalid payloads, commands, optimistic mode.
    disc("lawn_mower", "lm1", {"name": "Mower", "uniq_id": "lm1", "act_stat_t": "lm1/act",
                               "strt_mw_cmd_t": "lm1/start", "pause_cmd_t": "lm1/pause",
                               "dock_cmd_t": "lm1/dock", "stop_cmd_t": "lm1/stop"}),
    fire("lm1/act", "mowing"),
    fire("lm1/act", "paused"),
    fire("lm1/act", "returning"),
    fire("lm1/act", "docked"),
    fire("lm1/act", "idle"),
    fire("lm1/act", "error"),
    fire("lm1/act", "None"),
    fire("lm1/act", ""),
    fire("lm1/act", "bogus"),
    call("lawn_mower", "start_mowing", "lawn_mower.mower"),
    call("lawn_mower", "pause", "lawn_mower.mower"),
    call("lawn_mower", "dock", "lawn_mower.mower"),
    call("lawn_mower", "stop", "lawn_mower.mower"),
    disc("lawn_mower", "lm2", {"name": "OptMower", "act_stat_t": "lm2/act", "act_val_tpl": "{{ value_json.a }}",
                               "strt_mw_cmd_t": "lm2/start", "strt_mw_cmd_tpl": "do={{value}}",
                               "pause_cmd_t": "lm2/pause", "pause_mw_cmd_tpl": "{{value|upper}}",
                               "dock_cmd_t": "lm2/dock", "dock_cmd_tpl": "{{value|upper}}",
                               "stop_cmd_t": "lm2/stop", "stop_cmd_tpl": "{{value|upper}}",
                               "opt": True}),
    fire("lm2/act", '{"a": "docked"}'),
    call("lawn_mower", "start_mowing", "lawn_mower.optmower"),
    call("lawn_mower", "pause", "lawn_mower.optmower"),
    call("lawn_mower", "dock", "lawn_mower.optmower"),
    call("lawn_mower", "stop", "lawn_mower.optmower"),
    disc("lawn_mower", "lm3", {"strt_mw_cmd_t": "lm3/start", "dock_cmd_t": "lm3/dock"}),
    call("lawn_mower", "start_mowing", "lawn_mower.mqtt_lawn_mower"),
    call("lawn_mower", "dock", "lawn_mower.mqtt_lawn_mower"),
    disc("lawn_mower", "blm1", {"dock_command_topic": "#"}),
    # Notify: command topic/template, default name, template errors, invalid topic.
    disc("notify", "ntf1", {"cmd_t": "ntf1/send", "name": "Alert", "uniq_id": "ntf1"}),
    call("notify", "send_message", "notify.alert", message="door open"),
    call("notify", "send_message", "notify.alert", message="hi", title="Ignored"),
    disc("notify", "ntf2", {"cmd_t": "ntf2/send", "cmd_tpl": '{"msg":"{{ value }}"}', "ret": True}),
    call("notify", "send_message", "notify.mqtt_notify", message="ping"),
    disc("notify", "ntf_oops", {"cmd_t": "ntf/oops", "cmd_tpl": "{{ 1 / 0 }}", "name": "BadNotify"}),
    call("notify", "send_message", "notify.badnotify", message="boom"),
    disc("notify", "bntf1", {"command_topic": "#"}),
    # Water heaters: state/temp/mode topics, templates, commands, optimistic mode, Fahrenheit.
    disc("water_heater", "wh1", {"name": "Boiler", "uniq_id": "wh1",
                                 "modes": ["off", "eco", "electric", "performance"],
                                 "mode_state_topic": "wh1/mode", "mode_command_topic": "wh1/mode/set",
                                 "current_temperature_topic": "wh1/cur",
                                 "current_temperature_template": "{{ value_json.t }}",
                                 "temperature_state_topic": "wh1/temp", "temperature_command_topic": "wh1/temp/set",
                                 "power_command_topic": "wh1/pow",
                                 "precision": 0.5, "min_temp": 30, "max_temp": 70}),
    fire("wh1/mode", "eco"),
    fire("wh1/mode", "   "),
    fire("wh1/mode", "gas"),
    fire("wh1/mode", "None"),
    fire("wh1/mode", "electric"),
    fire("wh1/cur", '{"t": 48.37}'),
    fire("wh1/cur", '{"t": ""}'),
    fire("wh1/cur", '{"t": "hot"}'),
    fire("wh1/temp", "55"),
    fire("wh1/temp", "None"),
    fire("wh1/temp", "58.5"),
    call("water_heater", "set_temperature", "water_heater.boiler", temperature=60),
    call("water_heater", "set_temperature", "water_heater.boiler", temperature=62, operation_mode="performance"),
    call("water_heater", "set_operation_mode", "water_heater.boiler", operation_mode="eco"),
    call("water_heater", "set_operation_mode", "water_heater.boiler", operation_mode="gas"),
    call("water_heater", "turn_on", "water_heater.boiler"),
    call("water_heater", "turn_off", "water_heater.boiler"),
    disc("water_heater", "wh2", {"name": "OptTank", "temperature_unit": "F", "initial": 120,
                                 "mode_command_topic": "wh2/mode", "mode_command_template": "{{ value | upper }}",
                                 "temperature_command_topic": "wh2/temp",
                                 "temperature_command_template": "{{ value | int }}",
                                 "power_command_topic": "wh2/pow", "payload_on": "1", "payload_off": "0",
                                 "power_command_template": "pwr={{ value }}", "optimistic": True, "retain": True}),
    call("water_heater", "set_temperature", "water_heater.opttank", temperature=50, operation_mode="eco"),
    call("water_heater", "set_operation_mode", "water_heater.opttank", operation_mode="gas"),
    call("water_heater", "turn_on", "water_heater.opttank"),
    call("water_heater", "turn_off", "water_heater.opttank"),
    disc("water_heater", "wh3", {"mode_command_topic": "wh3/mode", "temperature_command_topic": "wh3/temp"}),
    call("water_heater", "set_operation_mode", "water_heater.mqtt_water_heater", operation_mode="eco"),
    call("water_heater", "set_temperature", "water_heater.mqtt_water_heater", temperature=55),
    disc("water_heater", "bwh1", {"mode_command_topic": "#"}),
    disc("water_heater", "bwh2", {"temperature_unit": "K"}),
    disc("water_heater", "bwh3", {"precision": 0.2}),
    # image
    disc("image", "rawimg", {"image_topic": "img/raw", "content_type": "image/png", "name": "Raw Img",
                             "uniq_id": "img1", "device": {"identifiers": ["imgdev1"], "name": "ImgDev"}}),
    image("image.raw_img"),
    fire("img/raw", "\x89PNG\x00"),
    image("image.raw_img"),
    disc("image", "b64img", {"image_topic": "img/b64", "image_encoding": "b64", "name": "B64 Img"}),
    fire("img/b64", "aGVsbG8="),
    image("image.b64_img"),
    fire("img/b64", "bad!"),
    image("image.b64_img"),
    disc("image", "urlimg", {"url_topic": "img/url", "url_template": "{{ value_json.u }}", "name": "URL Img"}),
    fire("img/url", '{"u": "https://example.com/pic.jpg"}'),
    fire("img/url", '{"u": "not-a-url"}'),
    fire("img/url", "not-json"),
    image("image.nope"),
    disc("image", "bi1", {"name": "No topic"}),
    disc("image", "bi2", {"image_topic": "bi2/i", "url_topic": "bi2/u"}),
    disc("image", "bi3", {"url_topic": "bi3/u", "content_type": "image/png"}),
    disc("image", "bi4", {"image_topic": "bi4/i", "image_encoding": "b32"}),
    # Vacuum: activity states, fan_speed persistence/default, segments, commands, invalid configs.
    disc("vacuum", "vac1", {"name": "Robo", "uniq_id": "vac1",
                            "state_topic": "vac1/state", "command_topic": "vac1/cmd",
                            "set_fan_speed_topic": "vac1/fan", "fan_speed_list": ["low", "medium", "high"],
                            "send_command_topic": "vac1/send",
                            "clean_segments_command_topic": "vac1/seg",
                            "clean_segments_command_template": '{"segs":{{ value | tojson }}}',
                            "supported_features": ["start", "pause", "stop", "return_home", "fan_speed", "send_command", "locate", "clean_spot"]}),
    fire("vac1/state", '{"state": "docked"}'),
    fire("vac1/state", '{"state": "cleaning", "fan_speed": "high", "segments": {"1": "Kitchen", "2": "Hall"}}'),
    fire("vac1/state", '{"state": "paused"}'),
    fire("vac1/state", '{"state": "returning"}'),
    fire("vac1/state", '{"state": "idle"}'),
    fire("vac1/state", '{"state": "error"}'),
    fire("vac1/state", '{"state": "bogus"}'),
    fire("vac1/state", '{"state": null, "fan_speed": "low"}'),
    fire("vac1/state", "not-json"),
    fire("vac1/state", "[1, 2]"),
    call("vacuum", "start", "vacuum.robo"),
    call("vacuum", "pause", "vacuum.robo"),
    call("vacuum", "stop", "vacuum.robo"),
    call("vacuum", "return_to_base", "vacuum.robo"),
    call("vacuum", "clean_spot", "vacuum.robo"),
    call("vacuum", "locate", "vacuum.robo"),
    call("vacuum", "set_fan_speed", "vacuum.robo", fan_speed="medium"),
    call("vacuum", "set_fan_speed", "vacuum.robo", fan_speed="turbo"),
    call("vacuum", "send_command", "vacuum.robo", command="go"),
    call("vacuum", "send_command", "vacuum.robo", command="spot", params={"x": 10, "y": 20}),
    disc("vacuum", "vac2", {"state_topic": "vac2/state", "command_topic": "vac2/cmd",
                            "payload_start": "GO", "payload_stop": "HALT", "retain": True}),
    fire("vac2/state", '{"state": "cleaning"}'),
    call("vacuum", "start", "vacuum.mqtt_state_vacuum"),
    call("vacuum", "stop", "vacuum.mqtt_state_vacuum"),
    call("vacuum", "pause", "vacuum.mqtt_state_vacuum"),
    disc("vacuum", "bvac1", {"clean_segments_command_topic": "vac/seg"}),
    disc("vacuum", "bvac2", {"command_topic": "#"}),
    disc("vacuum", "bvac3", {"supported_features": ["bogus"]}),
    # Triggers (trigger.py), attached as async_initialize_triggers does.
    trig("t1", "trigger: mqtt\ntopic: trig/a\n"),
    trig("t2", "trigger: mqtt\ntopic: \"trig/{{ room }}\"\npayload: \"on\"\nvalue_template: \"{{ value_json.state }}\"\nqos: 1\n",
         {"room": "b"}),
    trig("t3", "trigger: mqtt\ntopic: trig/c\npayload: \"{{ 'x' ~ 1 }}\"\nencoding: ''\n"),
    trig("t4", "trigger: mqtt\ntopic: trig/d/+\nencoding: ''\nid: raw\n"),
    trig("bad topic", "trigger: mqtt\ntopic: \"trig/#/x\"\n"),
    trig("bad rendered topic", "trigger: mqtt\ntopic: \"{{ 'trig/#/x' }}\"\n"),
    trig("bad qos", "trigger: mqtt\ntopic: trig/q\nqos: 3\n"),
    trig("bad encoding", "trigger: mqtt\ntopic: trig/q\nencoding: nope\n"),
    fire("trig/a", "hello"),
    fire("trig/a", '{"x": [1, 2]}'),
    fire("trig/b", '{"state": "on"}'),
    fire("trig/b", '{"state": "off"}'),
    fire("trig/b", "notjson"),
    fire("trig/c", "x1"),
    fire("trig/d/e", '{"n": 1}'),
    {"op": "untrigger", "name": "t1"},
    fire("trig/a", "hello"),
]


async def main_async():
    with english_translations([*PLATFORMS, "mqtt", "homeassistant"]):
        result = {"mqtt": await run(STEPS)}
    with open(sys.argv[1], "w", encoding="utf-8") as f:
        json.dump(result, f, indent=1, ensure_ascii=False)
        f.write("\n")


asyncio.run(main_async())
