"""Record Home Assistant's logbook API on events and states the real recorder wrote.

Usage: logbook_cases.py <out dir> [mariadb server url]

Each case starts the recorder, logbook, automation, script and
homeassistant (whose logbook platforms describe their events) on a fresh
database, sets states and fires events at times given as "ago" seconds
before the time the case is recorded at (negative: after it, for the live
stream), each with a named context of the case, commits, and then queries:

  ws      a websocket command through a real ActiveConnection of an admin
          user (logbook/get_events, logbook/event_stream,
          logbook/get_action_calls, unsubscribe_events): every message it
          sent until it went quiet
  live    states set and events fired while a stream is open, then the
          messages the stream sent within a second
  rest    GET /api/logbook[/<datetime>]?<query>: status and body
  service a logbook.log call: the logbook_entry events it fired

A context is created once per case and reused, as HA reuses a Context
object (its origin_event attributes the live entries). Times in a command
are written as {"ago": seconds} and resolved to an isoformat string at
recording; the golden has the resolved operations, the contexts and "now".
A stream's end_time that is the time its subscriptions were set up reads
"<now>". internal/components/logbook's TestGolden replays the cases on hago.

Writes <out dir>/logbook_<backend>.json.
"""

import asyncio
from datetime import UTC, datetime
import json
import logging
import os
import sys
import tempfile
import time
import types
from typing import Any
from urllib.parse import unquote

from aiohttp import web
from aiohttp.test_utils import make_mocked_request
from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from homeassistant.components import websocket_api  # noqa: E402
from homeassistant.components.http import KEY_HASS, KEY_HASS_USER  # noqa: E402
from homeassistant.components.logbook.rest_api import LogbookView  # noqa: E402
from homeassistant.components.recorder import get_instance  # noqa: E402
from homeassistant.components.websocket_api.commands import handle_unsubscribe_events  # noqa: E402
from homeassistant.components.websocket_api.connection import ActiveConnection  # noqa: E402
from homeassistant.core import Context, callback  # noqa: E402
from homeassistant.helpers import recorder as recorder_helper  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402
from homeassistant.util.json import json_loads  # noqa: E402

sys.path.insert(0, os.path.dirname(__file__))
from history_cases import normalize, resolve, resolve_path, settle  # noqa: E402
from recorder_cases import Capture, MariaDB, SQLite  # noqa: E402

U1 = "0123456789abcdef0123456789abcdef"

# A blank states row: the case's state ids start after it.
ID_GAP = "INSERT INTO states (state_id) VALUES (1000000)"
U2 = "fedcba9876543210fedcba9876543210"


def cid(n: int) -> str:
    return f"01J{n:023d}"


CONTEXTS = {
    "h0": {"id": cid(1)},
    "h1": {"id": cid(2)},
    "svc": {"id": cid(3), "user_id": U1},
    "auto": {"id": cid(4)},
    "scr": {"id": cid(5), "parent_id": cid(4)},
    "scr_call": {"id": cid(6), "parent_id": cid(5)},
    "child": {"id": cid(7), "parent_id": cid(3)},
    "log1": {"id": cid(8), "user_id": U2},
    "log2": {"id": cid(9), "user_id": U2},
    "log3": {"id": cid(10)},
    "auto2": {"id": cid(11)},
    "svc2": {"id": cid(12), "user_id": U1},
    "svc3": {"id": cid(13), "parent_id": cid(3)},
    "other": {"id": cid(14)},
    "door": {"id": cid(15)},
    "l1": {"id": cid(20), "user_id": U1},
    "l2": {"id": cid(21), "parent_id": cid(20)},
    "l3": {"id": cid(22)},
    "l4": {"id": cid(23), "user_id": U2},
    "l5": {"id": cid(24)},
    "l6": {"id": cid(25)},
}

KITCHEN = {"friendly_name": "Kitchen"}


def ago(s: float) -> dict[str, float]:
    return {"ago": s}


def get_events(**kw: Any) -> dict[str, Any]:
    return {"op": "ws", "msg": {"type": "logbook/get_events", **kw}}


def stream(**kw: Any) -> dict[str, Any]:
    return {"op": "ws", "msg": {"type": "logbook/event_stream", **kw}}


def setop(entity_id: str, state: str, attributes: dict | None, s: float, ctx: str | None = None) -> dict[str, Any]:
    op = {"op": "set", "entity_id": entity_id, "state": state, "attributes": attributes, "ago": s}
    if ctx:
        op["ctx"] = ctx
    return op


def fire(event_type: str, data: dict, s: float, ctx: str) -> dict[str, Any]:
    return {"op": "fire", "event_type": event_type, "data": data, "ago": s, "ctx": ctx}


def service(domain: str, svc: str, data: dict, ctx: str) -> dict[str, Any]:
    return {"op": "service", "domain": domain, "service": svc, "data": data, "ctx": ctx}


def log_call(data: dict, s: float, ctx: str, extra: dict | None = None) -> list[dict[str, Any]]:
    """The call_service and logbook_entry events of a logbook.log call."""
    return [fire("call_service", {"domain": "logbook", "service": "log", "service_data": data}, s, ctx),
            fire("logbook_entry", {**data, **(extra or {})}, s - 0.5, ctx)]


EVENTS = [
    fire("homeassistant_stop", {}, 90000, "h0"),
    setop("light.kitchen", "off", KITCHEN, 7400),
    setop("switch.fan", "off", None, 7400),
    setop("sensor.temp", "20", {"unit_of_measurement": "°C"}, 7400),
    setop("sensor.mode", "idle", {"friendly_name": "Mode"}, 7400),
    setop("counter.c", "1", None, 7400),
    setop("event.doorbell", "unknown", {"event_types": ["pressed"], "friendly_name": "Doorbell"}, 7400),
    fire("homeassistant_start", {}, 7300, "h1"),
    fire("call_service", {"domain": "light", "service": "turn_on", "service_data": {"entity_id": "light.kitchen"}},
         7200, "svc"),
    setop("light.kitchen", "on", {**KITCHEN, "icon": "mdi:lamp"}, 7199, "svc"),
    # Attributes only: not in the logbook.
    setop("light.kitchen", "on", {**KITCHEN, "brightness": 5}, 7100),
    fire("automation_triggered", {"name": "Wake", "entity_id": "automation.wake", "source": "time pattern",
                                  "item_id": "wake", "run_id": "r1"}, 7000, "auto"),
    fire("script_started", {"name": "Morning", "entity_id": "script.morning"}, 6999, "scr"),
    fire("call_service", {"domain": "switch", "service": "turn_on", "service_data": {"entity_id": ["switch.fan"]}},
         6998, "scr_call"),
    setop("switch.fan", "on", None, 6997, "scr_call"),
    # A sensor with a unit is continuous.
    setop("sensor.temp", "21", {"unit_of_measurement": "°C"}, 6900),
    setop("sensor.mode", "heating", {"friendly_name": "Mode"}, 6800, "child"),
    {"op": "commit"},
    # What logbook.log fires (the service runs at the time of the call, so
    # the cases fire its events at given times; "service" checks the
    # service itself).
    *log_call({"name": "Kitchen", "message": "was cleaned", "entity_id": "light.kitchen"}, 6750, "log1"),
    *log_call({"name": "Note", "message": "hello"}, 6740, "log2", {"domain": "logbook"}),
    *log_call({"name": "Other", "message": "armed", "domain": "alarm"}, 6730, "log3"),
    setop("counter.c", "2", None, 6600),
    setop("event.doorbell", "2026-01-01T00:00:00.000+00:00",
          {"event_type": "pressed", "event_types": ["pressed"], "friendly_name": "Doorbell"}, 6500, "door"),
    fire("some_other_event", {"entity_id": "light.kitchen"}, 6400, "other"),
    fire("automation_triggered", {"name": "Night", "entity_id": "automation.night"}, 6301, "auto2"),
    setop("light.kitchen", "off", KITCHEN, 6300, "auto2"),
    fire("call_service", {"domain": "light", "service": "turn_off", "service_data": {"entity_id": "light.kitchen"}},
         6200, "svc2"),
    setop("light.kitchen", "on", KITCHEN, 6100, "svc3"),
    {"op": "commit"},
]

CASES: dict[str, dict[str, Any]] = {
    "get_events": {
        "config": {},
        "ops": [
            *EVENTS,
            get_events(start_time=ago(7500)),
            get_events(start_time=ago(7500), end_time=ago(6950)),
            get_events(start_time=ago(7500), entity_ids=["light.kitchen"]),
            get_events(start_time=ago(7500), entity_ids=["switch.fan"]),
            get_events(start_time=ago(7500), entity_ids=["sensor.temp"]),
            get_events(start_time=ago(7500), entity_ids=["sensor.mode", "counter.c", "event.doorbell"]),
            get_events(start_time=ago(7500), device_ids=["nope"]),
            get_events(start_time=ago(7500), entity_ids=["light.kitchen"], device_ids=["nope"]),
            get_events(start_time=ago(7500), context_id=cid(4)),
            get_events(start_time=ago(7500), context_id=cid(3)),
            get_events(start_time=ago(7500), end_time=ago(7000), context_id="not a ulid"),
            get_events(start_time=ago(-3600)),
            get_events(start_time="nope"),
            get_events(start_time=ago(7500), end_time="nope"),
            get_events(start_time=ago(100000), end_time=ago(7350)),
            {"op": "ws", "msg": {"type": "logbook/get_events", "start_time": {"ago": 7500, "naive": True},
                                 "end_time": {"ago": 7000, "naive": True}}},
            {"op": "ws", "msg": {"type": "logbook/get_action_calls", "start_time": ago(7500)}},
            {"op": "ws", "msg": {"type": "logbook/get_action_calls", "start_time": ago(7500), "end_time": ago(6500)}},
            {"op": "ws", "msg": {"type": "logbook/get_action_calls", "start_time": "nope"}},
            {"op": "rest", "path": "/api/logbook/{7500}?end_time={6000}"},
            {"op": "rest", "path": "/api/logbook/{7500}?entity=light.kitchen&end_time={6000}"},
            {"op": "rest", "path": "/api/logbook/{7500}?entity=sensor.mode,switch.fan&end_time={6000}"},
            {"op": "rest", "path": "/api/logbook/{7500}"},
            {"op": "rest", "path": "/api/logbook/{7500}?period=2"},
            {"op": "rest", "path": "/api/logbook/{7500}?context_id=" + cid(5) + "&end_time={6000}"},
            {"op": "rest", "path": "/api/logbook/{7500}?entity=light.kitchen&context_id=" + cid(5)},
            {"op": "rest", "path": "/api/logbook/nope"},
            {"op": "rest", "path": "/api/logbook/{7500}?end_time=nope"},
            {"op": "rest", "path": "/api/logbook/{7500n}?entity=light.kitchen"},
            # Last: the service fires at the time of the call.
            service("logbook", "log", {"name": "Kitchen", "message": "was cleaned", "entity_id": "light.kitchen"},
                    "l1"),
            service("logbook", "log", {"name": "Note", "message": "hello"}, "l2"),
            service("logbook", "log", {"name": "Other", "message": "armed", "domain": "alarm"}, "l3"),
            service("logbook", "log", {"name": "Both", "message": "m", "domain": "x", "entity_id": "switch.fan"},
                    "l4"),
        ],
    },
    # The recorder's include/exclude merged with the logbook's, in the SQL
    # and on the live stream.
    "filter_include": {
        "config": {"recorder": {"exclude": {"entities": ["counter.c"]}},
                   "logbook": {"include": {"domains": ["light", "automation", "alarm"], "entity_globs": ["sensor.m*"]},
                               "exclude": {"entities": ["light.other"], "entity_globs": ["light.kit*"]}}},
        "ops": [
            *EVENTS,
            setop("light.other", "on", None, 6050),
            setop("light.other", "off", None, 6040),
            setop("light.third", "on", None, 6030),
            setop("light.third", "off", None, 6020),
            {"op": "commit"},
            get_events(start_time=ago(7500)),
            get_events(start_time=ago(7500), entity_ids=["switch.fan"]),
            stream(start_time=ago(100)),
            {"op": "live", "ops": [
                setop("light.third", "on", None, -100),
                setop("switch.fan", "off", None, -101),
                setop("sensor.mode", "off", {"friendly_name": "Mode"}, -102),
                fire("logbook_entry", {"name": "A", "message": "x", "domain": "alarm"}, -103, "l4"),
                fire("logbook_entry", {"name": "B", "message": "x", "domain": "switch"}, -104, "l4"),
                fire("logbook_entry", {"name": "C", "message": "x", "entity_id": "switch.fan"}, -105, "l4"),
                fire("logbook_entry", {"name": "D", "message": "x", "entity_id": "light.third,switch.fan"}, -106,
                     "l4"),
                fire("logbook_entry", {"name": "E", "message": "x"}, -107, "l4"),
            ]},
            {"op": "unsub"},
        ],
    },
    "filter_exclude": {
        "config": {"logbook": {"exclude": {"domains": ["switch"], "entity_globs": ["sensor.*"],
                                           "entities": ["automation.wake"]},
                               "include": {"entities": ["sensor.mode"]}}},
        "ops": [
            *EVENTS,
            get_events(start_time=ago(7500)),
            {"op": "rest", "path": "/api/logbook/{7500}?end_time={6000}"},
        ],
    },
    "stream": {
        "config": {},
        "ops": [
            *EVENTS,
            # Ended: the history, then nothing live.
            stream(start_time=ago(7500), end_time=ago(6950)),
            stream(start_time=ago(7500), end_time=ago(6950), entity_ids=["light.kitchen"]),
            # Over 25 hours: the last 24 first, then the older ones.
            stream(start_time=ago(100000), end_time=ago(7350)),
            stream(start_time=ago(7500), entity_ids=["sensor.temp"]),
            stream(start_time=ago(-3600)),
            stream(start_time=ago(3000), end_time=ago(4000)),
            stream(start_time=ago(3000), end_time="nope"),
            stream(start_time="nope"),
            # Live: the history up to now, then the entries as they come.
            stream(start_time=ago(7500)),
            {"op": "live", "ops": [
                fire("call_service", {"domain": "light", "service": "turn_off",
                                      "service_data": {"entity_id": "light.kitchen"}}, -100, "l1"),
                setop("light.kitchen", "off", KITCHEN, -101, "l1"),
                setop("switch.fan", "off", None, -102, "l2"),
                fire("automation_triggered", {"name": "Live", "entity_id": "automation.live"}, -103, "l3"),
                setop("sensor.mode", "cooling", {"friendly_name": "Mode"}, -104, "l3"),
                setop("sensor.temp", "25", {"unit_of_measurement": "°C"}, -105),
                setop("counter.c", "3", None, -106),
                setop("light.kitchen", "off", {**KITCHEN, "brightness": 9}, -107),
                fire("logbook_entry", {"name": "Live", "message": "noted", "domain": "logbook"}, -108, "l4"),
                fire("some_other_event", {}, -109, "l5"),
            ]},
            {"op": "unsub"},
            stream(start_time=ago(7500), entity_ids=["light.kitchen"]),
            {"op": "live", "ops": [
                setop("light.kitchen", "on", KITCHEN, -200, "l6"),
                setop("switch.fan", "on", None, -201),
                fire("logbook_entry", {"name": "Kitchen", "message": "live", "entity_id": "light.kitchen"}, -202, "l6"),
                fire("logbook_entry", {"name": "Fan", "message": "live", "entity_id": "switch.fan"}, -203, "l6"),
                fire("script_started", {"name": "S", "entity_id": "light.kitchen"}, -204, "l5"),
            ]},
            {"op": "unsub"},
        ],
    },
}


async def run_case(backend, cfg: str, case: dict[str, Any]) -> dict[str, Any]:
    capture = Capture()
    capture.replace = [(cfg, "<config>")]
    loggers = [logging.getLogger("homeassistant.components.recorder"),
               logging.getLogger("homeassistant.components.logbook")]
    for lg in loggers:
        lg.addHandler(capture)
    backend.reset()
    now = round(time.time(), 6)
    results = []
    async with async_test_home_assistant(config_dir=cfg) as hass:
        tz = hass.config.time_zone
        from zoneinfo import ZoneInfo

        tzinfo = ZoneInfo(tz)

        def timed(op: dict[str, Any]) -> dict[str, Any]:
            op = dict(op)
            if "ago" in op:
                op["time"] = round(now - op.pop("ago"), 6)
            if "msg" in op:
                op["msg"] = resolve(op["msg"], now, tzinfo)
            if "path" in op:
                op["path"] = resolve_path(op["path"], now, tzinfo)
            if "ops" in op:
                op["ops"] = [timed(o) for o in op["ops"]]
            return op

        ops = [timed(op) for op in case["ops"]]
        recorder_helper.async_initialize_recorder(hass)
        conf = {"db_url": backend.url(), **case["config"].get("recorder", {})}
        assert await async_setup_component(hass, "recorder", {"recorder": conf})
        for comp in ("homeassistant", "automation", "script"):
            assert await async_setup_component(hass, comp, {})
        lb_conf = {"logbook": case["config"]["logbook"]} if "logbook" in case["config"] else {}
        assert await async_setup_component(hass, "logbook", {"recorder": conf, **lb_conf})
        websocket_api.async_register_command(hass, handle_unsubscribe_events)
        await hass.async_block_till_done()
        instance = get_instance(hass)
        await instance.async_recorder_ready.wait()
        await instance.async_block_till_done()
        # _rows_ids_match compares a state's state_id with an event's
        # event_id: keep the state ids clear of the event ids, whose
        # numbering depends on the startup events, which hago does not fire.
        backend.exec(ID_GAP)
        described = sorted(hass.data["logbook"].external_events)

        contexts = {k: Context(**v) for k, v in CONTEXTS.items()}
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

        def apply(op: dict[str, Any]) -> None:
            ctx = contexts[op["ctx"]] if op.get("ctx") else None
            if op["op"] == "set":
                hass.states.async_set(op["entity_id"], op["state"], op.get("attributes"), False, ctx, None, op["time"])
            else:
                hass.bus.async_fire(op["event_type"], op["data"], context=ctx, time_fired=op["time"])

        entries: list[Any] = []

        @callback
        def on_entry(e) -> None:
            entries.append({"data": dict(e.data), "context_id": e.context.id, "user_id": e.context.user_id})

        hass.bus.async_listen("logbook_entry", on_entry)
        app = web.Application()
        app[KEY_HASS] = hass
        lb_data = hass.data["logbook"]
        view = LogbookView({}, lb_data.sqlalchemy_filter, lb_data.entity_filter)
        for op in ops:
            kind = op["op"]
            if kind in ("set", "fire"):
                apply(op)
            elif kind == "service":
                entries.clear()
                await hass.services.async_call(op["domain"], op["service"], op["data"], blocking=True,
                                               context=contexts[op["ctx"]])
                await hass.async_block_till_done()
                results.append(list(entries))
            elif kind == "commit":
                await settle(hass, instance)
            elif kind == "ws":
                msg_id[0] += 1
                if op["msg"]["type"] == "logbook/event_stream":
                    stream_id[0] = msg_id[0]
                conn.async_handle({"id": msg_id[0], **op["msg"]})
                results.append(normalize(await quiet(), now))
            elif kind == "live":
                for o in op["ops"]:
                    apply(o)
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
                prefix = "/api/logbook/"
                dt = path[len(prefix):] if path.startswith(prefix) else None
                resp = await view.get(req, unquote(dt) if dt else None)
                results.append({"status": resp.status, "body": json_loads(resp.body)})
            else:
                raise ValueError(kind)
        conn.async_handle_close()
        await settle(hass, instance)
        await hass.async_stop()
    for lg in loggers:
        lg.removeHandler(capture)
    return {"ops": ops, "now": now, "tz": tz, "contexts": CONTEXTS, "described": described, "results": results,
            "logs": capture.lines}


async def record(name: str, out_dir: str, server: str | None) -> None:
    result: dict[str, Any] = {"cases": {}}
    with tempfile.TemporaryDirectory() as cfg:
        backend = SQLite(cfg) if name == "sqlite" else MariaDB(server or "")
        for cname, case in CASES.items():
            print(f">> logbook {name} {cname}", file=sys.stderr)
            result["cases"][cname] = {"config": case["config"], **await run_case(backend, cfg, case)}
    with open(os.path.join(out_dir, f"logbook_{name}.json"), "w") as f:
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
