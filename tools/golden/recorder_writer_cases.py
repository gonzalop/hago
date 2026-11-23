"""Record the rows Home Assistant's recorder writes for scripted states and events.

Usage: recorder_writer_cases.py <out dir> [mariadb server url]

Each case starts the real recorder (as recorder_cases.py does) with a
recorder config, runs a list of operations on the state machine and the bus
with fixed times and contexts, and dumps the rows of events, event_types,
event_data, states, states_meta and state_attributes, plus the recorder's
log lines. internal/recorder's TestGoldenWriter replays the same
operations on hago and compares.

The rows are the ones the operations caused (by context; the event types and
data they reference), with every id renumbered by its order in its table, so
that the events HA fires at startup do not count. Times the operations do
not set (a removal's) read "<now>".

Operations:
  set     entity_id state [attributes] [time] [context] [force_update] [unrecorded]
  remove  entity_id [context]
  fire    event_type [data] [origin] [time] [context]
  commit  wait until what is queued is committed
  restart stop Home Assistant and start it again on the database
  rename  fire entity_registry_updated for entity_id old -> new

Writes <out dir>/writer_<backend>.json.
"""

import asyncio
import json
import logging
import os
import re
import sys
import tempfile
from typing import Any

from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from homeassistant.components.recorder import get_instance  # noqa: E402
from homeassistant.core import Context, EventOrigin  # noqa: E402
from homeassistant.helpers import recorder as recorder_helper  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402

sys.path.insert(0, os.path.dirname(__file__))
from recorder_cases import Capture, MariaDB, SQLite  # noqa: E402

T0 = 1795000000.0  # 2026-11-18T09:46:40Z


def ctx(n: int, user: str | None = None, parent: str | None = None) -> dict[str, Any]:
    # ULIDs of a fixed time; the last characters number them.
    return {"id": f"01KAQ3V4N5Q9X0J5Z8W2M7{n:04d}", "user_id": user, "parent_id": parent}


USER = "0123456789abcdef0123456789abcdef"
BIG = "x" * 17000


def t(n: float) -> float:
    return T0 + n


CASES: dict[str, dict[str, Any]] = {
    "states": {
        "config": {},
        "ops": [
            {"op": "set", "entity_id": "light.kitchen", "state": "on",
             "attributes": {"friendly_name": "Kitchen", "brightness": 200, "supported_features": 4,
                            "attribution": "x", "restored": True},
             "unrecorded": ["brightness"], "time": t(1), "context": ctx(1)},
            # Same attributes: one state_attributes row.
            {"op": "set", "entity_id": "light.kitchen", "state": "off",
             "attributes": {"friendly_name": "Kitchen", "brightness": 200, "supported_features": 4,
                            "attribution": "x", "restored": True},
             "unrecorded": ["brightness"], "time": t(2), "context": ctx(2)},
            # Reported: last_reported of the pending state.
            {"op": "set", "entity_id": "light.kitchen", "state": "off",
             "attributes": {"friendly_name": "Kitchen", "brightness": 200, "supported_features": 4,
                            "attribution": "x", "restored": True},
             "unrecorded": ["brightness"], "time": t(3), "context": ctx(3)},
            {"op": "set", "entity_id": "light.kitchen", "state": "on",
             "attributes": {"friendly_name": "Kitchen", "brightness": 10},
             "unrecorded": ["brightness"], "time": t(4), "context": ctx(4, USER)},
            {"op": "commit"},
            # Reported after a commit: last_reported of a committed state.
            {"op": "set", "entity_id": "light.kitchen", "state": "on",
             "attributes": {"friendly_name": "Kitchen", "brightness": 10},
             "unrecorded": ["brightness"], "time": t(5), "context": ctx(5)},
            {"op": "set", "entity_id": "light.kitchen", "state": "on",
             "attributes": {"friendly_name": "Kitchen", "brightness": 11},
             "unrecorded": ["brightness"], "time": t(6), "context": ctx(6, None, ctx(5)["id"])},
            # Attributes changed, state not: last_changed differs.
            {"op": "set", "entity_id": "sensor.temp", "state": "21.5",
             "attributes": {"unit_of_measurement": "°C", "device_class": "temperature", "state_class": "measurement",
                            "friendly_name": "Temp", "options": ["a"], "extra": {"nested": [1, 2.5, None, "ü"]}},
             "unrecorded": ["*"], "time": t(7), "context": ctx(7)},
            {"op": "set", "entity_id": "sensor.temp", "state": "21.5",
             "attributes": {"unit_of_measurement": "°C", "friendly_name": "Temp 2"},
             "time": t(8), "context": ctx(8)},
            {"op": "set", "entity_id": "sensor.temp", "state": "22", "force_update": True,
             "attributes": {"unit_of_measurement": "°C", "friendly_name": "Temp 2"},
             "time": t(9), "context": ctx(9)},
            {"op": "set", "entity_id": "sensor.temp", "state": "22", "force_update": True,
             "attributes": {"unit_of_measurement": "°C", "friendly_name": "Temp 2"},
             "time": t(10), "context": ctx(10)},
            # Same attributes as another entity.
            {"op": "set", "entity_id": "switch.pump", "state": "on",
             "attributes": {"unit_of_measurement": "°C", "friendly_name": "Temp 2"},
             "time": t(11), "context": ctx(11)},
            {"op": "set", "entity_id": "switch.big", "state": "on", "attributes": {"big": BIG},
             "time": t(12), "context": ctx(12)},
            {"op": "remove", "entity_id": "switch.pump", "context": ctx(13)},
            {"op": "set", "entity_id": "switch.pump", "state": "off", "time": t(14), "context": ctx(14)},
            {"op": "commit"},
            {"op": "remove", "entity_id": "switch.pump", "context": ctx(15)},
            {"op": "set", "entity_id": "switch.pump", "state": "on", "time": t(16), "context": ctx(16)},
            {"op": "set", "entity_id": "binary_sensor.door", "state": "off", "time": t(17),
             "context": {"id": "not-a-ulid", "user_id": "not-hex", "parent_id": None}},
        ],
    },
    "events": {
        "config": {},
        "ops": [
            {"op": "fire", "event_type": "hago_test", "data": {"a": 1, "b": [True, None, 1.5, "ö"]},
             "time": t(1), "context": ctx(1)},
            {"op": "fire", "event_type": "hago_test", "data": {"a": 1, "b": [True, None, 1.5, "ö"]},
             "time": t(2), "context": ctx(2, USER)},
            {"op": "fire", "event_type": "hago_other", "time": t(3), "context": ctx(3), "origin": "REMOTE"},
            {"op": "fire", "event_type": "hago_other", "data": {}, "time": t(4), "context": ctx(4, None, ctx(1)["id"])},
            {"op": "commit"},
            {"op": "fire", "event_type": "hago_test", "data": {"a": 2}, "time": t(5), "context": ctx(5)},
            {"op": "fire", "event_type": "hago_test", "data": {"a": 1, "b": [True, None, 1.5, "ö"]},
             "time": t(6), "context": ctx(6)},
            {"op": "fire", "event_type": "hago_big", "data": {"big": BIG * 2}, "time": t(7), "context": ctx(7)},
        ],
    },
    "restart": {
        "config": {},
        "ops": [
            {"op": "set", "entity_id": "sensor.a", "state": "1", "attributes": {"friendly_name": "A"},
             "time": t(1), "context": ctx(1)},
            {"op": "fire", "event_type": "hago_test", "data": {"x": 1}, "time": t(2), "context": ctx(2)},
            {"op": "restart"},
            # The first state after a start has no old state; the attributes,
            # the event type and the data come from the database.
            {"op": "set", "entity_id": "sensor.a", "state": "2", "attributes": {"friendly_name": "A"},
             "time": t(3), "context": ctx(3)},
            {"op": "fire", "event_type": "hago_test", "data": {"x": 1}, "time": t(4), "context": ctx(4)},
            {"op": "set", "entity_id": "sensor.a", "state": "3", "attributes": {"friendly_name": "A"},
             "time": t(5), "context": ctx(5)},
        ],
    },
    "filters": {
        "config": {
            "include": {"domains": ["sensor", "light"], "entities": ["switch.keep"]},
            "exclude": {"entity_globs": ["sensor.skip_*"], "event_types": ["hago_skip", "state_changed"]},
        },
        "ops": [
            {"op": "set", "entity_id": "sensor.keep", "state": "1", "time": t(1), "context": ctx(1)},
            {"op": "set", "entity_id": "sensor.skip_me", "state": "1", "time": t(2), "context": ctx(2)},
            {"op": "set", "entity_id": "switch.keep", "state": "on", "time": t(3), "context": ctx(3)},
            {"op": "set", "entity_id": "switch.drop", "state": "on", "time": t(4), "context": ctx(4)},
            {"op": "fire", "event_type": "hago_skip", "time": t(5), "context": ctx(5)},
            {"op": "fire", "event_type": "hago_ids", "data": {"entity_id": ["switch.drop", "light.x"]},
             "time": t(6), "context": ctx(6)},
            {"op": "fire", "event_type": "hago_ids", "data": {"entity_id": ["switch.drop"]},
             "time": t(7), "context": ctx(7)},
            {"op": "fire", "event_type": "hago_ids", "data": {"entity_id": "switch.drop"},
             "time": t(8), "context": ctx(8)},
            {"op": "fire", "event_type": "hago_ids", "data": {"entity_id": 5}, "time": t(9), "context": ctx(9)},
            {"op": "fire", "event_type": "hago_ids", "data": {"entity_id": ""}, "time": t(10), "context": ctx(10)},
        ],
    },
    "rename": {
        "config": {},
        "ops": [
            {"op": "set", "entity_id": "sensor.old", "state": "1", "time": t(1), "context": ctx(1)},
            {"op": "set", "entity_id": "sensor.taken", "state": "1", "time": t(2), "context": ctx(2)},
            {"op": "commit"},
            {"op": "rename", "old": "sensor.old", "new": "sensor.new", "time": t(3), "context": ctx(3)},
            {"op": "set", "entity_id": "sensor.new", "state": "2", "time": t(4), "context": ctx(4)},
            {"op": "rename", "old": "sensor.new", "new": "sensor.taken", "time": t(5), "context": ctx(5)},
            {"op": "commit"},
        ],
    },
    "commit_every_event": {
        "config": {"commit_interval": 0},
        "ops": [
            {"op": "set", "entity_id": "sensor.a", "state": "1", "time": t(1), "context": ctx(1)},
            {"op": "set", "entity_id": "sensor.a", "state": "1", "time": t(2), "context": ctx(2)},
            {"op": "set", "entity_id": "sensor.a", "state": "2", "time": t(3), "context": ctx(3)},
        ],
    },
}

TABLES = {
    "events": ["event_id", "event_type_id", "data_id", "origin_idx", "time_fired_ts", "context_id_bin",
               "context_user_id_bin", "context_parent_id_bin"],
    "event_types": ["event_type_id", "event_type"],
    "event_data": ["data_id", "hash", "shared_data"],
    "states": ["state_id", "metadata_id", "state", "attributes_id", "old_state_id", "last_updated_ts",
               "last_changed_ts", "last_reported_ts", "origin_idx", "context_id_bin", "context_user_id_bin",
               "context_parent_id_bin"],
    "states_meta": ["metadata_id", "entity_id"],
    "state_attributes": ["attributes_id", "hash", "shared_attrs"],
}


def dump(backend, ops: list[dict[str, Any]]) -> dict[str, Any]:
    """The rows the operations caused, ids renumbered."""
    ctx_ids = set()
    times = set()
    for op in ops:
        c = op.get("context")
        if c:
            ctx_ids.add(c["id"])
        if "time" in op:
            times.add(op["time"])
    from homeassistant.util.ulid import ulid_to_bytes

    ctx_bins = set()
    for c in ctx_ids:
        try:
            ctx_bins.add(ulid_to_bytes(c))
        except ValueError:
            pass
    raw: dict[str, list[dict[str, Any]]] = {}
    for table, cols in TABLES.items():
        sel = ", ".join(cols)
        raw[table] = [dict(zip(cols, r, strict=True)) for r in backend.query(f"SELECT {sel} FROM {table} ORDER BY {cols[0]}")]  # noqa: S608
    # Ours: by context; a context id that is not a ULID is stored as NULL.
    keep_null = any(c for c in ctx_ids if c and c not in {x for x in ctx_ids if len(x) == 26})

    def ours(row):
        b = row["context_id_bin"]
        return (b is not None and bytes(b) in ctx_bins) or (b is None and keep_null)

    events = [r for r in raw["events"] if ours(r)]
    states = [r for r in raw["states"] if ours(r)]
    used = {
        "event_types": {r["event_type_id"] for r in events},
        "event_data": {r["data_id"] for r in events},
        "states_meta": {r["metadata_id"] for r in states},
        "state_attributes": {r["attributes_id"] for r in states},
    }
    idcol = {"event_types": "event_type_id", "event_data": "data_id", "states_meta": "metadata_id",
             "state_attributes": "attributes_id", "events": "event_id", "states": "state_id"}
    rows = {
        "events": events,
        "states": states,
        **{tb: [r for r in raw[tb] if r[idcol[tb]] in used[tb]] for tb in used},
    }
    renum = {tb: {r[idcol[tb]]: i + 1 for i, r in enumerate(rs)} for tb, rs in rows.items()}
    # Rows of other tables a kept row points to but that are not ours
    # (a state's old state written before the case): "<other>".

    def ref(tb, v):
        if v is None:
            return None
        return renum[tb].get(v, "<other>")

    def tsv(v):
        if v is None:
            return None
        return v if v in times else "<now>"

    def hexb(v):
        return None if v is None else bytes(v).hex()

    out: dict[str, list[dict[str, Any]]] = {}
    for tb, rs in rows.items():
        out[tb] = []
        for r in rs:
            o = dict(r)
            o[idcol[tb]] = renum[tb][r[idcol[tb]]]
            if tb == "events":
                o["event_type_id"] = ref("event_types", r["event_type_id"])
                o["data_id"] = ref("event_data", r["data_id"])
                o["time_fired_ts"] = tsv(r["time_fired_ts"])
            if tb == "states":
                o["metadata_id"] = ref("states_meta", r["metadata_id"])
                o["attributes_id"] = ref("state_attributes", r["attributes_id"])
                o["old_state_id"] = ref("states", r["old_state_id"])
                for c in ("last_updated_ts", "last_changed_ts", "last_reported_ts"):
                    o[c] = tsv(r[c])
            for c in ("context_id_bin", "context_user_id_bin", "context_parent_id_bin"):
                if c in o:
                    o[c] = hexb(r[c])
            out[tb].append(o)
    return out


def context(c: dict[str, Any] | None) -> Context | None:
    if c is None:
        return None
    return Context(id=c["id"], user_id=c["user_id"], parent_id=c["parent_id"])


async def run_case(backend, cfg: str, case: dict[str, Any]) -> dict[str, Any]:
    capture = Capture()
    capture.replace = [(cfg, "<config>")]
    loggers = [logging.getLogger("homeassistant.components.recorder")]
    for lg in loggers:
        lg.addHandler(capture)
    backend.reset()
    ops = case["ops"]
    try:
        i = 0
        while i < len(ops):
            async with async_test_home_assistant(config_dir=cfg) as hass:
                recorder_helper.async_initialize_recorder(hass)
                conf = {"db_url": backend.url(), **case["config"]}
                assert await async_setup_component(hass, "recorder", {"recorder": conf})
                await hass.async_block_till_done()
                instance = get_instance(hass)
                await instance.async_recorder_ready.wait()
                await instance.async_block_till_done()
                while i < len(ops):
                    op = ops[i]
                    i += 1
                    kind = op["op"]
                    if kind == "restart":
                        break
                    if kind == "set":
                        info = None
                        if "unrecorded" in op:
                            info = {"unrecorded_attributes": frozenset(op["unrecorded"])}
                        hass.states.async_set(op["entity_id"], op["state"], op.get("attributes"),
                                              op.get("force_update", False), context(op.get("context")),
                                              info, op.get("time"))
                    elif kind == "remove":
                        hass.states.async_remove(op["entity_id"], context(op.get("context")))
                    elif kind == "fire":
                        hass.bus.async_fire(op["event_type"], op.get("data"), EventOrigin(op.get("origin", "LOCAL")),
                                            context(op.get("context")), op.get("time"))
                    elif kind == "rename":
                        hass.bus.async_fire("entity_registry_updated",
                                            {"action": "update", "entity_id": op["new"], "changes": {},
                                             "old_entity_id": op["old"]},
                                            EventOrigin.local, context(op.get("context")), op.get("time"))
                    elif kind == "commit":
                        await hass.async_block_till_done()
                        await instance.async_block_till_done()
                    else:
                        raise ValueError(kind)
                await hass.async_block_till_done()
                await instance.async_block_till_done()
                await hass.async_stop()
    finally:
        for lg in loggers:
            lg.removeHandler(capture)
    return {"rows": dump(backend, ops), "logs": capture.lines}


async def record(name: str, out_dir: str, server: str | None) -> None:
    result: dict[str, Any] = {"cases": {}}
    with tempfile.TemporaryDirectory() as cfg:
        backend = SQLite(cfg) if name == "sqlite" else MariaDB(server or "")
        for cname, case in CASES.items():
            print(f">> writer {name} {cname}", file=sys.stderr)
            result["cases"][cname] = {**case, **await run_case(backend, cfg, case)}
    with open(os.path.join(out_dir, f"writer_{name}.json"), "w") as f:
        # Key order kept: the operations' attributes are ordered.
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
