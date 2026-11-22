"""Record trace goldens: python tools/golden/trace_cases.py <out.json>.

Every case writes configuration.yaml (and a seeded
.storage/trace.saved_traces when it has "storage"), sets up the
automation and script integrations (which set up trace) on a stopped
instance with the clock frozen, starts it and runs the steps. Websocket
commands go through a real ActiveConnection of an admin user. After the
steps it records, through the same connection, trace/list of both
domains, trace/get of every listed trace and trace/contexts; then it
stops the instance and, with "saved", records the saved traces file.

Run ids (32 hex digits) and context ids (ULIDs, except the steps'
context CTX) are replaced by {run:N} and {ctx:N} in order of first
appearance, walking dicts in insertion order.

Steps:
    {"call": [domain, service, data]}   blocking service call (context CTX)
    {"spawn": [domain, service, data]}  the call in a background task
    {"fire": [event_type, data]}        fire an event (context CTX)
    {"set": [entity_id, state]}         set a state (context CTX)
    {"advance": seconds}                move the frozen clock forward
    {"ws": message}                     a websocket command (the id is added);
                                        "@run" in it is the run id of the last
                                        breakpoint event; records the messages
                                        sent while it ran and settled
    {"close": true}                     close the connection (its subscriptions)

Output: a list of {"name", "yaml", "storage"?, "steps": [{"step", "ws"?,
"error"?}], "lists", "gets", "contexts", "saved"?}.
"""

import asyncio
from datetime import UTC, datetime, timedelta
import json
import logging
import os
import re
import sys
import tempfile
from types import SimpleNamespace

sys.path.insert(0, ".")

import pytest_homeassistant.patch_time  # noqa: E402, F401

from freezegun import freeze_time  # noqa: E402
from pytest_homeassistant.common import async_fire_time_changed, async_test_home_assistant  # noqa: E402

from homeassistant import config as conf_util  # noqa: E402
from homeassistant.components.websocket_api.connection import ActiveConnection  # noqa: E402
from homeassistant.core import Context, CoreState  # noqa: E402
from homeassistant.helpers import frame  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402
from homeassistant.util.json import json_loads  # noqa: E402

START = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
CTX = "01J0000000000000000000000A"

RUN_ID = re.compile(r"^[0-9a-f]{32}$")
ULID = re.compile(r"^[0-9A-HJKMNP-TV-Z]{26}$")

AUTOMATIONS = """
automation:
  - id: basic
    alias: Basic
    triggers:
      - trigger: event
        event_type: ping
      - trigger: state
        entity_id: sensor.temp
        to: "on"
    conditions:
      - condition: template
        value_template: "{{ trigger.platform != 'event' or trigger.event.data.ok | default(true) }}"
      - condition: or
        conditions:
          - condition: state
            entity_id: [sensor.a, sensor.b]
            state: "on"
            match: any
          - condition: numeric_state
            entity_id: sensor.n
            above: 5
          - condition: not
            conditions:
              - condition: state
                entity_id: sensor.a
                state: "on"
    actions:
      - variables:
          greeting: "hello"
      - event: test_event
        event_data:
          msg: "{{ greeting }}"
      - alias: Pick one
        choose:
          - conditions:
              - condition: template
                value_template: "{{ trigger.platform == 'event' }}"
            sequence:
              - event: chose_event
          - conditions: "{{ false }}"
            sequence: []
        default:
          - event: chose_default
      - if:
          - condition: state
            entity_id: sensor.a
            state: "on"
        then:
          - event: then_branch
        else:
          - event: else_branch
      - repeat:
          count: 2
          sequence:
            - event: repeated
              event_data:
                i: "{{ repeat.index }}"
      - delay: 0
      - stop: done
  - id: waits
    alias: Waits
    mode: single
    triggers:
      - trigger: event
        event_type: wait
    actions:
      - delay: 2
      - wait_template: "{{ is_state('sensor.a', 'go') }}"
        timeout: 10
      - wait_for_trigger:
          - trigger: event
            event_type: release
        timeout: 5
        continue_on_timeout: false
      - event: after_wait
  - id: flow
    alias: Flow
    trace:
      stored_traces: 2
    triggers:
      - trigger: event
        event_type: flow
    actions:
      - parallel:
          - event: p1
          - sequence:
              - event: p2
              - variables:
                  inner: 1
      - repeat:
          while:
            - condition: template
              value_template: "{{ repeat.index < 3 }}"
          sequence:
            - event: loop
      - repeat:
          until: "{{ repeat.index >= 2 }}"
          sequence:
            - event: until
      - repeat:
          for_each: [a, b]
          sequence:
            - event: each
              event_data:
                item: "{{ repeat.item }}"
      - action: script.child
        data:
          x: 1
      - condition: state
        entity_id: sensor.a
        state: "nope"
      - event: never
  - id: errors
    alias: Errors
    triggers:
      - trigger: event
        event_type: errors
    variables:
      broken: "{{ trigger.event.data.x }}"
    actions:
      - action: test.missing
        continue_on_error: true
      - event: skipped
        enabled: false
      - action: test.missing
  - id: varerror
    alias: Variable error
    variables:
      bad: "{{ 1 / 0 }}"
    triggers:
      - trigger: event
        event_type: varerror
    actions:
      - event: test_event
  - alias: No id
    triggers:
      - trigger: event
        event_type: ping
    actions:
      - event: noid
script:
  child:
    sequence:
      - event: child_event
        event_data:
          x: "{{ x }}"
      - set_conversation_response: "child said {{ x }}"
      - stop: child done
        response_variable: out
"""

SCRIPTS = """
script:
  main:
    alias: Main
    fields:
      who:
        description: who
    variables:
      base: 10
    sequence:
      - variables:
          total: "{{ base + 1 }}"
      - action: script.turn_on
        target:
          entity_id: script.background
        data:
          variables:
            n: 1
      - action: script.helper
        response_variable: resp
      - event: main_event
        event_data:
          who: "{{ who | default('nobody') }}"
          resp: "{{ resp }}"
      - stop: finished
        response_variable: resp
  helper:
    sequence:
      - variables:
          result: {"ok": true}
      - stop: helped
        response_variable: result
  background:
    sequence:
      - delay: 3
      - event: background_done
  failing:
    sequence:
      - event: before_failure
      - stop: bad thing
        error: true
  queued:
    mode: parallel
    max: 2
    sequence:
      - delay: 1
"""

DEBUG = """
automation:
  - id: dbg
    alias: Debug
    triggers:
      - trigger: event
        event_type: dbg
    actions:
      - event: step0
      - event: step1
      - event: step2
"""

STORED = """
automation:
  - id: seeded
    alias: Seeded
    trace:
      stored_traces: 2
    triggers:
      - trigger: event
        event_type: seed
    actions:
      - event: seed_event
"""


def seeded_trace(run_id, ctx_id, start, not_triggered=False):
    short = {
        "last_step": "action/0",
        "run_id": run_id,
        "state": "stopped",
        "script_execution": "finished",
        "timestamp": {"start": start, "finish": start},
        "domain": "automation",
        "item_id": "seeded",
        "trigger": "event 'seed'",
    }
    if not_triggered:
        short["not_triggered"] = True
    ext = dict(short)
    ext.update(
        {
            "trace": {"trigger/0": [{"path": "trigger/0", "timestamp": start}]},
            "config": {"id": "seeded"},
            "blueprint_inputs": None,
            "context": {"id": ctx_id, "parent_id": None, "user_id": None},
        }
    )
    return {"extended_dict": ext, "short_dict": short}


STORAGE = {
    "version": 1,
    "minor_version": 1,
    "key": "trace.saved_traces",
    "data": {
        "automation.seeded": [
            seeded_trace("a" * 32, "01J00000000000000000000001", "2026-06-14T10:00:00+00:00"),
            seeded_trace("b" * 32, "01J00000000000000000000002", "2026-06-14T11:00:00+00:00"),
            seeded_trace("c" * 32, "01J00000000000000000000003", "2026-06-14T11:30:00+00:00"),
            seeded_trace("d" * 32, "01J00000000000000000000004", "2026-06-14T11:40:00+00:00", True),
            {"extended_dict": {}},
        ],
        "script.gone": [
            {
                "extended_dict": {
                    "domain": "script",
                    "item_id": "gone",
                    "run_id": "e" * 32,
                    "context": {"id": "01J00000000000000000000005", "parent_id": None, "user_id": None},
                    "trace": {},
                },
                "short_dict": {"run_id": "e" * 32, "domain": "script", "item_id": "gone", "state": "stopped"},
            }
        ],
    },
}

CASES = [
    {
        "name": "automation",
        "yaml": AUTOMATIONS,
        "saved": True,
        "steps": [
            {"set": ["sensor.a", "off"]},
            {"set": ["sensor.b", "on"]},
            {"set": ["sensor.n", "3"]},
            {"fire": ["ping", {}]},
            {"set": ["sensor.a", "on"]},
            {"set": ["sensor.temp", "on"]},
            {"fire": ["ping", {"ok": False}]},
            {"fire": ["wait", {}]},
            {"fire": ["wait", {}]},
            {"advance": 2},
            {"set": ["sensor.a", "go"]},
            {"advance": 6},
            {"fire": ["flow", {}]},
            {"fire": ["flow", {}]},
            {"fire": ["flow", {}]},
            {"fire": ["errors", {"x": 1}]},
            {"fire": ["varerror", {}]},
            {"call": ["automation", "trigger", {"entity_id": "automation.basic", "skip_condition": True}]},
            {"ws": {"type": "trace/list", "domain": "automation", "item_id": "nope"}},
            {"ws": {"type": "trace/get", "domain": "automation", "item_id": "basic", "run_id": "nope"}},
            {"ws": {"type": "trace/get", "domain": "light", "item_id": "basic", "run_id": "nope"}},
            {"ws": {"type": "trace/contexts", "domain": "automation"}},
            {"ws": {"type": "trace/contexts", "domain": "automation", "item_id": "waits"}},
        ],
    },
    {
        "name": "script",
        "yaml": SCRIPTS,
        "steps": [
            {"call": ["script", "main", {"who": "me"}]},
            {"advance": 3},
            {"call": ["script", "turn_on", {"entity_id": "script.failing"}]},
            {"call": ["script", "failing", {}]},
            {"spawn": ["script", "queued", {}]},
            {"spawn": ["script", "queued", {}]},
            {"spawn": ["script", "queued", {}]},
            {"advance": 1},
            {"advance": 1},
            {"ws": {"type": "trace/list", "domain": "script", "item_id": "main"}},
            {"ws": {"type": "trace/contexts", "domain": "script", "item_id": "helper"}},
        ],
    },
    {
        "name": "debug",
        "yaml": DEBUG,
        "steps": [
            {"ws": {"type": "trace/debug/breakpoint/set", "domain": "automation", "item_id": "dbg", "node": "action/1"}},
            {"ws": {"type": "trace/debug/breakpoint/subscribe"}},
            {"ws": {"type": "trace/debug/breakpoint/set", "domain": "automation", "item_id": "dbg", "node": "action/1"}},
            {"ws": {"type": "trace/debug/breakpoint/list"}},
            {"fire": ["dbg", {}]},
            {"ws": {"type": "trace/debug/step", "domain": "automation", "item_id": "dbg", "run_id": "@run"}},
            {"ws": {"type": "trace/debug/breakpoint/list"}},
            {"ws": {"type": "trace/debug/continue", "domain": "automation", "item_id": "dbg", "run_id": "@run"}},
            {"ws": {"type": "trace/debug/breakpoint/list"}},
            {"fire": ["dbg", {}]},
            {"ws": {"type": "trace/debug/stop", "domain": "automation", "item_id": "dbg", "run_id": "@run"}},
            {"ws": {"type": "trace/debug/breakpoint/set", "domain": "automation", "item_id": "dbg", "node": "action/2",
                    "run_id": "x"}},
            {"ws": {"type": "trace/debug/breakpoint/clear", "domain": "automation", "item_id": "dbg", "node": "action/1"}},
            {"ws": {"type": "trace/debug/breakpoint/clear", "domain": "automation", "item_id": "nope", "node": "x"}},
            {"ws": {"type": "trace/debug/breakpoint/list"}},
            {"ws": {"type": "trace/debug/breakpoint/set", "domain": "automation", "item_id": "dbg", "node": "action/0"}},
            {"fire": ["dbg", {}]},
            {"close": True},
            {"ws": {"type": "trace/debug/breakpoint/list"}},
        ],
    },
    {
        "name": "storage",
        "yaml": STORED,
        "storage": STORAGE,
        "saved": True,
        "steps": [
            {"fire": ["seed", {}]},
            {"ws": {"type": "trace/list", "domain": "automation", "item_id": "seeded"}},
            {"fire": ["seed", {}]},
        ],
    },
]


class Capture(logging.Handler):
    def __init__(self) -> None:
        super().__init__(logging.WARNING)
        self.lines: list[str] = []

    def emit(self, record: logging.LogRecord) -> None:
        self.lines.append(f"{record.levelname} {record.name}: {record.getMessage()}")


def normalize(v, ids):
    """Replace run and context ids by placeholders in first-seen order."""
    if isinstance(v, str):
        if v in ids:
            return ids[v]
        for kind, pat in (("run", RUN_ID), ("ctx", ULID)):
            if v != CTX and pat.match(v):
                n = sum(1 for x in ids.values() if x.startswith("{" + kind))
                ids[v] = "{%s:%d}" % (kind, n)
                return ids[v]
        return v
    if isinstance(v, dict):
        return {normalize(k, ids): normalize(x, ids) for k, x in v.items()}
    if isinstance(v, list):
        return [normalize(x, ids) for x in v]
    return v


async def settle():
    for _ in range(100):
        await asyncio.sleep(0)


async def run_case(case: dict, cap: Capture) -> dict:
    with tempfile.TemporaryDirectory() as cfg, freeze_time(START) as frozen:
        with open(os.path.join(cfg, "configuration.yaml"), "w") as f:
            f.write(case["yaml"].lstrip())
        if "storage" in case:
            os.makedirs(os.path.join(cfg, ".storage"))
            with open(os.path.join(cfg, ".storage", "trace.saved_traces"), "w") as f:
                json.dump(case["storage"], f)
        out = {"name": case["name"], "yaml": case["yaml"].lstrip()}
        async with async_test_home_assistant(config_dir=cfg, initial_state=CoreState.not_running) as hass:
            frame.async_setup(hass)
            conf = await conf_util.async_hass_config_yaml(hass)
            await async_setup_component(hass, "automation", conf)
            await async_setup_component(hass, "script", conf)
            await hass.async_block_till_done()
            await hass.async_start()
            await hass.async_block_till_done()
            sent = []
            last_run = [None]

            def ws_send(msg):
                m = json_loads(msg) if isinstance(msg, (bytes, str)) else json_loads(json.dumps(msg, default=str))
                if m.get("type") == "event" and isinstance(m.get("event"), dict) and "run_id" in m["event"]:
                    last_run[0] = m["event"]["run_id"]
                sent.append(m)

            conn = ActiveConnection(logging.getLogger("golden.ws"), hass, ws_send,
                                    SimpleNamespace(is_admin=True, id="user", name="user"), None, None)
            msg_id = [0]

            async def ws(msg):
                msg_id[0] += 1
                conn.async_handle({"id": msg_id[0], **msg})
                for _ in range(50):
                    await settle()
                    if any(m.get("id") == msg_id[0] and m.get("type") == "result" for m in sent):
                        break
                    await hass.async_add_executor_job(lambda: None)
                got = list(sent)
                sent.clear()
                return got

            steps = []
            cap.lines.clear()
            for step in case["steps"]:
                rec = {"step": step}
                ctx = Context(id=CTX)
                try:
                    if "call" in step:
                        domain, service, data = step["call"]
                        await hass.services.async_call(domain, service, data, blocking=True, context=ctx)
                    elif "spawn" in step:
                        domain, service, data = step["spawn"]
                        hass.async_create_background_task(
                            hass.services.async_call(domain, service, data, blocking=True, context=ctx), "spawn")
                    elif "fire" in step:
                        hass.bus.async_fire(step["fire"][0], step["fire"][1], context=ctx)
                    elif "set" in step:
                        hass.states.async_set(step["set"][0], step["set"][1], context=ctx)
                    elif "advance" in step:
                        frozen.tick(timedelta(seconds=step["advance"]))
                        async_fire_time_changed(hass)
                    elif "ws" in step:
                        msg = json.loads(json.dumps(step["ws"]).replace('"@run"', json.dumps(last_run[0])))
                        rec["ws"] = await ws(msg)
                    elif "close" in step:
                        for unsub in conn.subscriptions.values():
                            unsub()
                        conn.subscriptions.clear()
                except Exception as err:  # noqa: BLE001
                    rec["error"] = f"{type(err).__name__}: {err}"
                await settle()
                if sent:
                    rec.setdefault("ws", []).extend(sent)
                    sent.clear()
                steps.append(rec)
            out["steps"] = steps
            lists = {}
            gets = []
            for domain in ("automation", "script"):
                lists[domain] = (await ws({"type": "trace/list", "domain": domain}))[0]
                for t in lists[domain].get("result") or []:
                    gets.append((await ws({"type": "trace/get", "domain": domain, "item_id": t["item_id"],
                                           "run_id": t["run_id"]}))[0])
            out["lists"] = lists
            out["gets"] = gets
            out["contexts"] = (await ws({"type": "trace/contexts"}))[0]
            await hass.async_stop(force=True)
        if case.get("saved"):
            with open(os.path.join(cfg, ".storage", "trace.saved_traces")) as f:
                out["saved"] = json.load(f)["data"]
    out = normalize(out, {})
    if "storage" in case:
        out["storage"] = case["storage"]
    return out


async def main() -> None:
    cap = Capture()
    logging.getLogger().addHandler(cap)
    out = [await run_case(c, cap) for c in CASES]
    with open(sys.argv[1], "w") as f:
        json.dump(out, f, indent=1, ensure_ascii=False)
        f.write("\n")


if __name__ == "__main__":
    asyncio.run(main())
