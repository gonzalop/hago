"""Record differential golden cases from real Home Assistant's prometheus integration."""

from __future__ import annotations

import asyncio
import datetime as dt
import json
import os
import sys
import tempfile
from pathlib import Path
from typing import Any
from unittest.mock import patch

import prometheus_client
from freezegun import freeze_time

from homeassistant import bootstrap, config_entries, loader
from homeassistant.components import prometheus as prom
from homeassistant.core import HomeAssistant
from homeassistant.helpers import (
    area_registry as ar,
    device_registry as dr,
    entity_registry as er,
    floor_registry as fr,
)


class _DummyHTTP:
    def __init__(self) -> None:
        self.views: list[Any] = []

    def register_view(self, view: Any) -> None:
        self.views.append(view)


async def _run_case(case: dict[str, Any]) -> dict[str, Any]:
    reg = prometheus_client.CollectorRegistry()
    with (
        tempfile.TemporaryDirectory() as tmpdir,
        patch.object(prometheus_client, "REGISTRY", reg),
        freeze_time("2026-11-20T12:00:00+00:00") as frozen,
    ):
        os.makedirs(os.path.join(tmpdir, ".storage"))
        hass = HomeAssistant(tmpdir)
        hass.config.skip_pip = True
        await hass.config.async_set_time_zone("UTC")
        loader.async_setup(hass)
        hass.config_entries = config_entries.ConfigEntries(hass, {})
        hass.http = _DummyHTTP()  # type: ignore[assignment]

        # Initialize registries.
        assert await bootstrap.async_load_base_functionality(hass)
        await hass.config_entries.async_initialize()
        cfg_entry = config_entries.ConfigEntry(
            version=1,
            minor_version=1,
            domain="test",
            title="Test",
            data={},
            source="user",
            entry_id="cfg1",
            unique_id=None,
            discovery_keys={},
            options={},
            subentries_data=(),
        )
        await hass.config_entries.async_add(cfg_entry)

        floor_reg = fr.async_get(hass)
        area_reg = ar.async_get(hass)
        dev_reg = dr.async_get(hass)
        ent_reg = er.async_get(hass)

        # Map logical IDs in test steps to real generated IDs (e.g. device_id).
        ids: dict[str, str] = {}

        async def apply_step(step: dict[str, Any]) -> None:
            op = step["op"]
            if op == "advance_time":
                frozen.tick(dt.timedelta(seconds=step["seconds"]))
                return
            if op == "create_floor":
                entry = floor_reg.async_create(
                    step["name"],
                    level=step.get("level"),
                )
                ids[step["id"]] = entry.floor_id
                return
            if op == "update_floor":
                floor_reg.async_update(
                    ids[step["id"]],
                    name=step.get("name", floor_reg.async_get_floor(ids[step["id"]]).name),
                    level=step.get("level"),
                )
                return
            if op == "delete_floor":
                floor_reg.async_delete(ids[step["id"]])
                return
            if op == "create_area":
                kwargs: dict[str, Any] = {}
                if "floor" in step and step["floor"] is not None:
                    kwargs["floor_id"] = ids[step["floor"]]
                entry = area_reg.async_create(step["name"], **kwargs)
                ids[step["id"]] = entry.id
                return
            if op == "update_area":
                kwargs = {}
                if "name" in step:
                    kwargs["name"] = step["name"]
                if "floor" in step:
                    kwargs["floor_id"] = ids[step["floor"]] if step["floor"] else None
                area_reg.async_update(ids[step["id"]], **kwargs)
                return
            if op == "delete_area":
                area_reg.async_delete(ids[step["id"]])
                return
            if op == "create_device":
                dev = dev_reg.async_get_or_create(
                    config_entry_id="cfg1",
                    identifiers={("test", step["id"])},
                    name=step.get("name", step["id"]),
                )
                ids[step["id"]] = dev.id
                if "area" in step and step["area"] is not None:
                    dev_reg.async_update_device(dev.id, area_id=ids[step["area"]])
                return
            if op == "create_child_device":
                dev = dev_reg.async_get_or_create_child(
                    config_entry_id="cfg1",
                    parent_device_id=ids[step["parent"]],
                    identifiers={("test", step["id"])},
                    name=step.get("name", step["id"]),
                )
                ids[step["id"]] = dev.id
                return
            if op == "update_device_area":
                area_val = ids[step["area"]] if step.get("area") else None
                dev_reg.async_update_device(ids[step["id"]], area_id=area_val)
                return
            if op == "create_entity":
                ent = ent_reg.async_get_or_create(
                    step["domain"],
                    "test",
                    step["unique_id"],
                    suggested_object_id=step["object_id"],
                    device_id=ids[step["device"]] if step.get("device") else None,
                )
                if "area" in step and step["area"] is not None:
                    ent = ent_reg.async_update_entity(ent.entity_id, area_id=ids[step["area"]])
                ids[step.get("id", ent.entity_id)] = ent.entity_id
                return
            if op == "update_entity":
                eid = ids.get(step["entity_id"], step["entity_id"])
                kwargs = {}
                if "new_entity_id" in step:
                    kwargs["new_entity_id"] = step["new_entity_id"]
                if "disabled_by" in step:
                    kwargs["disabled_by"] = (
                        er.RegistryEntryDisabler(step["disabled_by"])
                        if step["disabled_by"]
                        else None
                    )
                if "area" in step:
                    kwargs["area_id"] = ids[step["area"]] if step["area"] else None
                if "device" in step:
                    kwargs["device_id"] = ids[step["device"]] if step["device"] else None
                ent_reg.async_update_entity(eid, **kwargs)
                return
            if op == "remove_entity":
                eid = ids.get(step["entity_id"], step["entity_id"])
                ent_reg.async_remove(eid)
                return
            if op == "set_state":
                hass.states.async_set(
                    step["entity_id"],
                    step["state"],
                    step.get("attributes", {}),
                )
                return
            raise ValueError(f"unknown op: {op}")

        # Pre-setup steps (seeded before prometheus.async_setup).
        for step in case.get("pre_steps", []):
            await apply_step(step)
            await hass.async_block_till_done()

        raw_cfg = case.get("config", {})
        validated = prom.CONFIG_SCHEMA({prom.DOMAIN: raw_cfg})
        ok = await prom.async_setup(hass, validated)
        assert ok, f"async_setup failed for {case['name']}"
        await hass.async_block_till_done()

        snapshots: list[dict[str, Any]] = []
        for idx, step in enumerate(case.get("steps", [])):
            if step["op"] == "snapshot":
                body = prometheus_client.generate_latest(reg).decode("utf-8")
                snapshots.append({"label": step["label"], "body": body})
            else:
                await apply_step(step)
                await hass.async_block_till_done()

        body = prometheus_client.generate_latest(reg).decode("utf-8")
        snapshots.append({"label": "final", "body": body})

        # Normalize random device/config IDs only if needed; area/floor IDs are slug-based.
        return {
            "name": case["name"],
            "config": raw_cfg,
            "pre_steps": case.get("pre_steps", []),
            "steps": case.get("steps", []),
            "requires_auth": hass.http.views[0].requires_auth,
            "snapshots": snapshots,
        }


CASES: list[dict[str, Any]] = [
    {
        "name": "all_domains",
        "config": {},
        "pre_steps": [
            {
                "op": "set_state",
                "entity_id": "sensor.seeded_temp",
                "state": "68",
                "attributes": {
                    "friendly_name": "Seeded Temp",
                    "device_class": "temperature",
                    "unit_of_measurement": "°F",
                    "battery_level": 87,
                },
            },
        ],
        "steps": [
            {
                "op": "set_state",
                "entity_id": "binary_sensor.door",
                "state": "on",
                "attributes": {"friendly_name": "Front Door"},
            },
            {
                "op": "set_state",
                "entity_id": "input_boolean.guest_mode",
                "state": "off",
                "attributes": {"friendly_name": "Guest Mode"},
            },
            {
                "op": "set_state",
                "entity_id": "input_number.setpoint",
                "state": "72",
                "attributes": {"friendly_name": "Setpoint", "unit_of_measurement": "°F"},
            },
            {
                "op": "set_state",
                "entity_id": "number.volume",
                "state": "45",
                "attributes": {"friendly_name": "Volume", "unit_of_measurement": "%"},
            },
            {
                "op": "set_state",
                "entity_id": "device_tracker.phone",
                "state": "home",
                "attributes": {"friendly_name": "Phone"},
            },
            {
                "op": "set_state",
                "entity_id": "person.alice",
                "state": "not_home",
                "attributes": {"friendly_name": "Alice"},
            },
            {
                "op": "set_state",
                "entity_id": "geo_location.quake",
                "state": "12.5",
                "attributes": {
                    "friendly_name": "Quake",
                    "source": "usgs",
                    "unit_of_measurement": "km",
                    "latitude": 37.7749,
                    "longitude": -122.4194,
                },
            },
            {
                "op": "set_state",
                "entity_id": "lock.front",
                "state": "locked",
                "attributes": {"friendly_name": "Front Lock"},
            },
            {
                "op": "set_state",
                "entity_id": "cover.blinds",
                "state": "open",
                "attributes": {
                    "friendly_name": "Blinds",
                    "current_position": 75,
                    "current_tilt_position": 30,
                },
            },
            {
                "op": "set_state",
                "entity_id": "light.lamp",
                "state": "on",
                "attributes": {"friendly_name": "Lamp", "brightness": 128},
            },
            {
                "op": "set_state",
                "entity_id": "light.porch",
                "state": "off",
                "attributes": {"friendly_name": "Porch"},
            },
            {
                "op": "set_state",
                "entity_id": "climate.thermostat",
                "state": "heat_cool",
                "attributes": {
                    "friendly_name": "Thermostat",
                    "temperature_unit": "°F",
                    "temperature": 70,
                    "target_temp_high": 74,
                    "target_temp_low": 66,
                    "current_temperature": 68,
                    "hvac_action": "heating",
                    "hvac_modes": ["off", "heat", "cool", "heat_cool"],
                    "preset_mode": "home",
                    "preset_modes": ["home", "away"],
                    "fan_mode": "auto",
                    "fan_modes": ["auto", "on"],
                },
            },
            {
                "op": "set_state",
                "entity_id": "humidifier.bedroom",
                "state": "on",
                "attributes": {
                    "friendly_name": "Bedroom Humidifier",
                    "humidity": 50,
                    "mode": "eco",
                    "available_modes": ["normal", "eco"],
                },
            },
            {
                "op": "set_state",
                "entity_id": "water_heater.tank",
                "state": "eco",
                "attributes": {
                    "friendly_name": "Water Tank",
                    "temperature_unit": "°F",
                    "temperature": 120,
                    "current_temperature": 115,
                    "target_temp_high": 130,
                    "target_temp_low": 110,
                    "min_temp": 95,
                    "max_temp": 140,
                    "operation_mode": "eco",
                    "operation_list": ["eco", "electric", "off"],
                    "away_mode": "on",
                },
            },
            {
                "op": "set_state",
                "entity_id": "switch.plug",
                "state": "on",
                "attributes": {
                    "friendly_name": "Desk Plug",
                    "current_power_w": 42.5,
                    "is_standby": False,
                    "notes": "not-a-number",
                },
            },
            {
                "op": "set_state",
                "entity_id": "fan.ceiling",
                "state": "on",
                "attributes": {
                    "friendly_name": "Ceiling Fan",
                    "percentage": 66,
                    "oscillating": True,
                    "preset_mode": "breeze",
                    "preset_modes": ["breeze", "sleep"],
                    "direction": "reverse",
                },
            },
            {
                "op": "set_state",
                "entity_id": "zwave.node2",
                "state": "ready",
                "attributes": {"friendly_name": "Node 2", "battery_level": 91},
            },
            {
                "op": "set_state",
                "entity_id": "automation.morning",
                "state": "on",
                "attributes": {"friendly_name": "Morning"},
            },
            {
                "op": "set_state",
                "entity_id": "counter.clicks",
                "state": "7",
                "attributes": {"friendly_name": "Clicks"},
            },
            {
                "op": "set_state",
                "entity_id": "update.firmware",
                "state": "on",
                "attributes": {"friendly_name": "Firmware"},
            },
            {
                "op": "set_state",
                "entity_id": "alarm_control_panel.home",
                "state": "armed_away",
                "attributes": {"friendly_name": "Home Alarm"},
            },
            {
                "op": "set_state",
                "entity_id": "sensor.last_boot",
                "state": "2026-11-20T10:30:00+00:00",
                "attributes": {
                    "friendly_name": "Last Boot",
                    "device_class": "timestamp",
                },
            },
            {
                "op": "set_state",
                "entity_id": "sensor.pm25",
                "state": "12.3",
                "attributes": {
                    "friendly_name": "PM2.5",
                    "unit_of_measurement": "μg/m³",
                },
            },
            {
                "op": "set_state",
                "entity_id": "sensor.no_friendly",
                "state": "99",
                "attributes": {},
            },
            {"op": "snapshot", "label": "after_all_domains"},
            # Test friendly_name change + unavailable transition.
            {"op": "advance_time", "seconds": 30},
            {
                "op": "set_state",
                "entity_id": "binary_sensor.door",
                "state": "off",
                "attributes": {"friendly_name": "Main Door"},
            },
            {
                "op": "set_state",
                "entity_id": "light.lamp",
                "state": "unavailable",
                "attributes": {"friendly_name": "Lamp"},
            },
        ],
    },
    {
        "name": "namespace_filter_overrides",
        "config": {
            "namespace": "",
            "requires_auth": False,
            "default_metric": "custom_default",
            "filter": {
                "include_domains": ["sensor", "switch"],
                "exclude_entities": ["switch.ignored"],
                "exclude_entity_globs": ["sensor.skip_*"],
            },
            "component_config": {
                "sensor.exact_one": {"override_metric": "exact_metric"},
            },
            "component_config_glob": {
                "sensor.glob_*": {"override_metric": "glob_metric"},
            },
            "component_config_domain": {
                "sensor": {"override_metric": "domain_metric"},
            },
        },
        "steps": [
            {
                "op": "set_state",
                "entity_id": "sensor.exact_one",
                "state": "10",
                "attributes": {"friendly_name": "Exact"},
            },
            {
                "op": "set_state",
                "entity_id": "sensor.glob_two",
                "state": "20",
                "attributes": {"friendly_name": "Glob"},
            },
            {
                "op": "set_state",
                "entity_id": "sensor.domain_three",
                "state": "30",
                "attributes": {"friendly_name": "Domain"},
            },
            {
                "op": "set_state",
                "entity_id": "sensor.skip_me",
                "state": "40",
                "attributes": {"friendly_name": "Skip"},
            },
            {
                "op": "set_state",
                "entity_id": "switch.ignored",
                "state": "on",
                "attributes": {"friendly_name": "Ignored"},
            },
            {
                "op": "set_state",
                "entity_id": "light.not_included",
                "state": "on",
                "attributes": {"friendly_name": "Not Included"},
            },
        ],
    },
    {
        "name": "registries_and_areas",
        "config": {"namespace": "ha"},
        "pre_steps": [
            {"op": "create_floor", "id": "f1", "name": "Ground", "level": 0},
            {"op": "create_area", "id": "a1", "name": "Kitchen", "floor": "f1"},
            {"op": "create_area", "id": "a2", "name": "Living Room"},
            {"op": "create_device", "id": "d1", "name": "Hub", "area": "a1"},
            {"op": "create_child_device", "id": "d2", "parent": "d1", "name": "Subnode"},
            {
                "op": "create_entity",
                "id": "e1",
                "domain": "sensor",
                "unique_id": "u1",
                "object_id": "kitchen_temp",
                "device": "d1",
            },
            {
                "op": "create_entity",
                "id": "e2",
                "domain": "sensor",
                "unique_id": "u2",
                "object_id": "direct_area",
                "area": "a2",
            },
            {
                "op": "create_entity",
                "id": "e3",
                "domain": "sensor",
                "unique_id": "u3",
                "object_id": "child_temp",
                "device": "d2",
            },
        ],
        "steps": [
            {
                "op": "set_state",
                "entity_id": "sensor.kitchen_temp",
                "state": "21.5",
                "attributes": {"friendly_name": "Kitchen Temp", "unit_of_measurement": "°C"},
            },
            {
                "op": "set_state",
                "entity_id": "sensor.direct_area",
                "state": "42",
                "attributes": {"friendly_name": "Direct"},
            },
            {
                "op": "set_state",
                "entity_id": "sensor.child_temp",
                "state": "19.0",
                "attributes": {"friendly_name": "Child Temp", "unit_of_measurement": "°C"},
            },
            {"op": "snapshot", "label": "initial_registries"},
            # Move device d1 to a2; both sensor.kitchen_temp and child device's sensor.child_temp inherit a2.
            {"op": "update_device_area", "id": "d1", "area": "a2"},
            # Move sensor.direct_area directly to a1.
            {"op": "update_entity", "entity_id": "sensor.direct_area", "area": "a1"},
            # Rename floor and area.
            {"op": "update_floor", "id": "f1", "name": "First Floor", "level": 1},
            {"op": "update_area", "id": "a1", "name": "Chef Kitchen", "floor": "f1"},
            {"op": "snapshot", "label": "after_area_moves"},
            # Rename sensor.kitchen_temp -> sensor.kitchen_renamed (clears old labelsets).
            {"op": "update_entity", "entity_id": "sensor.kitchen_temp", "new_entity_id": "sensor.kitchen_renamed"},
            # Disable e2 -> removes its metrics.
            {"op": "update_entity", "entity_id": "sensor.direct_area", "disabled_by": "user"},
            {"op": "snapshot", "label": "after_updates"},
            # Remove area a1 and floor f1; remove e3.
            {"op": "delete_area", "id": "a1"},
            {"op": "delete_floor", "id": "f1"},
            {"op": "remove_entity", "entity_id": "sensor.child_temp"},
        ],
    },
]


async def main() -> None:
    out_path = Path(sys.argv[1])
    results = []
    for case in CASES:
        results.append(await _run_case(case))
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(json.dumps({"cases": results}, indent=2) + "\n", encoding="utf-8")


if __name__ == "__main__":
    asyncio.run(main())
