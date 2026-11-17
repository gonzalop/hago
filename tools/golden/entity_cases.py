"""Record entity-model goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/entity_cases.py <out.json>

Each scenario is data: platforms, entity specs and steps. The script runs the
steps against Home Assistant's own EntityPlatform with a generic entity whose
_attr_* come from the spec, and records the bus events (state_changed,
state_reported, *_registry_updated) after each step. hago's
internal/entity/golden_test.go replays the same scenarios.

Platform translations are not loaded (a source checkout has no generated
translations), so hago replays with an empty translator.
"""

import asyncio
from datetime import timedelta
import json
import logging
import sys
import tempfile
from typing import Any

sys.path.insert(0, ".")

from pytest_homeassistant.common import (  # noqa: E402
    MockConfigEntry,
    async_test_home_assistant,
)

from homeassistant.const import EVENT_STATE_REPORTED, MATCH_ALL  # noqa: E402
from homeassistant.core import Event, callback  # noqa: E402
from homeassistant.helpers import (  # noqa: E402
    device_registry as dr,
    entity_registry as er,
    frame,
)
from homeassistant.const import EntityCategory  # noqa: E402
from homeassistant.helpers.device_registry import DeviceInfo  # noqa: E402
from homeassistant.helpers.entity import Entity, ToggleEntity  # noqa: E402
from homeassistant.helpers.entity_platform import EntityPlatform  # noqa: E402
from homeassistant.helpers.json import json_bytes  # noqa: E402
from homeassistant.util.json import json_loads  # noqa: E402

PLATFORM = "hago_test"

LAMP = {"name": "Living Lamp", "state": "on"}
SENSOR = {
    "unique_id": "s1",
    "name": "Temp",
    "state": 21.5,
    "unit_of_measurement": "°C",
    "device_class": "temperature",
    "capability_attributes": {"state_class": "measurement"},
    "extra_state_attributes": {"raw": [1, 2]},
}
DEVICE = {
    "identifiers": [["hago_test", "dev-1"]],
    "name": "Kitchen Hub",
    "manufacturer": "Acme",
    "suggested_area": "Kitchen",
}

SCENARIOS: dict[str, dict[str, Any]] = {
    "no_unique_id": {
        "platforms": [{"domain": "light"}],
        "steps": [
            {"op": "add", "entities": [LAMP, {"name": "Living Lamp", "state": "off"}, {"state": "on"}, {"name": None, "state": "on"}]},
            {"op": "add", "entities": [{"entity_id": "light.preset", "name": "X", "state": "on"}]},
            {"op": "add", "entities": [{"entity_id": "light.preset", "name": "Y", "state": "on"}]},
        ],
    },
    "state_formatting": {
        "platforms": [{"domain": "sensor"}],
        "steps": [
            {"op": "add", "entities": [
                {"name": "f", "state": 0.1 + 0.2},
                {"name": "g", "state": 1e-7},
                {"name": "h", "state": 123456789012345.67},
                {"name": "i", "state": 3},
                {"name": "j", "state": True},
                {"name": "k", "state": None},
                {"name": "l", "state": 2.0},
                {"name": "m", "state": "x", "available": False, "extra_state_attributes": {"hidden": 1}, "unit_of_measurement": "W"},
            ]},
        ],
    },
    "attributes": {
        "platforms": [{"domain": "sensor"}],
        "steps": [
            {"op": "add", "entities": [{
                "name": "All",
                "state": "v",
                "capability_attributes": {"options": ["a", "b"]},
                "extra_state_attributes": {"options": "overridden", "z": None},
                "unit_of_measurement": "kWh",
                "assumed_state": True,
                "attribution": "Data by X",
                "device_class": "energy",
                "entity_picture": "/p.png",
                "icon": "mdi:flash",
                "supported_features": 5,
            }]},
            {"op": "set", "entity": 0, "attrs": {"state": "w", "assumed_state": False}},
            {"op": "set", "entity": 0, "attrs": {}},
            {"op": "set", "entity": 0, "attrs": {"force_update": True}},
            {"op": "set", "entity": 0, "attrs": {}},
        ],
    },
    "unique_id_registry": {
        "platforms": [{"domain": "sensor"}],
        "steps": [
            {"op": "add", "entities": [SENSOR, {"unique_id": "s2", "name": "Temp", "state": 1}]},
            {"op": "add", "entities": [{"unique_id": "s1", "name": "Dup", "state": 2}]},
            {"op": "registry_update", "entity": 0, "changes": {"name": "Better", "icon": "mdi:x", "device_class": "humidity"}},
            {"op": "set", "entity": 0, "attrs": {"state": 22, "capability_attributes": {"state_class": "total"}}},
            {"op": "set", "entity": 0, "attrs": {"name": "Temperature"}},
            {"op": "registry_update", "entity": 0, "changes": {"new_entity_id": "sensor.renamed"}},
            {"op": "set", "entity": 0, "attrs": {"state": 23}},
            {"op": "registry_update", "entity": 0, "changes": {"disabled_by": "user"}},
            {"op": "registry_update", "entity": 0, "changes": {"disabled_by": None}},
            {"op": "registry_remove", "entity": 1},
        ],
    },
    "has_entity_name_device": {
        "platforms": [{"domain": "sensor", "config_entry": True}],
        "steps": [
            {"op": "add", "entities": [
                {"unique_id": "a", "has_entity_name": True, "name": "Battery", "state": 90, "device_info": DEVICE},
                {"unique_id": "b", "has_entity_name": True, "name": None, "state": 1, "device_info": DEVICE},
                {"unique_id": "c", "has_entity_name": True, "state": 2, "device_info": DEVICE},
                {"unique_id": "d", "has_entity_name": False, "name": "Plain", "state": 3, "device_info": DEVICE},
                {"unique_id": "e", "has_entity_name": True, "name": "Hidden", "state": 4, "device_info": DEVICE, "entity_registry_visible_default": False, "entity_category": "diagnostic"},
                {"unique_id": "f", "has_entity_name": True, "name": "Off", "state": 5, "device_info": DEVICE, "entity_registry_enabled_default": False},
            ]},
            {"op": "device_update", "entity": 0, "changes": {"name_by_user": "Hub"}},
            {"op": "registry_update", "entity": 0, "changes": {"name": "Charge"}},
        ],
    },
    "no_config_entry_device": {
        "platforms": [{"domain": "sensor"}],
        "steps": [
            {"op": "add", "entities": [{"unique_id": "x", "has_entity_name": True, "name": "N", "state": 1, "device_info": DEVICE}]},
        ],
    },
    "toggle": {
        "platforms": [{"domain": "switch"}],
        "steps": [
            {"op": "add", "entities": [{"toggle": True, "name": "Plug", "is_on": True}, {"toggle": True, "name": "Plug2"}]},
            {"op": "set", "entity": 1, "attrs": {"is_on": False}},
            {"op": "remove", "entity": 0},
        ],
    },
    "namespace": {
        "platforms": [{"domain": "light", "entity_namespace": "ns"}],
        "steps": [
            {"op": "add", "entities": [{"name": "Lamp", "state": "on"}, {"unique_id": "u9", "state": "on"}, {"unique_id": "u8", "name": "Named", "state": "on"}]},
        ],
    },
    "remove_with_registry": {
        "platforms": [{"domain": "sensor"}],
        "steps": [
            {"op": "add", "entities": [{"unique_id": "r1", "name": "Keep", "state": 1, "unit_of_measurement": "W"}, {"name": "Gone", "state": 2}]},
            {"op": "remove", "entity": 0},
            {"op": "remove", "entity": 1},
            {"op": "add_again", "entity": 0, "attrs": {"state": 5}},
        ],
    },
}


class GoldenEntity(Entity):
    """An entity whose properties come from a spec."""

    _attr_should_poll = False

    def __init__(self, spec: dict[str, Any]) -> None:
        self.apply(spec)

    def apply(self, spec: dict[str, Any]) -> None:
        for key, value in spec.items():
            if key in ("toggle", "is_on") and not isinstance(self, ToggleEntity):
                continue
            if key == "entity_id":
                self.entity_id = value
            elif key == "device_info":
                self._attr_device_info = DeviceInfo(
                    **{
                        k: ({tuple(x) for x in v} if k in ("identifiers", "connections") else v)
                        for k, v in value.items()
                    }
                )
            elif key == "toggle":
                continue
            elif key == "entity_category":
                self._attr_entity_category = EntityCategory(value) if value else None
            else:
                setattr(self, "_attr_" + key, value)
        # cached_property values are recomputed when _attr_ changes.


class GoldenToggle(GoldenEntity, ToggleEntity):
    """A toggle entity from a spec."""


def make(spec: dict[str, Any]) -> Entity:
    return GoldenToggle(spec) if spec.get("toggle") else GoldenEntity(spec)


async def run(name: str, scenario: dict[str, Any]) -> list[Any]:
    # A fresh config dir: the helper's default is the checkout's
    # tests/testing_config, and registries would persist there.
    with tempfile.TemporaryDirectory() as config_dir:
        return await _run(name, scenario, config_dir)


async def _run(name: str, scenario: dict[str, Any], config_dir: str) -> list[Any]:
    async with async_test_home_assistant(config_dir=config_dir) as hass:
        frame.async_setup(hass)
        ent_reg = er.async_get(hass)
        dev_reg = dr.async_get(hass)
        out: list[Any] = []
        events: list[Event] = []

        @callback
        def record(event: Event) -> None:
            if event.event_type in (
                "state_changed",
                "state_reported",
                "entity_registry_updated",
                "device_registry_updated",
                "area_registry_updated",
            ):
                events.append(event)

        hass.bus.async_listen(MATCH_ALL, record)
        hass.bus.async_listen(EVENT_STATE_REPORTED, record, event_filter=callback(lambda _: True))

        platforms = []
        for pspec in scenario["platforms"]:
            p = EntityPlatform(
                hass=hass,
                logger=logging.getLogger(name),
                domain=pspec["domain"],
                platform_name=PLATFORM,
                platform=None,
                scan_interval=timedelta(seconds=15),
                entity_namespace=pspec.get("entity_namespace"),
            )
            if pspec.get("config_entry"):
                entry = MockConfigEntry(domain=PLATFORM, title="Golden", entry_id="golden_entry")
                entry.add_to_hass(hass)
                p.config_entry = entry
            platforms.append(p)

        entities: list[Entity] = []
        dev_ids: dict[str, str] = {}

        def norm(value: Any) -> Any:
            if isinstance(value, dict):
                return {k: norm(v) for k, v in value.items()}
            if isinstance(value, list):
                return [norm(v) for v in value]
            if isinstance(value, str) and value in dev_ids:
                return dev_ids[value]
            return value

        def snapshot(step: dict[str, Any]) -> None:
            for d in dev_reg.devices:
                dev_ids.setdefault(d.id, f"device#{len(dev_ids) + 1}")
            recs = []
            for ev in events:
                data = json_loads(json_bytes(ev.data))
                if ev.event_type in ("state_changed", "state_reported"):
                    data = {
                        "entity_id": data["entity_id"],
                        **{
                            k: (None if data.get(k) is None else {"state": data[k]["state"], "attributes": data[k]["attributes"]})
                            for k in ("old_state", "new_state")
                            if k in data
                        },
                    }
                recs.append({"type": ev.event_type, "data": norm(data)})
            events.clear()
            states = {
                s.entity_id: {"state": s.state, "attributes": json_loads(json_bytes(s.attributes))}
                for s in sorted(hass.states.async_all(), key=lambda s: s.entity_id)
            }
            out.append({"step": step, "events": recs, "states": norm(states)})

        for step in scenario["steps"]:
            op = step["op"]
            platform = platforms[step.get("platform", 0)]
            if op == "add":
                new = [make(spec) for spec in step["entities"]]
                entities.extend(new)
                await platform.async_add_entities(new)
            elif op == "set":
                ent = entities[step["entity"]]
                ent.apply(step["attrs"])
                # Clear cached properties so the new _attr_ values are seen.
                for key in step["attrs"]:
                    ent.__dict__.pop(key, None)
                ent.async_write_ha_state()
            elif op == "registry_update":
                changes = dict(step["changes"])
                if "disabled_by" in changes and changes["disabled_by"] is not None:
                    changes["disabled_by"] = er.RegistryEntryDisabler(changes["disabled_by"])
                ent_reg.async_update_entity(entities[step["entity"]].entity_id, **changes)
            elif op == "registry_remove":
                ent_reg.async_remove(entities[step["entity"]].entity_id)
            elif op == "device_update":
                ent = entities[step["entity"]]
                assert ent.device_entry is not None
                dev_reg.async_update_device(ent.device_entry.id, **step["changes"])
            elif op == "remove":
                await entities[step["entity"]].async_remove()
            elif op == "add_again":
                old = entities[step["entity"]]
                ent = make({**_spec_of(name, step["entity"]), **step["attrs"]})
                entities.append(ent)
                await platform.async_add_entities([ent])
                del old
            await hass.async_block_till_done()
            snapshot(step)
        await hass.async_stop(force=True)
        return out


def _spec_of(name: str, index: int) -> dict[str, Any]:
    specs = [s for st in SCENARIOS[name]["steps"] if st["op"] == "add" for s in st["entities"]]
    return specs[index]


async def main() -> None:
    result = {}
    for name, scenario in SCENARIOS.items():
        result[name] = {"scenario": scenario, "records": await run(name, scenario)}
    with open(sys.argv[1], "w", encoding="utf-8") as f:
        json.dump(result, f, indent=1, ensure_ascii=False)
        f.write("\n")


asyncio.run(main())
