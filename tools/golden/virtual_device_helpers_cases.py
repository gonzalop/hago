"""Record differential golden cases from real Home Assistant's switch_as_x,
generic_thermostat, and generic_hygrostat helpers."""

import asyncio
import datetime as dt
import json
import pathlib
import sys
import tempfile
from unittest.mock import patch

from freezegun import freeze_time

from homeassistant import bootstrap, config_entries, loader, setup
from homeassistant.components.switch import SwitchEntity
from homeassistant.core import HomeAssistant
from homeassistant.helpers.entity_component import DATA_INSTANCES
from homeassistant.util import dt as dt_util

BASE_TIME = dt.datetime(2026, 6, 15, 12, 0, 0, tzinfo=dt.UTC)


class _DummySwitch(SwitchEntity):
    """Minimal real SwitchEntity for golden recording."""

    _attr_should_poll = False

    def __init__(self, entity_id: str, initial: str = "off") -> None:
        self.entity_id = entity_id
        self._attr_name = entity_id.split(".", 1)[1].replace("_", " ").title()
        self._attr_is_on = initial == "on"

    async def async_turn_on(self, **kwargs) -> None:
        self._attr_is_on = True
        self.async_write_ha_state()

    async def async_turn_off(self, **kwargs) -> None:
        self._attr_is_on = False
        self.async_write_ha_state()


def _snap_state(hass: HomeAssistant, entity_id: str) -> dict | None:
    st = hass.states.get(entity_id)
    if st is None:
        return None
    attrs = {}
    for k, v in st.attributes.items():
        if isinstance(v, dt.datetime):
            attrs[k] = v.isoformat()
        elif isinstance(v, (set, frozenset)):
            attrs[k] = sorted(v)
        else:
            attrs[k] = v
    return {
        "entity_id": st.entity_id,
        "state": st.state,
        "attributes": attrs,
    }


async def _new_hass(tmp: str) -> HomeAssistant:
    hass = HomeAssistant(tmp)
    loader.async_setup(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, {})
    await bootstrap.async_load_base_functionality(hass)
    await setup.async_setup_component(hass, "homeassistant", {})
    await hass.async_start()
    return hass


async def _setup_demo_switch(hass: HomeAssistant, entity_id: str, initial: str = "off") -> None:
    """Register a real SwitchEntity on HA's switch component."""
    await setup.async_setup_component(hass, "switch", {})
    comp = hass.data[DATA_INSTANCES]["switch"]
    await comp.async_add_entities([_DummySwitch(entity_id, initial)])
    await hass.async_block_till_done()


async def _run_switch_as_x_cases() -> list[dict]:
    cases = []
    specs = [
        ("switch_as_x_light", "light", False, [
            {"op": "set_switch", "state": "on"},
            {"op": "service", "domain": "light", "service": "turn_off"},
            {"op": "service", "domain": "light", "service": "turn_on"},
            {"op": "set_switch", "state": "unavailable"},
        ]),
        ("switch_as_x_fan", "fan", False, [
            {"op": "service", "domain": "fan", "service": "turn_on"},
            {"op": "service", "domain": "fan", "service": "turn_off"},
        ]),
        ("switch_as_x_siren", "siren", False, [
            {"op": "service", "domain": "siren", "service": "turn_on"},
            {"op": "service", "domain": "siren", "service": "turn_off"},
        ]),
        ("switch_as_x_cover", "cover", False, [
            {"op": "service", "domain": "cover", "service": "open_cover"},
            {"op": "service", "domain": "cover", "service": "close_cover"},
        ]),
        ("switch_as_x_cover_inverted", "cover", True, [
            {"op": "service", "domain": "cover", "service": "open_cover"},
            {"op": "service", "domain": "cover", "service": "close_cover"},
        ]),
        ("switch_as_x_lock", "lock", False, [
            {"op": "service", "domain": "lock", "service": "unlock"},
            {"op": "service", "domain": "lock", "service": "lock"},
        ]),
        ("switch_as_x_lock_inverted", "lock", True, [
            {"op": "service", "domain": "lock", "service": "unlock"},
            {"op": "service", "domain": "lock", "service": "lock"},
        ]),
        ("switch_as_x_valve", "valve", False, [
            {"op": "service", "domain": "valve", "service": "open_valve"},
            {"op": "service", "domain": "valve", "service": "close_valve"},
        ]),
        ("switch_as_x_valve_inverted", "valve", True, [
            {"op": "service", "domain": "valve", "service": "open_valve"},
            {"op": "service", "domain": "valve", "service": "close_valve"},
        ]),
    ]

    for name, target_domain, invert, steps in specs:
        with tempfile.TemporaryDirectory() as tmp:
            hass = await _new_hass(tmp)
            try:
                src = "switch.test_plug"
                await _setup_demo_switch(hass, src, "off")
                entry = config_entries.ConfigEntry(
                    version=1,
                    minor_version=3,
                    domain="switch_as_x",
                    title="Test Plug",
                    data={},
                    source="user",
                    options={
                        "entity_id": src,
                        "invert": invert,
                        "target_domain": target_domain,
                    },
                    entry_id=f"entry_{name}",
                    unique_id=None,
                    discovery_keys={},
                    subentries_data=None,
                )
                await hass.config_entries.async_add(entry)
                await hass.async_block_till_done()

                target_eid = f"{target_domain}.test_plug"
                recorded_steps = [{
                    "op": "init",
                    "result": _snap_state(hass, target_eid),
                    "switch": _snap_state(hass, src),
                }]
                for st in steps:
                    if st["op"] == "set_switch":
                        hass.states.async_set(src, st["state"], {"friendly_name": "Test Plug"})
                        await hass.async_block_till_done()
                    elif st["op"] == "service":
                        await hass.services.async_call(
                            st["domain"],
                            st["service"],
                            {"entity_id": target_eid},
                            blocking=True,
                        )
                        await hass.async_block_till_done()
                    recorded_steps.append({
                        **st,
                        "result": _snap_state(hass, target_eid),
                        "switch": _snap_state(hass, src),
                    })
                cases.append({
                    "helper": "switch_as_x",
                    "name": name,
                    "title": "Test Plug",
                    "switch_entity_id": src,
                    "target_domain": target_domain,
                    "invert": invert,
                    "target": target_eid,
                    "steps": recorded_steps,
                })
            finally:
                await hass.async_stop()
    return cases


async def _run_generic_thermostat_cases() -> list[dict]:
    cases = []

    specs = [
        (
            "thermostat_heat_presets",
            {
                "platform": "generic_thermostat",
                "name": "Living Room",
                "heater": "switch.heater",
                "target_sensor": "sensor.room_temp",
                "min_temp": 10,
                "max_temp": 30,
                "target_temp": 20.0,
                "cold_tolerance": 0.5,
                "hot_tolerance": 0.5,
                "initial_hvac_mode": "heat",
                "away_temp": 16.0,
                "comfort_temp": 22.0,
                "precision": 0.5,
            },
            "climate.living_room",
            "switch.heater",
            "sensor.room_temp",
            [
                {"op": "set_sensor", "state": "19.0"},
                {"op": "set_sensor", "state": "20.2"},
                {"op": "set_sensor", "state": "20.6"},
                {"op": "service", "domain": "climate", "service": "set_preset_mode", "data": {"preset_mode": "away"}},
                {"op": "service", "domain": "climate", "service": "set_preset_mode", "data": {"preset_mode": "none"}},
                {"op": "service", "domain": "climate", "service": "set_temperature", "data": {"temperature": 22.0}},
                {"op": "service", "domain": "climate", "service": "set_hvac_mode", "data": {"hvac_mode": "off"}},
            ],
        ),
        (
            "thermostat_ac_mode",
            {
                "platform": "generic_thermostat",
                "name": "Office AC",
                "heater": "switch.ac_unit",
                "target_sensor": "sensor.office_temp",
                "ac_mode": True,
                "target_temp": 22.0,
                "cold_tolerance": 0.5,
                "hot_tolerance": 0.5,
                "initial_hvac_mode": "cool",
            },
            "climate.office_ac",
            "switch.ac_unit",
            "sensor.office_temp",
            [
                {"op": "set_sensor", "state": "23.0"},
                {"op": "set_sensor", "state": "22.0"},
                {"op": "set_sensor", "state": "21.4"},
            ],
        ),
    ]

    for name, plat_cfg, target_eid, heater_eid, sensor_eid, steps in specs:
        with tempfile.TemporaryDirectory() as tmp:
            with (
                freeze_time(BASE_TIME),
                patch.object(dt_util, "utcnow", side_effect=lambda: dt.datetime.now(dt.UTC)),
            ):
                hass = await _new_hass(tmp)
                try:
                    await _setup_demo_switch(hass, heater_eid, "off")
                    ok = await setup.async_setup_component(
                        hass, "climate", {"climate": [plat_cfg]}
                    )
                    assert ok, f"climate setup failed for {name}"
                    await hass.async_block_till_done()

                    recorded_steps = [{
                        "op": "init",
                        "result": _snap_state(hass, target_eid),
                        "switch": _snap_state(hass, heater_eid),
                    }]
                    for st in steps:
                        if st["op"] == "set_sensor":
                            hass.states.async_set(sensor_eid, st["state"], {"unit_of_measurement": "°C"})
                            await hass.async_block_till_done()
                        elif st["op"] == "service":
                            data = {"entity_id": target_eid, **st.get("data", {})}
                            await hass.services.async_call(
                                st["domain"], st["service"], data, blocking=True
                            )
                            await hass.async_block_till_done()
                        recorded_steps.append({
                            **st,
                            "result": _snap_state(hass, target_eid),
                            "switch": _snap_state(hass, heater_eid),
                        })
                    cases.append({
                        "helper": "generic_thermostat",
                        "name": name,
                        "config": plat_cfg,
                        "heater": heater_eid,
                        "sensor": sensor_eid,
                        "target": target_eid,
                        "steps": recorded_steps,
                    })
                finally:
                    await hass.async_stop()
    return cases


async def _run_generic_hygrostat_cases() -> list[dict]:
    cases = []

    specs = [
        (
            "hygrostat_humidifier_away",
            {
                "name": "Bedroom Humidifier",
                "humidifier": "switch.humidifier_plug",
                "target_sensor": "sensor.bedroom_humidity",
                "device_class": "humidifier",
                "min_humidity": 20,
                "max_humidity": 80,
                "target_humidity": 50,
                "dry_tolerance": 3,
                "wet_tolerance": 3,
                "initial_state": True,
                "away_humidity": 35,
                "away_fixed": True,
            },
            "humidifier.bedroom_humidifier",
            "switch.humidifier_plug",
            "sensor.bedroom_humidity",
            [
                {"op": "set_sensor", "state": "45"},
                {"op": "set_sensor", "state": "52"},
                {"op": "set_sensor", "state": "54"},
                {"op": "service", "domain": "humidifier", "service": "set_mode", "data": {"mode": "away"}},
                {"op": "service", "domain": "humidifier", "service": "set_humidity", "data": {"humidity": 55}},
                {"op": "service", "domain": "humidifier", "service": "set_mode", "data": {"mode": "normal"}},
                {"op": "service", "domain": "humidifier", "service": "turn_off"},
                {"op": "set_sensor", "state": "unavailable"},
            ],
        ),
        (
            "hygrostat_dehumidifier",
            {
                "name": "Basement Dehumidifier",
                "humidifier": "switch.dehumidifier_plug",
                "target_sensor": "sensor.basement_humidity",
                "device_class": "dehumidifier",
                "target_humidity": 50,
                "dry_tolerance": 3,
                "wet_tolerance": 3,
                "initial_state": True,
            },
            "humidifier.basement_dehumidifier",
            "switch.dehumidifier_plug",
            "sensor.basement_humidity",
            [
                {"op": "set_sensor", "state": "55"},
                {"op": "set_sensor", "state": "46"},
            ],
        ),
    ]

    for name, gh_cfg, target_eid, switch_eid, sensor_eid, steps in specs:
        with tempfile.TemporaryDirectory() as tmp:
            with (
                freeze_time(BASE_TIME),
                patch.object(dt_util, "utcnow", side_effect=lambda: dt.datetime.now(dt.UTC)),
            ):
                hass = await _new_hass(tmp)
                try:
                    await _setup_demo_switch(hass, switch_eid, "off")
                    ok = await setup.async_setup_component(
                        hass, "generic_hygrostat", {"generic_hygrostat": [gh_cfg]}
                    )
                    assert ok, f"generic_hygrostat setup failed for {name}"
                    await hass.async_block_till_done()

                    recorded_steps = [{
                        "op": "init",
                        "result": _snap_state(hass, target_eid),
                        "switch": _snap_state(hass, switch_eid),
                    }]
                    for st in steps:
                        if st["op"] == "set_sensor":
                            hass.states.async_set(sensor_eid, st["state"], {"unit_of_measurement": "%"})
                            await hass.async_block_till_done()
                        elif st["op"] == "service":
                            data = {"entity_id": target_eid, **st.get("data", {})}
                            await hass.services.async_call(
                                st["domain"], st["service"], data, blocking=True
                            )
                            await hass.async_block_till_done()
                        recorded_steps.append({
                            **st,
                            "result": _snap_state(hass, target_eid),
                            "switch": _snap_state(hass, switch_eid),
                        })
                    cases.append({
                        "helper": "generic_hygrostat",
                        "name": name,
                        "config": gh_cfg,
                        "switch": switch_eid,
                        "sensor": sensor_eid,
                        "target": target_eid,
                        "steps": recorded_steps,
                    })
                finally:
                    await hass.async_stop()
    return cases


async def main() -> None:
    out_path = pathlib.Path(sys.argv[1])
    out_path.parent.mkdir(parents=True, exist_ok=True)
    all_cases = []
    all_cases.extend(await _run_switch_as_x_cases())
    all_cases.extend(await _run_generic_thermostat_cases())
    all_cases.extend(await _run_generic_hygrostat_cases())
    out_path.write_text(json.dumps({"cases": all_cases}, indent=2, sort_keys=True) + "\n")
    print(f"wrote {len(all_cases)} virtual_device_helpers golden cases to {out_path}")


if __name__ == "__main__":
    asyncio.run(main())
