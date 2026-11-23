"""Record Home Assistant's statistics compiler and its statistics queries.

Usage: statistics_cases.py <out dir> [mariadb server url]

Each case starts the recorder and the sensor integration's recorder
platform on a fresh database (the periodic compile is stopped), sets sensor
states at times given as "t" seconds from a base hour four hours before the
recording, and runs:

  compile  StatisticsTask(start, fire_events=False) for the 5-minute period
           at t (the recorder commits what is queued first)
  missing  statistics_runs replaced by one run at t, then
           CompileMissingStatisticsTask (up to the current period, firing
           the events of the last)
  period   statistics_during_period(start, end, ids, period, units, types)
  last     get_last_statistics / get_last_short_term_statistics
  latest   get_latest_short_term_statistics_with_session
  meta     get_metadata
  tables   the rows of statistics_meta, statistics_short_term, statistics
           and statistics_runs (created_ts left out, run starts as
           timestamps)
  events   the recorder_*_statistics_generated events fired so far

The golden has the resolved operations (absolute times), the base and
"now", the results, and the recorder and sensor.recorder log lines (INFO
and up for the sensor; a set of units in a message is sorted).
internal/components/sensor's TestGoldenStatistics* replay the cases on
hago.

Writes <out dir>/statistics_<backend>.json.
"""

import asyncio
from datetime import UTC, datetime
import json
import logging
import math
import os
import re
import sys
import tempfile
import time
from typing import Any

from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from homeassistant.components.recorder import get_instance, statistics  # noqa: E402
from homeassistant.components.recorder.tasks import CompileMissingStatisticsTask, StatisticsTask  # noqa: E402
from homeassistant.components.recorder.util import session_scope  # noqa: E402
from homeassistant.core import callback  # noqa: E402
from homeassistant.helpers import recorder as recorder_helper  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402

sys.path.insert(0, os.path.dirname(__file__))
from history_cases import settle  # noqa: E402
from recorder_cases import MariaDB, SQLite, shape, wait_period  # noqa: E402

H = 3600
DAY = 86400


def attrs(unit: str | None, state_class: str | None, device_class: str | None = None, **kw: Any) -> dict[str, Any]:
    a: dict[str, Any] = {}
    if state_class is not None:
        a["state_class"] = state_class
    if unit is not None:
        a["unit_of_measurement"] = unit
    if device_class is not None:
        a["device_class"] = device_class
    a.update(kw)
    return a


TEMP_C = attrs("°C", "measurement", "temperature", friendly_name="Temp")
TEMP_F = attrs("°F", "measurement", "temperature", friendly_name="Temp")
WIND = attrs("°", "measurement_angle", "wind_direction")
ENERGY = attrs("kWh", "total_increasing", "energy")
ENERGY_WH = attrs("Wh", "total_increasing", "energy")
POWER = attrs("W", "measurement", "power")


def gas(last_reset: str | None) -> dict[str, Any]:
    a = attrs("m³", "total", "gas")
    if last_reset is not None:
        a["last_reset"] = last_reset
    return a


def s(entity_id: str, state: str, a: dict[str, Any] | None, t: float) -> dict[str, Any]:
    return {"op": "set", "entity_id": entity_id, "state": state, "attributes": a, "t": t}


def compile_range(t0: int, t1: int) -> list[dict[str, Any]]:
    """Compile the 5-minute periods from t0 to t1."""
    return [{"op": "compile", "t": t} for t in range(t0, t1, 300)]


def period(start: float, end: float | None, ids: list[str] | None, p: str, types: list[str],
           units: dict[str, str] | None = None) -> dict[str, Any]:
    return {"op": "period", "start_t": start, "end_t": end, "ids": ids, "period": p, "units": units, "types": types}


ALL_TYPES = ["change", "last_reset", "max", "mean", "min", "state", "sum"]

HOUR0 = [
    s("sensor.temp", "20.0", TEMP_C, -600),
    s("sensor.temp", "21.5", TEMP_C, 60),
    s("sensor.temp", "22", TEMP_C, 200),
    s("sensor.temp", "unavailable", TEMP_C, 290),
    # Converted to °C.
    s("sensor.temp", "70.0", TEMP_F, 400),
    s("sensor.temp", "23", TEMP_C, 700),
    s("sensor.wind", "350", WIND, -60),
    s("sensor.wind", "10", WIND, 100),
    s("sensor.wind", "20.5", WIND, 200),
    s("sensor.wind", "340", WIND, 400),
    s("sensor.energy", "100", ENERGY, -600),
    s("sensor.energy", "101.5", ENERGY, 60),
    s("sensor.energy", "102", ENERGY, 120),
    # A dip of less than 10 %: warned the second time.
    s("sensor.energy", "101.95", ENERGY, 310),
    s("sensor.energy", "102.5", ENERGY, 320),
    s("sensor.energy", "102.4", ENERGY, 330),
    # A reset.
    s("sensor.energy", "5", ENERGY, 400),
    s("sensor.energy", "6", ENERGY, 500),
    # Negative: warned and skipped.
    s("sensor.energy", "-1", ENERGY, 610),
    s("sensor.energy", "7", ENERGY, 700),
    s("sensor.gas", "10", gas("2026-01-01T00:00:00+00:00"), -600),
    s("sensor.gas", "12", gas("2026-01-01T00:00:00+00:00"), 100),
    # A new cycle: a naive last_reset is in the instance's time zone.
    s("sensor.gas", "1", gas("2026-02-01T00:00:00"), 400),
    s("sensor.gas", "2", gas("2026-02-01T00:00:00"), 500),
    s("sensor.gas", "3", gas("nope"), 800),
    s("sensor.plain", "5", attrs(None, "measurement"), -100),
    s("sensor.plain", "7", attrs(None, "measurement"), 100),
    s("sensor.text", "abc", attrs(None, "measurement"), 100),
    s("sensor.excluded", "1", attrs(None, "measurement"), 100),
    s("sensor.nostate", "1", attrs("W", None), 100),
    s("sensor.badclass", "1", attrs("W", "nope"), 100),
    s("sensor.unstable", "1", attrs("foo", "measurement"), -100),
    s("sensor.unstable", "2", attrs("bar", "measurement"), 100),
    s("sensor.power", "100", POWER, -100),
    s("sensor.power", "1.5", attrs("kW", "measurement", "power"), 1000),
    s("sensor.mode", "1", attrs(None, "measurement"), -100),
    s("sensor.flow", "0", attrs("km/kWh", "measurement", "energy_distance"), -100),
    s("sensor.flow", "5", attrs("kWh/100km", "measurement", "energy_distance"), 1200),
    s("sensor.flow", "0", attrs("kWh/100km", "measurement", "energy_distance"), 1300),
    s("sensor.flow", "10", attrs("km/kWh", "measurement", "energy_distance"), 1400),
    {"op": "commit"},
]

HOUR1 = [
    s("sensor.temp", "24", TEMP_C, H + 100),
    s("sensor.temp", "24", {**TEMP_C, "friendly_name": "T"}, H + 200),
    s("sensor.wind", "180", WIND, H + 300),
    s("sensor.energy", "8.5", ENERGY, H + 100),
    s("sensor.energy", "9", ENERGY, H + 2000),
    s("sensor.gas", "4", gas("2026-02-01T00:00:00"), H + 100),
    # A unit the statistics' unit cannot be converted from.
    s("sensor.power", "3", attrs("°C", "measurement", "power"), H + 100),
    # Another mean type.
    s("sensor.mode", "90", attrs(None, "measurement_angle"), H + 100),
    {"op": "commit"},
]

HOUR2 = [
    # The state's unit is the display unit.
    s("sensor.energy", "9500", ENERGY_WH, 2 * H + 100),
    s("sensor.temp", "77", TEMP_F, 2 * H + 100),
    {"op": "commit"},
]

BASIC_QUERIES = [
    {"op": "tables"},
    {"op": "events"},
    period(0, H, None, "5minute", ALL_TYPES),
    period(0, None, None, "hour", ALL_TYPES),
    period(0, None, ["sensor.temp", "sensor.energy", "sensor.gas"], "hour", ["mean", "max", "min", "sum", "change"]),
    period(0, None, ["sensor.temp", "sensor.energy"], "hour", ["mean", "sum", "state"],
           {"temperature": "°F", "energy": "MWh"}),
    period(0, None, ["sensor.energy"], "hour", ["change"]),
    period(600, 2 * H, ["sensor.energy"], "5minute", ["change"]),
    period(0, None, ["sensor.wind"], "hour", ["mean", "min", "max"]),
    period(0, None, ["sensor.plain", "sensor.nope"], "hour", ["mean", "sum"]),
    period(0, None, ["sensor.nope"], "hour", ["mean"]),
    period(0, None, [], "hour", ["mean"]),
    period(0, None, None, "day", ALL_TYPES),
    period(0, None, None, "week", ALL_TYPES),
    period(0, None, None, "month", ALL_TYPES),
    period(0, None, None, "year", ALL_TYPES),
    period(0, 3 * H, None, "day", ["mean", "change"]),
    {"op": "last", "n": 2, "id": "sensor.temp", "convert": True, "short": False, "types": ["mean", "max", "min"]},
    {"op": "last", "n": 3, "id": "sensor.energy", "convert": False, "short": True, "types": ["sum", "state"]},
    {"op": "last", "n": 3, "id": "sensor.energy", "convert": True, "short": True, "types": ALL_TYPES[1:]},
    {"op": "last", "n": 1, "id": "sensor.wind", "convert": True, "short": True, "types": ["mean", "sum"]},
    {"op": "last", "n": 1, "id": "sensor.nope", "convert": True, "short": True, "types": ["mean"]},
    {"op": "latest", "ids": ["sensor.energy", "sensor.gas", "sensor.temp"], "types": ["last_reset", "state", "sum"]},
    {"op": "latest", "ids": ["sensor.gas"], "types": ["sum"]},
    {"op": "latest", "ids": ["sensor.temp"], "types": ["sum", "mean"]},
    {"op": "meta", "ids": None, "type": None},
    {"op": "meta", "ids": ["sensor.temp", "sensor.nope"], "type": None},
    {"op": "meta", "ids": None, "type": "sum"},
    {"op": "meta", "ids": None, "type": "mean"},
]


def long_ops() -> list[dict[str, Any]]:
    """Two days of a meter, an outside temperature and a wind direction."""
    ops = []
    meter = 1000.0
    for i in range(0, 17):
        t = -2 * DAY + i * 3 * H + 17
        meter += 1.25 * i
        if i == 9:
            meter = 3.0
        ops.append(s("sensor.meter", repr(meter), ENERGY, t))
    for i in range(0, 25):
        t = -2 * DAY + i * 2 * H + 31
        ops.append(s("sensor.outside", repr(round(5 + 10 * math.sin(i / 3), 3)), TEMP_C, t))
        ops.append(s("sensor.dir", repr((i * 47) % 360), WIND, t + 600))
    ops.append({"op": "commit"})
    return ops


CASES: dict[str, dict[str, Any]] = {
    "basic": {
        "config": {"exclude": {"entities": ["sensor.excluded"]}},
        "ops": [
            *HOUR0,
            *compile_range(0, H),
            *HOUR1,
            *compile_range(H, 2 * H),
            # Already compiled.
            {"op": "compile", "t": 0},
            *HOUR2,
            *compile_range(2 * H, 3 * H),
            *BASIC_QUERIES,
        ],
    },
    "missing": {
        "config": {},
        "ops": [
            *long_ops(),
            {"op": "missing", "t": -2 * DAY - H},
            {"op": "events"},
            {"op": "tables"},
            period(-2 * DAY, None, None, "hour", ["mean", "sum", "change"]),
            period(-2 * DAY, None, None, "day", ALL_TYPES),
            period(-2 * DAY + 5 * H, -DAY + 3 * H, None, "day", ALL_TYPES),
            period(-2 * DAY, None, ["sensor.meter"], "week", ["change", "sum"]),
            period(-2 * DAY, None, ["sensor.outside", "sensor.dir"], "month", ["mean", "min", "max"],
                   {"temperature": "K"}),
            period(-2 * DAY, None, None, "year", ["mean", "change"]),
            {"op": "last", "n": 3, "id": "sensor.meter", "convert": True, "short": False, "types": ALL_TYPES[1:]},
            # Nothing is missing now.
            {"op": "missing_again"},
            {"op": "events"},
        ],
    },
}


class Capture(logging.Handler):
    """The WARNING and up of the recorder, INFO and up of the sensor's."""

    def __init__(self) -> None:
        super().__init__(logging.INFO)
        self.lines: list[list[str]] = []

    def emit(self, record: logging.LogRecord) -> None:
        if record.levelno < logging.WARNING and record.name != "homeassistant.components.sensor.recorder":
            return
        msg = record.getMessage()
        msg = re.sub(r"got multiple \{([^}]*)\}",
                     lambda m: "got multiple {" + ", ".join(sorted(m[1].split(", "))) + "}", msg)
        self.lines.append([record.levelname, record.name, shape(msg)])


def row_dict(row: dict[str, Any]) -> dict[str, Any]:
    return {k: v for k, v in row.items()}


def result_dict(res: dict[str, list[dict[str, Any]]]) -> dict[str, Any]:
    return {k: [row_dict(r) for r in rows] for k, rows in res.items()}


def run_start(v: Any) -> float:
    if isinstance(v, str):
        v = datetime.fromisoformat(v)
    return v.replace(tzinfo=UTC).timestamp()


def tables(backend) -> dict[str, Any]:
    cols = "id, metadata_id, start_ts, mean, mean_weight, min, max, last_reset_ts, state, sum"
    out: dict[str, Any] = {
        "statistics_meta": [list(r) for r in backend.query(
            "SELECT id, statistic_id, source, unit_of_measurement, unit_class, has_mean, has_sum, name, mean_type "
            "FROM statistics_meta ORDER BY id")],
        "statistics_short_term": [list(r) for r in backend.query(f"SELECT {cols} FROM statistics_short_term ORDER BY id")],
        "statistics": [list(r) for r in backend.query(f"SELECT {cols} FROM statistics ORDER BY id")],
        "statistics_runs": [[r[0], run_start(r[1])] for r in backend.query(
            "SELECT run_id, start FROM statistics_runs ORDER BY run_id")],
    }
    return out


async def run_case(backend, cfg: str, case: dict[str, Any]) -> dict[str, Any]:
    capture = Capture()
    loggers = [logging.getLogger("homeassistant.components.recorder"),
               logging.getLogger("homeassistant.components.sensor.recorder")]
    for lg in loggers:
        lg.addHandler(capture)
    logging.getLogger("homeassistant.components.sensor.recorder").setLevel(logging.INFO)
    wait_period()
    backend.reset()
    now = round(time.time(), 6)
    base = math.floor(now / H) * H - 4 * H
    results: list[Any] = []

    def timed(op: dict[str, Any]) -> dict[str, Any]:
        op = dict(op)
        if "t" in op:
            op["time" if op["op"] == "set" else "start"] = base + op.pop("t")
        if "start_t" in op:
            op["start"] = base + op.pop("start_t")
            end = op.pop("end_t")
            op["end"] = None if end is None else base + end
        return op

    ops = [timed(op) for op in case["ops"]]
    async with async_test_home_assistant(config_dir=cfg) as hass:
        tz = hass.config.time_zone
        recorder_helper.async_initialize_recorder(hass)
        conf = {"db_url": backend.url(), **case["config"]}
        assert await async_setup_component(hass, "recorder", {"recorder": conf})
        assert await async_setup_component(hass, "sensor", {})
        await hass.async_block_till_done()
        instance = get_instance(hass)
        await instance.async_recorder_ready.wait()
        await instance.async_block_till_done()
        # The periodic compile would add the periods of the wall clock.
        if instance._periodic_listener:
            instance._periodic_listener()
            instance._periodic_listener = None
        events: list[str] = []

        @callback
        def on_event(e) -> None:
            events.append(e.event_type)

        hass.bus.async_listen("recorder_5min_statistics_generated", on_event)
        hass.bus.async_listen("recorder_hourly_statistics_generated", on_event)

        def dt(f: float) -> datetime:
            return datetime.fromtimestamp(f, UTC)

        for op in ops:
            kind = op["op"]
            if kind == "set":
                hass.states.async_set(op["entity_id"], op["state"], op["attributes"], False, None, None, op["time"])
            elif kind == "commit":
                await settle(hass, instance)
            elif kind == "compile":
                instance.queue_task(StatisticsTask(dt(op["start"]), False))
                await settle(hass, instance)
            elif kind == "missing":
                start = dt(op["start"]).strftime("%Y-%m-%d %H:%M:%S.%f")
                await settle(hass, instance)
                backend.exec("DELETE FROM statistics_runs")
                backend.exec(f"INSERT INTO statistics_runs (start) VALUES ('{start}')")  # noqa: S608
                instance.queue_task(CompileMissingStatisticsTask())
                await settle(hass, instance)
            elif kind == "missing_again":
                instance.queue_task(CompileMissingStatisticsTask())
                await settle(hass, instance)
            elif kind == "tables":
                await settle(hass, instance)
                results.append(await hass.async_add_executor_job(tables, backend))
            elif kind == "events":
                await settle(hass, instance)
                results.append(list(events))
                events.clear()
            elif kind == "period":
                ids = set(op["ids"]) if op["ids"] is not None else None
                res = await instance.async_add_executor_job(
                    statistics.statistics_during_period, hass, dt(op["start"]),
                    dt(op["end"]) if op["end"] is not None else None, ids, op["period"], op["units"], set(op["types"]))
                results.append(result_dict(res))
            elif kind == "last":
                fn = statistics.get_last_short_term_statistics if op["short"] else statistics.get_last_statistics
                res = await instance.async_add_executor_job(fn, hass, op["n"], op["id"], op["convert"], set(op["types"]))
                results.append(result_dict(res))
            elif kind == "latest":
                def latest(ids=set(op["ids"]), types=set(op["types"])):
                    with session_scope(hass=hass, read_only=True) as session:
                        return statistics.get_latest_short_term_statistics_with_session(hass, session, ids, types)
                results.append(result_dict(await instance.async_add_executor_job(latest)))
            elif kind == "meta":
                ids = set(op["ids"]) if op["ids"] is not None else None
                res = await instance.async_add_executor_job(
                    lambda ids=ids, typ=op["type"]: statistics.get_metadata(hass, statistic_ids=ids, statistic_type=typ))
                results.append({k: [v[0], {**v[1], "mean_type": int(v[1]["mean_type"])}] for k, v in res.items()})
            else:
                raise ValueError(kind)
        await settle(hass, instance)
        await hass.async_stop()
    for lg in loggers:
        lg.removeHandler(capture)
    return {"ops": ops, "now": now, "base": base, "tz": tz, "results": results, "logs": capture.lines}


async def record(name: str, out_dir: str, server: str | None) -> None:
    result: dict[str, Any] = {"cases": {}}
    with tempfile.TemporaryDirectory() as cfg:
        backend = SQLite(cfg) if name == "sqlite" else MariaDB(server or "")
        for cname, case in CASES.items():
            print(f">> statistics {name} {cname}", file=sys.stderr)
            result["cases"][cname] = {"config": case["config"], **await run_case(backend, cfg, case)}
    with open(os.path.join(out_dir, f"statistics_{name}.json"), "w") as f:
        json.dump(result, f, indent=1, ensure_ascii=False)
        f.write("\n")


async def main() -> None:
    out_dir = sys.argv[1]
    server = sys.argv[2] if len(sys.argv) > 2 else None
    await record("sqlite", out_dir, None)
    if server:
        await record("mariadb", out_dir, server)


if __name__ == "__main__":
    asyncio.run(main())
