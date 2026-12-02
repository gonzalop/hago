"""Record differential golden cases from real Home Assistant's integration,
derivative, and utility_meter helpers."""

import asyncio
import datetime as dt
import json
import pathlib
import sys
import tempfile
from unittest.mock import patch
from zoneinfo import ZoneInfo

from freezegun import freeze_time

from homeassistant import bootstrap, config_entries, loader, setup
from homeassistant.components.utility_meter import sensor as um_sensor
from homeassistant.core import HomeAssistant
from homeassistant.util import dt as dt_util

TZ_NAME = "America/Los_Angeles"
TZ = ZoneInfo(TZ_NAME)
BASE_TIME = dt.datetime(2026, 6, 15, 10, 0, 0, tzinfo=dt.UTC)


def _snap_state(hass: HomeAssistant, entity_id: str) -> dict | None:
    st = hass.states.get(entity_id)
    if st is None:
        return None
    attrs = {}
    for k, v in st.attributes.items():
        if isinstance(v, dt.datetime):
            attrs[k] = v.isoformat()
        else:
            attrs[k] = v
    return {
        "entity_id": st.entity_id,
        "state": st.state,
        "attributes": attrs,
    }


async def _new_hass(tmp: str) -> HomeAssistant:
    hass = HomeAssistant(tmp)
    await hass.config.async_set_time_zone(TZ_NAME)
    loader.async_setup(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, {})
    await bootstrap.async_load_base_functionality(hass)
    await hass.async_start()
    return hass


async def _run_integration_cases() -> list[dict]:
    cases = []

    # Case 1: Trapezoidal power (W) -> kWh with unavailable & recovery
    with tempfile.TemporaryDirectory() as tmp:
        with freeze_time(BASE_TIME) as freezer:
            hass = await _new_hass(tmp)
            try:
                hass.states.async_set(
                    "sensor.power",
                    "0",
                    {"unit_of_measurement": "W", "device_class": "power"},
                )
                assert await setup.async_setup_component(
                    hass,
                    "sensor",
                    {
                        "sensor": [
                            {
                                "platform": "integration",
                                "name": "Energy Trapezoidal",
                                "source": "sensor.power",
                                "unit_prefix": "k",
                                "unit_time": "h",
                                "round": 3,
                                "method": "trapezoidal",
                            }
                        ]
                    },
                )
                await hass.async_block_till_done()

                steps = []
                steps.append({"at_s": 0, "snap": _snap_state(hass, "sensor.energy_trapezoidal")})

                freezer.move_to(BASE_TIME + dt.timedelta(seconds=1800))
                hass.states.async_set(
                    "sensor.power",
                    "1000",
                    {"unit_of_measurement": "W", "device_class": "power"},
                )
                await hass.async_block_till_done()
                steps.append({"at_s": 1800, "set": "1000", "snap": _snap_state(hass, "sensor.energy_trapezoidal")})

                freezer.move_to(BASE_TIME + dt.timedelta(seconds=3600))
                hass.states.async_set(
                    "sensor.power",
                    "2000",
                    {"unit_of_measurement": "W", "device_class": "power"},
                )
                await hass.async_block_till_done()
                steps.append({"at_s": 3600, "set": "2000", "snap": _snap_state(hass, "sensor.energy_trapezoidal")})

                freezer.move_to(BASE_TIME + dt.timedelta(seconds=4500))
                hass.states.async_set(
                    "sensor.power",
                    "unavailable",
                    {"unit_of_measurement": "W", "device_class": "power"},
                )
                await hass.async_block_till_done()
                steps.append({"at_s": 4500, "set": "unavailable", "snap": _snap_state(hass, "sensor.energy_trapezoidal")})

                freezer.move_to(BASE_TIME + dt.timedelta(seconds=5400))
                hass.states.async_set(
                    "sensor.power",
                    "500",
                    {"unit_of_measurement": "W", "device_class": "power"},
                )
                await hass.async_block_till_done()
                steps.append({"at_s": 5400, "set": "500", "snap": _snap_state(hass, "sensor.energy_trapezoidal")})

                freezer.move_to(BASE_TIME + dt.timedelta(seconds=7200))
                hass.states.async_set(
                    "sensor.power",
                    "500",
                    {"unit_of_measurement": "W", "device_class": "power"},
                )
                await hass.async_block_till_done()
                steps.append({"at_s": 7200, "set": "500", "snap": _snap_state(hass, "sensor.energy_trapezoidal")})

                cases.append({
                    "name": "integration_trapezoidal_power_kwh",
                    "helper": "integration",
                    "steps": steps,
                })
            finally:
                await hass.async_stop()

    # Case 2: Left vs Right methods on step function
    with tempfile.TemporaryDirectory() as tmp:
        with freeze_time(BASE_TIME) as freezer:
            hass = await _new_hass(tmp)
            try:
                hass.states.async_set(
                    "sensor.load",
                    "100",
                    {"unit_of_measurement": "W", "device_class": "power"},
                )
                assert await setup.async_setup_component(
                    hass,
                    "sensor",
                    {
                        "sensor": [
                            {
                                "platform": "integration",
                                "name": "Int Left",
                                "source": "sensor.load",
                                "unit_time": "h",
                                "round": 3,
                                "method": "left",
                            },
                            {
                                "platform": "integration",
                                "name": "Int Right",
                                "source": "sensor.load",
                                "unit_time": "h",
                                "round": 3,
                                "method": "right",
                            },
                        ]
                    },
                )
                await hass.async_block_till_done()

                steps = []
                freezer.move_to(BASE_TIME + dt.timedelta(seconds=3600))
                hass.states.async_set(
                    "sensor.load",
                    "300",
                    {"unit_of_measurement": "W", "device_class": "power"},
                )
                await hass.async_block_till_done()
                steps.append({
                    "at_s": 3600,
                    "set": "300",
                    "left": _snap_state(hass, "sensor.int_left"),
                    "right": _snap_state(hass, "sensor.int_right"),
                })

                freezer.move_to(BASE_TIME + dt.timedelta(seconds=5400))
                hass.states.async_set(
                    "sensor.load",
                    "0",
                    {"unit_of_measurement": "W", "device_class": "power"},
                )
                await hass.async_block_till_done()
                steps.append({
                    "at_s": 5400,
                    "set": "0",
                    "left": _snap_state(hass, "sensor.int_left"),
                    "right": _snap_state(hass, "sensor.int_right"),
                })

                cases.append({
                    "name": "integration_left_vs_right",
                    "helper": "integration",
                    "steps": steps,
                })
            finally:
                await hass.async_stop()

    # Case 3: Speed unit cancellation (km/h * h -> km)
    with tempfile.TemporaryDirectory() as tmp:
        with freeze_time(BASE_TIME) as freezer:
            hass = await _new_hass(tmp)
            try:
                hass.states.async_set(
                    "sensor.speed",
                    "60",
                    {"unit_of_measurement": "km/h"},
                )
                assert await setup.async_setup_component(
                    hass,
                    "sensor",
                    {
                        "sensor": [
                            {
                                "platform": "integration",
                                "name": "Distance Traveled",
                                "source": "sensor.speed",
                                "unit_time": "h",
                                "round": 2,
                                "method": "trapezoidal",
                            }
                        ]
                    },
                )
                await hass.async_block_till_done()

                freezer.move_to(BASE_TIME + dt.timedelta(seconds=1800))
                hass.states.async_set(
                    "sensor.speed",
                    "80",
                    {"unit_of_measurement": "km/h"},
                )
                await hass.async_block_till_done()

                cases.append({
                    "name": "integration_unit_cancellation",
                    "helper": "integration",
                    "snap": _snap_state(hass, "sensor.distance_traveled"),
                })
            finally:
                await hass.async_stop()

    return cases


async def _run_derivative_cases() -> list[dict]:
    cases = []

    # Case 1: Energy (kWh, total_increasing) -> Power (kW) with time_window & reset drop
    with tempfile.TemporaryDirectory() as tmp:
        with freeze_time(BASE_TIME) as freezer:
            hass = await _new_hass(tmp)
            try:
                attrs = {
                    "unit_of_measurement": "kWh",
                    "device_class": "energy",
                    "state_class": "total_increasing",
                }
                hass.states.async_set("sensor.energy", "10", attrs)
                assert await setup.async_setup_component(
                    hass,
                    "sensor",
                    {
                        "sensor": [
                            {
                                "platform": "derivative",
                                "name": "Power From Energy",
                                "source": "sensor.energy",
                                "unit_time": "h",
                                "time_window": "01:00:00",
                                "round": 2,
                            }
                        ]
                    },
                )
                await hass.async_block_till_done()

                steps = []
                steps.append({"at_s": 0, "snap": _snap_state(hass, "sensor.power_from_energy")})

                # +1 kWh in 1800s -> segment = 2 kW, weighted over 3600s window = 1.00 kW
                freezer.move_to(BASE_TIME + dt.timedelta(seconds=1800))
                hass.states.async_set("sensor.energy", "11", attrs)
                await hass.async_block_till_done()
                steps.append({"at_s": 1800, "set": "11", "snap": _snap_state(hass, "sensor.power_from_energy")})

                # +2 kWh in next 1800s -> segment = 4 kW; window avg = 2*0.5 + 4*0.5 = 3.00 kW
                freezer.move_to(BASE_TIME + dt.timedelta(seconds=3600))
                hass.states.async_set("sensor.energy", "13", attrs)
                await hass.async_block_till_done()
                steps.append({"at_s": 3600, "set": "13", "snap": _snap_state(hass, "sensor.power_from_energy")})

                # Meter reset to 1 kWh (negative delta on total_increasing -> dropped!)
                freezer.move_to(BASE_TIME + dt.timedelta(seconds=4200))
                hass.states.async_set("sensor.energy", "1", attrs)
                await hass.async_block_till_done()
                steps.append({"at_s": 4200, "set": "1", "snap": _snap_state(hass, "sensor.power_from_energy")})

                # Unavailable -> sensor becomes unavailable
                freezer.move_to(BASE_TIME + dt.timedelta(seconds=4800))
                hass.states.async_set("sensor.energy", "unavailable", attrs)
                await hass.async_block_till_done()
                steps.append({"at_s": 4800, "set": "unavailable", "snap": _snap_state(hass, "sensor.power_from_energy")})

                # Recovery to 15 (higher than last_valid=13 at t=3600, elapsed=1800s -> +2 in 0.5h = 4 kW)
                freezer.move_to(BASE_TIME + dt.timedelta(seconds=5400))
                hass.states.async_set("sensor.energy", "15", attrs)
                await hass.async_block_till_done()
                steps.append({"at_s": 5400, "set": "15", "snap": _snap_state(hass, "sensor.power_from_energy")})

                cases.append({
                    "name": "derivative_energy_to_power_window",
                    "helper": "derivative",
                    "steps": steps,
                })
            finally:
                await hass.async_stop()

    # Case 2: Generic unit (°C) with unit_time=min, time_window=0
    with tempfile.TemporaryDirectory() as tmp:
        with freeze_time(BASE_TIME) as freezer:
            hass = await _new_hass(tmp)
            try:
                attrs = {"unit_of_measurement": "°C"}
                hass.states.async_set("sensor.temp", "20.0", attrs)
                assert await setup.async_setup_component(
                    hass,
                    "sensor",
                    {
                        "sensor": [
                            {
                                "platform": "derivative",
                                "name": "Temp Rate",
                                "source": "sensor.temp",
                                "unit_time": "min",
                                "round": 3,
                            }
                        ]
                    },
                )
                await hass.async_block_till_done()

                freezer.move_to(BASE_TIME + dt.timedelta(seconds=120))
                hass.states.async_set("sensor.temp", "23.0", attrs)
                await hass.async_block_till_done()

                cases.append({
                    "name": "derivative_generic_unit_per_min",
                    "helper": "derivative",
                    "snap": _snap_state(hass, "sensor.temp_rate"),
                })
            finally:
                await hass.async_stop()

    return cases


async def _run_utility_meter_cases() -> list[dict]:
    cases = []

    with (
        patch.object(
            um_sensor,
            "async_track_point_in_time",
            side_effect=lambda hass, action, point: (lambda: None),
        ),
        patch.object(dt_util, "utcnow", return_value=BASE_TIME),
    ):
        # Case 1: Single tariff daily + calibrate + reset
        with tempfile.TemporaryDirectory() as tmp:
            with freeze_time(BASE_TIME):
                hass = await _new_hass(tmp)
                try:
                    attrs = {"unit_of_measurement": "kWh", "device_class": "energy"}
                    hass.states.async_set("sensor.energy", "100", attrs)
                    assert await setup.async_setup_component(
                        hass,
                        "utility_meter",
                        {
                            "utility_meter": {
                                "daily_energy": {
                                    "source": "sensor.energy",
                                    "name": "Daily Energy",
                                    "cycle": "daily",
                                }
                            }
                        },
                    )
                    await hass.async_block_till_done()

                    steps = []
                    steps.append({"op": "init", "snap": _snap_state(hass, "sensor.daily_energy")})

                    hass.states.async_set("sensor.energy", "105.5", attrs)
                    await hass.async_block_till_done()
                    steps.append({"op": "set_105.5", "snap": _snap_state(hass, "sensor.daily_energy")})

                    hass.states.async_set("sensor.energy", "110.25", attrs)
                    await hass.async_block_till_done()
                    steps.append({"op": "set_110.25", "snap": _snap_state(hass, "sensor.daily_energy")})

                    # Decrease ignored when net_consumption is False
                    hass.states.async_set("sensor.energy", "108.0", attrs)
                    await hass.async_block_till_done()
                    steps.append({"op": "set_108.0", "snap": _snap_state(hass, "sensor.daily_energy")})

                    await hass.services.async_call(
                        "utility_meter",
                        "calibrate",
                        {"entity_id": "sensor.daily_energy", "value": "200.5"},
                        blocking=True,
                    )
                    steps.append({"op": "calibrate", "snap": _snap_state(hass, "sensor.daily_energy")})

                    await hass.services.async_call(
                        "utility_meter",
                        "reset",
                        {"entity_id": "sensor.daily_energy"},
                        blocking=True,
                    )
                    steps.append({"op": "reset", "snap": _snap_state(hass, "sensor.daily_energy")})

                    cases.append({
                        "name": "utility_meter_single_tariff_daily",
                        "helper": "utility_meter",
                        "steps": steps,
                    })
                finally:
                    await hass.async_stop()

        # Case 2: Multi-tariff with select entity + monthly offset + switch + reset
        with tempfile.TemporaryDirectory() as tmp:
            with freeze_time(BASE_TIME):
                hass = await _new_hass(tmp)
                try:
                    attrs = {"unit_of_measurement": "kWh", "device_class": "energy"}
                    hass.states.async_set("sensor.grid", "50", attrs)
                    assert await setup.async_setup_component(
                        hass,
                        "utility_meter",
                        {
                            "utility_meter": {
                                "monthly_grid": {
                                    "source": "sensor.grid",
                                    "name": "Monthly Grid",
                                    "cycle": "monthly",
                                    "offset": {"days": 2},
                                    "tariffs": ["peak", "offpeak"],
                                }
                            }
                        },
                    )
                    await hass.async_block_till_done()

                    steps = []
                    steps.append({
                        "op": "init",
                        "select": _snap_state(hass, "select.monthly_grid"),
                        "peak": _snap_state(hass, "sensor.monthly_grid_peak"),
                        "offpeak": _snap_state(hass, "sensor.monthly_grid_offpeak"),
                    })

                    hass.states.async_set("sensor.grid", "55", attrs)
                    await hass.async_block_till_done()
                    steps.append({
                        "op": "set_55",
                        "peak": _snap_state(hass, "sensor.monthly_grid_peak"),
                        "offpeak": _snap_state(hass, "sensor.monthly_grid_offpeak"),
                    })

                    await hass.services.async_call(
                        "select",
                        "select_option",
                        {"entity_id": "select.monthly_grid", "option": "offpeak"},
                        blocking=True,
                    )
                    await hass.async_block_till_done()
                    hass.states.async_set("sensor.grid", "62", attrs)
                    await hass.async_block_till_done()
                    steps.append({
                        "op": "switch_offpeak_set_62",
                        "select": _snap_state(hass, "select.monthly_grid"),
                        "peak": _snap_state(hass, "sensor.monthly_grid_peak"),
                        "offpeak": _snap_state(hass, "sensor.monthly_grid_offpeak"),
                    })

                    await hass.services.async_call(
                        "utility_meter",
                        "reset",
                        {"entity_id": "select.monthly_grid"},
                        blocking=True,
                    )
                    await hass.async_block_till_done()
                    steps.append({
                        "op": "reset_select",
                        "peak": _snap_state(hass, "sensor.monthly_grid_peak"),
                        "offpeak": _snap_state(hass, "sensor.monthly_grid_offpeak"),
                    })

                    cases.append({
                        "name": "utility_meter_multi_tariff",
                        "helper": "utility_meter",
                        "steps": steps,
                    })
                finally:
                    await hass.async_stop()

        # Case 3: delta_values + net_consumption + always_available + cron
        with tempfile.TemporaryDirectory() as tmp:
            with freeze_time(BASE_TIME):
                hass = await _new_hass(tmp)
                try:
                    attrs = {"unit_of_measurement": "kWh", "device_class": "energy"}
                    hass.states.async_set("sensor.net_delta", "0", attrs)
                    assert await setup.async_setup_component(
                        hass,
                        "utility_meter",
                        {
                            "utility_meter": {
                                "net_meter": {
                                    "source": "sensor.net_delta",
                                    "name": "Net Meter",
                                    "cron": "0 0 1 * *",
                                    "delta_values": True,
                                    "net_consumption": True,
                                    "always_available": True,
                                }
                            }
                        },
                    )
                    await hass.async_block_till_done()

                    steps = []
                    hass.states.async_set("sensor.net_delta", "4.5", attrs)
                    await hass.async_block_till_done()
                    steps.append({"op": "delta_4.5", "snap": _snap_state(hass, "sensor.net_meter")})

                    hass.states.async_set("sensor.net_delta", "-1.5", attrs)
                    await hass.async_block_till_done()
                    steps.append({"op": "delta_-1.5", "snap": _snap_state(hass, "sensor.net_meter")})

                    hass.states.async_set("sensor.net_delta", "unavailable", attrs)
                    await hass.async_block_till_done()
                    steps.append({"op": "unavailable", "snap": _snap_state(hass, "sensor.net_meter")})

                    cases.append({
                        "name": "utility_meter_delta_net_cron_always_avail",
                        "helper": "utility_meter",
                        "steps": steps,
                    })
                finally:
                    await hass.async_stop()

        # Case 4: periodically_resetting=False preserves delta across unavailable
        with tempfile.TemporaryDirectory() as tmp:
            with freeze_time(BASE_TIME):
                hass = await _new_hass(tmp)
                try:
                    attrs = {"unit_of_measurement": "kWh", "device_class": "energy"}
                    hass.states.async_set("sensor.total_src", "10", attrs)
                    assert await setup.async_setup_component(
                        hass,
                        "utility_meter",
                        {
                            "utility_meter": {
                                "non_resetting": {
                                    "source": "sensor.total_src",
                                    "name": "Non Resetting",
                                    "periodically_resetting": False,
                                }
                            }
                        },
                    )
                    await hass.async_block_till_done()

                    steps = []
                    hass.states.async_set("sensor.total_src", "12", attrs)
                    await hass.async_block_till_done()
                    steps.append({"op": "set_12", "snap": _snap_state(hass, "sensor.non_resetting")})

                    hass.states.async_set("sensor.total_src", "unavailable", attrs)
                    await hass.async_block_till_done()
                    steps.append({"op": "unavailable", "snap": _snap_state(hass, "sensor.non_resetting")})

                    hass.states.async_set("sensor.total_src", "17", attrs)
                    await hass.async_block_till_done()
                    steps.append({"op": "recover_17", "snap": _snap_state(hass, "sensor.non_resetting")})

                    cases.append({
                        "name": "utility_meter_periodically_resetting_false",
                        "helper": "utility_meter",
                        "steps": steps,
                    })
                finally:
                    await hass.async_stop()

    return cases


async def main(out_path: str) -> None:
    cases = []
    cases.extend(await _run_integration_cases())
    cases.extend(await _run_derivative_cases())
    cases.extend(await _run_utility_meter_cases())

    payload = {
        "schema_version": 1,
        "tz": TZ_NAME,
        "base_time": BASE_TIME.isoformat(),
        "cases": cases,
    }
    p = pathlib.Path(out_path)
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(json.dumps(payload, indent=2, sort_keys=True) + "\n")


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1]))
