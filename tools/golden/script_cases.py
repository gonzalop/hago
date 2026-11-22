"""Record script helper goldens: python tools/golden/script_cases.py <out_dir>.

runs.json: each case builds a Script from a validated sequence (name
"Test Name", domain "test", options mode/max/max_exceeded/variables) with
mock services, then runs steps; after each step (and block_till_done) it
records the service calls, the events, the helpers.script log lines, the
results of the runs that ended and the script's state.

Steps:
    {"run": variables}   start a run as a task (eager), context CTX
    {"advance": seconds} move the frozen clock forward
    {"stop": true}       await script.async_stop()
    {"set": [entity_id, state]}

Mock services (case "services": {"domain.service": behavior}): ok, response
(returns {"echo": data}), only (supports_response ONLY), none (supports
NONE), error (HomeAssistantError("boom")), unexpected (ValueError("bad")),
"sleep N" (awaits asyncio.sleep(N)).

schema.json: each case is a YAML action list (or a single action) run
through cv.SCRIPT_SCHEMA ("static") and then script.async_validate_actions_config
("full"), as automations and scripts validate their sequences. Each side
holds the validated value (encoded, see enc) or str() of the error.

Encoding of validated values: Template -> {"!template": source},
ScriptVariables -> {"!vars": variables}, timedelta -> {"!timedelta":
seconds}, time -> {"!time": isoformat}; dicts keep their key order.
"""

import asyncio
from datetime import UTC, datetime, time, timedelta
import json
import logging
import os
import sys

sys.path.insert(0, ".")

# Makes dt_util.utcnow and the loop clock follow freezegun; it must come
# before any Home Assistant import.
import pytest_homeassistant.patch_time  # noqa: E402, F401

import probatio  # noqa: E402
from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from freezegun import freeze_time  # noqa: E402
from pytest_homeassistant.common import async_fire_time_changed  # noqa: E402

from homeassistant.core import Context, ServiceResponse, SupportsResponse, callback  # noqa: E402
from homeassistant.exceptions import HomeAssistantError  # noqa: E402
from onboarding_transcript import english_translations  # noqa: E402

from homeassistant.helpers import config_validation as cv, script, translation  # noqa: E402
from homeassistant.helpers.script_variables import ScriptVariables  # noqa: E402
from homeassistant.helpers.template import Template  # noqa: E402
from homeassistant.util.yaml import parse_yaml  # noqa: E402

SCHEMA_CASES = {
    # call_service
    "service basic": "- action: light.turn_on\n  target: {entity_id: light.a}\n",
    "service legacy key": "- service: Light.Turn_On\n  entity_id: light.a\n",
    "service both keys": "- service: light.turn_on\n  action: light.turn_off\n",
    "service template name": "- action: \"{{ 'light.' ~ x }}\"\n",
    "service static template name": "- service_template: light.turn_on\n",
    "service template exclusive": "- action: light.turn_on\n  service_template: light.turn_off\n",
    "service bad name": "- action: turn_on\n",
    "service data": """
- action: notify.x
  alias: Tell
  continue_on_error: true
  enabled: "{{ true }}"
  data:
    message: "Hi {{ name }}"
    count: 3
    nested: [a, "{{ b }}", {c: "{{ d }}"}]
  data_template:
    title: t
  response_variable: resp
  metadata: {}
""",
    "service data template string": "- action: notify.x\n  data: \"{{ {'a': 1} }}\"\n",
    "service bad template": "- action: notify.x\n  data:\n    message: \"{{ x \"\n",
    "service target template": "- action: light.turn_on\n  target: \"{{ {'entity_id': 'light.a'} }}\"\n",
    "service target lists": """
- action: light.turn_on
  target:
    entity_id: [light.a, "{{ e }}"]
    device_id: abc
    area_id: [kitchen, "{{ a }}"]
    floor_id: none
    label_id: "{{ l }}"
""",
    "service target entity csv": "- action: light.turn_on\n  target:\n    entity_id: light.a, Light.B\n",
    "service target uuid": "- action: light.turn_on\n  target:\n    entity_id: 0123456789abcdef0123456789abcdef\n",
    "service target bad entity": "- action: light.turn_on\n  target:\n    entity_id: nope\n",
    "service target exclude": "- action: light.turn_on\n  target:\n    area_id: kitchen\n    exclude:\n      entity_id: light.a\n",
    "service exclude alone": "- action: light.turn_on\n  target:\n    exclude:\n      entity_id: light.a\n",
    "service entity all": "- action: light.turn_on\n  entity_id: ALL\n",
    "service extra key": "- action: light.turn_on\n  foo: 1\n",
    "service note removed": "- action: light.turn_on\n  note: hello\n",
    "service enabled false": "- action: light.turn_on\n  enabled: false\n",
    "service enabled bad": "- action: light.turn_on\n  enabled: maybe\n",
    "service response var not str": "- action: light.turn_on\n  response_variable: 3\n",
    # event
    "event": "- event: my_event\n  event_data:\n    a: \"{{ x }}\"\n  event_data_template:\n    b: 2\n",
    "event data not dict": "- event: my_event\n  event_data: [1]\n",
    "event number": "- event: 5\n",
    # delay
    "delay string": "- delay: '00:00:05'\n",
    "delay seconds": "- delay: 5\n",
    "delay dict": "- delay:\n    minutes: 1\n    seconds: 30\n",
    "delay template": "- delay: \"{{ d }}\"\n",
    "delay template dict": "- delay:\n    seconds: \"{{ s }}\"\n    minutes: 1\n",
    "delay template dict bad key": "- delay:\n    weeks: \"{{ s }}\"\n",
    "delay negative": "- delay: -5\n",
    "delay bad": "- delay: soon\n",
    "delay empty dict": "- delay: {}\n",
    "delay int string": "- delay: 1\n  alias: wait a bit\n",
    # wait_template
    "wait template": "- wait_template: \"{{ is_state('light.a', 'on') }}\"\n  timeout: 10\n  continue_on_timeout: false\n",
    "wait template static": "- wait_template: 'true'\n",
    # variables
    "variables": "- variables:\n    a: 1\n    b: \"{{ a + 1 }}\"\n    c: [\"{{ a }}\"]\n",
    "variables not dict": "- variables: [1]\n",
    "variables key not str": "- variables:\n    1: a\n",
    # stop
    "stop": "- stop: done\n",
    "stop none": "- stop:\n",
    "stop response": "- stop: done\n  response_variable: r\n",
    "stop error": "- stop: bad\n  error: true\n",
    "stop error response": "- stop: bad\n  error: true\n  response_variable: r\n",
    # set_conversation_response
    "conversation response": "- set_conversation_response: \"Hi {{ x }}\"\n",
    "conversation response none": "- set_conversation_response:\n",
    # scene
    "scene": "- scene: scene.night\n",
    "scene bad": "- scene: light.night\n",
    # sequence / parallel
    "sequence": "- sequence:\n    - event: a\n    - delay: 1\n  metadata: {}\n",
    "sequence empty": "- sequence: []\n",
    "sequence single": "- sequence:\n    event: a\n",
    "sequence bad": "- sequence:\n    - foo: 1\n",
    "parallel": "- parallel:\n    - event: a\n    - sequence:\n        - event: b\n      alias: seq\n    - [{event: c}, {delay: 1}]\n",
    "parallel bad": "- parallel:\n    - event: a\n    - bogus: 1\n",
    # choose / if / repeat
    "choose": """
- choose:
    - alias: first
      conditions:
        - condition: state
          entity_id: light.a
          state: "on"
      sequence:
        - event: a
    - conditions: "{{ x }}"
      sequence: {event: b}
  default:
    - event: c
""",
    "choose missing sequence": "- choose:\n    - conditions: []\n",
    "choose bad condition": "- choose:\n    - conditions: [{condition: state}]\n      sequence: []\n",
    "if": "- if:\n    - \"{{ x }}\"\n  then:\n    - event: a\n  else:\n    - event: b\n",
    "if missing then": "- if: []\n",
    "repeat count": "- repeat:\n    count: \"3\"\n    sequence:\n      - event: a\n",
    "repeat count template": "- repeat:\n    count: \"{{ n }}\"\n    sequence: [{event: a}]\n",
    "repeat for each": "- repeat:\n    for_each: [a, \"{{ b }}\"]\n    sequence: [{event: a}]\n",
    "repeat for each template": "- repeat:\n    for_each: \"{{ items }}\"\n    sequence: [{event: a}]\n",
    "repeat while": "- repeat:\n    while:\n      - condition: template\n        value_template: \"{{ repeat.index < 3 }}\"\n    sequence: [{event: a}]\n",
    "repeat until": "- repeat:\n    until: \"{{ x }}\"\n    sequence: [{event: a}]\n",
    "repeat two kinds": "- repeat:\n    count: 2\n    until: \"{{ x }}\"\n    sequence: [{event: a}]\n",
    "repeat none": "- repeat:\n    sequence: [{event: a}]\n",
    # condition actions
    "condition state": "- condition: state\n  entity_id: light.a\n  state: \"on\"\n  for: 5\n",
    "condition shorthand template": "- condition: \"{{ x }}\"\n  alias: test\n",
    "condition and shorthand": "- and:\n    - \"{{ x }}\"\n    - condition: template\n      value_template: \"{{ y }}\"\n",
    "condition list": "- condition:\n    - \"{{ x }}\"\n",
    "condition numeric": "- condition: numeric_state\n  entity_id: sensor.t\n  above: 5\n  below: sensor.b\n",
    "condition numeric none": "- condition: numeric_state\n  entity_id: sensor.t\n",
    "condition time": "- condition: time\n  after: '08:00'\n  weekday: [mon, tue]\n",
    "condition trigger": "- condition: trigger\n  id: a\n",
    "condition unknown": "- condition: bogus\n",
    "condition state attribute": "- condition: state\n  entity_id: light.a\n  attribute: brightness\n  state: 5\n",
    "condition state for attribute": "- condition: state\n  entity_id: light.a\n  attribute: b\n  state: 5\n  for: 1\n",
    # wait_for_trigger
    "wait for trigger": "- wait_for_trigger:\n    - trigger: state\n      entity_id: light.a\n      to: \"on\"\n  timeout: \"{{ t }}\"\n",
    "wait for trigger platform": "- wait_for_trigger:\n    platform: event\n    event_type: x\n",
    "wait for trigger both": "- wait_for_trigger:\n    - platform: event\n      trigger: event\n",
    "wait for trigger missing": "- wait_for_trigger:\n    - event_type: x\n",
    "wait for trigger sublist": "- wait_for_trigger:\n    - triggers:\n        - trigger: event\n          event_type: x\n",
    # device
    "device": "- device_id: abc\n  domain: light\n  type: turn_on\n  entity_id: light.a\n",
    # determine_script_action
    "unknown action": "- foo: bar\n",
    "not a dict": "- just a string\n",
    "ambiguous": "- delay: 1\n  event: a\n",
    "single action": "event: a\n",
    "none": "",
    "list of errors": "- delay: soon\n- event: [1]\n",
}


def enc(v):
    if isinstance(v, Template):
        return {"!template": v.template}
    if isinstance(v, ScriptVariables):
        return {"!vars": enc(v.variables)}
    if isinstance(v, timedelta):
        return {"!timedelta": v.total_seconds()}
    if isinstance(v, time):
        return {"!time": v.isoformat()}
    if isinstance(v, dict):
        return {str(k): enc(x) for k, x in v.items()}
    if isinstance(v, (list, tuple)):
        return [enc(x) for x in v]
    return v


def result(fn):
    try:
        return {"value": enc(fn())}
    except probatio.Invalid as err:
        return {"error": str(err)}
    except Exception as err:  # noqa: BLE001
        return {"error": f"{type(err).__name__}: {err}"}


async def record_schema(hass):
    out = []
    for name, yaml in SCHEMA_CASES.items():
        value = parse_yaml(yaml) if yaml else None
        static = result(lambda: cv.SCRIPT_SCHEMA(value))
        case = {"name": name, "yaml": yaml, "static": static}
        if "value" in static:
            validated = cv.SCRIPT_SCHEMA(value)
            try:
                full = {"value": enc(await script.async_validate_actions_config(hass, validated))}
            except probatio.Invalid as err:
                full = {"error": str(err)}
            except Exception as err:  # noqa: BLE001
                full = {"error": f"{type(err).__name__}: {err}"}
            case["full"] = full
        out.append(case)
    return out


START = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
CTX = "01J0000000000000000000000A"

SVC = {"test.ok": "ok", "test.resp": "response", "test.only": "only", "test.none": "none",
       "test.error": "error", "test.unexpected": "unexpected", "test.slow": "sleep 10"}

RUN_CASES = [
    {"name": "event basic", "sequence": "- event: test_event\n  alias: Fire\n  event_data:\n    hello: world\n",
     "steps": [{"run": None}]},
    {"name": "event template", "sequence": """
- event: test_event
  event_data:
    list: ["{{ a }}", 2]
    dict: {"{{ 'k' ~ a }}": "{{ b }}"}
    plain: "{{ a + 1 }}"
  event_data_template:
    extra: "{{ b | upper }}"
""", "steps": [{"run": {"a": 1, "b": "x"}}]},
    {"name": "event template error", "sequence": "- event: test_event\n  event_data:\n    a: \"{{ 1 / 0 }}\"\n  event_data_template:\n    b: 2\n",
     "steps": [{"run": None}]},
    {"name": "service basic", "sequence": """
- action: test.ok
  alias: Call it
  data: {hello: world}
  target: {entity_id: light.a}
- service: test.ok
  entity_id: light.b
""", "steps": [{"run": None}]},
    {"name": "service templates", "sequence": """
- action: "test.{{ svc }}"
  data:
    msg: "Hi {{ who }}"
    n: "{{ 2 + 3 }}"
  data_template:
    more: "{{ [who] }}"
  target:
    entity_id: ["light.a", "{{ ent }}"]
    area_id: "{{ area }}"
- action: test.ok
  target: "{{ {'device_id': 'abc'} }}"
- service_template: "{{ 'test.ok' }}"
  data: "{{ {'x': who} }}"
""", "steps": [{"run": {"svc": "ok", "who": "Bob", "ent": "light.b", "area": "kitchen"}}]},
    {"name": "service bad name template", "sequence": "- action: \"{{ 'nodot' }}\"\n- event: after\n", "steps": [{"run": None}]},
    {"name": "service bad entity template", "sequence": "- action: test.ok\n  target:\n    entity_id: \"{{ 'nope' }}\"\n", "steps": [{"run": None}]},
    {"name": "service data not dict", "sequence": "- action: test.ok\n  data: \"{{ [1] }}\"\n", "steps": [{"run": None}]},
    {"name": "service data error", "sequence": "- action: test.ok\n  data:\n    a: \"{{ 1 / 0 }}\"\n", "steps": [{"run": None}]},
    {"name": "service response", "sequence": """
- action: test.resp
  data: {x: 1}
  response_variable: r
- event: got
  event_data: {r: "{{ r }}"}
- action: test.only
  response_variable: o
- event: got
  event_data: {o: "{{ o }}"}
""", "steps": [{"run": None}]},
    {"name": "service only without response", "sequence": "- action: test.only\n", "steps": [{"run": None}]},
    {"name": "service none with response", "sequence": "- action: test.none\n  response_variable: r\n", "steps": [{"run": None}]},
    {"name": "service not found", "sequence": "- action: test.missing\n- event: after\n", "steps": [{"run": None}]},
    {"name": "service not found continue", "sequence": "- action: test.missing\n  continue_on_error: true\n- event: after\n", "steps": [{"run": None}]},
    {"name": "service error", "sequence": "- action: test.error\n- event: after\n", "steps": [{"run": None}]},
    {"name": "service error continue", "sequence": "- action: test.error\n  continue_on_error: true\n- event: after\n", "steps": [{"run": None}]},
    {"name": "service unexpected continue", "sequence": "- action: test.unexpected\n  continue_on_error: true\n- event: after\n", "steps": [{"run": None}]},
    {"name": "scene", "sequence": "- scene: scene.night\n", "services": {"scene.turn_on": "ok"}, "steps": [{"run": None}]},
    {"name": "delay basic", "sequence": "- delay: 5\n  alias: Wait\n- event: after\n",
     "steps": [{"run": None}, {"advance": 4}, {"advance": 1}]},
    {"name": "delay zero", "sequence": "- delay: 0\n- event: after\n", "steps": [{"run": None}]},
    {"name": "delay template", "sequence": "- delay: \"{{ d }}\"\n- event: after\n",
     "steps": [{"run": {"d": "00:00:03"}}, {"advance": 3}]},
    {"name": "delay template seconds", "sequence": "- delay: \"{{ d }}\"\n- event: after\n",
     "steps": [{"run": {"d": 2}}, {"advance": 2}]},
    {"name": "delay template invalid", "sequence": "- event: before\n- delay: \"{{ d }}\"\n- event: after\n",
     "steps": [{"run": {"d": "soon"}}]},
    {"name": "delay template complex", "sequence": "- delay:\n    seconds: \"{{ s }}\"\n    minutes: 1\n- event: after\n",
     "steps": [{"run": {"s": 5}}, {"advance": 64}, {"advance": 1}]},
    {"name": "delay template complex invalid", "sequence": "- delay:\n    seconds: \"{{ s }}\"\n- event: after\n",
     "steps": [{"run": {"s": "x"}}]},
    {"name": "delay stop", "sequence": "- delay: 10\n- event: after\n", "steps": [{"run": None}, {"advance": 2}, {"stop": True}, {"advance": 10}]},
    {"name": "stop", "sequence": "- event: a\n- stop: Done here\n- event: b\n", "steps": [{"run": None}]},
    {"name": "stop response", "sequence": "- variables:\n    out: {a: 1}\n- stop: Done\n  response_variable: out\n",
     "steps": [{"run": None}]},
    {"name": "stop response undefined", "sequence": "- stop: Done\n  response_variable: nope\n", "steps": [{"run": None}]},
    {"name": "stop error", "sequence": "- stop: Broken\n  error: true\n- event: b\n", "steps": [{"run": None}]},
    {"name": "stop in sequence", "sequence": "- sequence:\n    - variables: {r: {x: 2}}\n    - stop: inner\n      response_variable: r\n- event: after\n",
     "steps": [{"run": None}]},
    {"name": "variables", "sequence": """
- variables:
    a: 1
    b: "{{ a + 1 }}"
    c: ["{{ b * 2 }}"]
- event: vars
  event_data: {a: "{{ a }}", b: "{{ b }}", c: "{{ c }}", d: "{{ d }}"}
- variables:
    a: "{{ a + 10 }}"
- event: vars
  event_data: {a: "{{ a }}"}
""", "steps": [{"run": {"d": "run"}}]},
    {"name": "script variables", "sequence": "- event: vars\n  event_data: {x: \"{{ x }}\", y: \"{{ y }}\", z: \"{{ z }}\"}\n",
     "options": {"variables": "x: 1\ny: \"{{ x + 1 }}\"\nz: \"{{ y * 10 }}\"\n"},
     "steps": [{"run": None}, {"run": {"x": 5}}, {"run": {"y": 7}}]},
    {"name": "script variables error", "sequence": "- event: vars\n",
     "options": {"variables": "x: \"{{ 1 / 0 }}\"\n"}, "steps": [{"run": None}]},
    {"name": "variables in sequence", "sequence": """
- variables: {outer: 1}
- sequence:
    - variables: {outer: 2, inner: 3}
    - event: in
      event_data: {outer: "{{ outer }}", inner: "{{ inner }}"}
- event: out
  event_data: {outer: "{{ outer }}", inner: "{{ inner | default('none') }}"}
""", "steps": [{"run": None}]},
    {"name": "disabled", "sequence": """
- event: a
  enabled: false
- event: b
  enabled: "{{ flag }}"
- event: c
  alias: Gated
  enabled: "{{ is_state('input_boolean.x', 'on') }}"
- event: d
""", "steps": [{"run": {"flag": True}}, {"set": ["input_boolean.x", "on"]}, {"run": {"flag": False}}]},
    {"name": "enabled error", "sequence": "- event: a\n  enabled: \"{{ 1 / 0 }}\"\n- event: b\n", "steps": [{"run": None}]},
    {"name": "conversation response", "sequence": """
- set_conversation_response: "Hello {{ who }}"
- sequence:
    - set_conversation_response: "Inner"
- event: after
""", "steps": [{"run": {"who": "you"}}]},
    {"name": "conversation response none", "sequence": "- set_conversation_response: hi\n- set_conversation_response:\n", "steps": [{"run": None}]},
    {"name": "conversation response stop", "sequence": "- sequence:\n    - set_conversation_response: nested\n    - stop: s\n", "steps": [{"run": None}]},
    {"name": "mode single", "sequence": "- event: start\n- delay: 5\n- event: end\n",
     "steps": [{"run": None}, {"run": None}, {"advance": 5}, {"run": None}, {"advance": 5}]},
    {"name": "mode single silent", "sequence": "- delay: 5\n", "options": {"max_exceeded": "silent"},
     "steps": [{"run": None}, {"run": None}, {"advance": 5}]},
    {"name": "mode single error level", "sequence": "- delay: 5\n", "options": {"max_exceeded": "error"},
     "steps": [{"run": None}, {"run": None}, {"advance": 5}]},
    {"name": "mode restart", "sequence": "- event: start\n  event_data: {n: \"{{ n }}\"}\n- delay: 5\n- event: end\n  event_data: {n: \"{{ n }}\"}\n",
     "options": {"mode": "restart"}, "steps": [{"run": {"n": 1}}, {"advance": 3}, {"run": {"n": 2}}, {"advance": 3}, {"advance": 2}]},
    {"name": "mode queued", "sequence": "- event: start\n  event_data: {n: \"{{ n }}\"}\n- delay: 5\n- event: end\n  event_data: {n: \"{{ n }}\"}\n",
     "options": {"mode": "queued", "max": 2},
     "steps": [{"run": {"n": 1}}, {"run": {"n": 2}}, {"run": {"n": 3}}, {"advance": 5}, {"advance": 5}]},
    {"name": "mode queued stop", "sequence": "- event: start\n  event_data: {n: \"{{ n }}\"}\n- delay: 5\n",
     "options": {"mode": "queued"}, "steps": [{"run": {"n": 1}}, {"run": {"n": 2}}, {"stop": True}, {"advance": 5}]},
    {"name": "mode parallel", "sequence": "- event: start\n  event_data: {n: \"{{ n }}\"}\n- delay: \"{{ n }}\"\n- event: end\n  event_data: {n: \"{{ n }}\"}\n",
     "options": {"mode": "parallel", "max": 2},
     "steps": [{"run": {"n": 4}}, {"run": {"n": 2}}, {"run": {"n": 1}}, {"advance": 2}, {"advance": 2}]},
    {"name": "stop during service", "sequence": "- action: test.slow\n- event: after\n",
     "steps": [{"run": None}, {"advance": 1}, {"stop": True}, {"advance": 10}]},
    {"name": "restart during service", "sequence": "- event: start\n- action: test.slow\n- event: after\n",
     "options": {"mode": "restart"}, "steps": [{"run": None}, {"advance": 1}, {"run": None}, {"advance": 10}]},
    {"name": "unsupported later", "sequence": "- event: a\n", "steps": [{"run": None}, {"stop": True}]},
]


class Capture(logging.Handler):
    def __init__(self):
        super().__init__(logging.DEBUG)
        self.lines = []

    def emit(self, record):
        if record.name.startswith("homeassistant.helpers.script"):
            self.lines.append(f"{record.levelname} {record.name}: {record.getMessage()}")


def enc_result(res):
    if res is None:
        return None
    conv = res.conversation_response
    variables = {k: v for k, v in res.variables.items() if k != "context"}
    return {
        "conversation_response": "!undefined" if conv is script.Undefined else conv,
        "service_response": enc(res.service_response),
        "variables": enc(variables),
    }


async def settle():
    """Let every task run until it waits (block_till_done would wait for
    the delayed runs themselves)."""
    for _ in range(100):
        await asyncio.sleep(0)


async def run_case(case, cap):
    rec = {"name": case["name"], "sequence": case["sequence"], "options": case.get("options", {}),
           "services": case.get("services", {}), "steps": []}
    with freeze_time(START) as frozen:
        async with async_test_home_assistant() as hass:
            # As after a real start: exception messages are translated.
            hass.config.components.add("homeassistant")
            await translation.async_load_integrations(hass, {"homeassistant"})
            calls, events, results = [], [], []
            ctx = Context(id=CTX)

            def make_handler(name, behavior):
                async def handler(call):
                    calls.append({"service": name, "data": enc(dict(call.data)),
                                  "context": call.context.id == CTX})
                    if behavior.startswith("sleep"):
                        await asyncio.sleep(float(behavior.split()[1]))
                    if behavior == "error":
                        raise HomeAssistantError("boom")
                    if behavior == "unexpected":
                        raise ValueError("bad")
                    if behavior in ("response", "only"):
                        return {"echo": enc(dict(call.data))}
                    return None
                return handler

            for name, behavior in {**SVC, **case.get("services", {})}.items():
                domain, svc = name.split(".")
                supports = SupportsResponse.NONE
                if behavior == "response":
                    supports = SupportsResponse.OPTIONAL
                elif behavior == "only":
                    supports = SupportsResponse.ONLY
                hass.services.async_register(domain, svc, make_handler(name, behavior), supports_response=supports)

            @callback
            def on_event(event):
                if event.event_type in ("state_changed", "call_service", "service_registered") or event.event_type.startswith(
                    ("homeassistant_", "core_config", "component_loaded")
                ):
                    if event.event_type != "call_service":
                        return
                events.append({"type": event.event_type, "data": enc(dict(event.data)),
                               "context": event.context.id == CTX})

            hass.bus.async_listen("*", on_event)
            await hass.async_block_till_done()
            options = case.get("options", {})
            kwargs = {}
            if "mode" in options:
                kwargs["script_mode"] = options["mode"]
            if "max" in options:
                kwargs["max_runs"] = options["max"]
            if "max_exceeded" in options:
                kwargs["max_exceeded"] = options["max_exceeded"].upper()
            if "variables" in options:
                kwargs["variables"] = cv.SCRIPT_VARIABLES_SCHEMA(parse_yaml(options["variables"]))
            seq = await script.async_validate_actions_config(hass, cv.SCRIPT_SCHEMA(parse_yaml(case["sequence"])))
            obj = script.Script(hass, seq, "Test Name", "test", **kwargs)
            runs = 0
            for step in case["steps"]:
                cap.lines.clear()
                calls.clear()
                events.clear()
                results.clear()
                if "run" in step:
                    runs += 1
                    n = runs

                    async def do_run(variables, n=n):
                        try:
                            res = await obj.async_run(variables, context=ctx)
                            results.append({"run": n, "result": enc_result(res)})
                        except asyncio.CancelledError:
                            results.append({"run": n, "error": "CancelledError"})
                        except Exception as err:  # noqa: BLE001
                            results.append({"run": n, "error": f"{type(err).__name__}: {err}"})

                    hass.async_create_background_task(do_run(step["run"]), f"run {n}", eager_start=True)
                elif "advance" in step:
                    frozen.tick(timedelta(seconds=step["advance"]))
                    async_fire_time_changed(hass)
                elif "stop" in step:
                    await obj.async_stop()
                elif "set" in step:
                    hass.states.async_set(*step["set"])
                await settle()
                rec["steps"].append({
                    "step": step, "calls": list(calls), "events": list(events), "logs": list(cap.lines),
                    "results": sorted(results, key=lambda r: r["run"]),
                    "running": obj.runs, "last_action": obj.last_action,
                })
            await obj.async_unload()
            await hass.async_stop(force=True)
    return rec


async def main():
    out_dir = sys.argv[1]
    os.makedirs(out_dir, exist_ok=True)
    async with async_test_home_assistant() as hass:
        schema = await record_schema(hass)
        await hass.async_stop(force=True)
    with open(os.path.join(out_dir, "schema.json"), "w") as f:
        json.dump(schema, f, indent=1, ensure_ascii=False)
        f.write("\n")
    cap = Capture()
    logging.getLogger().addHandler(cap)
    logging.getLogger().setLevel(logging.DEBUG)
    with english_translations(["homeassistant"]):
        runs = [await run_case(c, cap) for c in RUN_CASES]
    with open(os.path.join(out_dir, "runs.json"), "w") as f:
        json.dump(runs, f, indent=1, ensure_ascii=False)
        f.write("\n")


asyncio.run(main())
