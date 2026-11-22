"""Record script component goldens: python tools/golden/script_component_cases.py <out.json>.

Every case writes a configuration.yaml, sets up the script integration on
a stopped instance and starts it, then runs the steps. After the start and
after each step it records the script states, the events of interest, the
script repair issues and the log lines (warnings and above); after the
start and after a reload also the script service descriptions and each
script entity's raw config (what script/config returns).

Steps:
    {"call": [domain, service, data]}             blocking service call
    {"call": [domain, service, data], "response": true}  ... with return_response
    {"spawn": [domain, service, data]}            the call in a background task
    {"advance": seconds}                          move the (frozen) clock forward
    {"reload": yaml}                              rewrite the file, script.reload

A case with "restore": [[entity_id, state, attributes]] seeds the restore
cache as a previous run left it.

Output: a list of {"name", "yaml", "restore"?, "steps": [{"step", "error"?,
"response"?, "logs", "events", "states", "issues", "descriptions"?,
"configs"?}]}.
"""

import asyncio
from datetime import UTC, datetime, timedelta
import json
import logging
import os
import sys
import tempfile

sys.path.insert(0, ".")

# Makes dt_util.utcnow and the loop clock follow freezegun; it must come
# before any Home Assistant import.
import pytest_homeassistant.patch_time  # noqa: E402, F401

from freezegun import freeze_time  # noqa: E402
from pytest_homeassistant.common import (  # noqa: E402
    async_fire_time_changed,
    async_test_home_assistant,
    mock_restore_cache,
)

from homeassistant import config as conf_util  # noqa: E402
from homeassistant.core import Context, CoreState, State, callback  # noqa: E402
from homeassistant.helpers import frame, issue_registry as ir  # noqa: E402
from homeassistant.helpers.service import async_get_all_descriptions  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402

START = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
CTX = "01J0000000000000000000000A"
EVENTS = ["test_event", "script_started"]

BASIC = """
script:
  hello:
    alias: Say hello
    icon: mdi:hand-wave
    description: Says hello
    fields:
      who:
        name: Who
        description: Whom to greet
        example: world
        required: true
        selector:
          text:
      times:
        default: 1
        advanced: true
        selector:
          number: {min: 1, max: 5}
    sequence:
      - event: test_event
        event_data:
          msg: "hello {{ who | default('nobody') }}"
          this_id: "{{ this.entity_id }}"
          this_state: "{{ this.state }}"
          times: "{{ times | default('unset') }}"
  slow:
    mode: queued
    max: 3
    sequence:
      - event: test_event
        event_data: {msg: start}
      - delay: 5
        alias: Wait a bit
      - event: test_event
        event_data: {msg: done}
  restarter:
    mode: restart
    sequence:
      - event: test_event
        event_data: {msg: restarter}
      - delay: 10
  par:
    mode: parallel
    max: 2
    max_exceeded: silent
    sequence:
      - delay: 10
  answer:
    variables:
      greeting: "hi {{ who | default('you') }}"
    sequence:
      - variables:
          resp:
            answer: "{{ greeting }}"
      - stop: done
        response_variable: resp
  empty:
    sequence: []
"""

CASES = [
    {
        "name": "basic",
        "yaml": BASIC,
        "steps": [
            {"call": ["script", "hello", {"who": "world"}]},
            {"call": ["script", "hello", {}]},
            {"call": ["script", "turn_on", {"entity_id": "script.hello", "variables": {"who": "there", "times": 3}}]},
            {"call": ["script", "turn_on", {"entity_id": "script.slow"}]},
            {"call": ["script", "turn_on", {"entity_id": "script.slow"}]},
            {"call": ["script", "turn_on", {"entity_id": "script.slow"}]},
            {"spawn": ["script", "turn_on", {"entity_id": "script.slow"}]},
            {"advance": 5},
            {"advance": 5},
            {"advance": 5},
            {"call": ["script", "toggle", {"entity_id": "script.restarter"}]},
            {"call": ["script", "turn_on", {"entity_id": "script.restarter"}]},
            {"call": ["script", "toggle", {"entity_id": "script.restarter"}]},
            {"call": ["script", "turn_on", {"entity_id": ["script.par", "script.slow"]}]},
            {"call": ["script", "turn_on", {"entity_id": "script.par"}]},
            {"spawn": ["script", "turn_on", {"entity_id": "script.par"}]},
            {"call": ["script", "turn_off", {"entity_id": "all"}]},
            {"call": ["script", "answer", {"who": "world"}], "response": True},
            {"call": ["script", "answer", {}]},
            {"call": ["script", "empty", {}], "response": True},
            {"call": ["script", "turn_on", {"entity_id": "script.answer"}], "response": True},
            {"call": ["script", "turn_on", {"entity_id": "script.missing"}]},
            {"call": ["script", "turn_on", {"entity_id": "script.hello", "variables": "nope"}]},
            {"spawn": ["script", "slow", {}]},
            {"call": ["script", "turn_off", {"entity_id": "script.slow"}]},
        ],
    },
    {
        "name": "validation",
        "yaml": """
script:
  turn_on:
    sequence: []
  Bad Key:
    alias: Bad key
    sequence: []
  bad_schema:
    alias: Broken schema
    description: Has an unknown key
    sequence: []
    unknown_key: 1
  bad_mode:
    mode: sometimes
    max: 1
    sequence:
      - delay: 1
  bad_sequence:
    sequence:
      - wait_for_trigger:
          - trigger: http
  no_alias_bad:
    sequence: 5
  dup:
    alias: First dup
    sequence: []
  bad_fields:
    fields:
      f:
        selector:
          nope:
    sequence: []
script 2:
  dup:
    alias: Second dup
    sequence: []
  other:
    sequence: []
""",
        "steps": [
            {"call": ["script", "bad_schema", {}]},
            {"call": ["script", "turn_on", {"entity_id": "script.bad_sequence"}]},
        ],
    },
    {
        "name": "reload",
        "yaml": """
script:
  keep:
    sequence:
      - event: test_event
        event_data: {msg: keep}
      - delay: 10
  change:
    alias: Before
    sequence:
      - delay: 10
  gone:
    sequence: []
  broken:
    sequence: 5
""",
        "steps": [
            {"call": ["script", "turn_on", {"entity_id": ["script.keep", "script.change"]}]},
            {
                "reload": """
script:
  keep:
    sequence:
      - event: test_event
        event_data: {msg: keep}
      - delay: 10
  change:
    alias: After
    sequence:
      - delay: 10
  added:
    sequence: []
  broken:
    sequence: 6
"""
            },
            {"advance": 10},
            {
                "reload": """
script:
  keep:
    sequence: []
  broken:
    sequence: []
"""
            },
            {"reload": "script: []\n"},
            {"reload": "default_config_off: true\n"},
        ],
    },
    {
        "name": "restore",
        "yaml": """
script:
  hello:
    sequence: []
  other:
    sequence: []
  third:
    sequence: []
""",
        "restore": [
            ["script.hello", "off", {"last_triggered": "2026-06-14T10:00:00+00:00", "mode": "single", "current": 0}],
            ["script.other", "on", {"last_triggered": None}],
            ["script.third", "off", {"last_triggered": "bogus"}],
        ],
        "steps": [
            {"call": ["script", "hello", {}]},
        ],
    },
    {
        "name": "recursion",
        "yaml": """
script:
  me:
    mode: parallel
    sequence:
      - event: test_event
        event_data: {n: "{{ n | default(0) }}"}
      - if: "{{ n | default(0) | int < 2 }}"
        then:
          - action: script.turn_on
            target: {entity_id: script.me}
            data:
              variables: {n: "{{ n | default(0) | int + 1 }}"}
  waiter:
    mode: queued
    sequence:
      - event: test_event
        event_data: {msg: waiter}
      - action: script.waiter
""",
        "steps": [
            {"call": ["script", "me", {}]},
            {"call": ["script", "waiter", {}]},
        ],
    },
]


class Capture(logging.Handler):
    """Collect log messages."""

    def __init__(self) -> None:
        super().__init__(logging.WARNING)
        self.lines: list[str] = []

    def emit(self, record: logging.LogRecord) -> None:
        self.lines.append(f"{record.levelname} {record.name}: {record.getMessage()}")


def jsonable(v):
    """Datetimes as isoformat, recursively."""
    if hasattr(v, "isoformat"):
        return v.isoformat()
    if isinstance(v, dict):
        return {str(k): jsonable(x) for k, x in v.items()}
    if isinstance(v, (list, tuple, set)):
        return [jsonable(x) for x in v]
    return v


def states(hass) -> dict:
    out = {}
    for s in sorted(hass.states.async_all("script"), key=lambda s: s.entity_id):
        out[s.entity_id] = {"state": s.state, "attributes": jsonable(dict(s.attributes))}
    return out


def issues(hass) -> list:
    out = []
    for (domain, issue_id), issue in sorted(ir.async_get(hass).issues.items()):
        if domain != "script" or not issue.active:
            continue
        out.append(
            {
                "issue_id": issue_id,
                "translation_key": issue.translation_key,
                "severity": str(issue.severity),
                "is_fixable": issue.is_fixable,
                "placeholders": issue.translation_placeholders,
            }
        )
    return out


async def descriptions(hass) -> dict:
    return jsonable((await async_get_all_descriptions(hass)).get("script", {}))


def configs(hass) -> dict:
    component = hass.data["script"]
    return {e.entity_id: jsonable(e.raw_config) for e in sorted(component.entities, key=lambda e: e.entity_id)}


async def settle():
    """Let every task run until it waits (block_till_done would wait for
    the delayed runs themselves)."""
    for _ in range(100):
        await asyncio.sleep(0)


async def run_case(case: dict, cap: Capture) -> dict:
    with tempfile.TemporaryDirectory() as cfg, freeze_time(START) as frozen:
        path = os.path.join(cfg, "configuration.yaml")
        with open(path, "w") as f:
            f.write(case["yaml"].lstrip())
        async with async_test_home_assistant(config_dir=cfg, initial_state=CoreState.not_running) as hass:
            frame.async_setup(hass)
            events = []

            @callback
            def listener(ev):
                data = dict(ev.data)
                if "run_id" in data:
                    data["run_id"] = bool(data["run_id"])
                events.append({"type": ev.event_type, "data": jsonable(data), "ctx": ev.context.id == CTX})

            for t in EVENTS:
                hass.bus.async_listen(t, listener)
            restore = case.get("restore")
            if restore:
                mock_restore_cache(
                    hass,
                    [State(eid, st, attrs, last_changed=START - timedelta(days=1)) for eid, st, attrs in restore],
                )
            cap.lines.clear()
            conf = await conf_util.async_hass_config_yaml(hass)
            await async_setup_component(hass, "script", conf)
            await hass.async_block_till_done()
            await hass.async_start()
            await hass.async_block_till_done()

            async def record(step, **extra):
                rec = {"step": step, **extra}
                rec["logs"] = list(cap.lines)
                rec["events"] = list(events)
                rec["states"] = states(hass)
                rec["issues"] = issues(hass)
                if step is None or "reload" in step:
                    rec["descriptions"] = await descriptions(hass)
                    rec["configs"] = configs(hass)
                cap.lines.clear()
                events.clear()
                return rec

            steps = [await record(None)]
            for step in case["steps"]:
                extra = {}
                ctx = Context(id=CTX)
                try:
                    if "call" in step:
                        domain, service, data = step["call"]
                        resp = await hass.services.async_call(
                            domain, service, data, blocking=True, context=ctx,
                            return_response=step.get("response", False),
                        )
                        if step.get("response"):
                            extra["response"] = jsonable(resp)
                    elif "spawn" in step:
                        domain, service, data = step["spawn"]
                        hass.async_create_background_task(
                            hass.services.async_call(domain, service, data, blocking=True, context=ctx), "spawn"
                        )
                    elif "advance" in step:
                        frozen.tick(timedelta(seconds=step["advance"]))
                        async_fire_time_changed(hass)
                    elif "reload" in step:
                        with open(path, "w") as f:
                            f.write(step["reload"].lstrip())
                        await hass.services.async_call("script", "reload", {}, blocking=True, context=ctx)
                except Exception as err:  # noqa: BLE001
                    extra["error"] = f"{type(err).__name__}: {err}"
                await settle()
                steps.append(await record(step, **extra))
            await hass.async_stop(force=True)
    out = {"name": case["name"], "yaml": case["yaml"].lstrip(), "steps": steps}
    if restore:
        out["restore"] = restore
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
