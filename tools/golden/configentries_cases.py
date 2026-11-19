"""Record config entry goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/configentries_cases.py <out.json>

Each scenario seeds .storage/core.config_entries (and optionally the device
registry), loads it the way bootstrap does and runs steps against
hass.config_entries with two mock integrations:

- golden: a config flow handler at version 1.2, async_setup_entry,
  async_unload_entry, async_migrate_entry and async_remove_entry;
- golden_nounload: a handler at version 1.1 with only async_setup_entry.

What an entry does comes from its data: "setup" is a list of outcomes, one
per attempt ("ok", "not_ready:<msg>", "not_ready_after:<secs>:<msg>",
"error:<msg>", "exception:<msg>"), "unload" ("ok", "error:<msg>"),
"migrate" ("ok", "error:<msg>", "exception:<msg>"), "forward" (entity domains)
and "entities" (sensors the forwarded platform adds). Every step records
its result, the entries as the WS API sends them, the dispatched changes,
the integration hooks called, the registries, states and log lines.
internal/configentries' golden test replays them.
"""

import asyncio
from datetime import UTC, datetime, timedelta
import json
import logging
import os
import sys
import tempfile
from typing import Any

sys.path.insert(0, ".")

import pytest_homeassistant.patch_time  # noqa: E402, F401

from freezegun import freeze_time  # noqa: E402
from pytest_homeassistant.common import (  # noqa: E402
    MockModule,
    MockPlatform,
    async_fire_time_changed,
    mock_integration,
    mock_platform,
)

from homeassistant import bootstrap, config_entries, loader  # noqa: E402
from homeassistant.components.sensor import SensorEntity  # noqa: E402
from homeassistant.core import HomeAssistant, callback  # noqa: E402
from homeassistant.exceptions import ConfigEntryError, ConfigEntryNotReady  # noqa: E402
from homeassistant.helpers import (  # noqa: E402
    device_registry as dr,
    entity_registry as er,
    issue_registry as ir,
)
from homeassistant.helpers.device_registry import DeviceInfo  # noqa: E402
from homeassistant.helpers.dispatcher import async_dispatcher_connect  # noqa: E402
from homeassistant.helpers.json import json_bytes  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402
from homeassistant.util import dt as dt_util  # noqa: E402
from homeassistant.util.json import json_loads  # noqa: E402

AT = datetime(2026, 6, 15, 12, tzinfo=UTC)
SEEDED = "2026-06-14T12:00:00+00:00"


def entry(entry_id, domain="golden", title=None, **kw):
    """A stored entry (as_dict) with defaults."""
    out = {
        "created_at": SEEDED,
        "data": kw.pop("data", {}),
        "discovery_keys": {},
        "disabled_by": None,
        "domain": domain,
        "entry_id": entry_id,
        "minor_version": 2 if domain == "golden" else 1,
        "modified_at": SEEDED,
        "options": {},
        "pref_disable_new_entities": False,
        "pref_disable_polling": False,
        "source": "user",
        "subentries": [],
        "title": title or entry_id.title(),
        "unique_id": None,
        "version": 1,
    }
    out.update(kw)
    return out


SENSOR = {"unique_id": "s1", "name": "Temp", "state": 21.5, "device": "hub"}

SCENARIOS: dict[str, dict[str, Any]] = {
    "lifecycle": {
        "entries": [
            entry("e1", data={"setup": ["ok", "ok"], "unload": "ok"}),
            entry("e2", disabled_by="user", data={"setup": ["ok"]}),
            entry("e3", domain="missing"),
            entry("e4", source="ignore", unique_id="ignored-1"),
            entry("e5", domain="golden_nounload", data={"setup": ["ok", "ok"]}),
        ],
        "steps": [
            {"op": "setup_domain", "domain": "golden"},
            {"op": "setup_domain", "domain": "golden_nounload"},
            {"op": "start"},
            {"op": "unload", "entry": "e1"},
            {"op": "unload", "entry": "e1"},
            {"op": "setup", "entry": "e1"},
            {"op": "setup", "entry": "e1"},
            {"op": "reload", "entry": "e1"},
            {"op": "reload", "entry": "e5"},
            {"op": "unload", "entry": "e5"},
            {"op": "remove", "entry": "e5"},
            {"op": "unload", "entry": "e3"},
            {"op": "remove", "entry": "e3"},
            {"op": "remove", "entry": "e1"},
            {"op": "remove", "entry": "nope"},
            {"op": "store"},
        ],
    },
    "retry": {
        "entries": [
            entry("r1", data={"setup": ["not_ready:Device offline", "not_ready:", "ok"]}),
            entry("r2", data={"setup": ["not_ready_after:120:Rate limited", "error:Gave up"]}),
        ],
        "steps": [
            {"op": "setup_domain", "domain": "golden"},
            {"op": "start"},
            {"op": "advance", "seconds": 9},
            {"op": "advance", "seconds": 2},
            {"op": "advance", "seconds": 120},
            {"op": "store"},
        ],
    },
    "retry_running": {
        "entries": [
            entry("r3", data={"setup": ["not_ready:Later", "ok"], "unload": "ok"}),
        ],
        "steps": [
            {"op": "start"},
            {"op": "setup_domain", "domain": "golden"},
            {"op": "reload", "entry": "r3"},
            {"op": "advance", "seconds": 60},
        ],
    },
    "errors": {
        "entries": [
            entry("x1", data={"setup": ["error:Bad config"]}),
            entry("x2", data={"setup": ["error:"]}),
            entry("x3", data={"setup": ["exception:boom"]}),
            entry("x4", data={"setup": ["ok"], "unload": "error:stuck"}),
        ],
        "steps": [
            {"op": "setup_domain", "domain": "golden"},
            {"op": "unload", "entry": "x1"},
            {"op": "setup", "entry": "x1"},
            {"op": "unload", "entry": "x4"},
            {"op": "unload", "entry": "x4"},
            {"op": "reload", "entry": "x4"},
            {"op": "remove", "entry": "x4"},
        ],
    },
    "migration": {
        "entries": [
            entry("m1", minor_version=1, data={"setup": ["ok"], "migrate": "ok"}),
            entry("m2", minor_version=1, data={"setup": ["ok"], "migrate": "error:Too old"}),
            entry("m3", minor_version=1, data={"setup": ["ok"], "migrate": "exception:cannot"}),
            entry("m4", version=3, data={"setup": ["ok"]}),
            entry("m5", domain="golden_nounload", minor_version=2, data={"setup": ["ok"]}),
            entry("m6", domain="golden_nounload", version=0, data={"setup": ["ok"]}),
        ],
        "steps": [
            {"op": "setup_domain", "domain": "golden"},
            {"op": "setup_domain", "domain": "golden_nounload"},
            {"op": "unload", "entry": "m2"},
            {"op": "store"},
        ],
    },
    "forward": {
        "entries": [
            entry("f1", data={"setup": ["ok"] * 4, "unload": "ok", "forward": ["sensor"], "entities": [SENSOR]}),
        ],
        "steps": [
            {"op": "setup_domain", "domain": "golden"},
            {"op": "start"},
            {"op": "disable", "entry": "f1"},
            {"op": "enable", "entry": "f1"},
            {"op": "entity_update", "entity_id": "sensor.hub_temp", "changes": {"disabled_by": "user"}},
            {"op": "advance", "seconds": 31},
            {"op": "entity_update", "entity_id": "sensor.hub_temp", "changes": {"disabled_by": None}},
            {"op": "advance", "seconds": 31},
            {"op": "update", "entry": "f1", "changes": {"pref_disable_polling": True}},
            {"op": "remove", "entry": "f1"},
            {"op": "store"},
        ],
    },
    "update": {
        "entries": [
            entry("u1", unique_id="abc", data={"setup": ["ok", "ok"], "unload": "ok"}),
            entry("u2", unique_id="abc", data={"setup": ["ok"]}),
            entry("u3", unique_id="abc", source="ignore"),
            entry("u4", domain="golden_nounload", unique_id="abc"),
        ],
        "steps": [
            {"op": "update", "entry": "u2", "changes": {"unique_id": "def"}},
            {"op": "update", "entry": "u2", "changes": {"unique_id": "abc"}},
            {"op": "update", "entry": "u1", "changes": {"title": "Renamed", "options": {"x": 1}}},
            {"op": "update", "entry": "u1", "changes": {"title": "Renamed"}},
            {"op": "update", "entry": "u1", "changes": {"data": {"setup": ["ok"], "extra": [1, 2]},
                                                        "pref_disable_new_entities": True}},
            {"op": "remove", "entry": "u1"},
            {"op": "store"},
        ],
    },
    "device_cleanup": {
        "entries": [entry("d1", data={"setup": ["ok"]})],
        "devices": [
            {"id": "dev_kept", "config_entry_id": "d1"},
            {"id": "dev_gone_entry", "config_entry_id": "gone"},
        ],
        "steps": [
            {"op": "setup_domain", "domain": "golden"},
            {"op": "start"},
            {"op": "advance", "seconds": 9},
            {"op": "advance", "seconds": 2},
        ],
    },
}


def device(spec):
    """A stored device (core.device_registry 3.4 shape) for spec."""
    return {
        "area_id": None, "config_entry_id": spec["config_entry_id"], "config_subentry_id": None,
        "configuration_url": None, "connections": [], "created_at": SEEDED, "disabled_by": None,
        "entry_type": None, "hw_version": None, "id": spec["id"], "identifiers": [["golden", spec["id"]]],
        "labels": [], "composite_device_id": None, "composite_primary_config_entry": None, "split_at": None,
        "manufacturer": None, "model": None, "model_id": None, "modified_at": SEEDED, "name_by_user": None,
        "name": spec["id"], "has_composite_identifiers": False, "primary_config_entry": spec["config_entry_id"],
        "serial_number": None, "sw_version": None, "via_device_id": None,
    }


class Capture(logging.Handler):
    """WARNING+ lines and the INFO lines about retries."""

    def __init__(self):
        super().__init__(logging.DEBUG)
        self.lines = []

    def emit(self, record):
        msg = record.getMessage()
        if record.levelno >= logging.WARNING or (record.levelno == logging.INFO and "Retrying" in msg):
            self.lines.append([record.levelname, msg])

    def take(self):
        out, self.lines = self.lines, []
        return out


class GoldenSensor(SensorEntity):
    _attr_has_entity_name = True

    def __init__(self, spec):
        self._attr_unique_id = spec["unique_id"]
        self._attr_name = spec["name"]
        self._attr_native_value = spec["state"]
        if spec.get("device"):
            self._attr_device_info = DeviceInfo(identifiers={("golden", spec["device"])}, name=spec["device"].title())


def outcome(text):
    kind, _, rest = text.partition(":")
    return kind, rest


class Hooks:
    """The mock integrations' hooks; calls records what ran."""

    def __init__(self, hass):
        self.hass = hass
        self.calls = []
        self.attempts = {}

    async def setup_entry(self, hass, entry):
        self.calls.append(["setup", entry.entry_id])
        n = self.attempts.get(entry.entry_id, 0)
        self.attempts[entry.entry_id] = n + 1
        plan = entry.data.get("setup", ["ok"])
        kind, rest = outcome(plan[min(n, len(plan) - 1)])
        if kind == "not_ready":
            raise ConfigEntryNotReady(*([rest] if rest else []))
        if kind == "not_ready_after":
            secs, _, msg = rest.partition(":")
            raise ConfigEntryNotReady(*([msg] if msg else []), retry_after=float(secs))
        if kind == "error":
            raise ConfigEntryError(*([rest] if rest else []))
        if kind == "exception":
            raise RuntimeError(rest)
        entry.async_on_unload(lambda: self.calls.append(["on_unload", entry.entry_id]))
        entry.async_on_unload(entry.add_update_listener(self.update_listener))
        if forward := entry.data.get("forward"):
            await hass.config_entries.async_forward_entry_setups(entry, forward)

    async def update_listener(self, hass, entry):
        self.calls.append(["update_listener", entry.entry_id])

    async def unload_entry(self, hass, entry):
        self.calls.append(["unload", entry.entry_id])
        kind, rest = outcome(entry.data.get("unload", "ok"))
        if kind == "error":
            raise RuntimeError(rest)
        if forward := entry.data.get("forward"):
            await hass.config_entries.async_unload_platforms(entry, forward)

    async def migrate_entry(self, hass, entry):
        self.calls.append(["migrate", entry.entry_id])
        kind, rest = outcome(entry.data.get("migrate", "ok"))
        if kind == "exception":
            raise RuntimeError(rest)
        if kind == "error":
            raise ConfigEntryError(*([rest] if rest else []))
        hass.config_entries.async_update_entry(entry, minor_version=2)

    async def remove_entry(self, hass, entry):
        self.calls.append(["remove", entry.entry_id])

    async def sensor_setup_entry(self, hass, entry, add_entities):
        self.calls.append(["sensor_setup", entry.entry_id])
        add_entities([GoldenSensor(s) for s in entry.data.get("entities", [])])


class GoldenFlow(config_entries.ConfigFlow):
    VERSION = 1
    MINOR_VERSION = 2


class NoUnloadFlow(config_entries.ConfigFlow):
    VERSION = 1
    MINOR_VERSION = 1


def mock(hass, hooks):
    mock_integration(hass, MockModule(
        "golden", async_setup_entry=hooks.setup_entry, async_unload_entry=hooks.unload_entry,
        async_migrate_entry=hooks.migrate_entry, async_remove_entry=hooks.remove_entry))
    mock_platform(hass, "golden.config_flow")
    mock_platform(hass, "golden.sensor", MockPlatform(async_setup_entry=hooks.sensor_setup_entry))
    config_entries.HANDLERS["golden"] = GoldenFlow
    mock_integration(hass, MockModule("golden_nounload", async_setup_entry=hooks.setup_entry))
    mock_platform(hass, "golden_nounload.config_flow")
    config_entries.HANDLERS["golden_nounload"] = NoUnloadFlow


def plain(v):
    return json_loads(json_bytes(v))


async def run(scenario, config_dir, frozen):
    store = os.path.join(config_dir, ".storage")
    os.makedirs(store)
    with open(os.path.join(store, "core.config_entries"), "w") as f:
        json.dump({"version": 1, "minor_version": 5, "key": "core.config_entries",
                   "data": {"entries": scenario["entries"]}}, f)
    if devs := scenario.get("devices"):
        with open(os.path.join(store, "core.device_registry"), "w") as f:
            json.dump({"version": 3, "minor_version": 4, "key": "core.device_registry",
                       "data": {"devices": [device(d) for d in devs], "child_devices": [], "deleted_devices": []}}, f)
    hass = HomeAssistant(config_dir)
    hass.config.skip_pip = True
    await hass.config.async_set_time_zone("UTC")
    loader.async_setup(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, {})
    hooks = Hooks(hass)
    mock(hass, hooks)
    cap = Capture()
    logging.getLogger().addHandler(cap)
    logging.getLogger().setLevel(logging.INFO)
    changes = []
    out = []
    try:
        if not await bootstrap.async_load_base_functionality(hass):
            raise RuntimeError("base functionality failed")
        async_dispatcher_connect(hass, config_entries.SIGNAL_CONFIG_ENTRY_CHANGED,
                                 callback(lambda change, e: changes.append([str(change), e.entry_id])))
        ent_reg, dev_reg, iss_reg = er.async_get(hass), dr.async_get(hass), ir.async_get(hass)

        def snapshot(step, result):
            rec = {"step": step}
            if result is not None:
                rec["result"] = result
            rec["entries"] = [plain(e.as_json_fragment) for e in hass.config_entries.async_entries()]
            rec["changes"] = list(changes)
            changes.clear()
            rec["calls"] = list(hooks.calls)
            hooks.calls.clear()
            rec["entities"] = sorted([e.entity_id, e.config_entry_id, e.disabled_by and str(e.disabled_by),
                                      e.device_id and dev_reg.async_get(e.device_id).name]
                                     for e in ent_reg.entities.values())
            rec["devices"] = sorted([d.name, d.config_entry_id, d.disabled_by and str(d.disabled_by)]
                                    for d in dev_reg.devices)
            rec["issues"] = sorted([i.domain, i.issue_id, i.translation_key, i.translation_placeholders]
                                   for i in iss_reg.issues.values())
            rec["states"] = {s.entity_id: s.state for s in hass.states.async_all()}
            rec["logs"] = cap.take()
            out.append(rec)

        snapshot({"op": "load"}, None)
        for step in scenario["steps"]:
            op = step["op"]
            ce = hass.config_entries
            result = None
            try:
                if op == "setup_domain":
                    result = await async_setup_component(hass, step["domain"], {})
                elif op == "start":
                    await hass.async_start()
                elif op == "advance":
                    frozen.tick(timedelta(seconds=step["seconds"]))
                    async_fire_time_changed(hass, dt_util.utcnow())
                elif op == "setup":
                    result = await ce.async_setup(step["entry"])
                elif op == "unload":
                    result = await ce.async_unload(step["entry"])
                elif op == "reload":
                    result = await ce.async_reload(step["entry"])
                elif op == "remove":
                    result = await ce.async_remove(step["entry"])
                elif op == "disable":
                    result = await ce.async_set_disabled_by(step["entry"], config_entries.ConfigEntryDisabler.USER)
                elif op == "enable":
                    result = await ce.async_set_disabled_by(step["entry"], None)
                elif op == "update":
                    result = ce.async_update_entry(ce.async_get_known_entry(step["entry"]), **step["changes"])
                elif op == "entity_update":
                    changes_ = dict(step["changes"])
                    if changes_.get("disabled_by"):
                        changes_["disabled_by"] = er.RegistryEntryDisabler(changes_["disabled_by"])
                    ent_reg.async_update_entity(step["entity_id"], **changes_)
                elif op == "store":
                    await ce._store.async_save(ce._data_to_save())
                    with open(os.path.join(store, "core.config_entries")) as f:
                        result = json.load(f)["data"]
                else:
                    raise ValueError(op)
            except Exception as err:  # noqa: BLE001
                result = f"{type(err).__name__}: {err}"
            await hass.async_block_till_done()
            snapshot(step, result)
        await hass.async_stop(force=True)
    finally:
        logging.getLogger().removeHandler(cap)
    return out


async def main_async():
    result = {}
    only = os.environ.get("GOLDEN_ONLY")
    for name, scenario in SCENARIOS.items():
        if only and name != only:
            continue
        with tempfile.TemporaryDirectory() as tmp, freeze_time(AT) as frozen:
            result[name] = {"scenario": scenario, "records": await run(scenario, tmp, frozen)}
    with open(sys.argv[1], "w", encoding="utf-8") as f:
        json.dump(result, f, indent=1, ensure_ascii=False)
        f.write("\n")


asyncio.run(main_async())
