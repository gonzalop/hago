"""Record Home Assistant's history API on states the real recorder wrote.

Usage: history_cases.py <out dir> [mariadb server url]

Each case starts the recorder and the history integration on a fresh
database (as recorder_writer_cases.py does), sets states at times given as
"ago" seconds before the time the case is recorded at (negative: after it,
for the live stream), commits, and then queries:

  ws      a websocket command through a real ActiveConnection of an admin
          user (history/history_during_period, history/stream,
          unsubscribe_events): every message it sent until it went quiet
  live    states set while a stream is open, then the messages the stream
          sent within a second (EVENT_COALESCE_TIME groups them)
  rest    GET /api/history/period[/<datetime>]?<query>: status and body
  call    recorder.history.state_changes_during_period or
          get_last_state_changes: the states, as their times and
          attributes

Times in a command are written as {"ago": seconds} and resolved to an
isoformat string at recording; the golden has the resolved operations and
"now". A stream's end_time that is the time its subscriptions were set up
reads "<now>". internal/components/history's TestGolden replays the cases
on hago.

Writes <out dir>/history_<backend>.json.
"""

import asyncio
from datetime import UTC, datetime
from functools import partial
import json
import logging
import os
import sys
import tempfile
import time
import types
from typing import Any
from urllib.parse import quote

from aiohttp import web
from aiohttp.test_utils import make_mocked_request
from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402
from pytest_homeassistant.components.recorder.common import async_recorder_block_till_done  # noqa: E402

from homeassistant.components.history import HistoryPeriodView  # noqa: E402
from homeassistant.components.http import KEY_HASS, KEY_HASS_USER  # noqa: E402
from homeassistant.components.recorder import get_instance, history  # noqa: E402
from homeassistant.components import websocket_api  # noqa: E402
from homeassistant.components.websocket_api.commands import handle_unsubscribe_events  # noqa: E402
from homeassistant.components.websocket_api.connection import ActiveConnection  # noqa: E402
from homeassistant.helpers import recorder as recorder_helper  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402
from homeassistant.util.json import json_loads  # noqa: E402

sys.path.insert(0, os.path.dirname(__file__))
from recorder_cases import Capture, MariaDB, SQLite  # noqa: E402

KITCHEN = {"friendly_name": "Kitchen", "brightness": 200}
TEMP = {"unit_of_measurement": "°C", "friendly_name": "Temp", "state_class": "measurement"}
HVAC = {"friendly_name": "HVAC", "temperature": 20, "hvac_modes": ["heat", "off"]}
ALARM = {"friendly_name": "Alarm", "has_date": False, "has_time": True}

ALL = ["light.kitchen", "sensor.temp", "climate.hvac", "input_datetime.alarm"]


def ago(s: float) -> dict[str, float]:
    return {"ago": s}


def hist(**kw: Any) -> dict[str, Any]:
    return {"op": "ws", "msg": {"type": "history/history_during_period", **kw}}


def stream(**kw: Any) -> dict[str, Any]:
    return {"op": "ws", "msg": {"type": "history/stream", **kw}}


STATES = [
    {"op": "set", "entity_id": "light.kitchen", "state": "on", "attributes": KITCHEN, "ago": 7200},
    {"op": "set", "entity_id": "sensor.temp", "state": "20", "attributes": TEMP, "ago": 7100},
    {"op": "set", "entity_id": "climate.hvac", "state": "heat", "attributes": HVAC, "ago": 7050},
    # Attributes only: not significant, but climate is a significant domain.
    {"op": "set", "entity_id": "light.kitchen", "state": "on", "attributes": {**KITCHEN, "brightness": 100},
     "ago": 7000},
    {"op": "set", "entity_id": "sensor.temp", "state": "20", "attributes": {**TEMP, "friendly_name": "Temp 2"},
     "ago": 6900},
    {"op": "set", "entity_id": "input_datetime.alarm", "state": "07:00:00", "attributes": ALARM, "ago": 6500},
    {"op": "set", "entity_id": "climate.hvac", "state": "heat", "attributes": {**HVAC, "temperature": 21},
     "ago": 6000.5},
    {"op": "set", "entity_id": "light.kitchen", "state": "off", "attributes": KITCHEN, "ago": 5000.25},
    {"op": "set", "entity_id": "input_datetime.alarm", "state": "07:30:00", "attributes": ALARM, "ago": 4800},
    {"op": "set", "entity_id": "sensor.temp", "state": "21.5", "attributes": TEMP, "ago": 4000},
    {"op": "set", "entity_id": "light.kitchen", "state": "on", "attributes": KITCHEN, "ago": 3000},
    {"op": "set", "entity_id": "light.kitchen", "state": "on", "attributes": {}, "ago": 2000},
    {"op": "set", "entity_id": "sensor.empty", "state": "", "ago": 1500},
    {"op": "commit"},
]

CASES: dict[str, dict[str, Any]] = {
    "history": {
        "config": {},
        "ops": [
            *STATES,
            hist(start_time=ago(7300), entity_ids=ALL),
            hist(start_time=ago(7300), entity_ids=ALL, minimal_response=True),
            hist(start_time=ago(7300), entity_ids=ALL, minimal_response=True, no_attributes=True),
            hist(start_time=ago(7300), entity_ids=ALL, significant_changes_only=False),
            hist(start_time=ago(7300), entity_ids=ALL, significant_changes_only=False, no_attributes=True),
            # The states at the start time come first.
            hist(start_time=ago(6000), end_time=ago(3500), entity_ids=ALL),
            hist(start_time=ago(6000), end_time=ago(3500), entity_ids=ALL, minimal_response=True,
                 significant_changes_only=False),
            hist(start_time=ago(6000), entity_ids=ALL, include_start_time_state=False),
            hist(start_time=ago(4500), entity_ids=["light.kitchen"]),
            hist(start_time=ago(4500), entity_ids=["light.kitchen"], significant_changes_only=False,
                 no_attributes=True),
            hist(start_time=ago(4500), entity_ids=["light.kitchen", "sensor.nope"], minimal_response=True),
            hist(start_time=ago(7300), entity_ids=["sensor.nope"]),
            hist(start_time=ago(7300), entity_ids=["sensor.empty"]),
            # Nothing was changed after the start time.
            hist(start_time=ago(1000), entity_ids=["light.kitchen"], include_start_time_state=False),
            hist(start_time=ago(1000), entity_ids=["light.kitchen"]),
            # Nothing is older than the end time.
            hist(start_time=ago(9000), end_time=ago(8000), entity_ids=ALL),
            hist(start_time=ago(-3600), entity_ids=ALL),
            hist(start_time="nope", entity_ids=ALL),
            hist(start_time=ago(7300), end_time="nope", entity_ids=ALL),
            hist(start_time=ago(7300), entity_ids=["not valid"]),
            hist(start_time=ago(7300), entity_ids=["Light.Kitchen"]),
            hist(start_time=ago(7300), entity_ids=[]),
            hist(start_time="2026-13-01T00:00:00", entity_ids=ALL),
            hist(entity_ids=ALL),
            # Naive times are in the instance's time zone.
            {"op": "ws", "msg": {"type": "history/history_during_period", "start_time": {"ago": 7300, "naive": True},
                                 "entity_ids": ["light.kitchen"]}},
            {"op": "rest", "path": "/api/history/period/{7300}?filter_entity_id=light.kitchen,sensor.temp"},
            {"op": "rest", "path": "/api/history/period/{7300}?filter_entity_id=LIGHT.KITCHEN&minimal_response"},
            {"op": "rest", "path": "/api/history/period/{7300}?filter_entity_id=light.kitchen,climate.hvac"
                                  "&no_attributes&significant_changes_only=0"},
            {"op": "rest", "path": "/api/history/period/{6000}?filter_entity_id=light.kitchen,sensor.temp"
                                  "&end_time={3500}"},
            {"op": "rest", "path": "/api/history/period/{6000}?filter_entity_id=light.kitchen&skip_initial_state"},
            {"op": "rest", "path": "/api/history/period?filter_entity_id=light.kitchen,input_datetime.alarm"
                                  "&minimal_response&no_attributes"},
            {"op": "rest", "path": "/api/history/period?filter_entity_id=light.kitchen&end_time={4000}"},
            {"op": "rest", "path": "/api/history/period/{-3600}?filter_entity_id=light.kitchen"},
            {"op": "rest", "path": "/api/history/period/{7300}"},
            {"op": "rest", "path": "/api/history/period/{7300}?filter_entity_id="},
            {"op": "rest", "path": "/api/history/period/{7300}?filter_entity_id=not%20valid"},
            {"op": "rest", "path": "/api/history/period/nope?filter_entity_id=light.kitchen"},
            {"op": "rest", "path": "/api/history/period/{7300}?filter_entity_id=light.kitchen&end_time=nope"},
            {"op": "rest", "path": "/api/history/period/{9000}?filter_entity_id=light.kitchen&end_time={8000}"},
            {"op": "rest", "path": "/api/history/period/{7300n}?filter_entity_id=light.kitchen"},
            {"op": "call", "fn": "state_changes_during_period", "start": 7300, "entity_id": "light.kitchen"},
            {"op": "call", "fn": "state_changes_during_period", "start": 7300, "entity_id": "light.kitchen",
             "descending": True, "limit": 2},
            {"op": "call", "fn": "state_changes_during_period", "start": 7300, "entity_id": "light.kitchen",
             "limit": 2},
            {"op": "call", "fn": "state_changes_during_period", "start": 4500, "end": 2500,
             "entity_id": "light.kitchen", "no_attributes": True},
            {"op": "call", "fn": "state_changes_during_period", "start": 4500, "entity_id": "light.kitchen",
             "include_start_time_state": False},
            {"op": "call", "fn": "state_changes_during_period", "start": 4500, "entity_id": "sensor.nope"},
            {"op": "call", "fn": "get_last_state_changes", "number": 1, "entity_id": "light.kitchen"},
            {"op": "call", "fn": "get_last_state_changes", "number": 3, "entity_id": "Light.Kitchen"},
            {"op": "call", "fn": "get_last_state_changes", "number": 2, "entity_id": "sensor.nope"},
        ],
    },
    "stream": {
        "config": {},
        "ops": [
            *STATES,
            # Ended: the history, then nothing live.
            stream(start_time=ago(7300), end_time=ago(3500), entity_ids=ALL),
            stream(start_time=ago(7300), end_time=ago(3500), entity_ids=ALL, minimal_response=True,
                   no_attributes=True),
            stream(start_time=ago(1000), end_time=ago(500), entity_ids=["light.kitchen"],
                   include_start_time_state=False),
            stream(start_time=ago(9000), end_time=ago(8000), entity_ids=ALL),
            stream(start_time=ago(7300), entity_ids=["sensor.nope"]),
            stream(start_time=ago(-3600), entity_ids=ALL),
            stream(start_time=ago(3000), end_time=ago(4000), entity_ids=ALL),
            stream(start_time=ago(3000), end_time="nope", entity_ids=ALL),
            stream(start_time=ago(3000), entity_ids=["not valid"]),
            # Live: the history up to now, then the changes as they come.
            stream(start_time=ago(4500), entity_ids=["light.kitchen", "climate.hvac", "sensor.temp"],
                   no_attributes=True),
            {"op": "live", "sets": [
                {"entity_id": "light.kitchen", "state": "off", "attributes": KITCHEN, "ago": -100},
                {"entity_id": "light.kitchen", "state": "off", "attributes": {**KITCHEN, "brightness": 1},
                 "ago": -101},
                {"entity_id": "climate.hvac", "state": "heat", "attributes": {**HVAC, "temperature": 22},
                 "ago": -102},
                {"entity_id": "switch.other", "state": "on", "ago": -103},
            ]},
            {"op": "unsub"},
            stream(start_time=ago(100), entity_ids=["light.kitchen", "sensor.temp"],
                   significant_changes_only=False),
            {"op": "live", "sets": [
                {"entity_id": "light.kitchen", "state": "off", "attributes": {**KITCHEN, "brightness": 2},
                 "ago": -200},
                {"entity_id": "sensor.temp", "state": "22", "attributes": TEMP, "ago": -201},
            ]},
            {"op": "unsub"},
        ],
    },
}


def resolve(v: Any, now: float, tz) -> Any:
    """{"ago": s} as an isoformat string of now - s."""
    if isinstance(v, dict) and set(v) <= {"ago", "naive"} and "ago" in v:
        t = datetime.fromtimestamp(round(now - v["ago"], 6), UTC)
        if v.get("naive"):
            return t.astimezone(tz).replace(tzinfo=None).isoformat()
        return t.isoformat()
    if isinstance(v, dict):
        return {k: resolve(x, now, tz) for k, x in v.items()}
    if isinstance(v, list):
        return [resolve(x, now, tz) for x in v]
    return v


def resolve_path(p: str, now: float, tz) -> str:
    """{s} in a path as the isoformat of now - s, quoted; {sn}: naive."""
    out = ""
    while "{" in p:
        pre, rest = p.split("{", 1)
        key, p = rest.split("}", 1)
        naive = key.endswith("n")
        s = resolve({"ago": float(key.rstrip("n")), "naive": naive}, now, tz)
        out += pre + (quote(s, safe=":") if "?" in pre or "?" in out else s)
    return out + p


def state_dict(s) -> dict[str, Any]:
    return {"entity_id": s.entity_id, "state": s.state, "attributes": dict(s.attributes),
            "last_changed": s.last_changed.isoformat(), "last_updated": s.last_updated.isoformat(),
            "last_reported": s.last_reported.isoformat()}


def normalize(v: Any, now: float) -> Any:
    """A stream's end_time at the subscription time reads "<now>"."""
    if isinstance(v, dict):
        out = {}
        for k, x in v.items():
            if k == "end_time" and isinstance(x, float) and now - 1 <= x <= now + 30:
                x = "<now>"
            out[k] = normalize(x, now)
        return out
    if isinstance(v, list):
        return [normalize(x, now) for x in v]
    return v


async def settle(hass, instance) -> None:
    await hass.async_block_till_done()
    await async_recorder_block_till_done(hass)
    await instance.async_block_till_done()
    await hass.async_block_till_done()


async def run_case(backend, cfg: str, case: dict[str, Any]) -> dict[str, Any]:
    capture = Capture()
    capture.replace = [(cfg, "<config>")]
    loggers = [logging.getLogger("homeassistant.components.recorder"),
               logging.getLogger("homeassistant.components.history")]
    for lg in loggers:
        lg.addHandler(capture)
    backend.reset()
    now = round(time.time(), 6)
    results = []
    async with async_test_home_assistant(config_dir=cfg) as hass:
        tz = hass.config.time_zone
        from zoneinfo import ZoneInfo

        tzinfo = ZoneInfo(tz)
        ops = []
        for op in case["ops"]:
            op = dict(op)
            if "ago" in op:
                op["time"] = round(now - op.pop("ago"), 6)
            if "msg" in op:
                op["msg"] = resolve(op["msg"], now, tzinfo)
            if "path" in op:
                op["path"] = resolve_path(op["path"], now, tzinfo)
            if "sets" in op:
                op["sets"] = [{**{k: x for k, x in s.items() if k != "ago"}, "time": round(now - s["ago"], 6)}
                              for s in op["sets"]]
            ops.append(op)
        recorder_helper.async_initialize_recorder(hass)
        conf = {"db_url": backend.url(), **case["config"]}
        assert await async_setup_component(hass, "recorder", {"recorder": conf})
        assert await async_setup_component(hass, "history", {})
        websocket_api.async_register_command(hass, handle_unsubscribe_events)
        await hass.async_block_till_done()
        instance = get_instance(hass)
        await instance.async_recorder_ready.wait()
        await instance.async_block_till_done()

        sent: list[Any] = []

        def ws_send(msg):
            sent.append(json_loads(msg) if isinstance(msg, (bytes, str)) else json_loads(json.dumps(msg, default=str)))

        user = types.SimpleNamespace(is_admin=True, id="u1", name="Admin")
        conn = ActiveConnection(logging.getLogger("golden.ws"), hass, ws_send, user, None, None)
        msg_id = [0]
        stream_id = [0]

        async def quiet() -> list[Any]:
            """Wait until the connection has sent nothing for a while."""
            n = -1
            stable = 0
            while stable < 5:
                await settle(hass, instance)
                await asyncio.sleep(0.05)
                stable = stable + 1 if len(sent) == n else 0
                n = len(sent)
            got = list(sent)
            sent.clear()
            return got

        app = web.Application()
        app[KEY_HASS] = hass
        view = HistoryPeriodView()
        for op in ops:
            kind = op["op"]
            if kind == "set":
                hass.states.async_set(op["entity_id"], op["state"], op.get("attributes"), False, None, None,
                                      op["time"])
            elif kind == "commit":
                await settle(hass, instance)
            elif kind == "ws":
                msg_id[0] += 1
                if op["msg"]["type"] == "history/stream":
                    stream_id[0] = msg_id[0]
                conn.async_handle({"id": msg_id[0], **op["msg"]})
                results.append(normalize(await quiet(), now))
            elif kind == "live":
                for s in op["sets"]:
                    hass.states.async_set(s["entity_id"], s["state"], s.get("attributes"), False, None, None,
                                          s["time"])
                await asyncio.sleep(1)
                results.append(normalize(await quiet(), now))
            elif kind == "unsub":
                msg_id[0] += 1
                conn.async_handle({"id": msg_id[0], "type": "unsubscribe_events", "subscription": stream_id[0]})
                results.append(await quiet())
            elif kind == "rest":
                path, _, _ = op["path"].partition("?")
                req = make_mocked_request("GET", op["path"], app=app)
                req[KEY_HASS_USER] = user
                prefix = "/api/history/period/"
                dt = path[len(prefix):] if path.startswith(prefix) else None
                from urllib.parse import unquote

                resp = await view.get(req, unquote(dt) if dt else None)
                results.append({"status": resp.status, "body": json_loads(resp.body)})
            elif kind == "call":
                if op["fn"] == "state_changes_during_period":
                    start = datetime.fromtimestamp(round(now - op["start"], 6), UTC)
                    end = datetime.fromtimestamp(round(now - op["end"], 6), UTC) if "end" in op else None
                    got = await instance.async_add_executor_job(partial(
                        history.state_changes_during_period, hass, start, end, op["entity_id"],
                        op.get("no_attributes", False), op.get("descending", False), op.get("limit"),
                        op.get("include_start_time_state", True)))
                else:
                    got = await instance.async_add_executor_job(
                        history.get_last_state_changes, hass, op["number"], op["entity_id"])
                results.append({k: [state_dict(s) for s in v] for k, v in got.items()})
            else:
                raise ValueError(kind)
        conn.async_handle_close()
        await settle(hass, instance)
        await hass.async_stop()
    for lg in loggers:
        lg.removeHandler(capture)
    return {"ops": ops, "now": now, "tz": tz, "results": results, "logs": capture.lines}


async def record(name: str, out_dir: str, server: str | None) -> None:
    result: dict[str, Any] = {"cases": {}}
    with tempfile.TemporaryDirectory() as cfg:
        backend = SQLite(cfg) if name == "sqlite" else MariaDB(server or "")
        for cname, case in CASES.items():
            print(f">> history {name} {cname}", file=sys.stderr)
            result["cases"][cname] = {"config": case["config"], **await run_case(backend, cfg, case)}
    with open(os.path.join(out_dir, f"history_{name}.json"), "w") as f:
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
