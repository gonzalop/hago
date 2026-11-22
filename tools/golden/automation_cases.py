"""Record automation component goldens: python tools/golden/automation_cases.py <out.json>.

Every case writes configuration.yaml (and its "files"), sets up the
automation and script integrations on a stopped instance and starts it,
then runs the steps. After the start and after each step it records the
automation and script states, the events of interest (with whether their
context is, or descends from, the step's), the repair issues of both
domains and the log lines (warnings and above, the config dir as
<config>); after the start and after a reload also each automation
entity's raw config (what automation/config returns).

Steps:
    {"call": [domain, service, data]}            blocking service call
    {"spawn": [domain, service, data]}           the call in a background task
    {"fire": [event_type, data]}                 fire an event
    {"set": [entity_id, state]}                  set a state
    {"advance": seconds}                         move the (frozen) clock forward
    {"reload": yaml, "id"?: id}                  rewrite configuration.yaml, automation.reload
    {"edit": [view, method, key, body]}          the config editor view ("automation" or
                                                 "script"); body is JSON text; records the
                                                 response and the view's file

A case with "restore": [[entity_id, state, attributes]] seeds the restore
cache as a previous run left it.

Output: a list of {"name", "yaml", "files"?, "restore"?, "steps": [{"step",
"error"?, "status"?, "body"?, "file"?, "logs", "events", "states",
"issues", "configs"?}]}.
"""

import asyncio
from datetime import UTC, datetime, timedelta
import json
import logging
import os
import sys
import tempfile
import types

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
from homeassistant.components.config import (  # noqa: E402
    automation as config_automation,
    script as config_script,
)
from homeassistant.components.http import KEY_HASS  # noqa: E402
from homeassistant.core import Context, CoreState, State, callback  # noqa: E402
from homeassistant.helpers import frame, issue_registry as ir  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402

START = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
CTX = "01J0000000000000000000000A"
EVENTS = ["test_event", "automation_triggered", "automation_reloaded"]
DOMAINS = ("automation", "script")

BASIC = """
automation:
  - id: hello
    alias: Hello
    triggers:
      - trigger: event
        event_type: ping
    actions:
      - event: test_event
        event_data:
          msg: "hello {{ trigger.event.data.who | default('nobody') }}"
          this_state: "{{ this.state }}"
          platform: "{{ trigger.platform }}"
          idx: "{{ trigger.idx }}"
  - alias: No id
    trigger:
      platform: state
      entity_id: sensor.temp
      to: "on"
    action:
      - event: test_event
        event_data:
          msg: "state {{ trigger.to_state.state }}"
  - id: cond
    alias: With condition
    triggers:
      - trigger: event
        event_type: ping
    conditions:
      - condition: template
        value_template: "{{ trigger.event.data.who == 'world' }}"
    actions:
      - event: test_event
        event_data: {msg: cond passed}
  - id: slow
    alias: Slow
    mode: queued
    max: 2
    triggers:
      - trigger: event
        event_type: slow
    actions:
      - event: test_event
        event_data: {msg: slow start}
      - delay: 5
      - event: test_event
        event_data: {msg: slow done}
  - id: vars
    alias: Variables
    trigger_variables:
      tv: from trigger vars
    variables:
      v: "{{ tv }} and {{ trigger.event.data.x | default('none') }}"
    triggers:
      - trigger: event
        event_type: vars
    actions:
      - event: test_event
        event_data:
          v: "{{ v }}"
  - id: off_initially
    alias: Off
    initial_state: false
    triggers:
      - trigger: event
        event_type: ping
    actions:
      - event: test_event
        event_data: {msg: off ran}
  - id: started
    alias: On start
    triggers:
      - trigger: homeassistant
        event: start
    actions:
      - event: test_event
        event_data: {msg: started}
  - id: missing
    alias: Missing action
    triggers:
      - trigger: event
        event_type: missing
    actions:
      - action: nope.nothing
  - id: error
    alias: Erroring
    triggers:
      - trigger: event
        event_type: err
    actions:
      - event: test_event
        event_data:
          x: "{{ 1 / 0 }}"
  - id: cond_error
    alias: Condition error
    triggers:
      - trigger: event
        event_type: cond_error
    conditions:
      - condition: numeric_state
        entity_id: sensor.temp
        above: 5
    actions:
      - event: test_event
        event_data: {msg: above}
  - id: loop
    alias: Loop
    mode: parallel
    triggers:
      - trigger: event
        event_type: loop
    actions:
      - event: test_event
        event_data:
          n: "{{ trigger.event.data.n }}"
      - if: "{{ trigger.event.data.n < 2 }}"
        then:
          - event: loop
            event_data:
              n: "{{ trigger.event.data.n + 1 }}"
"""

CASES = [
    {
        "name": "basic",
        "yaml": BASIC,
        "steps": [
            {"fire": ["ping", {"who": "world"}]},
            {"fire": ["ping", {}]},
            {"set": ["sensor.temp", "on"]},
            {"set": ["sensor.temp", "off"]},
            {"call": ["automation", "trigger", {"entity_id": "automation.with_condition"}]},
            {"call": ["automation", "trigger", {"entity_id": "automation.with_condition", "skip_condition": False}]},
            {"call": ["automation", "trigger", {"entity_id": "automation.hello", "variables": {"x": 1}}]},
            {"call": ["automation", "trigger", {"entity_id": "automation.hello", "skip_condition": "yes"}]},
            {"call": ["automation", "turn_on", {"entity_id": "automation.off"}]},
            {"call": ["automation", "turn_off", {"entity_id": "automation.hello"}]},
            {"fire": ["ping", {"who": "world"}]},
            {"call": ["automation", "toggle", {"entity_id": ["automation.hello", "automation.off"]}]},
            {"fire": ["ping", {"who": "world"}]},
            {"fire": ["slow", {}]},
            {"fire": ["slow", {}]},
            {"fire": ["slow", {}]},
            {"advance": 5},
            {"call": ["automation", "turn_off", {"entity_id": "automation.slow", "stop_actions": False}]},
            {"fire": ["slow", {}]},
            {"advance": 5},
            {"call": ["automation", "turn_on", {"entity_id": "automation.slow"}]},
            {"fire": ["slow", {}]},
            {"call": ["automation", "turn_off", {"entity_id": "automation.slow"}]},
            {"fire": ["vars", {"x": 1}]},
            {"call": ["automation", "trigger", {"entity_id": "automation.variables"}]},
            {"fire": ["missing", {}]},
            {"fire": ["err", {}]},
            {"set": ["sensor.temp", "abc"]},
            {"fire": ["cond_error", {}]},
            {"set": ["sensor.temp", "7"]},
            {"fire": ["cond_error", {}]},
            {"fire": ["loop", {"n": 0}]},
            {"call": ["automation", "trigger", {"entity_id": "automation.missing_entity"}]},
        ],
    },
    {
        "name": "validation",
        "yaml": """
automation:
  - id: no_triggers
    alias: No triggers
    actions: []
  - id: bad_trigger
    alias: Bad trigger
    triggers:
      - trigger: nonexistent
    actions: []
  - id: bad_condition
    alias: Bad condition
    triggers:
      - trigger: event
        event_type: x
    conditions:
      - condition: nope
    actions: []
  - id: bad_action
    alias: Bad action
    triggers:
      - trigger: event
        event_type: x
    actions:
      - wait_for_trigger:
          - trigger: nonexistent
  - id: both_keys
    triggers:
      - trigger: event
        event_type: x
    trigger:
      - trigger: event
        event_type: y
    actions: []
  - id: hidden
    alias: Hidden
    hide_entity: true
    triggers:
      - trigger: event
        event_type: x
    actions: []
  - triggers:
      - trigger: event
        event_type: x
    actions: []
  - id: 7
    alias: Numeric id
    triggers: []
    actions: []
  - alias: Bad mode
    mode: sometimes
    triggers: []
    actions: []
automation 2:
  id: single
  alias: Single
  triggers:
    - trigger: event
      event_type: x
  actions: []
""",
        "steps": [
            {"call": ["automation", "trigger", {"entity_id": "automation.no_triggers"}]},
            {"call": ["automation", "turn_off", {"entity_id": "automation.bad_trigger"}]},
        ],
    },
    {
        "name": "reload",
        "yaml": """
automation:
  - id: keep
    alias: Keep
    triggers:
      - trigger: event
        event_type: go
    actions:
      - event: test_event
        event_data: {msg: keep}
      - delay: 10
  - id: change
    alias: Before
    triggers:
      - trigger: event
        event_type: go
    actions:
      - delay: 10
  - alias: No id kept
    triggers:
      - trigger: event
        event_type: go
    actions: []
  - id: gone
    alias: Gone
    triggers: []
    actions: []
  - id: broken
    alias: Broken
    triggers: 5
    actions: []
""",
        "steps": [
            {"fire": ["go", {}]},
            {
                "reload": """
automation:
  - id: keep
    alias: Keep
    triggers:
      - trigger: event
        event_type: go
    actions:
      - event: test_event
        event_data: {msg: keep}
      - delay: 10
  - id: change
    alias: After
    triggers:
      - trigger: event
        event_type: go
    actions:
      - delay: 10
  - alias: No id kept
    triggers:
      - trigger: event
        event_type: go
    actions: []
  - id: added
    alias: Added
    triggers: []
    actions: []
  - id: broken
    alias: Broken
    triggers: 6
    actions: []
"""
            },
            {"advance": 10},
            {
                "reload": """
automation:
  - id: keep
    alias: Keep changed
    triggers: []
    actions: []
  - id: change
    alias: After again
    triggers: []
    actions: []
""",
                "id": "change",
            },
            {"reload": "automation: []\n"},
            {"reload": "default_config_off: true\n"},
        ],
    },
    {
        "name": "restore",
        "yaml": """
automation:
  - id: a
    alias: A
    triggers: []
    actions: []
  - id: b
    alias: B
    triggers: []
    actions: []
  - id: c
    alias: C
    initial_state: true
    triggers: []
    actions: []
  - id: d
    alias: D
    initial_state: false
    triggers: []
    actions: []
  - id: e
    alias: E
    triggers: []
    actions: []
""",
        "restore": [
            ["automation.a", "off", {"last_triggered": "2026-06-14T10:00:00+00:00", "mode": "single", "current": 0}],
            ["automation.b", "on", {"last_triggered": None}],
            ["automation.c", "off", {}],
            ["automation.d", "on", {}],
            ["automation.e", "off", {"last_triggered": "bogus"}],
        ],
        "steps": [
            {"call": ["automation", "trigger", {"entity_id": "automation.a"}]},
        ],
    },
    {
        "name": "editor",
        "yaml": """
automation: !include automations.yaml
script: !include scripts.yaml
""",
        "files": {
            "automations.yaml": """- id: existing
  alias: Existing
  triggers:
  - trigger: event
    event_type: x
  actions: []
- alias: Without id
  triggers: []
  actions: []
""",
            "scripts.yaml": """hello:
  sequence: []
""",
        },
        "steps": [
            {"edit": ["automation", "GET", "existing", None]},
            {"edit": ["automation", "GET", "nope", None]},
            {
                "edit": [
                    "automation",
                    "POST",
                    "new_one",
                    '{"mode": "single", "action": [{"event": "test_event"}], "trigger": [{"trigger": "event", '
                    '"event_type": "new"}], "alias": "New one", "description": ""}',
                ]
            },
            {"fire": ["new", {}]},
            {"edit": ["automation", "POST", "existing", '{"alias": "Broken"}']},
            {"edit": ["automation", "POST", "existing", "not json"]},
            {
                "edit": [
                    "automation",
                    "POST",
                    "existing",
                    '{"alias": "Existing renamed", "triggers": [], "actions": [], "conditions": []}',
                ]
            },
            {"edit": ["automation", "DELETE", "new_one", None]},
            {"edit": ["automation", "DELETE", "new_one", None]},
            {"edit": ["script", "GET", "hello", None]},
            {"edit": ["script", "POST", "Bad Key", '{"sequence": []}']},
            {"edit": ["script", "POST", "new_script", '{"alias": "New script", "sequence": [{"event": "test_event"}]}']},
            {"edit": ["script", "POST", "broken", '{"sequence": 5}']},
            {"edit": ["script", "POST", "turn_on", '{"sequence": []}']},
            {"edit": ["script", "DELETE", "new_script", None]},
        ],
    },
]


class Capture(logging.Handler):
    """Collect log messages."""

    def __init__(self) -> None:
        super().__init__(logging.WARNING)
        self.lines: list[str] = []
        self.config_dir = ""

    def emit(self, record: logging.LogRecord) -> None:
        msg = record.getMessage().replace(self.config_dir, "<config>")
        self.lines.append(f"{record.levelname} {record.name}: {msg}")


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
    for s in sorted(hass.states.async_all(DOMAINS), key=lambda s: s.entity_id):
        out[s.entity_id] = {"state": s.state, "attributes": jsonable(dict(s.attributes))}
    return out


def issues(hass) -> list:
    out = []
    for (domain, issue_id), issue in sorted(ir.async_get(hass).issues.items()):
        if domain not in DOMAINS or not issue.active:
            continue
        out.append(
            {
                "domain": domain,
                "issue_id": issue_id,
                "translation_key": issue.translation_key,
                "severity": str(issue.severity),
                "is_fixable": issue.is_fixable,
                "placeholders": issue.translation_placeholders,
            }
        )
    return out


def configs(hass) -> dict:
    component = hass.data["automation"]
    return {e.entity_id: jsonable(e.raw_config) for e in sorted(component.entities, key=lambda e: e.entity_id)}


async def settle():
    """Let every task run until it waits (block_till_done would wait for
    the delayed runs themselves)."""
    for _ in range(100):
        await asyncio.sleep(0)


class FakeRequest:
    """What the config views use of an aiohttp request: the app, the JSON
    body and the admin user."""

    def __init__(self, hass, body):
        self.app = {KEY_HASS: hass}
        self._body = body

    def __getitem__(self, key):
        assert key == "hass_user"
        return types.SimpleNamespace(is_admin=True)

    async def json(self):
        return json.loads(self._body)


async def run_case(case: dict, cap: Capture) -> dict:
    with tempfile.TemporaryDirectory() as cfg, freeze_time(START) as frozen:
        cap.config_dir = cfg
        path = os.path.join(cfg, "configuration.yaml")
        with open(path, "w") as f:
            f.write(case["yaml"].lstrip())
        for name, content in case.get("files", {}).items():
            with open(os.path.join(cfg, name), "w") as f:
                f.write(content)
        async with async_test_home_assistant(config_dir=cfg, initial_state=CoreState.not_running) as hass:
            frame.async_setup(hass)
            events = []

            @callback
            def listener(ev):
                data = dict(ev.data)
                if "run_id" in data:
                    data["run_id"] = bool(data["run_id"])
                events.append(
                    {
                        "type": ev.event_type,
                        "data": jsonable(data),
                        "ctx": ev.context.id == CTX,
                        "parent": ev.context.parent_id == CTX,
                    }
                )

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
            await async_setup_component(hass, "automation", conf)
            await async_setup_component(hass, "script", conf)
            views = {}
            hass.http = types.SimpleNamespace(register_view=lambda v: views.__setitem__(v.url.split("/")[3], v))
            config_automation.async_setup(hass)
            config_script.async_setup(hass)
            await hass.async_block_till_done()
            await hass.async_start()
            await hass.async_block_till_done()

            async def record(step, **extra):
                rec = {"step": step, **extra}
                rec["logs"] = list(cap.lines)
                rec["events"] = list(events)
                rec["states"] = states(hass)
                rec["issues"] = issues(hass)
                if step is None or "reload" in step or "edit" in step:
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
                        await hass.services.async_call(domain, service, data, blocking=True, context=ctx)
                    elif "spawn" in step:
                        domain, service, data = step["spawn"]
                        hass.async_create_background_task(
                            hass.services.async_call(domain, service, data, blocking=True, context=ctx), "spawn"
                        )
                    elif "fire" in step:
                        event_type, data = step["fire"]
                        hass.bus.async_fire(event_type, data, context=ctx)
                    elif "set" in step:
                        entity_id, state = step["set"]
                        hass.states.async_set(entity_id, state, context=ctx)
                    elif "advance" in step:
                        frozen.tick(timedelta(seconds=step["advance"]))
                        async_fire_time_changed(hass)
                    elif "reload" in step:
                        with open(path, "w") as f:
                            f.write(step["reload"].lstrip())
                        data = {"id": step["id"]} if "id" in step else {}
                        await hass.services.async_call("automation", "reload", data, blocking=True, context=ctx)
                    elif "edit" in step:
                        view_name, method, key, body = step["edit"]
                        view = views[view_name]
                        handler = {"GET": view.get, "POST": view.post, "DELETE": view.delete}[method]
                        resp = await handler(FakeRequest(hass, body), key)
                        extra["status"] = resp.status
                        extra["body"] = json.loads(resp.body)
                        await hass.async_block_till_done()
                        fpath = os.path.join(cfg, view.path)
                        if os.path.exists(fpath):
                            with open(fpath) as f:
                                extra["file"] = f.read()
                except Exception as err:  # noqa: BLE001
                    extra["error"] = f"{type(err).__name__}: {err}"
                await settle()
                steps.append(await record(step, **extra))
            await hass.async_stop(force=True)
    out = {"name": case["name"], "yaml": case["yaml"].lstrip(), "steps": steps}
    if "files" in case:
        out["files"] = case["files"]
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
