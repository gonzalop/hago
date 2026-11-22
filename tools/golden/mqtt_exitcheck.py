"""Stage 4 exit check: pinned Home Assistant on a config dir against local mosquitto.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/mqtt_exitcheck.py <config dir> <out.json>
        [--snapshot <file>] [--broker host:port] [--prefix <prefix>] [--time <iso>]

The config dir is copied first; nothing is written to it. The copy is
started once with the pinned release's storage (its stores migrated, as
when a user upgrades before switching) and kept as <out>.config for hago.
A fresh temp copy is then started against the local mosquitto broker
(replaying --snapshot if given), and states, MQTT entity/device registries,
names and WARNING+ logs are recorded.
"""

import argparse
import asyncio
import base64
from datetime import UTC, datetime
import json
import logging
import os
import re
import shutil
import sys
import tempfile
import time
import types

sys.path.insert(0, ".")
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import paho.mqtt.client as paho  # noqa: E402
import pytest_homeassistant.patch_time  # noqa: E402, F401
from freezegun import freeze_time  # noqa: E402

from homeassistant import bootstrap, config as conf_util, config_entries, loader, requirements  # noqa: E402
from homeassistant.components import camera as _ha_camera  # noqa: E402, F401
from homeassistant.components.mqtt import config_flow as _mqtt_config_flow  # noqa: E402, F401
from homeassistant.core import HomeAssistant  # noqa: E402
from homeassistant.core_config import async_process_ha_core_config  # noqa: E402
from homeassistant.helpers import device_registry as dr, entity_registry as er, translation  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402
from onboarding_transcript import english_translations  # noqa: E402

PLATFORMS = (
    "alarm_control_panel", "binary_sensor", "button", "camera", "climate", "cover", "date", "datetime",
    "device_tracker", "event", "fan", "humidifier", "image", "lawn_mower", "light", "lock", "notify",
    "number", "scene", "select", "sensor", "siren", "switch", "text", "time", "update", "vacuum",
    "valve", "water_heater",
)


async def _no_pip(*_args, **_kwargs):
    return None


requirements.RequirementsManager._async_process_integration = _no_pip
requirements.RequirementsManager.async_process_requirements = _no_pip

STAGE3_DOMAINS = [
    "zone", "person", "input_boolean", "input_button", "input_number", "input_text", "input_select",
    "input_datetime", "counter", "timer", "schedule", "tag", "group", "template",
]


class Capture(logging.Handler):
    def __init__(self, level):
        super().__init__(level)
        self.lines = []

    def emit(self, record):
        msg = record.getMessage().split("\nTraceback (most recent call last):", 1)[0]
        self.lines.append([record.levelname, record.name, msg])


def plain(v):
    if isinstance(v, dict):
        return {str(k): plain(x) for k, x in v.items()}
    if isinstance(v, (list, tuple, set)):
        return [plain(x) for x in v]
    if isinstance(v, (str, int, float, bool)) or v is None:
        return v
    if hasattr(v, "isoformat"):
        return v.isoformat()
    return str(v)


def parse_snapshot(path: str, prefix: str) -> list[tuple[str, bytes, int, bool]]:
    msgs = []
    with open(path, encoding="utf-8") as f:
        for lineno, raw in enumerate(f, 1):
            line = raw.rstrip("\r\n")
            if not line.strip():
                continue
            if line.lstrip().startswith("{"):
                obj = json.loads(line)
                topic = obj["topic"].replace("{prefix}", prefix)
                qos = int(obj.get("qos", 1))
                retain = bool(obj.get("retain", True))
                if "payload_b64" in obj:
                    payload = base64.b64decode(obj["payload_b64"])
                else:
                    p = obj.get("payload", "")
                    if not isinstance(p, str):
                        p = json.dumps(p, separators=(",", ":"), ensure_ascii=False)
                    payload = p.replace("{prefix}", prefix).encode("utf-8")
                msgs.append((topic, payload, qos, retain))
            else:
                parts = line.split("\t", 3)
                if len(parts) != 4:
                    raise ValueError(f"{path}:{lineno}: expected 4 tab-separated fields")
                retain = parts[0] == "1"
                qos = int(parts[1])
                payload = bytes.fromhex(parts[2])
                topic = parts[3].replace("{prefix}", prefix)
                msgs.append((topic, payload, qos, retain))
    return msgs


def replay_snapshot(broker: str, msgs: list[tuple[str, bytes, int, bool]]) -> list[str]:
    host, port_s = broker.rsplit(":", 1)
    port = int(port_s)
    client = paho.Client(paho.CallbackAPIVersion.VERSION2, protocol=paho.MQTTv5)
    connected = False

    def on_connect(_c, _u, _f, rc, _props=None):
        nonlocal connected
        connected = rc == 0

    client.on_connect = on_connect
    client.connect(host, port, 60)
    client.loop_start()
    try:
        deadline = time.monotonic() + 5.0
        while not connected and time.monotonic() < deadline:
            time.sleep(0.05)
        if not connected:
            raise RuntimeError(f"failed to connect to broker {broker}")
        infos = []
        retained_topics = []
        seen = set()
        for topic, payload, qos, retain in msgs:
            infos.append(client.publish(topic, payload, qos=max(qos, 1), retain=retain))
            if retain and topic not in seen:
                seen.add(topic)
                retained_topics.append(topic)
        for info in infos:
            info.wait_for_publish(timeout=5.0)
        return retained_topics
    finally:
        client.loop_stop()
        client.disconnect()


def clear_topics(broker: str, topics: list[str]) -> None:
    if not topics:
        return
    host, port_s = broker.rsplit(":", 1)
    port = int(port_s)
    client = paho.Client(paho.CallbackAPIVersion.VERSION2, protocol=paho.MQTTv5)
    try:
        client.connect(host, port, 60)
        client.loop_start()
        infos = [client.publish(t, b"", qos=1, retain=True) for t in topics]
        for info in infos:
            info.wait_for_publish(timeout=5.0)
    finally:
        client.loop_stop()
        client.disconnect()


def prepare_temp_config(cfg: str, broker: str, prefix: str) -> None:
    # Substitute {prefix} in YAML files when running against a shared broker.
    for root, _dirs, files in os.walk(cfg):
        for name in files:
            if name.endswith((".yaml", ".yml")):
                p = os.path.join(root, name)
                with open(p, encoding="utf-8") as f:
                    text = f.read()
                if "{prefix}" in text:
                    with open(p, "w", encoding="utf-8") as f:
                        f.write(text.replace("{prefix}", prefix))

    host, port_s = broker.rsplit(":", 1)
    port = int(port_s)
    ce_path = os.path.join(cfg, ".storage", "core.config_entries")
    if os.path.exists(ce_path):
        with open(ce_path, encoding="utf-8") as f:
            ce_text = f.read()
        if "{prefix}" in ce_text:
            ce_text = ce_text.replace("{prefix}", prefix)
        ce = json.loads(ce_text)
        for entry in ce.get("data", {}).get("entries", []):
            if entry.get("domain") != "mqtt":
                continue
            data = entry.setdefault("data", {})
            data["broker"] = host
            data["port"] = port
            for k in ("username", "password", "certificate", "client_key", "client_cert", "tls_insecure"):
                data.pop(k, None)
            opts = entry.setdefault("options", {})
            if prefix:
                dp = opts.get("discovery_prefix", "homeassistant")
                if not dp.startswith(prefix):
                    opts["discovery_prefix"] = prefix + dp
                opts["birth_message"] = {}
                opts["will_message"] = {}
        with open(ce_path, "w", encoding="utf-8") as f:
            json.dump(ce, f, indent=2, ensure_ascii=False)


def device_key(d: dr.DeviceEntry) -> str:
    if d.identifiers:
        return "id:" + json.dumps(sorted([list(i) for i in d.identifiers]), separators=(",", ":"))
    if d.connections:
        return "conn:" + json.dumps(sorted([list(c) for c in d.connections]), separators=(",", ":"))
    return d.id


def strip_prefix(v, prefix: str):
    if not prefix:
        return v
    if isinstance(v, str):
        return v.replace(prefix, "")
    if isinstance(v, list):
        return [strip_prefix(x, prefix) for x in v]
    if isinstance(v, dict):
        return {k: strip_prefix(val, prefix) for k, val in v.items()}
    return v


def collect_records(hass: HomeAssistant, entry_id: str, cfg: str, prefix: str, logs: list[list[str]]) -> dict:
    dev_reg = dr.async_get(hass)
    ent_reg = er.async_get(hass)
    dev_keys = {d.id: device_key(d) for d in dev_reg.devices}

    states = {}
    for s in sorted(hass.states.async_all(), key=lambda s: s.entity_id):
        state = s.state
        if s.domain == "button" and state not in ("unknown", "unavailable"):
            state = "{pressed}"
        if s.domain == "scene" and state not in ("unknown", "unavailable"):
            state = "{activated}"
        if s.domain == "event" and state not in ("unknown", "unavailable"):
            state = "{triggered}"
        if s.domain == "notify" and state not in ("unknown", "unavailable"):
            state = "{notified}"
        if s.domain == "image" and state not in ("unknown", "unavailable"):
            state = "{updated}"
        attrs = plain(dict(s.attributes))
        if s.domain in ("camera", "image"):
            if "access_token" in attrs:
                attrs["access_token"] = "{token}"
            if "entity_picture" in attrs:
                attrs["entity_picture"] = re.sub(r"token=\w+", "token={token}", attrs["entity_picture"])
        states[s.entity_id] = strip_prefix({"state": state, "attributes": attrs}, prefix)

    entities = []
    for e in sorted(ent_reg.entities.values(), key=lambda e: e.entity_id):
        if e.platform != "mqtt":
            continue
        entities.append(strip_prefix({
            "entity_id": e.entity_id,
            "unique_id": e.unique_id,
            "device": dev_keys.get(e.device_id) if e.device_id else None,
            "name": e.name,
            "original_name": e.original_name,
            "has_entity_name": e.has_entity_name,
            "disabled_by": e.disabled_by,
            "hidden_by": e.hidden_by,
            "entity_category": e.entity_category,
            "original_icon": e.original_icon,
            "original_device_class": e.original_device_class,
            "capabilities": plain(e.capabilities),
            "supported_features": e.supported_features,
            "translation_key": e.translation_key,
            "unit_of_measurement": e.unit_of_measurement,
            "area_id": e.area_id,
            "aliases": sorted(a for a in e.aliases if isinstance(a, str)),
            "labels": sorted(a for a in e.labels if isinstance(a, str)),
        }, prefix))

    devices = []
    for d in sorted(dr.async_entries_for_config_entry(dev_reg, entry_id), key=device_key):
        devices.append(strip_prefix({
            "key": device_key(d),
            "identifiers": sorted(list(i) for i in d.identifiers),
            "connections": sorted(list(c) for c in d.connections),
            "name": d.name,
            "name_by_user": d.name_by_user,
            "manufacturer": d.manufacturer,
            "model": d.model,
            "model_id": d.model_id,
            "sw_version": d.sw_version,
            "hw_version": d.hw_version,
            "serial_number": d.serial_number,
            "configuration_url": d.configuration_url,
            "via_device": dev_keys.get(d.via_device_id) if d.via_device_id else None,
            "area_id": d.area_id,
            "disabled_by": d.disabled_by,
        }, prefix))

    norm_logs = [[lv, n, m.replace(cfg, "<config>").replace(prefix, "") if prefix else m.replace(cfg, "<config>")]
                 for lv, n, m in logs]
    return {"states": states, "entities": entities, "devices": devices, "logs": norm_logs}


async def run_ha(cfg: str, prefix: str) -> dict:
    hass = HomeAssistant(cfg)
    hass.config.skip_pip = True
    cap = Capture(logging.WARNING)
    logging.getLogger().addHandler(cap)
    try:
        loader.async_setup(hass)
        config = await conf_util.async_hass_config_yaml(hass)
        # Omit YAML entity platform sections (e.g. sensor: platform: statistics)
        # that stage 4 does not set up when mqtt forwards entity platforms; YAML
        # MQTT entities live under config["mqtt"].
        for p in PLATFORMS:
            config.pop(p, None)
        hass.config_entries = config_entries.ConfigEntries(hass, config)
        if not await bootstrap.async_load_base_functionality(hass):
            raise RuntimeError("base functionality failed")
        await async_process_ha_core_config(hass, config.get("homeassistant", {}))
        await translation.async_load_integrations(hass, {"homeassistant", "mqtt", *PLATFORMS, *STAGE3_DOMAINS})
        hass.config.components.update({"http", "file_upload"})
        hass.http = types.SimpleNamespace(register_view=lambda view: None)

        for d in ("homeassistant", "persistent_notification"):
            await async_setup_component(hass, d, config)
        for d in STAGE3_DOMAINS:
            await async_setup_component(hass, d, config)
        if not await async_setup_component(hass, "mqtt", config):
            raise RuntimeError("mqtt setup failed")

        await hass.async_start()
        await hass.async_block_till_done()

        # Wait until MQTT connects, pending subscriptions flush, and entity/device/state
        # snapshots stay unchanged for 1.5s (handles large pre-populated registries where
        # counts do not change while restored entities come alive).
        mqtt_data = hass.data.get("mqtt")
        deadline = time.monotonic() + 10.0
        client = None
        while time.monotonic() < deadline:
            client = getattr(mqtt_data, "client", None) if mqtt_data is not None else None
            if client is not None and client.connected:
                break
            await asyncio.sleep(0.05)
        else:
            raise RuntimeError("HA MQTT client did not connect to broker within 10s")

        dev_reg = dr.async_get(hass)
        ent_reg = er.async_get(hass)
        last_sig = None
        stable_since = time.monotonic()
        deadline = stable_since + 30.0
        while time.monotonic() < deadline:
            await hass.async_block_till_done()
            if getattr(client, "_pending_subscriptions", None):
                stable_since = time.monotonic()
                await asyncio.sleep(0.1)
                continue
            states_sig = tuple((s.entity_id, s.state) for s in sorted(hass.states.async_all(), key=lambda x: x.entity_id))
            devs_sig = tuple((d.id, d.name, d.model, d.sw_version) for d in dev_reg.devices)
            sig = (len(ent_reg.entities), devs_sig, states_sig)
            if sig != last_sig:
                last_sig = sig
                stable_since = time.monotonic()
            elif time.monotonic() - stable_since >= 1.5:
                break
            await asyncio.sleep(0.1)

        entries = hass.config_entries.async_entries("mqtt")
        entry_id = entries[0].entry_id if entries else ""
        rec = collect_records(hass, entry_id, cfg, prefix, cap.lines)
        await hass.async_stop(force=True)
        return rec
    finally:
        logging.getLogger().removeHandler(cap)


async def upgrade(cfg: str) -> None:
    hass = HomeAssistant(cfg)
    hass.config.skip_pip = True
    loader.async_setup(hass)
    config = await conf_util.async_hass_config_yaml(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, config)
    if not await bootstrap.async_load_base_functionality(hass):
        raise RuntimeError("base functionality failed")
    await async_process_ha_core_config(hass, config.get("homeassistant", {}))
    await hass.async_stop(force=True)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("config_dir")
    ap.add_argument("out_json")
    ap.add_argument("--snapshot", default="")
    ap.add_argument("--broker", default="127.0.0.1:1883")
    ap.add_argument("--prefix", default="")
    ap.add_argument("--time", default="2026-11-21T12:00:00+00:00")
    args = ap.parse_args()

    at = datetime.fromisoformat(args.time).astimezone(UTC)
    ignore = shutil.ignore_patterns(".ssh", "*.bin", "*.log*", ".cache", "deps", "tts", "www")
    upgraded = os.path.splitext(args.out_json)[0] + ".config"
    shutil.rmtree(upgraded, ignore_errors=True)
    shutil.copytree(args.config_dir, upgraded, ignore=ignore, symlinks=True)
    with freeze_time(at):
        asyncio.run(upgrade(upgraded))

    retained = []
    try:
        if args.snapshot:
            msgs = parse_snapshot(args.snapshot, args.prefix)
            retained = replay_snapshot(args.broker, msgs)
        with tempfile.TemporaryDirectory() as tmp:
            cfg = os.path.join(tmp, "config")
            shutil.copytree(upgraded, cfg, symlinks=True)
            prepare_temp_config(cfg, args.broker, args.prefix)
            with freeze_time(at, tick=True), english_translations([*PLATFORMS, *STAGE3_DOMAINS, "mqtt", "homeassistant"]):
                rec = asyncio.run(run_ha(cfg, args.prefix))
        text = json.dumps({"time": at.isoformat(), **rec}, indent=1, ensure_ascii=False)
        with open(args.out_json, "w", encoding="utf-8") as f:
            f.write(text + "\n")
    finally:
        if args.prefix and retained:
            clear_topics(args.broker, retained)


main()
