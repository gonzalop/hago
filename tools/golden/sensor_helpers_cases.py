"""Record differential golden cases from real Home Assistant's min_max,
threshold, trend, filter, and tod helpers."""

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
from homeassistant.components.trend import binary_sensor as trend_bs
from homeassistant.core import HomeAssistant
from homeassistant.helpers import recorder as recorder_helper
from homeassistant.util import dt as dt_util

TZ_NAME = "America/Los_Angeles"
TZ = ZoneInfo(TZ_NAME)
BASE_TIME = dt.datetime(2026, 6, 15, 15, 0, 0, tzinfo=dt.UTC)  # 08:00 PDT
SF_LAT = 37.7749
SF_LON = -122.4194
SF_ELEV = 16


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
    hass.config.latitude = SF_LAT
    hass.config.longitude = SF_LON
    hass.config.elevation = SF_ELEV
    loader.async_setup(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, {})
    await bootstrap.async_load_base_functionality(hass)
    await hass.async_start()
    return hass


async def _run_min_max_cases() -> list[dict]:
    cases = []

    # Case 1: All 7 min_max types with temperature sensors, unavailable, recovery
    with tempfile.TemporaryDirectory() as tmp:
        with freeze_time(BASE_TIME) as freezer:
            hass = await _new_hass(tmp)
            try:
                attrs = {"unit_of_measurement": "°C", "device_class": "temperature"}
                hass.states.async_set("sensor.t1", "10.0", attrs)
                hass.states.async_set("sensor.t2", "20.0", attrs)
                hass.states.async_set("sensor.t3", "25.5", attrs)

                types = ["min", "max", "mean", "median", "last", "range", "sum"]
                cfg_list = [
                    {
                        "platform": "min_max",
                        "name": f"Temp {t}",
                        "type": t,
                        "round_digits": 2,
                        "entity_ids": ["sensor.t1", "sensor.t2", "sensor.t3"],
                    }
                    for t in types
                ]
                assert await setup.async_setup_component(hass, "sensor", {"sensor": cfg_list})
                await hass.async_block_till_done()

                targets = [f"sensor.temp_{t}" for t in types]

                def snap_all():
                    return {e: _snap_state(hass, e) for e in targets}

                steps = [{"at_s": 0, "snaps": snap_all()}]

                freezer.move_to(BASE_TIME + dt.timedelta(seconds=60))
                hass.states.async_set("sensor.t2", "unavailable", attrs)
                await hass.async_block_till_done()
                steps.append({"at_s": 60, "snaps": snap_all()})

                freezer.move_to(BASE_TIME + dt.timedelta(seconds=120))
                hass.states.async_set("sensor.t2", "15.25", attrs)
                await hass.async_block_till_done()
                steps.append({"at_s": 120, "snaps": snap_all()})

                cases.append({"name": "min_max_all_types", "steps": steps})
            finally:
                await hass.async_stop()

    # Case 2: Unit mismatch -> state unknown, unit ERR
    with tempfile.TemporaryDirectory() as tmp:
        with freeze_time(BASE_TIME):
            hass = await _new_hass(tmp)
            try:
                hass.states.async_set("sensor.u1", "10", {"unit_of_measurement": "°C"})
                hass.states.async_set("sensor.u2", "50", {"unit_of_measurement": "°F"})
                assert await setup.async_setup_component(
                    hass,
                    "sensor",
                    {
                        "sensor": [
                            {
                                "platform": "min_max",
                                "name": "Bad Units",
                                "type": "mean",
                                "entity_ids": ["sensor.u1", "sensor.u2"],
                            }
                        ]
                    },
                )
                await hass.async_block_till_done()
                cases.append(
                    {
                        "name": "min_max_unit_mismatch",
                        "steps": [{"at_s": 0, "snaps": {"sensor.bad_units": _snap_state(hass, "sensor.bad_units")}}],
                    }
                )
            finally:
                await hass.async_stop()

    return cases


async def _run_threshold_cases() -> list[dict]:
    cases = []

    with tempfile.TemporaryDirectory() as tmp:
        with freeze_time(BASE_TIME) as freezer:
            hass = await _new_hass(tmp)
            try:
                hass.states.async_set("sensor.temp", "15.0")
                assert await setup.async_setup_component(
                    hass,
                    "binary_sensor",
                    {
                        "binary_sensor": [
                            {
                                "platform": "threshold",
                                "name": "High Temp",
                                "entity_id": "sensor.temp",
                                "upper": 20.0,
                                "hysteresis": 1.5,
                            },
                            {
                                "platform": "threshold",
                                "name": "Low Temp",
                                "entity_id": "sensor.temp",
                                "lower": 10.0,
                                "hysteresis": 2.0,
                            },
                            {
                                "platform": "threshold",
                                "name": "Comfort Range",
                                "entity_id": "sensor.temp",
                                "lower": 10.0,
                                "upper": 20.0,
                                "hysteresis": 1.0,
                            },
                        ]
                    },
                )
                await hass.async_block_till_done()

                targets = [
                    "binary_sensor.high_temp",
                    "binary_sensor.low_temp",
                    "binary_sensor.comfort_range",
                ]

                def snap_all():
                    return {e: _snap_state(hass, e) for e in targets}

                steps = [{"at_s": 0, "val": "15.0", "snaps": snap_all()}]
                vals = ["21.0", "22.0", "19.0", "18.0", "9.0", "7.0", "11.5", "13.0", "unavailable", "15.0"]
                for idx, v in enumerate(vals, start=1):
                    freezer.move_to(BASE_TIME + dt.timedelta(seconds=idx * 10))
                    hass.states.async_set("sensor.temp", v)
                    await hass.async_block_till_done()
                    steps.append({"at_s": idx * 10, "val": v, "snaps": snap_all()})

                cases.append({"name": "threshold_modes_hysteresis", "steps": steps})
            finally:
                await hass.async_stop()

    return cases


async def _run_trend_cases() -> list[dict]:
    cases = []

    with tempfile.TemporaryDirectory() as tmp:
        with (
            freeze_time(BASE_TIME) as freezer,
            patch.object(dt_util, "utcnow", side_effect=lambda: dt.datetime.now(dt.UTC)),
            patch.object(trend_bs, "utcnow", side_effect=lambda: dt.datetime.now(dt.UTC)),
        ):
            hass = await _new_hass(tmp)
            try:
                assert await setup.async_setup_component(
                    hass,
                    "binary_sensor",
                    {
                        "binary_sensor": [
                            {
                                "platform": "trend",
                                "sensors": {
                                    "temp_rising": {
                                        "entity_id": "sensor.t",
                                        "friendly_name": "Temp Rising",
                                        "max_samples": 4,
                                        "min_samples": 2,
                                        "min_gradient": 0.05,
                                        "sample_duration": 120,
                                    },
                                    "temp_falling": {
                                        "entity_id": "sensor.t",
                                        "friendly_name": "Temp Falling",
                                        "max_samples": 3,
                                        "min_samples": 2,
                                        "min_gradient": -0.05,
                                    },
                                    "temp_not_rising": {
                                        "entity_id": "sensor.t",
                                        "friendly_name": "Temp Not Rising",
                                        "max_samples": 3,
                                        "min_samples": 2,
                                        "min_gradient": 0.05,
                                        "invert": True,
                                    },
                                    "attr_rising": {
                                        "entity_id": "sensor.t",
                                        "attribute": "level",
                                        "friendly_name": "Attr Rising",
                                        "max_samples": 3,
                                        "min_samples": 2,
                                        "min_gradient": 0.1,
                                    },
                                },
                            }
                        ]
                    },
                )
                await hass.async_block_till_done()

                targets = [
                    "binary_sensor.temp_rising",
                    "binary_sensor.temp_falling",
                    "binary_sensor.temp_not_rising",
                    "binary_sensor.attr_rising",
                ]

                def snap_all():
                    return {e: _snap_state(hass, e) for e in targets}

                steps = [{"at_s": 0, "snaps": snap_all()}]
                events = [
                    (10, "10.0", {"level": 1}),
                    (20, "12.0", {"level": 3}),
                    (30, "14.0", {"level": 5}),
                    (40, "14.0", {"level": 5}),
                    (50, "12.0", {"level": 4}),
                    (60, "10.0", {"level": 2}),
                    (70, "unavailable", {"level": 2}),
                    (250, "20.0", {"level": 10}),
                    (260, "22.0", {"level": 14}),
                ]
                for at_s, val, attrs in events:
                    freezer.move_to(BASE_TIME + dt.timedelta(seconds=at_s))
                    hass.states.async_set("sensor.t", val, attrs)
                    await hass.async_block_till_done()
                    steps.append({"at_s": at_s, "val": val, "attrs": attrs, "snaps": snap_all()})

                cases.append({"name": "trend_scenarios", "steps": steps})
            finally:
                await hass.async_stop()

    return cases


async def _run_filter_cases() -> list[dict]:
    cases = []

    with tempfile.TemporaryDirectory() as tmp:
        with (
            freeze_time(BASE_TIME) as freezer,
            patch.object(dt_util, "utcnow", side_effect=lambda: dt.datetime.now(dt.UTC)),
        ):
            hass = HomeAssistant(tmp)
            await hass.config.async_set_time_zone(TZ_NAME)
            hass.config.latitude = SF_LAT
            hass.config.longitude = SF_LON
            hass.config.elevation = SF_ELEV
            loader.async_setup(hass)
            hass.config_entries = config_entries.ConfigEntries(hass, {})
            recorder_helper.async_initialize_recorder(hass)
            await bootstrap.async_load_base_functionality(hass)
            assert await setup.async_setup_component(
                hass, "recorder", {"recorder": {"db_url": f"sqlite:///{tmp}/rec.db"}}
            )
            await hass.async_start()
            try:
                assert await setup.async_setup_component(
                    hass,
                    "sensor",
                    {
                        "sensor": [
                            {
                                "platform": "filter",
                                "name": "Chained Filter",
                                "entity_id": "sensor.raw",
                                "filters": [
                                    {"filter": "outlier", "window_size": 4, "radius": 2.0},
                                    {"filter": "lowpass", "time_constant": 2, "precision": 2},
                                    {"filter": "range", "lower_bound": 0.0, "upper_bound": 25.0},
                                ],
                            },
                            {
                                "platform": "filter",
                                "name": "Time SMA Filter",
                                "entity_id": "sensor.raw",
                                "filters": [
                                    {
                                        "filter": "time_simple_moving_average",
                                        "window_size": "00:01:00",
                                        "precision": 2,
                                    }
                                ],
                            },
                            {
                                "platform": "filter",
                                "name": "Throttle Filter",
                                "entity_id": "sensor.raw",
                                "filters": [
                                    {"filter": "throttle", "window_size": 3},
                                ],
                            },
                            {
                                "platform": "filter",
                                "name": "Time Throttle Filter",
                                "entity_id": "sensor.raw",
                                "filters": [
                                    {"filter": "time_throttle", "window_size": "00:00:30"},
                                ],
                            },
                        ]
                    },
                )
                await hass.async_block_till_done()

                targets = [
                    "sensor.chained_filter",
                    "sensor.time_sma_filter",
                    "sensor.throttle_filter",
                    "sensor.time_throttle_filter",
                ]

                def snap_all():
                    return {e: _snap_state(hass, e) for e in targets}

                steps = [{"at_s": 0, "snaps": snap_all()}]
                attrs_c = {"unit_of_measurement": "m", "state_class": "measurement"}
                attrs_f = {"unit_of_measurement": "cm", "state_class": "measurement"}
                events = [
                    (10, "10.0", attrs_c),
                    (20, "11.0", attrs_c),
                    (30, "10.5", attrs_c),
                    (40, "11.5", attrs_c),
                    (50, "99.0", attrs_c),   # outlier!
                    (80, "30.0", attrs_c),   # clamped by range & SMA leaks
                    (100, "unavailable", attrs_c),
                    (110, "68.0", attrs_f),  # unit change resets filters
                ]
                for at_s, val, attrs in events:
                    freezer.move_to(BASE_TIME + dt.timedelta(seconds=at_s))
                    hass.states.async_set("sensor.raw", val, attrs)
                    await hass.async_block_till_done()
                    steps.append({"at_s": at_s, "val": val, "attrs": attrs, "snaps": snap_all()})

                cases.append({"name": "filter_all_algorithms", "steps": steps})
            finally:
                await hass.async_stop()

    return cases


async def _run_tod_cases() -> list[dict]:
    cases = []

    # Test fixed daytime, midnight-wrap, and sunrise/sunset with offsets at multiple start times
    start_times = [
        ("morning_0730", dt.datetime(2026, 6, 15, 14, 30, 0, tzinfo=dt.UTC)),  # 07:30 PDT
        ("midday_1200", dt.datetime(2026, 6, 15, 19, 0, 0, tzinfo=dt.UTC)),   # 12:00 PDT
        ("late_2300", dt.datetime(2026, 6, 16, 6, 0, 0, tzinfo=dt.UTC)),      # 23:00 PDT
    ]

    for label, start_dt in start_times:
        with tempfile.TemporaryDirectory() as tmp:
            with (
                freeze_time(start_dt),
                patch.object(dt_util, "utcnow", side_effect=lambda: dt.datetime.now(dt.UTC)),
            ):
                hass = await _new_hass(tmp)
                try:
                    assert await setup.async_setup_component(
                        hass,
                        "binary_sensor",
                        {
                            "binary_sensor": [
                                {
                                    "platform": "tod",
                                    "name": "Work Hours",
                                    "after": "08:00",
                                    "before": "17:00",
                                },
                                {
                                    "platform": "tod",
                                    "name": "Night Wrap",
                                    "after": "22:00",
                                    "before": "06:00",
                                },
                                {
                                    "platform": "tod",
                                    "name": "Daylight Offset",
                                    "after": "sunrise",
                                    "after_offset": "00:30:00",
                                    "before": "sunset",
                                    "before_offset": "-00:15:00",
                                },
                            ]
                        },
                    )
                    await hass.async_block_till_done()

                    targets = [
                        "binary_sensor.work_hours",
                        "binary_sensor.night_wrap",
                        "binary_sensor.daylight_offset",
                    ]
                    cases.append(
                        {
                            "name": f"tod_{label}",
                            "start_time": start_dt.isoformat(),
                            "snaps": {e: _snap_state(hass, e) for e in targets},
                        }
                    )
                finally:
                    await hass.async_stop()

    return cases


async def main(out_path: str) -> None:
    payload = {
        "schema_version": 1,
        "tz": TZ_NAME,
        "base_time": BASE_TIME.isoformat(),
        "location": {"latitude": SF_LAT, "longitude": SF_LON, "elevation": SF_ELEV},
        "min_max": await _run_min_max_cases(),
        "threshold": await _run_threshold_cases(),
        "trend": await _run_trend_cases(),
        "filter": await _run_filter_cases(),
        "tod": await _run_tod_cases(),
    }
    p = pathlib.Path(out_path)
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(json.dumps(payload, indent=2, sort_keys=True) + "\n")


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1]))
