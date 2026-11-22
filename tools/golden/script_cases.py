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
    {"fire": [event_type, data]} fires an event with context CTX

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
import tempfile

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

from homeassistant.core import Event, State  # noqa: E402
from homeassistant.helpers import condition, config_validation as cv, script, translation, trigger  # noqa: E402
from homeassistant.helpers.script_variables import ScriptVariables  # noqa: E402
from homeassistant.helpers.template import Template  # noqa: E402
from homeassistant.util.yaml import parse_yaml  # noqa: E402
from collections.abc import Mapping  # noqa: E402
from homeassistant.components import persistent_notification, webhook  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402
from homeassistant.util.aiohttp import MockRequest  # noqa: E402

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
    "condition sun": "- condition: sun\n  after: Sunrise\n  after_offset: '-01:00'\n  alias: day\n",
    "condition sun options": "- condition: sun\n  options:\n    before: sunset\n    before_offset: 30\n",
    "condition sun none": "- condition: sun\n",
    "condition sun bad event": "- condition: sun\n  after: noon\n",
    "condition sun extra": "- condition: sun\n  after: sunset\n  foo: 1\n",
    "condition sun options and top": "- condition: sun\n  after: sunset\n  options: {before: sunrise}\n",
    "condition sun target": "- condition: sun\n  after: sunset\n  target: {exclude: {entity_id: light.a}}\n",
    "condition zone": "- condition: zone\n  entity_id: person.a, device_tracker.b\n  zone: zone.home\n",
    "condition zone options": "- condition: zone\n  options:\n    entity_id: [person.a]\n    zone: [zone.home, zone.work]\n",
    "condition zone missing": "- condition: zone\n  entity_id: person.a\n",
    "condition zone bad entity": "- condition: zone\n  entity_id: nope\n  zone: zone.home\n",
    "condition not integration": "- condition: not_a_domain.thing\n",
    "condition no platform": "- condition: http\n",
    "condition sun unknown sub": "- condition: sun.bogus\n",
    "condition nested sun": "- or:\n    - condition: sun\n      before: sunrise\n    - condition: zone\n      zone: zone.home\n",
    "condition nested bad": "- not:\n    - condition: state\n      entity_id: light.a\n      state: \"on\"\n    - condition: bogus\n",
    "condition uuid": "- condition: numeric_state\n  entity_id: 0123456789abcdef0123456789abcdef\n  above: 1\n",
    "choose sun": "- choose:\n    - conditions: [{condition: sun, before: sunset}]\n      sequence: []\n",
    "if zone bad": "- if:\n    - condition: zone\n      entity_id: person.a\n  then: []\n",
    # wait_for_trigger
    "wait for trigger": "- wait_for_trigger:\n    - trigger: state\n      entity_id: light.a\n      to: \"on\"\n  timeout: \"{{ t }}\"\n",
    "wait for trigger platform": "- wait_for_trigger:\n    platform: event\n    event_type: x\n",
    "wait for trigger both": "- wait_for_trigger:\n    - platform: event\n      trigger: event\n",
    "wait for trigger missing": "- wait_for_trigger:\n    - event_type: x\n",
    "wait for trigger sublist": "- wait_for_trigger:\n    - triggers:\n        - trigger: event\n          event_type: x\n",
    "wait for trigger invalid": "- wait_for_trigger:\n    - trigger: nope_not_here\n",
    "wait for trigger no support": "- wait_for_trigger:\n    - trigger: http\n",
    "wait for trigger state from": "- wait_for_trigger:\n    - trigger: state\n      entity_id: light.a\n      from: 1\n",
    "wait for trigger state exclusive": "- wait_for_trigger:\n    - trigger: state\n      entity_id: light.a\n      from: 'on'\n      not_from: 'off'\n",
    "wait for trigger numeric": "- wait_for_trigger:\n    - trigger: numeric_state\n      entity_id: sensor.t\n      above: 30\n      below: 20\n",
    "wait for trigger numeric none": "- wait_for_trigger:\n    - trigger: numeric_state\n      entity_id: sensor.t\n",
    "wait for trigger time pattern": "- wait_for_trigger:\n    - trigger: time_pattern\n      minutes: '/61'\n",
    "wait for trigger options": "- wait_for_trigger:\n    - trigger: event\n      id: x\n      options:\n        event_type: a\n",
    "wait for trigger new style": "- wait_for_trigger:\n    - trigger: homeassistant.nope\n",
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
    {"name": "condition pass fail", "sequence": """
- condition: state
  alias: Light on
  entity_id: light.a
  state: "on"
- event: passed
- condition: "{{ x == 1 }}"
- event: second
""", "steps": [{"set": ["light.a", "on"]}, {"run": {"x": 1}}, {"run": {"x": 2}}, {"set": ["light.a", "off"]}, {"run": {"x": 1}}]},
    {"name": "condition error", "sequence": """
- condition: and
  conditions:
    - condition: state
      entity_id: light.missing
      state: "on"
    - condition: numeric_state
      entity_id: [sensor.t, sensor.missing]
      above: 1
- event: after
""", "steps": [{"set": ["sensor.t", "abc"]}, {"run": None}]},
    {"name": "condition template error", "sequence": "- condition: template\n  value_template: \"{{ 1 / 0 }}\"\n- event: after\n",
     "steps": [{"run": None}]},
    {"name": "condition disabled", "sequence": """
- condition: "{{ false }}"
  enabled: false
- condition: or
  conditions:
    - condition: template
      value_template: "{{ false }}"
      enabled: "{{ false }}"
    - "{{ true }}"
- condition: not
  conditions:
    - condition: state
      entity_id: light.a
      state: "on"
      enabled: false
- event: after
""", "steps": [{"run": None}]},
    {"name": "condition enabled template", "sequence": "- condition: \"{{ false }}\"\n  enabled: \"{{ go }}\"\n- event: after\n",
     "steps": [{"run": {"go": True}}, {"run": {"go": False}}]},
    {"name": "condition trigger id", "sequence": "- condition: trigger\n  id: [a, b]\n- event: after\n",
     "steps": [{"run": {"trigger": {"id": "b"}}}, {"run": {"trigger": {"id": "c"}}}, {"run": None}]},
    {"name": "condition in sequence", "sequence": "- sequence:\n    - condition: \"{{ false }}\"\n    - event: inner\n- event: outer\n",
     "steps": [{"run": None}]},
    {"name": "choose", "sequence": """
- choose:
    - alias: Is one
      conditions: "{{ x == 1 }}"
      sequence:
        - event: one
    - conditions:
        - condition: template
          value_template: "{{ x == 2 }}"
        - condition: state
          entity_id: light.a
          state: "on"
      sequence:
        - event: two
          event_data: {x: "{{ x }}"}
  default:
    - event: other
- event: after
""", "steps": [{"run": {"x": 1}}, {"run": {"x": 2}}, {"set": ["light.a", "on"]}, {"run": {"x": 2}}, {"run": {"x": 3}}]},
    {"name": "choose alias no default", "sequence": "- alias: Pick\n  choose:\n    - conditions: \"{{ false }}\"\n      sequence: [{event: a}]\n- event: after\n",
     "steps": [{"run": None}]},
    {"name": "choose condition error", "sequence": """
- choose:
    - conditions:
        - condition: state
          entity_id: light.missing
          state: "on"
      sequence: [{event: a}]
    - conditions: "{{ true }}"
      sequence: [{event: b}]
""", "steps": [{"run": None}]},
    {"name": "choose stop inside", "sequence": "- choose:\n    - conditions: \"{{ true }}\"\n      sequence:\n        - stop: inner\n- event: after\n",
     "steps": [{"run": None}]},
    {"name": "choose condition fail inside", "sequence": "- choose:\n    - conditions: \"{{ true }}\"\n      sequence:\n        - condition: \"{{ false }}\"\n        - event: a\n- event: after\n",
     "steps": [{"run": None}]},
    {"name": "choose delay", "sequence": "- choose:\n    - conditions: \"{{ true }}\"\n      sequence:\n        - event: a\n        - delay: 3\n        - event: b\n- event: after\n",
     "steps": [{"run": None}, {"advance": 3}]},
    {"name": "if then else", "sequence": """
- if:
    - "{{ x > 0 }}"
    - condition: state
      entity_id: light.a
      state: "on"
  then:
    - event: then
  else:
    - event: else
- event: after
""", "steps": [{"run": {"x": 1}}, {"set": ["light.a", "on"]}, {"run": {"x": 1}}, {"run": {"x": 0}}]},
    {"name": "if no else", "sequence": "- if: \"{{ x }}\"\n  then:\n    - event: then\n- event: after\n",
     "steps": [{"run": {"x": True}}, {"run": {"x": False}}]},
    {"name": "if condition error", "sequence": "- if:\n    - condition: numeric_state\n      entity_id: sensor.none\n      above: 1\n  then: [{event: then}]\n  else: [{event: else}]\n",
     "steps": [{"run": None}]},
    {"name": "if variables", "sequence": """
- variables: {n: 1}
- if: "{{ true }}"
  then:
    - variables: {n: 2, inner: 3}
- event: after
  event_data: {n: "{{ n }}", inner: "{{ inner | default('none') }}"}
""", "steps": [{"run": None}]},
    {"name": "repeat count", "sequence": """
- repeat:
    count: 3
    sequence:
      - event: iter
        event_data: {i: "{{ repeat.index }}", first: "{{ repeat.first }}", last: "{{ repeat.last }}"}
- event: after
  event_data: {repeat: "{{ repeat is defined }}"}
""", "steps": [{"run": None}]},
    {"name": "repeat count template", "sequence": "- alias: Loop\n  repeat:\n    count: \"{{ n }}\"\n    sequence:\n      - event: iter\n        event_data: {i: \"{{ repeat.index }}\"}\n",
     "steps": [{"run": {"n": 2}}, {"run": {"n": "2"}}, {"run": {"n": 0}}, {"run": {"n": "x"}}, {"run": {"n": 2.7}}]},
    {"name": "repeat count template error", "sequence": "- repeat:\n    count: \"{{ 1 / 0 }}\"\n    sequence: [{event: iter}]\n- event: after\n",
     "steps": [{"run": None}]},
    {"name": "repeat for each", "sequence": """
- repeat:
    for_each:
      - a
      - "{{ b }}"
      - {k: 1}
    sequence:
      - event: iter
        event_data: {item: "{{ repeat.item }}", i: "{{ repeat.index }}", last: "{{ repeat.last }}"}
""", "steps": [{"run": {"b": "bee"}}]},
    {"name": "repeat for each template", "sequence": "- repeat:\n    for_each: \"{{ items }}\"\n    sequence:\n      - event: iter\n        event_data: {item: \"{{ repeat.item }}\"}\n- event: after\n",
     "steps": [{"run": {"items": [1, None, "z"]}}, {"run": {"items": []}}, {"run": {"items": "abc"}}, {"run": {"items": {"a": 1}}}]},
    {"name": "repeat for each error", "sequence": "- repeat:\n    for_each: \"{{ 1 / 0 }}\"\n    sequence: [{event: iter}]\n", "steps": [{"run": None}]},
    {"name": "repeat while", "sequence": """
- variables: {n: 0}
- repeat:
    while:
      - "{{ repeat.index <= 3 }}"
      - condition: state
        entity_id: light.a
        state: "off"
    sequence:
      - event: iter
        event_data: {i: "{{ repeat.index }}", first: "{{ repeat.first }}", last: "{{ repeat.last is defined }}"}
      - variables: {n: "{{ n + 1 }}"}
- event: after
  event_data: {n: "{{ n }}"}
""", "steps": [{"set": ["light.a", "off"]}, {"run": None}, {"set": ["light.a", "on"]}, {"run": None}]},
    {"name": "repeat while error", "sequence": "- repeat:\n    while:\n      - condition: state\n        entity_id: light.none\n        state: \"on\"\n    sequence: [{event: iter}]\n- event: after\n",
     "steps": [{"run": None}]},
    {"name": "repeat until", "sequence": """
- repeat:
    until: "{{ repeat.index >= 2 }}"
    sequence:
      - event: iter
        event_data: {i: "{{ repeat.index }}"}
- repeat:
    until:
      - condition: state
        entity_id: light.none
        state: "on"
    sequence:
      - event: once
""", "steps": [{"run": None}]},
    {"name": "repeat nested", "sequence": """
- repeat:
    count: 2
    sequence:
      - repeat:
          for_each: [x, y]
          sequence:
            - event: iter
              event_data: {item: "{{ repeat.item }}", i: "{{ repeat.index }}"}
      - event: outer
        event_data: {i: "{{ repeat.index }}"}
""", "steps": [{"run": None}]},
    {"name": "repeat stop", "sequence": "- repeat:\n    count: 5\n    sequence:\n      - event: iter\n        event_data: {i: \"{{ repeat.index }}\"}\n      - delay: 2\n- event: after\n",
     "steps": [{"run": None}, {"advance": 2}, {"stop": True}, {"advance": 10}]},
    {"name": "repeat stop inside", "sequence": "- repeat:\n    count: 3\n    sequence:\n      - event: iter\n      - stop: out\n- event: after\n",
     "steps": [{"run": None}]},
    {"name": "parallel", "sequence": """
- parallel:
    - sequence:
        - event: a1
        - delay: 2
        - event: a2
      alias: First
    - - event: b1
      - delay: 1
      - event: b2
    - event: c
- event: after
""", "steps": [{"run": None}, {"advance": 1}, {"advance": 1}]},
    {"name": "parallel variables", "sequence": """
- variables: {shared: 0}
- parallel:
    - - variables: {shared: 1, mine: a}
      - event: a
        event_data: {shared: "{{ shared }}", mine: "{{ mine }}"}
    - - delay: 1
      - event: b
        event_data: {shared: "{{ shared }}", mine: "{{ mine | default('none') }}"}
- event: after
  event_data: {shared: "{{ shared }}", mine: "{{ mine | default('none') }}"}
""", "steps": [{"run": None}, {"advance": 1}]},
    {"name": "parallel error", "sequence": """
- parallel:
    - - event: a
      - stop: broken
        error: true
    - - delay: 1
      - event: b
- event: after
""", "steps": [{"run": None}, {"advance": 1}]},
    {"name": "parallel stop", "sequence": "- parallel:\n    - - delay: 5\n      - event: a\n    - - delay: 3\n      - event: b\n- event: after\n",
     "steps": [{"run": None}, {"advance": 1}, {"stop": True}, {"advance": 10}]},
    {"name": "parallel disabled branch", "sequence": "- parallel:\n    - sequence: [{event: a}]\n      enabled: false\n    - sequence: [{event: b}]\n",
     "steps": [{"run": None}]},
    {"name": "parallel response", "sequence": "- parallel:\n    - - set_conversation_response: from a\n    - - delay: 1\n      - set_conversation_response: from b\n",
     "steps": [{"run": None}, {"advance": 1}]},
    {"name": "wait template true", "sequence": "- wait_template: \"{{ true }}\"\n- event: after\n  event_data: {wait: \"{{ wait }}\"}\n",
     "steps": [{"run": None}]},
    {"name": "wait template", "sequence": """
- wait_template: "{{ is_state('light.a', 'on') }}"
  alias: Wait for light
- event: after
  event_data: {completed: "{{ wait.completed }}", remaining: "{{ wait.remaining }}"}
""", "steps": [{"run": None}, {"advance": 3}, {"set": ["light.a", "dim"]}, {"set": ["light.a", "on"]}]},
    {"name": "wait template timeout", "sequence": """
- wait_template: "{{ is_state('light.a', 'on') }}"
  timeout: 5
- event: after
  event_data: {completed: "{{ wait.completed }}", remaining: "{{ wait.remaining }}"}
""", "steps": [{"run": None}, {"advance": 2}, {"set": ["light.a", "on"]}, {"set": ["light.a", "off"]}, {"run": None}, {"advance": 5}]},
    {"name": "wait template timeout abort", "sequence": """
- wait_template: "{{ is_state('light.a', 'on') }}"
  timeout: "{{ t }}"
  continue_on_timeout: false
- event: after
""", "steps": [{"run": {"t": 2}}, {"advance": 2}, {"run": {"t": 0}}, {"run": {"t": "x"}}]},
    {"name": "wait template zero timeout", "sequence": "- wait_template: \"{{ false }}\"\n  timeout: 0\n- event: after\n  event_data: {wait: \"{{ wait }}\"}\n",
     "steps": [{"run": None}]},
    {"name": "wait template error", "sequence": "- wait_template: \"{{ 1 / 0 }}\"\n- event: after\n", "steps": [{"run": None}]},
    {"name": "wait template stop", "sequence": "- wait_template: \"{{ is_state('light.a', 'on') }}\"\n- event: after\n",
     "steps": [{"run": None}, {"stop": True}, {"set": ["light.a", "on"]}]},
    {"name": "wait template parallel", "sequence": """
- parallel:
    - - wait_template: "{{ is_state('light.a', 'on') }}"
        timeout: 4
      - event: a
        event_data: {wait: "{{ wait }}"}
    - - wait_template: "{{ is_state('light.b', 'on') }}"
      - event: b
        event_data: {wait: "{{ wait }}"}
- event: after
  event_data: {wait: "{{ wait | default('none') }}"}
""", "steps": [{"run": None}, {"advance": 1}, {"set": ["light.a", "on"]}, {"set": ["light.b", "on"]}]},
    {"name": "condition state for", "sequence": "- condition: state\n  entity_id: light.a\n  state: \"on\"\n  for: \"{{ secs }}\"\n- event: after\n",
     "steps": [{"set": ["light.a", "on"]}, {"advance": 5}, {"run": {"secs": 10}}, {"run": {"secs": 4}}, {"run": {"secs": "x"}}]},
    {"name": "wait for trigger event", "sequence": """
- wait_for_trigger:
    - trigger: event
      event_type: "{{ ev }}"
      event_data: {k: "{{ k }}"}
      id: go
  alias: Wait go
- event: after
  event_data:
    c: "{{ wait.completed }}"
    r: "{{ wait.remaining }}"
    id: "{{ wait.trigger.id }}"
    p: "{{ wait.trigger.platform }}"
    x: "{{ wait.trigger.event.data.x }}"
    d: "{{ wait.trigger.description }}"
""", "steps": [{"run": {"ev": "go", "k": 1}}, {"fire": ["go", {"k": 2, "x": "no"}]}, {"fire": ["go", {"k": 1, "x": "yes"}]},
               {"fire": ["go", {"k": 1, "x": "again"}]}]},
    {"name": "wait for trigger state", "sequence": """
- wait_for_trigger:
    - trigger: state
      entity_id: light.a
      to: "on"
    - trigger: state
      entity_id: light.b
      to: "on"
      id: b
- event: after
  event_data:
    id: "{{ wait.trigger.idx }}/{{ wait.trigger.id }}"
    e: "{{ wait.trigger.entity_id }}"
    to: "{{ wait.trigger.to_state.state }}"
    from: "{{ wait.trigger.from_state.state }}"
    lc: "{{ wait.trigger.to_state.last_changed }}"
    ctx: "{{ wait.trigger.to_state.context.id == context.id }}"
""", "steps": [{"set": ["light.b", "off"]}, {"run": None}, {"set": ["light.b", "on"]}]},
    {"name": "wait for trigger timeout", "sequence": """
- wait_for_trigger:
    - trigger: event
      event_type: go
  timeout: 2
  continue_on_timeout: false
- event: after
""", "steps": [{"run": None}, {"advance": 1}, {"advance": 1.5}]},
    {"name": "wait for trigger timeout continue", "sequence": """
- wait_for_trigger:
    - trigger: event
      event_type: go
  timeout: "{{ t }}"
- event: after
  event_data:
    c: "{{ wait.completed }}"
    r: "{{ wait.remaining }}"
    t: "{{ wait.trigger }}"
""", "steps": [{"run": {"t": 2}}, {"advance": 3}, {"run": {"t": 5}}, {"advance": 1.5}, {"fire": ["go", {}]}]},
    {"name": "wait for trigger timeout zero", "sequence": "- wait_for_trigger:\n    - trigger: event\n      event_type: go\n  timeout: 0\n- event: after\n  event_data: {c: \"{{ wait.completed }}\", r: \"{{ wait.remaining }}\"}\n",
     "steps": [{"run": None}]},
    {"name": "wait for trigger disabled", "sequence": "- wait_for_trigger:\n    - trigger: event\n      event_type: go\n      enabled: \"{{ on }}\"\n- event: after\n  event_data: {c: \"{{ wait.completed }}\"}\n",
     "steps": [{"run": {"on": False}}, {"run": {"on": True}}, {"fire": ["go", {}]}], "options": {"mode": "parallel"}},
    {"name": "wait for trigger attach error", "sequence": "- wait_for_trigger:\n    - trigger: time\n      at: \"{{ 'soon' }}\"\n- event: after\n",
     "steps": [{"run": None}]},
    {"name": "wait for trigger stop", "sequence": "- wait_for_trigger:\n    - trigger: event\n      event_type: go\n- event: after\n",
     "steps": [{"run": None}, {"stop": True}, {"fire": ["go", {}]}]},
    {"name": "wait for trigger template", "sequence": """
- wait_for_trigger:
    - trigger: template
      value_template: "{{ is_state('light.a', 'on') }}"
      for: 2
- event: after
  event_data:
    f: "{{ wait.trigger.for }}"
    d: "{{ wait.trigger.description }}"
""", "steps": [{"run": None}, {"set": ["light.a", "on"]}, {"advance": 1}, {"advance": 1.5}]},
    {"name": "wait for trigger parallel", "sequence": """
- parallel:
    - - wait_for_trigger:
          - trigger: event
            event_type: a
      - event: got_a
        event_data: {t: "{{ wait.trigger.event.event_type }}"}
    - - wait_for_trigger:
          - trigger: event
            event_type: b
      - event: got_b
        event_data: {t: "{{ wait.trigger.event.event_type }}"}
- event: after
  event_data: {w: "{{ wait is defined }}"}
""", "steps": [{"run": None}, {"fire": ["b", {}]}, {"fire": ["a", {}]}]},
    {"name": "wait for trigger variables", "sequence": """
- variables: {n: 3}
- wait_for_trigger:
    - trigger: event
      event_type: go
      variables:
        m: "{{ n * 2 }}"
- event: after
  event_data: {m: "{{ wait.trigger.m | default('none') }}"}
""", "steps": [{"run": None}, {"fire": ["go", {}]}]},
]

# Each condition case is one condition: validated with cv.CONDITION_SCHEMA
# and condition.async_validate_condition_config, made with
# condition.async_from_config once, then checked after each step. Steps:
# {"set": {entity_id: [state, attributes]}}, {"advance": seconds},
# {"at": iso datetime} (moves the frozen clock), {"check": variables}.
COND_STATES = {
    "light.a": ["on", {"brightness": 100, "list": [1, 2]}],
    "light.b": ["off", {}],
    "sensor.t": ["21.5", {"unit_of_measurement": "°C", "level": 3, "text": "x"}],
    "sensor.low": ["10", {}],
    "sensor.high": ["30", {}],
    "sensor.bad": ["abc", {}],
    "sensor.unav": ["unavailable", {}],
    "input_select.mode": ["on", {}],
    "input_datetime.wake": ["04:30:00", {"hour": 4, "minute": 30, "second": 0}],
    "input_datetime.empty": ["unknown", {}],
    "time.alarm": ["06:15:00", {}],
    "time.bad": ["6pm", {}],
    "sensor.ts": ["2026-06-15T11:30:00+00:00", {"device_class": "timestamp"}],
    "sensor.ts_bad": ["soon", {"device_class": "timestamp"}],
    "zone.home": ["0", {"latitude": 32.87336, "longitude": -117.22743, "radius": 100}],
    "zone.work": ["0", {"latitude": 32.9, "longitude": -117.2, "radius": 50}],
    "zone.off": ["unavailable", {"latitude": 32.87336, "longitude": -117.22743, "radius": 100}],
    "person.a": ["home", {"in_zones": ["zone.home"]}],
    "device_tracker.b": ["not_home", {"latitude": 32.8734, "longitude": -117.2274, "gps_accuracy": 10}],
    "device_tracker.far": ["not_home", {"latitude": 33.5, "longitude": -117.0}],
    "device_tracker.nogps": ["home", {}],
    "device_tracker.unknown": ["unknown", {}],
}

CHECK = {"check": None}

CONDITION_CASES = [
    {"name": "state", "yaml": "condition: state\nentity_id: light.a\nstate: 'on'\n",
     "steps": [CHECK, {"set": {"light.a": ["off", {}]}}, CHECK]},
    {"name": "state list any", "yaml": "condition: state\nentity_id: [light.a, light.b]\nstate: ['off', 'dim']\nmatch: any\n",
     "steps": [CHECK, {"set": {"light.a": ["dim", {}]}}, CHECK, {"set": {"light.b": ["on", {}]}}, CHECK]},
    {"name": "state all", "yaml": "condition: state\nentity_id: [light.a, light.b]\nstate: 'on'\n",
     "steps": [CHECK, {"set": {"light.b": ["on", {}]}}, CHECK]},
    {"name": "state attribute", "yaml": "condition: state\nentity_id: light.a\nattribute: brightness\nstate: 100\n",
     "steps": [CHECK, {"set": {"light.a": ["on", {"brightness": 50}]}}, CHECK, {"set": {"light.a": ["on", {}]}}, CHECK]},
    {"name": "state attribute list", "yaml": "condition: state\nentity_id: light.a\nattribute: list\nstate: [[1, 2]]\n", "steps": [CHECK]},
    {"name": "state entity ref", "yaml": "condition: state\nentity_id: light.a\nstate: input_select.mode\n",
     "steps": [CHECK, {"set": {"input_select.mode": ["off", {}]}}, CHECK]},
    {"name": "state entity ref missing", "yaml": "condition: state\nentity_id: light.a\nstate: input_select.none\n", "steps": [CHECK]},
    {"name": "state unknown entity", "yaml": "condition: state\nentity_id: light.none\nstate: 'on'\n", "steps": [CHECK]},
    {"name": "state errors", "yaml": "condition: state\nentity_id: [light.x, light.a, light.y]\nstate: 'on'\n",
     "steps": [CHECK, {"set": {"light.a": ["off", {}]}}, CHECK]},
    {"name": "state errors any", "yaml": "condition: state\nentity_id: [light.x, light.a]\nstate: 'on'\nmatch: any\n", "steps": [CHECK]},
    {"name": "state for", "yaml": "condition: state\nentity_id: light.a\nstate: 'on'\nfor: 5\n",
     "steps": [CHECK, {"advance": 5}, CHECK, {"advance": 0.5}, CHECK]},
    {"name": "state for template", "yaml": "condition: state\nentity_id: light.a\nstate: 'on'\nfor:\n  seconds: \"{{ s }}\"\n",
     "steps": [{"advance": 10}, {"check": {"s": 5}}, {"check": {"s": 20}}, {"check": {"s": "x"}}, {"check": {"s": -3}}]},
    {"name": "state for template error", "yaml": "condition: state\nentity_id: light.a\nstate: 'on'\nfor: \"{{ 1 / 0 }}\"\n", "steps": [CHECK]},
    {"name": "numeric above below", "yaml": "condition: numeric_state\nentity_id: sensor.t\nabove: 20\nbelow: 22\n",
     "steps": [CHECK, {"set": {"sensor.t": ["22", {}]}}, CHECK, {"set": {"sensor.t": ["20", {}]}}, CHECK,
               {"set": {"sensor.t": ["unknown", {}]}}, CHECK, {"set": {"sensor.t": ["warm", {}]}}, CHECK]},
    {"name": "numeric entities", "yaml": "condition: numeric_state\nentity_id: sensor.t\nabove: sensor.low\nbelow: sensor.high\n",
     "steps": [CHECK, {"set": {"sensor.high": ["unavailable", {}]}}, CHECK, {"set": {"sensor.high": ["x", {}]}}, CHECK,
               {"set": {"sensor.high": ["40", {}], "sensor.low": ["y", {}]}}, CHECK]},
    {"name": "numeric missing threshold", "yaml": "condition: numeric_state\nentity_id: sensor.t\nbelow: sensor.none\n", "steps": [CHECK]},
    {"name": "numeric missing above", "yaml": "condition: numeric_state\nentity_id: sensor.t\nabove: sensor.none\n", "steps": [CHECK]},
    {"name": "numeric attribute", "yaml": "condition: numeric_state\nentity_id: sensor.t\nattribute: level\nabove: 2\n",
     "steps": [CHECK, {"set": {"sensor.t": ["1", {"level": None}]}}, CHECK, {"set": {"sensor.t": ["1", {}]}}, CHECK,
               {"set": {"sensor.t": ["1", {"level": [1]}]}}, CHECK]},
    {"name": "numeric template", "yaml": "condition: numeric_state\nentity_id: sensor.t\nvalue_template: \"{{ state.state | float * f }}\"\nbelow: 50\n",
     "steps": [{"check": {"f": 2}}, {"check": {"f": 3}}, {"check": {"f": "z"}}]},
    {"name": "numeric template error", "yaml": "condition: numeric_state\nentity_id: sensor.t\nvalue_template: \"{{ 1 / 0 }}\"\nbelow: 50\n", "steps": [CHECK]},
    {"name": "numeric errors", "yaml": "condition: numeric_state\nentity_id: [sensor.bad, sensor.none, sensor.t]\nabove: 10\n",
     "steps": [CHECK, {"set": {"sensor.t": ["5", {}]}}, CHECK]},
    {"name": "numeric unavailable", "yaml": "condition: numeric_state\nentity_id: sensor.unav\nabove: 10\n", "steps": [CHECK]},
    {"name": "template", "yaml": "condition: template\nvalue_template: \"{{ x }}\"\n",
     "steps": [{"check": {"x": True}}, {"check": {"x": "TRUE"}}, {"check": {"x": 1}}, {"check": {"x": " true"}}, CHECK]},
    {"name": "template shorthand", "yaml": "\"{{ is_state('light.a', 'on') }}\"\n", "steps": [CHECK, {"set": {"light.a": ["off", {}]}}, CHECK]},
    {"name": "template error", "yaml": "condition: template\nvalue_template: \"{{ 1 / 0 }}\"\n", "steps": [CHECK]},
    {"name": "trigger", "yaml": "condition: trigger\nid: [a, '1']\n",
     "steps": [{"check": {"trigger": {"id": "a"}}}, {"check": {"trigger": {"id": "c"}}}, {"check": {"trigger": {}}}, {"check": {"x": 1}}, CHECK]},
    {"name": "time after before", "yaml": "condition: time\nafter: '04:00'\nbefore: '06:00'\n",
     "steps": [CHECK, {"at": "2026-06-15T13:00:00+00:00"}, CHECK, {"at": "2026-06-15T11:00:00+00:00"}, CHECK]},
    {"name": "time midnight", "yaml": "condition: time\nafter: '22:00'\nbefore: '06:00:30'\n",
     "steps": [CHECK, {"at": "2026-06-15T20:00:00+00:00"}, CHECK, {"at": "2026-06-16T05:30:00+00:00"}, CHECK, {"at": "2026-06-15T13:00:29+00:00"}, CHECK]},
    {"name": "time weekday", "yaml": "condition: time\nweekday: [mon, wed]\n",
     "steps": [CHECK, {"at": "2026-06-16T12:00:00+00:00"}, CHECK, {"at": "2026-06-16T06:00:00+00:00"}, CHECK]},
    {"name": "time weekday single", "yaml": "condition: time\nafter: '01:00'\nweekday: tue\n", "steps": [CHECK]},
    {"name": "time entities", "yaml": "condition: time\nafter: input_datetime.wake\nbefore: time.alarm\n",
     "steps": [CHECK, {"at": "2026-06-15T11:00:00+00:00"}, CHECK, {"set": {"time.alarm": ["unknown", {}]}}, CHECK]},
    {"name": "time input datetime empty", "yaml": "condition: time\nafter: input_datetime.empty\n", "steps": [CHECK]},
    {"name": "time sensor", "yaml": "condition: time\nafter: sensor.ts\n",
     "steps": [CHECK, {"at": "2026-06-15T11:00:00+00:00"}, CHECK, {"set": {"sensor.ts": ["unavailable", {"device_class": "timestamp"}]}}, CHECK]},
    {"name": "time sensor bad", "yaml": "condition: time\nbefore: sensor.ts_bad\n", "steps": [CHECK]},
    {"name": "time before bad time entity", "yaml": "condition: time\nbefore: time.bad\n", "steps": [CHECK]},
    {"name": "time sensor no class", "yaml": "condition: time\nafter: sensor.t\n", "steps": [CHECK]},
    {"name": "time unknown entity", "yaml": "condition: time\nbefore: sensor.none\n", "steps": [CHECK]},
    {"name": "time unknown after", "yaml": "condition: time\nafter: time.none\n", "steps": [CHECK]},
    {"name": "and", "yaml": "condition: and\nconditions:\n  - condition: state\n    entity_id: light.a\n    state: 'on'\n  - \"{{ x }}\"\n",
     "steps": [{"check": {"x": True}}, {"check": {"x": False}}]},
    {"name": "and errors", "yaml": "and:\n  - condition: state\n    entity_id: light.none\n    state: 'on'\n  - condition: template\n    value_template: \"{{ x }}\"\n",
     "steps": [{"check": {"x": True}}, {"check": {"x": False}}]},
    {"name": "or errors", "yaml": "or:\n  - condition: state\n    entity_id: light.none\n    state: 'on'\n  - \"{{ x }}\"\n  - condition: numeric_state\n    entity_id: sensor.bad\n    above: 1\n",
     "steps": [{"check": {"x": True}}, {"check": {"x": False}}]},
    {"name": "or single error", "yaml": "or:\n  - condition: state\n    entity_id: light.none\n    state: 'on'\n", "steps": [CHECK]},
    {"name": "not", "yaml": "not:\n  - condition: state\n    entity_id: light.a\n    state: 'off'\n  - \"{{ x }}\"\n",
     "steps": [{"check": {"x": False}}, {"check": {"x": True}}]},
    {"name": "not errors", "yaml": "not:\n  - condition: state\n    entity_id: light.none\n    state: 'on'\n  - \"{{ x }}\"\n",
     "steps": [{"check": {"x": False}}, {"check": {"x": True}}]},
    {"name": "nested errors", "yaml": "or:\n  - and:\n      - condition: state\n        entity_id: [light.a, light.none]\n        state: 'on'\n  - not:\n      - condition: template\n        value_template: \"{{ 1 / 0 }}\"\n", "steps": [CHECK]},
    {"name": "disabled", "yaml": "condition: state\nentity_id: light.none\nstate: 'on'\nenabled: false\n", "steps": [CHECK]},
    {"name": "disabled template", "yaml": "condition: template\nvalue_template: \"{{ false }}\"\nenabled: \"{{ is_state('light.a', 'off') }}\"\n",
     "steps": [CHECK, {"set": {"light.a": ["off", {}]}}, CHECK]},
    {"name": "enabled template error", "yaml": "condition: template\nvalue_template: \"{{ false }}\"\nenabled: \"{{ 1 / 0 }}\"\n", "steps": [CHECK]},
    {"name": "and disabled children", "yaml": "or:\n  - condition: state\n    entity_id: light.none\n    state: 'on'\n    enabled: false\n  - \"{{ false }}\"\n", "steps": [CHECK]},
    {"name": "not disabled", "yaml": "not:\n  - condition: state\n    entity_id: light.a\n    state: 'on'\n    enabled: false\n", "steps": [CHECK]},
    {"name": "sun after sunrise", "yaml": "condition: sun\nafter: sunrise\n",
     "steps": [CHECK, {"at": "2026-06-15T13:00:00+00:00"}, CHECK, {"at": "2026-06-16T06:30:00+00:00"}, CHECK]},
    {"name": "sun before sunset offset", "yaml": "condition: sun\nbefore: sunset\nbefore_offset: '-02:00'\n",
     "steps": [CHECK, {"at": "2026-06-16T01:00:00+00:00"}, CHECK, {"at": "2026-06-16T03:00:00+00:00"}, CHECK, {"at": "2026-06-16T07:30:00+00:00"}, CHECK]},
    {"name": "sun dark", "yaml": "condition: sun\nafter: sunset\nbefore: sunrise\n",
     "steps": [CHECK, {"at": "2026-06-15T20:00:00+00:00"}, CHECK, {"at": "2026-06-16T05:00:00+00:00"}, CHECK]},
    {"name": "sun day", "yaml": "condition: sun\nafter: sunrise\nafter_offset: '00:30'\nbefore: sunset\n",
     "steps": [CHECK, {"at": "2026-06-15T13:00:00+00:00"}, CHECK, {"at": "2026-06-15T12:50:00+00:00"}, CHECK]},
    {"name": "sun options", "yaml": "condition: sun\noptions:\n  after: sunset\n",
     "steps": [CHECK, {"at": "2026-06-16T05:00:00+00:00"}, CHECK, {"at": "2026-12-21T07:59:00+00:00"}, CHECK]},
    {"name": "zone", "yaml": "condition: zone\nentity_id: [person.a, device_tracker.b]\nzone: zone.home\n",
     "steps": [CHECK, {"set": {"person.a": ["away", {"in_zones": []}]}}, CHECK]},
    {"name": "zone any of zones", "yaml": "condition: zone\nentity_id: device_tracker.far\nzone: [zone.home, zone.work]\n",
     "steps": [CHECK, {"set": {"device_tracker.far": ["x", {"latitude": 32.9001, "longitude": -117.2001}]}}, CHECK]},
    {"name": "zone unavailable zone", "yaml": "condition: zone\nentity_id: device_tracker.b\nzone: zone.off\n", "steps": [CHECK]},
    {"name": "zone errors", "yaml": "condition: zone\nentity_id: [device_tracker.nogps, device_tracker.b]\nzone: [zone.home, zone.none]\n", "steps": [CHECK]},
    {"name": "zone errors match", "yaml": "condition: zone\nentity_id: device_tracker.b\nzone: [zone.none, zone.home]\n", "steps": [CHECK]},
    {"name": "zone unknown entity", "yaml": "condition: zone\nentity_id: [device_tracker.unknown, person.none]\nzone: zone.home\n", "steps": [CHECK]},
    {"name": "zone no longitude", "yaml": "condition: zone\nentity_id: device_tracker.x\nzone: zone.home\n",
     "steps": [{"set": {"device_tracker.x": ["home", {"latitude": 1}]}}, CHECK]},
]


async def record_conditions():
    out = []
    for case in CONDITION_CASES:
        rec = {"name": case["name"], "yaml": case["yaml"], "states": COND_STATES, "steps": []}
        with freeze_time(START) as frozen:
            async with async_test_home_assistant() as hass:
                for eid, (st, attrs) in COND_STATES.items():
                    hass.states.async_set(eid, st, attrs)
                try:
                    static = cv.CONDITION_SCHEMA(parse_yaml(case["yaml"]))
                    validated = await condition.async_validate_condition_config(hass, static)
                    rec["validated"] = enc(validated)
                except probatio.Invalid as err:
                    rec["error"] = str(err)
                except Exception as err:  # noqa: BLE001
                    rec["error"] = f"{type(err).__name__}: {err}"
                checker = None
                if "error" not in rec:
                    try:
                        checker = await condition.async_from_config(hass, validated)
                    except Exception as err:  # noqa: BLE001
                        rec["from_config_error"] = f"{type(err).__name__}: {err}"
                if checker is not None:
                    for step in case["steps"]:
                        if "set" in step:
                            for eid, (st, attrs) in step["set"].items():
                                hass.states.async_set(eid, st, attrs)
                        elif "advance" in step:
                            frozen.tick(timedelta(seconds=step["advance"]))
                        elif "at" in step:
                            frozen.move_to(datetime.fromisoformat(step["at"]))
                        res = {"step": step}
                        rec["steps"].append(res)
                        if "check" not in step:
                            continue
                        try:
                            res["result"] = checker.async_check(variables=step["check"])
                        except HomeAssistantError as err:
                            res["error"] = f"{type(err).__name__}: {err}"
                await hass.async_stop(force=True)
        out.append(rec)
    return out


# triggers.json: each trigger list (or single trigger) runs through
# cv.TRIGGER_SCHEMA and trigger.async_validate_trigger_config, then
# async_initialize_triggers(hass, triggers, action, "test", "Test Name",
# log_cb, variables=case variables) with the TRIGGER_STATES set. After
# each step it records the action calls (run variables encoded, whether
# the context is CTX), the log_cb lines and the trigger platform logs.
# Steps: {"set": {entity_id: [state, attributes]}} (context CTX),
# {"delete": entity_id}, {"event": [type, data]} (context CTX, user u1),
# {"advance": seconds}, {"remove": true}. The clock starts at 12:00:00
# UTC (05:00:00 in US/Pacific). Run variables encode State as
# {"!state": [entity_id, state, attributes]}, Event as {"!event": [type,
# data, context is CTX]} and datetimes as {"!dt": isoformat to the second}.
TRIG_STATES = {
    "light.a": ["on", {"brightness": 100}],
    "light.b": ["off", {}],
    "sensor.t": ["21.5", {"level": 3}],
    "sensor.low": ["10", {}],
    "sensor.bad": ["abc", {}],
    "input_datetime.wake": ["05:00:04", {"has_date": False, "has_time": True, "hour": 5, "minute": 0, "second": 4}],
    "input_datetime.day": ["2026-06-15 05:00:03", {"has_date": True, "has_time": True, "year": 2026, "month": 6,
                                                   "day": 15, "hour": 5, "minute": 0, "second": 3}],
    "sensor.ts": ["2026-06-15T12:00:03+00:00", {"device_class": "timestamp"}],
}

ADV = {"advance": 1}

ZONE_STATES = {
    "zone.home": ["0", {"latitude": 32.87336, "longitude": -117.22743, "radius": 100, "friendly_name": "Home"}],
    "device_tracker.p": ["not_home", {"latitude": 33.0, "longitude": -117.0, "gps_accuracy": 0}],
    "person.q": ["home", {"in_zones": ["zone.home"]}],
}

TRIGGER_CASES = [
    {"name": "state to", "yaml": "trigger: state\nentity_id: light.a\nto: 'off'\n",
     "steps": [{"set": {"light.a": ["off", {}]}}, {"set": {"light.a": ["on", {}]}}, {"set": {"light.a": ["off", {"x": 1}]}},
               {"set": {"light.a": ["off", {"x": 2}]}}]},
    {"name": "state from to", "yaml": "trigger: state\nentity_id: [light.a, light.b]\nfrom: 'off'\nto: ['on', 'dim']\n",
     "steps": [{"set": {"light.b": ["dim", {}]}}, {"set": {"light.a": ["off", {}]}}, {"set": {"light.a": ["on", {}]}},
               {"set": {"light.b": ["bright", {}]}}]},
    {"name": "state any change", "yaml": "trigger: state\nentity_id: light.a\n",
     "steps": [{"set": {"light.a": ["on", {"brightness": 50}]}}, {"set": {"light.a": ["off", {}]}}]},
    {"name": "state to null", "yaml": "trigger: state\nentity_id: light.a\nto: null\n",
     "steps": [{"set": {"light.a": ["on", {"brightness": 50}]}}, {"set": {"light.a": ["off", {}]}}]},
    {"name": "state not", "yaml": "trigger: state\nentity_id: light.a\nnot_from: 'off'\nnot_to: [unavailable, unknown]\n",
     "steps": [{"set": {"light.a": ["unavailable", {}]}}, {"set": {"light.a": ["off", {}]}}, {"set": {"light.a": ["on", {}]}},
               {"set": {"light.a": ["dim", {}]}}]},
    {"name": "state attribute", "yaml": "trigger: state\nentity_id: light.a\nattribute: brightness\nto: 50\n",
     "steps": [{"set": {"light.a": ["on", {"brightness": 50}]}}, {"set": {"light.a": ["off", {"brightness": 50}]}},
               {"set": {"light.a": ["on", {"brightness": 60}]}}, {"set": {"light.a": ["on", {"brightness": 50}]}}]},
    {"name": "state attribute any", "yaml": "trigger: state\nentity_id: light.a\nattribute: brightness\n",
     "steps": [{"set": {"light.a": ["off", {"brightness": 100}]}}, {"set": {"light.a": ["off", {}]}}]},
    {"name": "state deleted", "yaml": "trigger: state\nentity_id: [light.a, light.new]\n",
     "steps": [{"delete": "light.a"}, {"set": {"light.new": ["on", {}]}}]},
    {"name": "state for", "yaml": "trigger: state\nentity_id: light.a\nto: 'off'\nfor: 3\n",
     "steps": [{"set": {"light.a": ["off", {}]}}, {"advance": 2}, {"set": {"light.a": ["off", {"x": 1}]}}, {"advance": 2},
               {"set": {"light.a": ["on", {}]}}, {"set": {"light.a": ["off", {}]}}, {"advance": 1}, {"set": {"light.a": ["on", {}]}},
               {"advance": 5}]},
    {"name": "state for zero", "yaml": "trigger: state\nentity_id: light.a\nto: 'off'\nfor: 0\n",
     "steps": [{"set": {"light.a": ["off", {}]}}]},
    {"name": "state for template", "yaml": "trigger: state\nentity_id: light.a\nfor:\n  seconds: \"{{ trigger.to_state.attributes.delay | default(s) }}\"\n",
     "variables": {"s": 2},
     "steps": [{"set": {"light.a": ["off", {"delay": 4}]}}, {"advance": 3}, ADV, {"set": {"light.a": ["on", {}]}}, {"advance": 2}]},
    {"name": "state for template error", "yaml": "trigger: state\nentity_id: light.a\nfor: \"{{ 1 / 0 }}\"\n",
     "steps": [{"set": {"light.a": ["off", {}]}}]},
    {"name": "state for negative", "yaml": "trigger: state\nentity_id: light.a\nfor: \"{{ -5 }}\"\n",
     "steps": [{"set": {"light.a": ["off", {}]}}]},
    {"name": "state from only for", "yaml": "trigger: state\nentity_id: light.a\nfrom: 'on'\nfor: 2\n",
     "steps": [{"set": {"light.a": ["off", {}]}}, ADV, {"set": {"light.a": ["dim", {}]}}, {"advance": 2}]},
    {"name": "state for two entities", "yaml": "trigger: state\nentity_id: [light.a, light.b]\nto: 'dim'\nfor: 2\n",
     "steps": [{"set": {"light.a": ["dim", {}]}}, ADV, {"set": {"light.b": ["dim", {}]}}, ADV, ADV]},
    {"name": "state id alias variables", "yaml": "trigger: state\nentity_id: light.a\nid: lamp\nalias: Lamp\nvariables:\n  who: \"{{ trigger.entity_id }}\"\n  n: \"{{ who ~ '!' }}\"\n  trigger: ignored\n",
     "variables": {"x": 1}, "steps": [{"set": {"light.a": ["off", {}]}}]},
    {"name": "variables error", "yaml": "trigger: state\nentity_id: light.a\nvariables:\n  n: \"{{ x + 1 }}\"\n",
     "variables": {"x": 1}, "steps": [{"set": {"light.a": ["off", {}]}}]},
    {"name": "state list", "yaml": "- trigger: state\n  entity_id: light.a\n  to: 'off'\n- trigger: state\n  entity_id: light.a\n  to: 'off'\n  id: second\n  enabled: false\n- triggers:\n    - trigger: state\n      entity_id: light.b\n",
     "steps": [{"set": {"light.a": ["off", {}]}}, {"set": {"light.b": ["on", {}]}}, {"remove": True}, {"set": {"light.a": ["on", {}]}}]},
    {"name": "enabled template", "yaml": "- trigger: state\n  entity_id: light.a\n  enabled: \"{{ x }}\"\n- trigger: state\n  entity_id: light.b\n  enabled: \"{{ 1 / 0 }}\"\n",
     "variables": {"x": True}, "steps": [{"set": {"light.a": ["off", {}], "light.b": ["on", {}]}}]},
    {"name": "all disabled", "yaml": "trigger: state\nentity_id: light.a\nenabled: false\n", "steps": []},
    {"name": "state options", "yaml": "trigger: state\noptions:\n  entity_id: light.a\n  to: 'off'\n",
     "steps": [{"set": {"light.a": ["off", {}]}}]},
    {"name": "state bad from", "yaml": "trigger: state\nentity_id: light.a\nfrom: 5\n", "steps": []},
    {"name": "state bad entity", "yaml": "trigger: state\nentity_id: nope\n", "steps": []},
    {"name": "state attribute from int", "yaml": "trigger: state\nentity_id: light.a\nattribute: brightness\nfrom: 100\n",
     "steps": [{"set": {"light.a": ["on", {"brightness": 5}]}}]},
    {"name": "numeric above", "yaml": "trigger: numeric_state\nentity_id: sensor.t\nabove: 22\n",
     "steps": [{"set": {"sensor.t": ["23", {}]}}, {"set": {"sensor.t": ["24", {}]}}, {"set": {"sensor.t": ["20", {}]}},
               {"set": {"sensor.t": ["25", {}]}}, {"set": {"sensor.t": ["unknown", {}]}}, {"set": {"sensor.t": ["26", {}]}}]},
    {"name": "numeric in range at start", "yaml": "trigger: numeric_state\nentity_id: sensor.t\nabove: 20\nbelow: 30\n",
     "steps": [{"set": {"sensor.t": ["23", {}]}}, {"set": {"sensor.t": ["31", {}]}}, {"set": {"sensor.t": ["29", {}]}}]},
    {"name": "numeric for", "yaml": "trigger: numeric_state\nentity_id: sensor.t\nbelow: 20\nfor:\n  seconds: 2\n",
     "steps": [{"set": {"sensor.t": ["19", {}]}}, ADV, {"set": {"sensor.t": ["18", {}]}}, ADV, {"set": {"sensor.t": ["25", {}]}},
               {"set": {"sensor.t": ["10", {}]}}, ADV, {"set": {"sensor.t": ["30", {}]}}, {"advance": 3}]},
    {"name": "numeric value template", "yaml": "trigger: numeric_state\nentity_id: sensor.t\nvalue_template: \"{{ state.attributes.level * f }}\"\nabove: 10\n",
     "variables": {"f": 2}, "steps": [{"set": {"sensor.t": ["1", {"level": 6}]}}, {"set": {"sensor.t": ["1", {"level": "x"}]}}]},
    {"name": "numeric attribute", "yaml": "trigger: numeric_state\nentity_id: sensor.t\nattribute: level\nbelow: 2\n",
     "steps": [{"set": {"sensor.t": ["1", {"level": 1}]}}, {"set": {"sensor.t": ["1", {}]}}, {"set": {"sensor.t": ["1", {"level": 0}]}}]},
    {"name": "numeric entity threshold", "yaml": "trigger: numeric_state\nentity_id: sensor.t\nbelow: sensor.low\n",
     "steps": [{"set": {"sensor.t": ["5", {}]}}, {"set": {"sensor.low": ["x", {}]}}, {"set": {"sensor.t": ["6", {}]}}]},
    {"name": "numeric errors", "yaml": "trigger: numeric_state\nentity_id: [sensor.bad, sensor.none]\nabove: 1\n",
     "steps": [{"set": {"sensor.bad": ["2", {}]}}, {"set": {"sensor.none": ["x", {}]}}]},
    {"name": "numeric for template error", "yaml": "trigger: numeric_state\nentity_id: sensor.t\nabove: 22\nfor: \"{{ x }}\"\n",
     "steps": [{"set": {"sensor.t": ["23", {}]}}]},
    {"name": "event", "yaml": "trigger: event\nevent_type: test_event\n",
     "steps": [{"event": ["test_event", {"a": 1}]}, {"event": ["other", {}]}]},
    {"name": "event data", "yaml": "trigger: event\nevent_type: [a, b]\nevent_data:\n  x: 1\n  y: \"{{ v }}\"\n",
     "variables": {"v": "yes"},
     "steps": [{"event": ["a", {"x": 1, "y": "yes", "z": 3}]}, {"event": ["b", {"x": 1}]}, {"event": ["b", {"x": 1, "y": "yes"}]}]},
    {"name": "event data nested", "yaml": "trigger: event\nevent_type: a\nevent_data:\n  d:\n    k: [1, 2]\n",
     "steps": [{"event": ["a", {"d": {"k": [2], "o": 1}}]}, {"event": ["a", {"d": {"k": [3]}}]}, {"event": ["a", {"d": {"k": []}}]},
               {"event": ["a", {"d": 5}]}]},
    {"name": "event context", "yaml": "trigger: event\nevent_type: a\ncontext:\n  user_id: [u1, u2]\n",
     "steps": [{"event": ["a", {}]}]},
    {"name": "event context other", "yaml": "trigger: event\nevent_type: a\ncontext:\n  user_id: u2\n",
     "steps": [{"event": ["a", {}]}]},
    {"name": "event type template", "yaml": "trigger: event\nevent_type: \"{{ 'ev_' ~ n }}\"\n", "variables": {"n": "x"},
     "steps": [{"event": ["ev_x", {}]}]},
    {"name": "event state reported", "yaml": "trigger: event\nevent_type: state_reported\n", "steps": []},
    {"name": "event state reported template", "yaml": "trigger: event\nevent_type: \"{{ 'state_reported' }}\"\n", "steps": []},
    {"name": "event bad data", "yaml": "trigger: event\nevent_type: a\nevent_data: [1]\n", "steps": []},
    {"name": "homeassistant start", "yaml": "trigger: homeassistant\nevent: start\n",
     "steps": [{"event": ["homeassistant_started", {}]}, {"event": ["homeassistant_started", {}]}]},
    {"name": "homeassistant bad", "yaml": "trigger: homeassistant\nevent: restart\n", "steps": []},
    {"name": "time", "yaml": "trigger: time\nat: '05:00:02'\n", "steps": [ADV, ADV, ADV]},
    {"name": "time list weekday", "yaml": "trigger: time\nat: ['05:00:01', '05:00:02']\nweekday: [mon, tue]\n", "steps": [ADV, ADV, ADV]},
    {"name": "time other weekday", "yaml": "trigger: time\nat: '05:00:01'\nweekday: sun\n", "steps": [ADV, ADV]},
    {"name": "time input datetime", "yaml": "trigger: time\nat: [input_datetime.wake, input_datetime.day]\n",
     "steps": [{"advance": 2.5}, ADV, ADV, {"set": {"input_datetime.wake": ["05:00:06", {"has_date": False, "has_time": True,
                                                                                         "hour": 5, "minute": 0, "second": 6}]}}, ADV, ADV]},
    {"name": "time sensor", "yaml": "trigger: time\nat: sensor.ts\n",
     "steps": [{"advance": 2.5}, ADV, {"set": {"sensor.ts": ["2026-06-15T12:00:05+00:00", {"device_class": "timestamp"}]}}, ADV, ADV,
               {"set": {"sensor.ts": ["2026-06-15T12:00:01+00:00", {"device_class": "timestamp"}]}}]},
    {"name": "time sensor offset", "yaml": "trigger: time\nat:\n  - entity_id: sensor.ts\n    offset: '00:00:02'\n  - entity_id: input_datetime.wake\n    offset: -2\n",
     "steps": [ADV, ADV, ADV, ADV, ADV, ADV]},
    {"name": "time template", "yaml": "trigger: time\nat: \"{{ t }}\"\n", "variables": {"t": "05:00:02"}, "steps": [ADV, ADV, ADV]},
    {"name": "time template entity", "yaml": "trigger: time\nat: \"{{ 'sensor.ts' }}\"\n", "steps": [ADV, ADV, ADV, ADV]},
    {"name": "time template bad", "yaml": "trigger: time\nat: \"{{ 'soon' }}\"\n", "steps": []},
    {"name": "time bad", "yaml": "trigger: time\nat: '25:00'\n", "steps": []},
    {"name": "time bad entity", "yaml": "trigger: time\nat: light.a\n", "steps": []},
    {"name": "time pattern seconds", "yaml": "trigger: time_pattern\nseconds: '/2'\n",
     "steps": [ADV, ADV, ADV, ADV, {"remove": True}, {"advance": 2}]},
    {"name": "time pattern hours", "yaml": "trigger: time_pattern\nhours: 5\n", "steps": [{"advance": 0.6}, ADV]},
    {"name": "time pattern minutes", "yaml": "trigger: time_pattern\nminutes: '*'\n", "steps": [{"advance": 0.6}, {"advance": 60}]},
    {"name": "time pattern bad", "yaml": "trigger: time_pattern\nseconds: 60\n", "steps": []},
    {"name": "time pattern zero", "yaml": "trigger: time_pattern\nseconds: '/0'\n", "steps": []},
    {"name": "time pattern word", "yaml": "trigger: time_pattern\nhours: x\n", "steps": []},
    {"name": "time pattern none", "yaml": "trigger: time_pattern\n", "steps": []},
    {"name": "template", "yaml": "trigger: template\nvalue_template: \"{{ is_state('light.a', 'off') }}\"\n",
     "steps": [{"set": {"light.a": ["off", {}]}}, {"set": {"light.a": ["off", {"x": 1}]}}, {"set": {"light.a": ["on", {}]}},
               {"set": {"light.a": ["off", {}]}}]},
    {"name": "template true at start", "yaml": "trigger: template\nvalue_template: \"{{ is_state('light.a', 'on') }}\"\nid: t\n",
     "steps": [{"set": {"light.a": ["on", {"x": 1}]}}, {"set": {"light.a": ["off", {}]}}, {"set": {"light.a": ["on", {}]}}]},
    {"name": "template for", "yaml": "trigger: template\nvalue_template: \"{{ states('sensor.t') | float(0) > 22 }}\"\nfor: \"{{ d }}\"\n",
     "variables": {"d": 2},
     "steps": [{"set": {"sensor.t": ["23", {}]}}, ADV, {"set": {"sensor.t": ["24", {}]}}, ADV, ADV, {"set": {"sensor.t": ["1", {}]}},
               {"set": {"sensor.t": ["30", {}]}}, ADV, {"set": {"sensor.t": ["2", {}]}}, {"advance": 3}]},
    {"name": "template error", "yaml": "trigger: template\nvalue_template: \"{{ states('sensor.t') | float > 22 }}\"\n",
     "steps": [{"set": {"sensor.t": ["abc", {}]}}, {"set": {"sensor.t": ["23", {}]}}, {"set": {"sensor.t": ["20", {}]}},
               {"set": {"sensor.t": ["25", {}]}}]},
    {"name": "template variables", "yaml": "trigger: template\nvalue_template: \"{{ is_state(e, 'off') }}\"\n",
     "variables": {"e": "light.b"}, "steps": [{"set": {"light.b": ["on", {}]}}, {"set": {"light.b": ["off", {}]}}]},
    # 5h: sun (sunrise ~12:41 UTC, sunset ~03:00 UTC the next day), zone,
    # geo_location, tag, persistent_notification and webhook.
    {"name": "sun legacy sunrise", "yaml": "trigger: sun\nevent: sunrise\nid: s\n",
     "steps": [{"advance": 3600}, {"advance": 86400}, {"remove": True}, {"advance": 86400}]},
    {"name": "sun legacy sunset offset", "yaml": "trigger: sun\nevent: SUNSET\noffset: '-01:00:00'\n",
     "steps": [{"advance": 50000}, {"advance": 4000}]},
    {"name": "sun legacy options", "yaml": "trigger: sun\noptions:\n  event: sunrise\n  offset: 600\n",
     "steps": [{"advance": 4000}]},
    {"name": "sun legacy bad event", "yaml": "trigger: sun\nevent: noon\n", "steps": []},
    {"name": "sun legacy no event", "yaml": "trigger: sun\n", "steps": []},
    {"name": "sun legacy extra", "yaml": "trigger: sun\nevent: sunset\nfoo: 1\n", "steps": []},
    {"name": "sun sunrise before", "yaml": "trigger: sun.sunrise\noptions:\n  offset: '00:10:00'\n  offset_type: before\n",
     "steps": [{"advance": 3600}]},
    {"name": "sun sunrise after", "yaml": "trigger: sun.sunrise\noptions:\n  offset: 120\n  offset_type: after\n",
     "steps": [{"advance": 3600}]},
    {"name": "sun sunset", "yaml": "trigger: sun.sunset\nalias: evening\n", "steps": [{"advance": 54000}]},
    {"name": "sun solar noon", "yaml": "trigger: sun.solar_noon\n", "steps": [{"advance": 30000}]},
    {"name": "sun solar midnight", "yaml": "trigger: sun.solar_midnight\n", "steps": [{"advance": 72000}]},
    {"name": "sun dawn nautical", "yaml": "trigger: sun.dawn\noptions:\n  type: nautical\n", "steps": [{"advance": 86400}]},
    {"name": "sun dusk", "yaml": "trigger: sun.dusk\n", "steps": [{"advance": 57600}]},
    {"name": "sun golden hour started", "yaml": "trigger: sun.golden_hour_started\n",
     "steps": [{"advance": 3600}, {"advance": 30000}, {"advance": 30000}]},
    {"name": "sun blue hour ended evening", "yaml": "trigger: sun.blue_hour_ended\noptions:\n  period: evening\n",
     "steps": [{"advance": 60000}]},
    {"name": "sun bad offset type", "yaml": "trigger: sun.sunrise\noptions:\n  offset_type: sideways\n", "steps": []},
    {"name": "sun bad dawn type", "yaml": "trigger: sun.dawn\noptions:\n  type: x\n", "steps": []},
    {"name": "sun bad option", "yaml": "trigger: sun.sunset\noptions:\n  event: sunset\n", "steps": []},
    {"name": "sun unknown", "yaml": "trigger: sun.nope\n", "steps": []},
    {"name": "sun midnight sun ended", "yaml": "trigger: sun.midnight_sun_ended\n",
     "steps": [{"advance": 3600}, {"location": [70, 20]}, {"advance": 4320000}]},
    {"name": "sun polar night started", "yaml": "trigger: sun.polar_night_started\noptions:\n  offset: 60\n",
     "steps": [{"location": [70, 20]}, {"advance": 14688000}]},
    {"name": "zone enter", "yaml": "trigger: zone\nentity_id: device_tracker.p\nzone: zone.home\n",
     "states": ZONE_STATES,
     "steps": [{"set": {"device_tracker.p": ["home", {"latitude": 32.8734, "longitude": -117.2274, "gps_accuracy": 0}]}},
               {"set": {"device_tracker.p": ["home", {"latitude": 32.8735, "longitude": -117.2274, "gps_accuracy": 0}]}},
               {"set": {"device_tracker.p": ["not_home", {"latitude": 33.0, "longitude": -117.0}]}},
               {"set": {"device_tracker.p": ["home", {"latitude": 32, "longitude": -117}]}},
               {"set": {"device_tracker.p": ["home", {"in_zones": ["zone.home"]}]}}]},
    {"name": "zone leave options", "yaml": "trigger: zone\noptions:\n  entity_id: [person.q, device_tracker.p]\n  zone: zone.home\n  event: leave\n",
     "states": ZONE_STATES,
     "steps": [{"set": {"person.q": ["not_home", {"in_zones": []}]}},
               {"set": {"device_tracker.p": ["home", {"latitude": 32.8734, "longitude": -117.2274}]}},
               {"set": {"device_tracker.p": ["away", {"latitude": 33.0, "longitude": -117.0}]}},
               {"delete": "person.q"}]},
    {"name": "zone missing zone", "yaml": "trigger: zone\nentity_id: device_tracker.p\nzone: zone.nowhere\n",
     "states": ZONE_STATES,
     "steps": [{"set": {"device_tracker.p": ["home", {"latitude": 32.8734, "longitude": -117.2274}]}}]},
    {"name": "zone bad event", "yaml": "trigger: zone\nentity_id: device_tracker.p\nzone: zone.home\nevent: stay\n", "steps": []},
    {"name": "zone bad zone", "yaml": "trigger: zone\nentity_id: device_tracker.p\nzone: [zone.a, zone.b]\n", "steps": []},
    {"name": "zone new style", "yaml": "trigger: zone.nope\n", "steps": []},
    {"name": "geo location enter", "yaml": "trigger: geo_location\nsource: USGS\nzone: zone.home\n",
     "states": ZONE_STATES,
     "steps": [{"set": {"geo_location.q": ["5", {"latitude": 32.8734, "longitude": -117.2274, "source": "usgs"}]}},
               {"set": {"geo_location.r": ["1", {"latitude": 32.8734, "longitude": -117.2274, "source": "usgs"}]}},
               {"set": {"geo_location.s": ["1", {"latitude": 32.8734, "longitude": -117.2274, "source": "other"}]}},
               {"delete": "geo_location.r"}]},
    {"name": "geo location leave missing zone", "yaml": "trigger: geo_location\nsource: usgs\nzone: zone.gone\nevent: leave\n",
     "states": ZONE_STATES,
     "steps": [{"set": {"geo_location.q": ["5", {"latitude": 1.0, "longitude": 1.0, "source": "usgs"}]}}]},
    {"name": "geo location bad zone", "yaml": "trigger: geo_location\nsource: usgs\nzone: light.a\n", "steps": []},
    {"name": "tag", "yaml": "trigger: tag\ntag_id: abc\n",
     "steps": [{"event": ["tag_scanned", {"tag_id": "abc", "device_id": "d1"}]}, {"event": ["tag_scanned", {"tag_id": "x"}]}]},
    {"name": "tag devices", "yaml": "trigger: tag\ntag_id: [abc, 12]\ndevice_id: d2\n",
     "steps": [{"event": ["tag_scanned", {"tag_id": "abc", "device_id": "d1"}]},
               {"event": ["tag_scanned", {"tag_id": "12", "device_id": "d2"}]}]},
    {"name": "tag missing id", "yaml": "trigger: tag\n", "steps": []},
    {"name": "notification added", "yaml": "trigger: persistent_notification\nupdate_type: added\n",
     "steps": [{"notify": ["create", "hello", "Hi", "n1"]}, {"notify": ["create", "again", None, "n1"]},
               {"notify": ["dismiss", "n1"]}]},
    {"name": "notification id", "yaml": "trigger: persistent_notification\nnotification_id: n2\nupdate_type: [removed, updated]\n",
     "steps": [{"notify": ["create", "a", None, "n1"]}, {"notify": ["create", "b", None, "n2"]},
               {"notify": ["create", "c", "T", "n2"]}, {"notify": ["dismiss", "n1"]}, {"notify": ["dismiss", "n2"]}]},
    {"name": "notification any", "yaml": "trigger: persistent_notification\n",
     "steps": [{"notify": ["create", "a", None, "n1"]}, {"notify": ["dismiss", "n1"]}]},
    {"name": "notification bad type", "yaml": "trigger: persistent_notification\nupdate_type: gone\n", "steps": []},
    {"name": "notification bad id", "yaml": "trigger: persistent_notification\nnotification_id: 5\n", "steps": []},
    {"name": "webhook", "yaml": "trigger: webhook\nwebhook_id: hook1\nallowed_methods: [post, PUT]\nid: w\n",
     "steps": [{"webhook": ["hook1", "POST", "application/json", "{\"a\": [1, 2]}", "x=1&y=a+b&x=2"]},
               {"webhook": ["hook1", "PUT", "application/x-www-form-urlencoded", "a=1&b=two%21&a=3", ""]},
               {"webhook": ["hook1", "POST", "application/json", "", "flag"]},
               {"webhook": ["hook1", "GET", "", "", ""]},
               {"webhook": ["other", "POST", "application/json", "{}", ""]},
               {"remove": True},
               {"webhook": ["hook1", "POST", "application/json", "{}", ""]}]},
    {"name": "webhook template", "yaml": "trigger: webhook\nwebhook_id: \"{{ hid }}\"\nlocal_only: false\n",
     "variables": {"hid": "h2"}, "steps": [{"webhook": ["h2", "POST", "", "body", ""]}]},
    {"name": "webhook two triggers", "yaml": "- trigger: webhook\n  webhook_id: h3\n- trigger: webhook\n  webhook_id: h3\n  id: second\n",
     "steps": [{"webhook": ["h3", "POST", "application/json", "[1]", ""]}]},
    {"name": "webhook duplicate methods", "yaml": "trigger: webhook\nwebhook_id: h\nallowed_methods: [POST, post]\n", "steps": []},
    {"name": "webhook bad method", "yaml": "trigger: webhook\nwebhook_id: h\nallowed_methods: DELETE\n", "steps": []},
    {"name": "invalid platform", "yaml": "trigger: nope_not_here\n", "steps": []},
    {"name": "no trigger support", "yaml": "trigger: http\n", "steps": []},
    {"name": "new style only", "yaml": "trigger: light\n", "steps": []},
    {"name": "new style unknown", "yaml": "trigger: homeassistant.nope\n", "steps": []},
]


def enc_run(v):
    if isinstance(v, State):
        return {"!state": [v.entity_id, v.state, enc_run(dict(v.attributes))]}
    if isinstance(v, Event):
        return {"!event": [v.event_type, enc_run(dict(v.data)), v.context.id == CTX]}
    if isinstance(v, datetime):
        return {"!dt": v.isoformat(timespec="seconds")}
    if isinstance(v, Mapping):
        # A webhook's query and form data (MultiDictProxy) as dict() sees
        # them: the first value of each key.
        return {str(k): enc_run(x) for k, x in dict(v).items()}
    if isinstance(v, (list, tuple)):
        return [enc_run(x) for x in v]
    return enc(v)


TRIGGER_LOGGERS = ("homeassistant.components.homeassistant.triggers", "homeassistant.components.template.trigger",
                   "homeassistant.helpers.trigger", "homeassistant.components.sun.trigger",
                   "homeassistant.components.zone.trigger", "homeassistant.components.geo_location.trigger",
                   "homeassistant.components.persistent_notification.trigger")


async def record_triggers(cap):
    out = []
    for case in TRIGGER_CASES:
        states = {**TRIG_STATES, **case.get("states", {})}
        rec = {"name": case["name"], "yaml": case["yaml"], "variables": case.get("variables"), "states": states,
               "steps": []}
        with freeze_time(START) as frozen:
            async with async_test_home_assistant() as hass:
                await hass.config.async_set_time_zone("US/Pacific")
                ctx = Context(id=CTX, user_id="u1")
                for eid, (st, attrs) in states.items():
                    hass.states.async_set(eid, st, attrs)
                if any("notify" in step for step in case["steps"]):
                    await async_setup_component(hass, "persistent_notification", {})
                await hass.async_block_till_done()
                calls, cb_logs = [], []
                cap.lines.clear()
                try:
                    validated = await trigger.async_validate_trigger_config(
                        hass, cv.TRIGGER_SCHEMA(parse_yaml(case["yaml"])))
                    rec["validated"] = enc(validated)
                except probatio.Invalid as err:
                    rec["error"] = str(err)
                except Exception as err:  # noqa: BLE001
                    rec["error"] = f"{type(err).__name__}: {err}"
                remove = None
                if "error" not in rec:
                    @callback
                    def action(run_variables, context=None):
                        calls.append({"vars": enc_run(run_variables), "context": context is not None and context.id == CTX})

                    def log_cb(level, msg, **kwargs):
                        cb_logs.append(f"{logging.getLevelName(level)} {msg}")

                    remove = await trigger.async_initialize_triggers(
                        hass, validated, action, "test", "Test Name", log_cb, variables=case.get("variables"))
                    await settle()
                    rec["attached"] = remove is not None
                    rec["init_logs"] = list(cb_logs) + [x for x in cap.lines if x.split(" ")[1].startswith(TRIGGER_LOGGERS)]
                    for step in case["steps"]:
                        calls.clear()
                        cb_logs.clear()
                        cap.lines.clear()
                        if "set" in step:
                            for eid, (st, attrs) in step["set"].items():
                                hass.states.async_set(eid, st, attrs, context=ctx)
                        elif "delete" in step:
                            hass.states.async_remove(step["delete"], context=ctx)
                        elif "event" in step:
                            hass.bus.async_fire(step["event"][0], step["event"][1], context=ctx)
                        elif "advance" in step:
                            frozen.tick(timedelta(seconds=step["advance"]))
                            async_fire_time_changed(hass)
                        elif "remove" in step and remove is not None:
                            remove()
                            remove = None
                        elif "location" in step:
                            lat, lon = step["location"]
                            await hass.config.async_update(latitude=lat, longitude=lon)
                        elif "notify" in step:
                            op, *args = step["notify"]
                            if op == "create":
                                persistent_notification.async_create(hass, args[0], args[1], args[2])
                            else:
                                persistent_notification.async_dismiss(hass, args[0])
                        elif "webhook" in step:
                            hook_id, method, ctype, body, query = step["webhook"]
                            await webhook.async_handle_webhook(hass, hook_id, MockRequest(
                                content=body.encode(), mock_source="golden", method=method,
                                headers={"Content-Type": ctype} if ctype else {}, query_string=query,
                                remote="127.0.0.1"))
                        await settle()
                        await hass.async_block_till_done()
                        rec["steps"].append({"step": step, "calls": list(calls),
                                             "logs": list(cb_logs) + [x for x in cap.lines if x.split(" ")[1].startswith(TRIGGER_LOGGERS)]})
                if remove is not None:
                    remove()
                await hass.async_stop(force=True)
        out.append(rec)
    return out


class Capture(logging.Handler):
    def __init__(self):
        super().__init__(logging.DEBUG)
        self.lines = []

    def emit(self, record):
        if record.name.startswith(("homeassistant.helpers.script",) + TRIGGER_LOGGERS):
            self.lines.append(f"{record.levelname} {record.name}: {record.getMessage()}")


# entity.json: new-style entity triggers and conditions
# (helpers/trigger/entity_trigger.py, helpers/condition/entity_condition.py)
# over the ENTITY_REGISTRY fixture (a config entry "demo", areas, labels,
# devices and registry entries) and ENTITY_STATES. Trigger cases record as
# triggers.json does; condition cases record async_check results at
# {"check": vars} steps. Steps add {"area": [entity_id, area_id]} (an
# entity registry update). "issues" are the homeassistant repair issue ids
# after validation.
ENTITY_REGISTRY = {
    "areas": ["Hall", "Garage"],
    "labels": ["Doors"],
    "devices": [{"name": "Front", "area_id": "hall"}],
    "entities": [
        {"entity_id": "binary_sensor.front_door", "device": "Front"},
        {"entity_id": "binary_sensor.front_diag", "device": "Front", "entity_category": "diagnostic"},
        {"entity_id": "binary_sensor.back_door"},
        {"entity_id": "cover.garage_door", "area_id": "garage", "labels": ["doors"]},
        {"entity_id": "binary_sensor.hall_motion", "area_id": "hall"},
    ],
}

ENTITY_STATES = {
    "binary_sensor.front_door": ["off", {"device_class": "door"}],
    "binary_sensor.front_diag": ["off", {"device_class": "door"}],
    "binary_sensor.back_door": ["off", {"device_class": "door"}],
    "binary_sensor.hall_motion": ["off", {"device_class": "motion"}],
    "cover.front": ["closed", {"device_class": "door", "is_closed": True}],
    "cover.garage_door": ["closed", {"device_class": "garage", "is_closed": True}],
    "light.a": ["off", {}],
    "lock.a": ["unlocked", {}],
    "switch.s": ["off", {}],
    "input_boolean.ib": ["off", {}],
    "valve.v": ["closed", {"is_closed": True}],
    "event.e": ["unknown", {"event_type": None, "event_types": ["press", "hold"]}],
    "scene.s": ["unknown", {}],
    "select.s": ["a", {"options": ["a", "b"]}],
    "input_select.i": ["a", {"options": ["a", "b"]}],
    "text.t": ["hi", {}],
    "humidifier.h": ["on", {"mode": "normal", "action": "idle", "supported_features": 1}],
    "humidifier.nomodes": ["on", {"mode": "normal", "supported_features": 0}],
    "alarm_control_panel.a": ["disarmed", {"supported_features": 2}],
    "alarm_control_panel.b": ["disarmed", {"supported_features": 1}],
    "timer.t": ["idle", {"last_transition": None}],
    "schedule.s": ["off", {"next_event": "2026-06-15T13:00:00+00:00"}],
    "water_heater.w": ["off", {}],
    "climate.c": ["off", {"hvac_action": "off"}],
    "update.u": ["off", {}],
    "sensor.t1": ["20", {"device_class": "temperature", "unit_of_measurement": "°C"}],
    "sensor.t2": ["60", {"device_class": "temperature", "unit_of_measurement": "°F"}],
    "sensor.lim": ["21", {"unit_of_measurement": "°C"}],
    "sensor.pct": ["50", {"unit_of_measurement": "%"}],
    "sensor.bat": ["50", {"device_class": "battery", "unit_of_measurement": "%"}],
    "sensor.lux": ["100", {"device_class": "illuminance", "unit_of_measurement": "lx"}],
    "sensor.pw": ["500", {"device_class": "power", "unit_of_measurement": "W"}],
    "sensor.hum": ["40", {"device_class": "humidity", "unit_of_measurement": "%"}],
    "sensor.moist": ["30", {"device_class": "moisture", "unit_of_measurement": "%"}],
    "light.b": ["on", {"brightness": 128}],
    "climate.t": ["heat", {"current_temperature": 20, "temperature": 21, "temperature_unit": "°C", "humidity": 45,
                           "current_humidity": 40}],
    "counter.c": ["3", {}],
    "water_heater.h": ["eco", {"temperature": 50, "temperature_unit": "°C", "current_temperature": 45}],
    "weather.w": ["sunny", {"temperature": 68, "temperature_unit": "°F", "humidity": 50}],
    "humidifier.t": ["on", {"humidity": 50}],
    "button.b": ["unknown", {}],
    "input_button.ib": ["unknown", {}],
    "event.btn": ["unknown", {"device_class": "button", "event_type": None,
                               "event_types": ["single_press", "press_end", "long_press_start", "long_press_end"]}],
    "event.btn_start": ["unknown", {"device_class": "button", "event_type": None,
                                     "event_types": ["press_start", "long_press_end"]}],
    "event.bell": ["unknown", {"device_class": "doorbell", "event_type": None, "event_types": ["ring"]}],
    "counter.c2": ["3", {"initial": 1, "minimum": 0, "maximum": 5}],
    "person.p": ["home", {"in_zones": ["zone.home"]}],
    "device_tracker.dt": ["not_home", {"in_zones": []}],
    "zone.home": ["1", {"latitude": 32.87336, "longitude": -117.22743, "radius": 100}],
    "zone.work": ["0", {"latitude": 33.0, "longitude": -117.0, "radius": 100}],
    "sun.sun": ["above_horizon", {"elevation": 10.0}],
    "sensor.deg": ["15", {"unit_of_measurement": "°"}],
}

DOORS = "target:\n  entity_id: [binary_sensor.front_door, binary_sensor.back_door, cover.front, binary_sensor.hall_motion]\n"
FRONT_ON = {"set": {"binary_sensor.front_door": ["on", {"device_class": "door"}]}}
FRONT_OFF = {"set": {"binary_sensor.front_door": ["off", {"device_class": "door"}]}}
BACK_ON = {"set": {"binary_sensor.back_door": ["on", {"device_class": "door"}]}}
BACK_OFF = {"set": {"binary_sensor.back_door": ["off", {"device_class": "door"}]}}
CHK = {"check": {}}


def _st(eid, state, attrs=None):
    return {"set": {eid: [state, {**ENTITY_STATES.get(eid, [None, {}])[1], **(attrs or {})}]}}


ENTITY_CASES = [
    {"kind": "trigger", "name": "door opened", "yaml": "trigger: door.opened\n" + DOORS,
     "steps": [FRONT_ON, _st("binary_sensor.front_door", "on", {"x": 1}), _st("binary_sensor.back_door", "unavailable"),
               BACK_ON, _st("cover.front", "open", {"is_closed": False}), _st("binary_sensor.hall_motion", "on"),
               _st("cover.front", "closed", {"is_closed": None}), _st("cover.front", "open", {"is_closed": False})]},
    {"kind": "trigger", "name": "door closed all", "yaml": "trigger: door.closed\noptions:\n  behavior: all\n" + DOORS,
     "steps": [FRONT_ON, BACK_ON, FRONT_OFF, BACK_OFF, FRONT_ON, _st("cover.front", "unavailable"), FRONT_OFF]},
    {"kind": "trigger", "name": "door opened first for",
     "yaml": "trigger: door.opened\noptions:\n  behavior: first\n  for: 5\n" + DOORS,
     "steps": [FRONT_ON, {"advance": 3}, BACK_ON, {"advance": 3}, FRONT_OFF, BACK_OFF, FRONT_ON, {"advance": 2},
               FRONT_OFF, {"advance": 5}]},
    {"kind": "trigger", "name": "door opened each for", "yaml": "trigger: door.opened\noptions:\n  for:\n    seconds: 2\n" + DOORS,
     "steps": [FRONT_ON, BACK_ON, {"advance": 1}, _st("binary_sensor.back_door", "unavailable"), {"advance": 2}, {"remove": True},
               FRONT_OFF, FRONT_ON, {"advance": 3}]},
    {"kind": "trigger", "name": "door opened all for", "yaml": "trigger: door.opened\noptions:\n  behavior: all\n  for: 2\n"
     "target:\n  entity_id: [binary_sensor.front_door, binary_sensor.back_door]\n",
     "steps": [FRONT_ON, BACK_ON, {"advance": 1}, FRONT_OFF, {"advance": 2}, FRONT_ON, {"advance": 3}]},
    {"kind": "trigger", "name": "door area", "yaml": "trigger: door.opened\ntarget:\n  area_id: hall\n",
     "steps": [_st("binary_sensor.front_diag", "on"), _st("binary_sensor.hall_motion", "on"), FRONT_ON]},
    {"kind": "trigger", "name": "garage label", "yaml": "trigger: garage_door.opened\ntarget:\n  label_id: doors\n",
     "steps": [_st("cover.garage_door", "open", {"is_closed": False}), _st("cover.front", "open", {"is_closed": False})]},
    {"kind": "trigger", "name": "door area moved", "yaml": "trigger: door.opened\ntarget:\n  area_id: garage\n",
     "steps": [BACK_ON, BACK_OFF, {"area": ["binary_sensor.back_door", "garage"]}, BACK_ON, BACK_OFF,
               {"area": ["binary_sensor.back_door", None]}, BACK_ON]},
    {"kind": "trigger", "name": "door exclude", "yaml": "trigger: door.opened\ntarget:\n  area_id: hall\n  exclude:\n    entity_id: binary_sensor.front_door\n",
     "steps": [FRONT_ON]},
    {"kind": "trigger", "name": "behavior any", "yaml": "trigger: door.opened\noptions:\n  behavior: any\n" + DOORS, "steps": []},
    {"kind": "trigger", "name": "behavior last", "yaml": "trigger: door.opened\noptions:\n  behavior: last\n" + DOORS, "steps": []},
    {"kind": "trigger", "name": "no target", "yaml": "trigger: door.opened\n", "steps": []},
    {"kind": "trigger", "name": "empty target", "yaml": "trigger: door.opened\ntarget: {}\n", "steps": []},
    {"kind": "trigger", "name": "bad behavior", "yaml": "trigger: door.opened\noptions:\n  behavior: most\n" + DOORS, "steps": []},
    {"kind": "trigger", "name": "bad for", "yaml": "trigger: door.opened\noptions:\n  for: -1\n" + DOORS, "steps": []},
    {"kind": "trigger", "name": "extra option", "yaml": "trigger: door.opened\noptions:\n  x: 1\n" + DOORS, "steps": []},
    {"kind": "trigger", "name": "top level field", "yaml": "trigger: door.opened\nbehavior: all\n" + DOORS, "steps": []},
    {"kind": "trigger", "name": "unknown key", "yaml": "trigger: door.ajar\n" + DOORS, "steps": []},
    {"kind": "trigger", "name": "legacy key", "yaml": "trigger: door\n" + DOORS, "steps": []},
    {"kind": "trigger", "name": "light on off", "yaml": "- trigger: light.turned_on\n  target:\n    entity_id: light.a\n"
     "- trigger: light.turned_off\n  id: 'off'\n  target:\n    entity_id: light.a\n",
     "steps": [_st("light.a", "on"), _st("light.a", "on", {"brightness": 3}), _st("light.a", "off"), _st("light.a", "unknown"),
               _st("light.a", "on")]},
    {"kind": "trigger", "name": "lock locked", "yaml": "trigger: lock.locked\ntarget:\n  entity_id: lock.a\n",
     "steps": [_st("lock.a", "locking"), _st("lock.a", "locked"), _st("lock.a", "unlocked")]},
    {"kind": "trigger", "name": "switch input boolean", "yaml": "trigger: switch.turned_on\ntarget:\n  entity_id: [switch.s, input_boolean.ib, light.a]\n",
     "steps": [_st("input_boolean.ib", "on"), _st("switch.s", "on"), _st("light.a", "on")]},
    {"kind": "trigger", "name": "valve opened", "yaml": "trigger: valve.opened\ntarget:\n  entity_id: valve.v\n",
     "steps": [_st("valve.v", "opening", {"is_closed": True}), _st("valve.v", "open", {"is_closed": False}),
               _st("valve.v", "closed", {"is_closed": None}), _st("valve.v", "open", {"is_closed": False})]},
    {"kind": "trigger", "name": "event received", "yaml": "trigger: event.received\noptions:\n  event_type: press\ntarget:\n  entity_id: event.e\n",
     "steps": [_st("event.e", "2026-06-15T12:00:01.000+00:00", {"event_type": "press"}),
               _st("event.e", "2026-06-15T12:00:02.000+00:00", {"event_type": "hold"}),
               _st("event.e", "2026-06-15T12:00:03.000+00:00", {"event_type": "press"}),
               _st("event.e", "unavailable"), _st("event.e", "2026-06-15T12:00:04.000+00:00", {"event_type": "press"})]},
    {"kind": "trigger", "name": "event no type", "yaml": "trigger: event.received\ntarget:\n  entity_id: event.e\n", "steps": []},
    {"kind": "trigger", "name": "event behavior", "yaml": "trigger: event.received\noptions:\n  event_type: [press]\n  behavior: all\ntarget:\n  entity_id: event.e\n", "steps": []},
    {"kind": "trigger", "name": "scene activated", "yaml": "trigger: scene.activated\ntarget:\n  entity_id: scene.s\n",
     "steps": [_st("scene.s", "2026-06-15T12:00:01.000+00:00"), _st("scene.s", "2026-06-15T12:00:01.000+00:00", {"x": 1}),
               _st("scene.s", "unavailable"), _st("scene.s", "2026-06-15T12:00:02.000+00:00")]},
    {"kind": "trigger", "name": "selection changed", "yaml": "trigger: select.selection_changed\ntarget:\n  entity_id: [select.s, input_select.i]\n",
     "steps": [_st("select.s", "b"), _st("input_select.i", "b"), _st("select.s", "unknown"), _st("select.s", "a")]},
    {"kind": "trigger", "name": "text changed", "yaml": "trigger: text.changed\ntarget:\n  entity_id: text.t\n",
     "steps": [_st("text.t", "ho"), _st("text.t", "ho", {"x": 1})]},
    {"kind": "trigger", "name": "humidifier mode", "yaml": "trigger: humidifier.mode_changed\noptions:\n  mode: [eco, away]\ntarget:\n  entity_id: [humidifier.h, humidifier.nomodes]\n",
     "steps": [_st("humidifier.h", "on", {"mode": "eco"}), _st("humidifier.h", "on", {"mode": "away"}), _st("humidifier.h", "on", {"mode": "normal"}),
               _st("humidifier.nomodes", "on", {"mode": "eco"})]},
    {"kind": "trigger", "name": "humidifier mode missing", "yaml": "trigger: humidifier.mode_changed\ntarget:\n  entity_id: humidifier.h\n", "steps": []},
    {"kind": "trigger", "name": "humidifier action", "yaml": "trigger: humidifier.started_drying\ntarget:\n  entity_id: humidifier.h\n",
     "steps": [_st("humidifier.h", "on", {"action": "drying"}), _st("humidifier.h", "off", {"action": "drying"})]},
    {"kind": "trigger", "name": "alarm armed away", "yaml": "trigger: alarm_control_panel.armed_away\ntarget:\n  entity_id: [alarm_control_panel.a, alarm_control_panel.b]\n",
     "steps": [_st("alarm_control_panel.a", "armed_away"), _st("alarm_control_panel.b", "armed_away")]},
    {"kind": "trigger", "name": "alarm armed", "yaml": "trigger: alarm_control_panel.armed\ntarget:\n  entity_id: alarm_control_panel.a\n",
     "steps": [_st("alarm_control_panel.a", "arming"), _st("alarm_control_panel.a", "armed_home"), _st("alarm_control_panel.a", "armed_away")]},
    {"kind": "trigger", "name": "timer started", "yaml": "trigger: timer.started\ntarget:\n  entity_id: timer.t\n",
     "steps": [_st("timer.t", "active", {"last_transition": "started"}), _st("timer.t", "paused", {"last_transition": "paused"}),
               _st("timer.t", "active", {"last_transition": "started"})]},
    {"kind": "trigger", "name": "schedule block started", "yaml": "trigger: schedule.block_started\ntarget:\n  entity_id: schedule.s\n",
     "steps": [_st("schedule.s", "on", {"next_event": "2026-06-15T14:00:00+00:00"}),
               _st("schedule.s", "on", {"next_event": "2026-06-15T15:00:00+00:00"}),
               _st("schedule.s", "on", {"next_event": "2026-06-15T15:00:00+00:00", "x": 1})]},
    {"kind": "trigger", "name": "water heater on", "yaml": "trigger: water_heater.turned_on\ntarget:\n  entity_id: water_heater.w\n",
     "steps": [_st("water_heater.w", "eco"), _st("water_heater.w", "gas"), _st("water_heater.w", "off"), _st("water_heater.w", "unknown")]},
    {"kind": "trigger", "name": "climate on", "yaml": "trigger: climate.turned_on\ntarget:\n  entity_id: climate.c\n",
     "steps": [_st("climate.c", "heat"), _st("climate.c", "cool"), _st("climate.c", "off"), _st("climate.c", "dry")]},
    {"kind": "trigger", "name": "trigger variables", "yaml": "trigger: update.became_available\nvariables:\n  e: '{{ trigger.entity_id }}'\ntarget:\n  entity_id: update.u\n",
     "steps": [_st("update.u", "on")]},
    {"kind": "trigger", "name": "temperature changed", "yaml": "trigger: temperature.changed\noptions:\n  threshold:\n    type: any\n"
     "target:\n  entity_id: [sensor.t1, sensor.t2, sensor.lim, climate.t, weather.w]\n",
     "steps": [_st("sensor.t1", "21"), _st("sensor.t1", "21", {"x": 1}), _st("sensor.t2", "72"), _st("sensor.t1", "abc"),
               _st("sensor.t1", "22"), _st("climate.t", "heat", {"current_temperature": 22}), _st("weather.w", "sunny", {"temperature": 70}),
               _st("sensor.lim", "30"), _st("sensor.t1", "unavailable"), _st("sensor.t1", "23"),
               _st("sensor.t1", "24", {"unit_of_measurement": "lx"}), _st("sensor.t1", "24")]},
    {"kind": "trigger", "name": "temperature changed above", "yaml": "trigger: temperature.changed\noptions:\n  threshold:\n    type: above\n"
     "    value:\n      number: 70\n      unit_of_measurement: °F\ntarget:\n  entity_id: sensor.t1\n",
     "steps": [_st("sensor.t1", "21"), _st("sensor.t1", "22"), _st("sensor.t1", "20")]},
    {"kind": "trigger", "name": "temperature crossed", "yaml": "trigger: temperature.crossed_threshold\noptions:\n  threshold:\n    type: above\n"
     "    value:\n      number: 21\n      unit_of_measurement: °C\ntarget:\n  entity_id: [sensor.t1, sensor.t2]\n",
     "steps": [_st("sensor.t1", "22"), _st("sensor.t1", "23"), _st("sensor.t1", "20"), _st("sensor.t2", "75"), _st("sensor.t2", "60"),
               _st("sensor.t1", "300", {"unit_of_measurement": "K"})]},
    {"kind": "trigger", "name": "temperature crossed between entity", "yaml": "trigger: temperature.crossed_threshold\noptions:\n  threshold:\n"
     "    type: between\n    value_min:\n      entity: sensor.lim\n    value_max:\n      number: 25\n      unit_of_measurement: °C\n"
     "target:\n  entity_id: sensor.t1\n",
     "steps": [_st("sensor.t1", "22"), _st("sensor.t1", "26"), _st("sensor.lim", "abc"), _st("sensor.t1", "23"), _st("sensor.t1", "30"),
               _st("sensor.lim", "70", {"unit_of_measurement": "°F"}), _st("sensor.t1", "22"), _st("sensor.t1", "30"),
               _st("sensor.lim", "5", {"unit_of_measurement": "lx"}), _st("sensor.t1", "22")]},
    {"kind": "trigger", "name": "temperature crossed all for", "yaml": "trigger: temperature.crossed_threshold\noptions:\n  behavior: all\n  for: 5\n"
     "  threshold:\n    type: below\n    value:\n      number: 15\n      unit_of_measurement: °C\ntarget:\n  entity_id: [sensor.t1, climate.t]\n",
     "steps": [_st("sensor.t1", "10"), _st("climate.t", "heat", {"current_temperature": 12}), {"advance": 3},
               _st("climate.t", "heat", {"current_temperature": None}), {"advance": 3}, _st("climate.t", "heat", {"current_temperature": 20}),
               _st("climate.t", "heat", {"current_temperature": 11}), {"advance": 6}]},
    {"kind": "trigger", "name": "power crossed", "yaml": "trigger: power.crossed_threshold\noptions:\n  threshold:\n    type: above\n"
     "    value:\n      number: 1\n      unit_of_measurement: kW\ntarget:\n  entity_id: sensor.pw\n",
     "steps": [_st("sensor.pw", "1500"), _st("sensor.pw", "2", {"unit_of_measurement": "kW"}), _st("sensor.pw", "0.5", {"unit_of_measurement": "kW"}),
               _st("sensor.pw", "1.2", {"unit_of_measurement": "kW"}), _st("sensor.pw", "5", {"unit_of_measurement": "lx"}),
               _st("sensor.pw", "1500", {"unit_of_measurement": "W"})]},
    {"kind": "trigger", "name": "brightness crossed", "yaml": "- trigger: light.brightness_crossed_threshold\n  options:\n    threshold:\n"
     "      type: above\n      value:\n        number: 60\n  target:\n    entity_id: [light.b, light.a]\n"
     "- trigger: light.brightness_changed\n  id: changed\n  options:\n    threshold:\n      type: below\n      value:\n        entity: sensor.pct\n"
     "  target:\n    entity_id: light.b\n",
     "steps": [_st("light.b", "on", {"brightness": 200}), _st("light.b", "on", {"brightness": 100}), _st("light.b", "on", {"brightness": 90}),
               _st("sensor.pct", "30"), _st("light.b", "on", {"brightness": 60}), _st("sensor.pct", "30", {"unit_of_measurement": "lx"}),
               _st("light.b", "on", {"brightness": 50}), _st("light.b", "off", {"brightness": None}), _st("light.b", "on", {"brightness": 255})]},
    {"kind": "trigger", "name": "battery level", "yaml": "trigger: battery.level_changed\noptions:\n  threshold:\n    type: below\n"
     "    value:\n      number: 20\ntarget:\n  entity_id: sensor.bat\n",
     "steps": [_st("sensor.bat", "15"), _st("sensor.bat", "10"), _st("sensor.bat", "30"), _st("sensor.bat", "5", {"unit_of_measurement": "V"})]},
    {"kind": "trigger", "name": "illuminance outside", "yaml": "trigger: illuminance.crossed_threshold\noptions:\n  threshold:\n    type: outside\n"
     "    value_min:\n      number: 50\n    value_max:\n      number: 200\ntarget:\n  entity_id: sensor.lux\n",
     "steps": [_st("sensor.lux", "250"), _st("sensor.lux", "20"), _st("sensor.lux", "60"), _st("sensor.lux", "10")]},
    {"kind": "trigger", "name": "climate targets", "yaml": "- trigger: climate.target_temperature_changed\n  options:\n    threshold:\n      type: any\n"
     "  target:\n    entity_id: climate.t\n"
     "- trigger: climate.target_humidity_crossed_threshold\n  id: hum\n  options:\n    threshold:\n      type: above\n      value:\n        number: 50\n"
     "  target:\n    entity_id: climate.t\n",
     "steps": [_st("climate.t", "heat", {"temperature": 22}), _st("climate.t", "heat", {"temperature": 72, "temperature_unit": "°F"}),
               _st("climate.t", "heat", {"humidity": 55}), _st("climate.t", "heat", {"humidity": None}), _st("climate.t", "heat", {"humidity": 60})]},
    {"kind": "trigger", "name": "water heater target", "yaml": "trigger: water_heater.target_temperature_crossed_threshold\noptions:\n  threshold:\n"
     "    type: below\n    value:\n      number: 45\n      unit_of_measurement: °C\ntarget:\n  entity_id: water_heater.h\n",
     "steps": [_st("water_heater.h", "eco", {"temperature": 40}), _st("water_heater.h", "eco", {"temperature": 50}),
               _st("water_heater.h", "eco", {"temperature": 100, "temperature_unit": "°F"})]},
    {"kind": "trigger", "name": "humidity moisture", "yaml": "- trigger: humidity.changed\n  options:\n    threshold:\n      type: any\n"
     "  target:\n    entity_id: [sensor.hum, climate.t, humidifier.t, weather.w]\n"
     "- trigger: moisture.crossed_threshold\n  id: moist\n  options:\n    threshold:\n      type: above\n      value:\n        number: 50\n"
     "  target:\n    entity_id: sensor.moist\n",
     "steps": [_st("sensor.hum", "41"), _st("climate.t", "heat", {"current_humidity": 42}), _st("humidifier.t", "on", {"humidity": 60}),
               _st("weather.w", "sunny", {"humidity": 55}), _st("sensor.moist", "60")]},
    {"kind": "trigger", "name": "crossed no options", "yaml": "trigger: illuminance.crossed_threshold\ntarget:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "unit crossed no options", "yaml": "trigger: temperature.crossed_threshold\ntarget:\n  entity_id: sensor.t1\n", "steps": []},
    {"kind": "trigger", "name": "changed no options", "yaml": "trigger: power.changed\ntarget:\n  entity_id: sensor.pw\n", "steps": []},
    {"kind": "trigger", "name": "crossed any", "yaml": "trigger: illuminance.crossed_threshold\noptions:\n  threshold:\n    type: any\ntarget:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "missing unit", "yaml": "trigger: temperature.changed\noptions:\n  threshold:\n    type: above\n    value:\n      number: 5\n"
     "target:\n  entity_id: sensor.t1\n", "steps": []},
    {"kind": "trigger", "name": "bad unit", "yaml": "trigger: power.crossed_threshold\noptions:\n  threshold:\n    type: between\n    value_min:\n"
     "      entity: sensor.pw\n    value_max:\n      number: 5\n      unit_of_measurement: lx\ntarget:\n  entity_id: sensor.pw\n", "steps": []},
    {"kind": "trigger", "name": "min above max", "yaml": "trigger: illuminance.changed\noptions:\n  threshold:\n    type: between\n    value_min:\n"
     "      number: 5\n    value_max:\n      number: 1\ntarget:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "number and entity", "yaml": "trigger: illuminance.changed\noptions:\n  threshold:\n    type: above\n    value:\n"
     "      number: 5\n      entity: sensor.lux\ntarget:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "active choice", "yaml": "trigger: illuminance.changed\noptions:\n  threshold:\n    type: above\n    value:\n"
     "      active_choice: entity\n      number: 5\n      entity: Sensor.Lux\n      unit_of_measurement: lx\ntarget:\n  entity_id: sensor.lux\n",
     "steps": [_st("sensor.lux", "150")]},
    {"kind": "trigger", "name": "active choice missing", "yaml": "trigger: illuminance.changed\noptions:\n  threshold:\n    type: above\n    value:\n"
     "      active_choice: entity\n      number: 5\ntarget:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "bad active choice", "yaml": "trigger: illuminance.changed\noptions:\n  threshold:\n    type: above\n    value:\n"
     "      active_choice: both\n      number: 5\ntarget:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "empty entry", "yaml": "trigger: illuminance.changed\noptions:\n  threshold:\n    type: above\n    value: {}\n"
     "target:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "bad type", "yaml": "trigger: illuminance.changed\noptions:\n  threshold:\n    type: abov\ntarget:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "bad number", "yaml": "trigger: illuminance.changed\noptions:\n  threshold:\n    type: below\n    value:\n      number: abc\n"
     "target:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "missing max", "yaml": "trigger: illuminance.changed\noptions:\n  threshold:\n    type: outside\n    value_min:\n      number: 1\n"
     "target:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "changed behavior", "yaml": "trigger: illuminance.changed\noptions:\n  behavior: all\n  threshold:\n    type: any\n"
     "target:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "trigger", "name": "bad unit type", "yaml": "trigger: illuminance.changed\noptions:\n  threshold:\n    type: above\n    value:\n"
     "      number: 1\n      unit_of_measurement: [lx]\ntarget:\n  entity_id: sensor.lux\n", "steps": []},
    {"kind": "condition", "name": "door is open", "yaml": "condition: door.is_open\n" + DOORS,
     "steps": [CHK, FRONT_ON, CHK, _st("binary_sensor.front_door", "unavailable"), CHK, _st("cover.front", "open", {"is_closed": False}), CHK]},
    {"kind": "condition", "name": "door is closed all", "yaml": "condition: door.is_closed\noptions:\n  behavior: all\n" + DOORS,
     "steps": [CHK, FRONT_ON, CHK, _st("binary_sensor.front_door", "unknown"), CHK]},
    {"kind": "condition", "name": "door is open for", "yaml": "condition: door.is_open\noptions:\n  for: 10\n" + DOORS,
     "steps": [CHK, FRONT_ON, CHK, {"advance": 5}, _st("binary_sensor.front_door", "on", {"x": 1}), CHK, {"advance": 6}, CHK,
               FRONT_OFF, FRONT_ON, {"advance": 5}, CHK]},
    {"kind": "condition", "name": "door is closed for primed", "yaml": "condition: door.is_closed\noptions:\n  for: 10\n  behavior: all\n" + DOORS,
     "steps": [CHK, {"advance": 11}, CHK]},
    {"kind": "condition", "name": "light is on for", "yaml": "condition: light.is_on\noptions:\n  for: 10\ntarget:\n  entity_id: light.a\n",
     "steps": [CHK, _st("light.a", "on"), {"advance": 5}, _st("light.a", "on", {"brightness": 1}), CHK, {"advance": 6}, CHK]},
    {"kind": "condition", "name": "door area", "yaml": "condition: door.is_open\ntarget:\n  area_id: hall\n",
     "steps": [CHK, _st("binary_sensor.front_diag", "on"), CHK, FRONT_ON, CHK]},
    {"kind": "condition", "name": "empty match", "yaml": "- condition: door.is_open\n  target:\n    entity_id: light.a\n"
     "- condition: door.is_open\n  options:\n    behavior: all\n  target:\n    entity_id: light.a\n",
     "steps": [CHK]},
    {"kind": "condition", "name": "option selected", "yaml": "condition: select.is_option_selected\noptions:\n  option: b\ntarget:\n  entity_id: [select.s, input_select.i]\n",
     "steps": [CHK, _st("input_select.i", "b"), CHK]},
    {"kind": "condition", "name": "option missing", "yaml": "condition: select.is_option_selected\ntarget:\n  entity_id: select.s\n", "steps": []},
    {"kind": "condition", "name": "text equal", "yaml": "condition: text.is_equal_to\noptions:\n  value: hi\n  behavior: all\ntarget:\n  entity_id: text.t\n",
     "steps": [CHK, _st("text.t", "ho"), CHK]},
    {"kind": "condition", "name": "alarm armed away", "yaml": "condition: alarm_control_panel.is_armed_away\noptions:\n  behavior: all\ntarget:\n  entity_id: [alarm_control_panel.a, alarm_control_panel.b]\n",
     "steps": [CHK, _st("alarm_control_panel.a", "armed_away"), CHK]},
    {"kind": "condition", "name": "water heater on", "yaml": "condition: water_heater.is_on\ntarget:\n  entity_id: water_heater.w\n",
     "steps": [CHK, _st("water_heater.w", "eco"), CHK]},
    {"kind": "condition", "name": "valve and switch", "yaml": "- condition: valve.is_open\n  target:\n    entity_id: valve.v\n"
     "- condition: switch.is_off\n  target:\n    entity_id: input_boolean.ib\n",
     "steps": [CHK, _st("valve.v", "open", {"is_closed": False}), CHK]},
    {"kind": "condition", "name": "humidifier mode", "yaml": "condition: humidifier.is_mode\noptions:\n  mode: normal\n  for: 5\ntarget:\n  entity_id: [humidifier.h, humidifier.nomodes]\n",
     "steps": [CHK, {"advance": 6}, CHK]},
    {"kind": "condition", "name": "temperature is value", "yaml": "- condition: temperature.is_value\n  options:\n    threshold:\n      type: above\n"
     "      value:\n        number: 21\n        unit_of_measurement: °C\n  target:\n    entity_id: [sensor.t1, sensor.t2, weather.w, sensor.lim]\n"
     "- condition: temperature.is_value\n  options:\n    behavior: all\n    threshold:\n      type: above\n"
     "      value:\n        number: 21\n        unit_of_measurement: °C\n  target:\n    entity_id: [sensor.t1, sensor.t2, weather.w]\n",
     "steps": [CHK, _st("sensor.t1", "22"), CHK, _st("sensor.t2", "75"), _st("weather.w", "sunny", {"temperature": 72}), CHK,
               _st("weather.w", "sunny", {"temperature": None}), CHK, _st("sensor.t2", "abc"), CHK]},
    {"kind": "condition", "name": "brightness counter", "yaml": "- condition: light.is_brightness\n  options:\n    threshold:\n      type: between\n"
     "      value_min:\n        number: 40\n      value_max:\n        entity: sensor.pct\n  target:\n    entity_id: light.b\n"
     "- condition: counter.is_value\n  options:\n    threshold:\n      type: below\n      value:\n        number: 5\n  target:\n    entity_id: counter.c\n",
     "steps": [CHK, _st("light.b", "on", {"brightness": 140}), CHK, _st("sensor.pct", "60"), _st("counter.c", "7"), CHK,
               _st("sensor.pct", "60", {"unit_of_measurement": "lx"}), CHK]},
    {"kind": "condition", "name": "power for", "yaml": "condition: power.is_value\noptions:\n  for: 5\n  threshold:\n    type: above\n    value:\n"
     "      number: 1\n      unit_of_measurement: kW\ntarget:\n  entity_id: sensor.pw\n",
     "steps": [CHK, _st("sensor.pw", "1500"), CHK, {"advance": 3}, _st("sensor.pw", "1.6", {"unit_of_measurement": "kW"}), {"advance": 3}, CHK,
               _st("sensor.pw", "0.5", {"unit_of_measurement": "kW"}), _st("sensor.pw", "2000"), {"advance": 6}, CHK]},
    {"kind": "condition", "name": "targets", "yaml": "- condition: climate.is_target_temperature\n  options:\n    threshold:\n      type: above\n"
     "      value:\n        number: 70\n        unit_of_measurement: °F\n  target:\n    entity_id: climate.t\n"
     "- condition: climate.is_target_humidity\n  options:\n    threshold:\n      type: below\n      value:\n        number: 50\n  target:\n    entity_id: climate.t\n"
     "- condition: humidifier.is_target_humidity\n  options:\n    threshold:\n      type: above\n      value:\n        number: 40\n  target:\n    entity_id: [humidifier.t, humidifier.h]\n"
     "- condition: water_heater.is_target_temperature\n  options:\n    threshold:\n      type: outside\n      value_min:\n        number: 40\n"
     "        unit_of_measurement: °C\n      value_max:\n        number: 60\n        unit_of_measurement: °C\n  target:\n    entity_id: water_heater.h\n",
     "steps": [CHK, _st("climate.t", "heat", {"temperature": 22, "humidity": 55}), _st("water_heater.h", "eco", {"temperature": 70}), CHK]},
    {"kind": "condition", "name": "sensor values", "yaml": "- condition: battery.is_level\n  options:\n    threshold:\n      type: below\n      value:\n        entity: sensor.pct\n"
     "  target:\n    entity_id: sensor.bat\n"
     "- condition: humidity.is_value\n  options:\n    behavior: all\n    threshold:\n      type: above\n      value:\n        number: 30\n"
     "  target:\n    entity_id: [sensor.hum, climate.t, humidifier.t]\n"
     "- condition: illuminance.is_value\n  options:\n    threshold:\n      type: above\n      value:\n        number: 50\n  target:\n    entity_id: sensor.lux\n"
     "- condition: moisture.is_value\n  options:\n    threshold:\n      type: above\n      value:\n        number: 50\n  target:\n    entity_id: sensor.moist\n",
     "steps": [CHK, _st("sensor.bat", "40"), _st("sensor.lux", "10"), _st("sensor.moist", "80"), CHK]},
    {"kind": "condition", "name": "numeric no options", "yaml": "condition: counter.is_value\ntarget:\n  entity_id: counter.c\n", "steps": []},
    {"kind": "condition", "name": "numeric any", "yaml": "condition: counter.is_value\noptions:\n  threshold:\n    type: any\ntarget:\n  entity_id: counter.c\n", "steps": []},
    {"kind": "condition", "name": "numeric missing unit", "yaml": "condition: power.is_value\noptions:\n  threshold:\n    type: below\n    value:\n"
     "      number: 1\ntarget:\n  entity_id: sensor.pw\n", "steps": []},
    {"kind": "condition", "name": "condition bad behavior", "yaml": "condition: door.is_open\noptions:\n  behavior: each\n" + DOORS, "steps": []},
    {"kind": "condition", "name": "condition no target", "yaml": "condition: door.is_open\n", "steps": []},
    {"kind": "condition", "name": "condition unknown key", "yaml": "condition: door.is_ajar\n" + DOORS, "steps": []},

    # Part 3: integration-specific triggers and conditions
    {"kind": "trigger", "name": "button pressed",
     "yaml": "trigger: button.pressed\ntarget:\n  entity_id: [button.b, input_button.ib, event.btn, event.btn_start, event.e]\n",
     "steps": [
         _st("button.b", "2026-06-15T12:00:01+00:00"),
         _st("input_button.ib", "2026-06-15T12:00:02+00:00"),
         _st("event.btn", "2026-06-15T12:00:03+00:00", {"event_type": "single_press"}),
         _st("event.btn", "2026-06-15T12:00:04+00:00", {"event_type": "press_end"}),
         _st("event.btn", "unavailable"),
         _st("event.btn", "2026-06-15T12:00:05+00:00", {"event_type": "single_press"}),
         _st("event.btn_start", "2026-06-15T12:00:06+00:00", {"event_type": "press_start"}),
         _st("event.e", "2026-06-15T12:00:07+00:00", {"event_type": "press"}),
     ]},
    {"kind": "trigger", "name": "button held and hold_ended",
     "yaml": "- trigger: button.held\n  options:\n    interval: 2\n  target:\n    entity_id: [event.btn, event.btn_start]\n"
             "- trigger: button.hold_ended\n  target:\n    entity_id: [event.btn, event.btn_start]\n",
     "steps": [
         _st("event.btn", "2026-06-15T12:00:01+00:00", {"event_type": "long_press_start"}),
         {"advance": 2},
         _st("event.btn", "2026-06-15T12:00:01+00:00", {"event_type": "long_press_start", "extra": 1}),
         {"advance": 2},
         _st("event.btn", "2026-06-15T12:00:06+00:00", {"event_type": "long_press_end"}),
         {"advance": 3},
         _st("event.btn_start", "2026-06-15T12:00:10+00:00", {"event_type": "long_press_end"}),
         {"advance": 3},
     ]},
    {"kind": "trigger", "name": "button held zero interval",
     "yaml": "trigger: button.held\noptions:\n  interval: 0\ntarget:\n  entity_id: event.btn\n", "steps": []},
    {"kind": "trigger", "name": "button held max interval",
     "yaml": "trigger: button.held\noptions:\n  interval: 30\ntarget:\n  entity_id: event.btn\n", "steps": []},
    {"kind": "trigger", "name": "doorbell rang",
     "yaml": "trigger: doorbell.rang\ntarget:\n  entity_id: [event.bell, event.btn]\n",
     "steps": [
         _st("event.bell", "2026-06-15T12:00:01+00:00", {"event_type": "ring"}),
         _st("event.bell", "2026-06-15T12:00:02+00:00", {"event_type": "other"}),
         _st("event.btn", "2026-06-15T12:00:03+00:00", {"event_type": "ring"}),
     ]},
    {"kind": "trigger", "name": "climate hvac mode changed",
     "yaml": "trigger: climate.hvac_mode_changed\noptions:\n  hvac_mode: [heat, cool]\n  behavior: first\n  for: 2\n"
             "target:\n  entity_id: [climate.c, climate.t]\n",
     "steps": [
         _st("climate.t", "off"),
         _st("climate.c", "heat"),
         {"advance": 3},
         _st("climate.t", "cool"),
         _st("climate.c", "off"),
         _st("climate.c", "cool"),
         {"advance": 3},
     ]},
    {"kind": "trigger", "name": "climate hvac mode bad",
     "yaml": "trigger: climate.hvac_mode_changed\noptions:\n  hvac_mode: bogus\ntarget:\n  entity_id: climate.c\n", "steps": []},
    {"kind": "trigger", "name": "counter triggers",
     "yaml": "- trigger: counter.incremented\n  target:\n    entity_id: counter.c2\n"
             "- trigger: counter.decremented\n  target:\n    entity_id: counter.c2\n"
             "- trigger: counter.maximum_reached\n  target:\n    entity_id: counter.c2\n"
             "- trigger: counter.minimum_reached\n  target:\n    entity_id: counter.c2\n"
             "- trigger: counter.reset\n  target:\n    entity_id: counter.c2\n",
     "steps": [
         _st("counter.c2", "4"),
         _st("counter.c2", "5"),
         _st("counter.c2", "2"),
         _st("counter.c2", "1"),
         _st("counter.c2", "0"),
         _st("counter.c2", "unavailable"),
         _st("counter.c2", "2"),
     ]},
    {"kind": "trigger", "name": "timer remaining time reached",
     "yaml": "trigger: timer.remaining_time_reached\noptions:\n  remaining:\n    seconds: 10\ntarget:\n  entity_id: timer.t\n",
     "steps": [
         _st("timer.t", "active", {"finishes_at": "2026-06-15T12:00:30+00:00"}),
         {"advance": 15},
         {"advance": 6},
         _st("timer.t", "active", {"finishes_at": "2026-06-15T12:00:40+00:00"}),
         _st("timer.t", "paused", {"finishes_at": None}),
         {"advance": 25},
         _st("timer.t", "active", {"finishes_at": "2026-06-15T12:00:50+00:00"}),
         {"advance": 10},
     ]},
    {"kind": "trigger", "name": "timer remaining bad str",
     "yaml": "trigger: timer.remaining_time_reached\noptions:\n  remaining: '00:00:10'\ntarget:\n  entity_id: timer.t\n", "steps": []},
    {"kind": "trigger", "name": "sun elevation triggers",
     "yaml": "- trigger: sun.elevation_changed\n  options:\n    threshold:\n      type: above\n      value:\n        entity: sensor.deg\n"
             "- trigger: sun.elevation_crossed_threshold\n  options:\n    for: 3\n    threshold:\n      type: above\n      value:\n        number: 15\n",
     "steps": [
         _st("sun.sun", "above_horizon", {"elevation": 16.0}),
         {"advance": 4},
         _st("sun.sun", "above_horizon", {"elevation": 18.0}),
         _st("sun.sun", "above_horizon", {"elevation": 12.0}),
         _st("sun.sun", "above_horizon", {"elevation": 17.0}),
         {"advance": 4},
     ]},
    {"kind": "trigger", "name": "sun elevation target rejected",
     "yaml": "trigger: sun.elevation_changed\noptions:\n  threshold:\n    type: any\ntarget:\n  entity_id: sun.sun\n", "steps": []},
    {"kind": "trigger", "name": "zone entered and left",
     "yaml": "- trigger: zone.entered\n  options:\n    zone: zone.work\n    behavior: all\n  target:\n    entity_id: [person.p, device_tracker.dt]\n"
             "- trigger: zone.left\n  options:\n    zone: zone.home\n  target:\n    entity_id: [person.p, device_tracker.dt]\n",
     "steps": [
         _st("person.p", "not_home", {"in_zones": ["zone.work"]}),
         _st("device_tracker.dt", "not_home", {"in_zones": ["zone.work"]}),
         _st("person.p", "not_home", {"in_zones": ["zone.work", "zone.home"]}),
         _st("person.p", "not_home", {"in_zones": []}),
     ]},
    {"kind": "trigger", "name": "zone occupancy triggers",
     "yaml": "- trigger: zone.occupancy_detected\n  options:\n    zone: zone.work\n    for: 2\n"
             "- trigger: zone.occupancy_cleared\n  options:\n    zone: zone.work\n",
     "steps": [
         _st("zone.work", "1"),
         {"advance": 3},
         _st("zone.work", "2"),
         _st("zone.work", "0"),
     ]},
    {"kind": "trigger", "name": "zone bad zone",
     "yaml": "trigger: zone.entered\noptions:\n  zone: light.a\ntarget:\n  entity_id: person.p\n", "steps": []},
    {"kind": "trigger", "name": "zone occupancy target rejected",
     "yaml": "trigger: zone.occupancy_detected\noptions:\n  zone: zone.work\ntarget:\n  entity_id: zone.work\n", "steps": []},
    {"kind": "trigger", "name": "homeassistant new style triggers",
     "yaml": "- trigger: homeassistant.restart_required\n"
             "- trigger: homeassistant.host_reboot_required\n"
             "- trigger: homeassistant.updated\n",
     "steps": []},
    {"kind": "trigger", "name": "homeassistant updated options rejected",
     "yaml": "trigger: homeassistant.updated\noptions: {}\n", "steps": []},
    {"kind": "trigger", "name": "homeassistant restart target rejected",
     "yaml": "trigger: homeassistant.restart_required\ntarget:\n  entity_id: sun.sun\n", "steps": []},

    {"kind": "condition", "name": "climate is hvac mode",
     "yaml": "condition: climate.is_hvac_mode\noptions:\n  hvac_mode: [heat, cool]\n  behavior: all\n  for: 2\n"
             "target:\n  entity_id: [climate.c, climate.t]\n",
     "steps": [CHK, _st("climate.c", "heat"), CHK, {"advance": 3}, CHK]},
    {"kind": "condition", "name": "climate is hvac mode bad",
     "yaml": "condition: climate.is_hvac_mode\noptions:\n  hvac_mode: bogus\ntarget:\n  entity_id: climate.c\n", "steps": []},
    {"kind": "condition", "name": "sun conditions",
     "yaml": "- condition: sun.is_up\n"
             "- condition: sun.is_set\n"
             "- condition: sun.is_ascending\n"
             "- condition: sun.is_descending\n"
             "- condition: sun.is_night\n"
             "- condition: sun.is_morning_twilight\n"
             "- condition: sun.is_morning_twilight\n  options:\n    type: civil\n"
             "- condition: sun.is_evening_twilight\n  options:\n    type: astronomical\n"
             "- condition: sun.is_golden_hour\n  options:\n    period: morning\n"
             "- condition: sun.is_blue_hour\n  options:\n    period: evening\n"
             "- condition: sun.is_midnight_sun\n"
             "- condition: sun.is_polar_night\n"
             "- condition: sun.elevation\n  options:\n    threshold:\n      type: above\n      value:\n        number: 5\n",
     "steps": [
         CHK,
         {"advance": 2100},
         CHK,
         {"advance": 21600},
         CHK,
         {"advance": 28800},
         CHK,
         {"advance": 2400},
         _st("sun.sun", "below_horizon", {"elevation": 3.0}),
         CHK,
         {"advance": 900},
         CHK,
         {"advance": 2100},
         CHK,
         {"location": [70, 20]},
         CHK,
         {"advance": 15552000},
         CHK,
     ]},
    {"kind": "condition", "name": "sun twilight bad type",
     "yaml": "condition: sun.is_morning_twilight\noptions:\n  type: bogus\n", "steps": []},
    {"kind": "condition", "name": "sun golden hour bad period",
     "yaml": "condition: sun.is_golden_hour\noptions:\n  period: noon\n", "steps": []},
    {"kind": "condition", "name": "zone conditions",
     "yaml": "- condition: zone.in_zone\n  options:\n    zone: zone.home\n    behavior: all\n  target:\n    entity_id: [person.p, device_tracker.dt]\n"
             "- condition: zone.not_in_zone\n  options:\n    zone: zone.work\n  target:\n    entity_id: [person.p, device_tracker.dt]\n"
             "- condition: zone.occupancy_is_detected\n  options:\n    zone: zone.work\n    for: 2\n"
             "- condition: zone.occupancy_is_not_detected\n  options:\n    zone: zone.work\n",
     "steps": [
         CHK,
         _st("device_tracker.dt", "home", {"in_zones": ["zone.home"]}),
         _st("zone.work", "2"),
         CHK,
         {"advance": 3},
         CHK,
     ]},
    {"kind": "condition", "name": "zone condition bad zone",
     "yaml": "condition: zone.in_zone\noptions:\n  zone: light.a\ntarget:\n  entity_id: person.p\n", "steps": []},
    {"kind": "condition", "name": "homeassistant conditions",
     "yaml": "- condition: homeassistant.restart_required\n"
             "- condition: homeassistant.host_reboot_required\n",
     "steps": [CHK]},
    {"kind": "condition", "name": "homeassistant condition extra option",
     "yaml": "condition: homeassistant.restart_required\noptions:\n  extra: 1\n", "steps": []},
]


async def setup_entity_registry(hass):
    from pytest_homeassistant.common import MockConfigEntry
    from homeassistant.const import EntityCategory
    from homeassistant.helpers import area_registry as ar, device_registry as dr, entity_registry as er, label_registry as lr
    entry = MockConfigEntry(domain="demo", entry_id="e1")
    entry.add_to_hass(hass)
    for name in ENTITY_REGISTRY["labels"]:
        lr.async_get(hass).async_create(name)
    for name in ENTITY_REGISTRY["areas"]:
        ar.async_get(hass).async_create(name)
    dev_reg, ent_reg = dr.async_get(hass), er.async_get(hass)
    devices = {}
    for d in ENTITY_REGISTRY["devices"]:
        dev = dev_reg.async_get_or_create(config_entry_id=entry.entry_id, identifiers={("demo", d["name"])}, name=d["name"])
        dev_reg.async_update_device(dev.id, area_id=d.get("area_id"))
        devices[d["name"]] = dev.id
    for i, e in enumerate(ENTITY_REGISTRY["entities"]):
        domain = e["entity_id"].split(".")[0]
        created = ent_reg.async_get_or_create(
            domain, "demo", f"u{i}", config_entry=entry, device_id=devices.get(e.get("device")),
            entity_category=EntityCategory(e["entity_category"]) if "entity_category" in e else None)
        ent_reg.async_update_entity(created.entity_id, new_entity_id=e["entity_id"], area_id=e.get("area_id"),
                                    labels=set(e.get("labels", [])))


async def record_entity(cap):
    from homeassistant.helpers import entity_registry as er, issue_registry as ir
    out = []
    for case in ENTITY_CASES:
        rec = {"name": case["name"], "kind": case["kind"], "yaml": case["yaml"], "steps": []}
        with freeze_time(START) as frozen, tempfile.TemporaryDirectory() as config_dir:
            async with async_test_home_assistant(config_dir=config_dir) as hass:
                await hass.config.async_set_time_zone("US/Pacific")
                await setup_entity_registry(hass)
                ctx = Context(id=CTX, user_id="u1")
                for eid, (st, attrs) in ENTITY_STATES.items():
                    hass.states.async_set(eid, st, attrs)
                await hass.async_block_till_done()
                calls, cb_logs = [], []
                cap.lines.clear()
                try:
                    if case["kind"] == "trigger":
                        validated = await trigger.async_validate_trigger_config(hass, cv.TRIGGER_SCHEMA(parse_yaml(case["yaml"])))
                    else:
                        static = parse_yaml(case["yaml"])
                        static = static if isinstance(static, list) else [static]
                        validated = await condition.async_validate_conditions_config(
                            hass, [cv.CONDITION_SCHEMA(c) for c in static])
                    rec["validated"] = enc(validated)
                except probatio.Invalid as err:
                    rec["error"] = str(err)
                except Exception as err:  # noqa: BLE001
                    rec["error"] = f"{type(err).__name__}: {err}"
                rec["issues"] = sorted(i for d, i in ir.async_get(hass).issues if d == "homeassistant")
                remove, checkers = None, None
                if "error" not in rec and case["kind"] == "trigger":
                    @callback
                    def action(run_variables, context=None):
                        calls.append({"vars": enc_run(run_variables), "context": context is not None and context.id == CTX})

                    def log_cb(level, msg, **kwargs):
                        cb_logs.append(f"{logging.getLevelName(level)} {msg}")

                    remove = await trigger.async_initialize_triggers(hass, validated, action, "test", "Test Name", log_cb)
                    await settle()
                    rec["attached"] = remove is not None
                    rec["init_logs"] = list(cb_logs)
                elif "error" not in rec:
                    try:
                        checkers = [await condition.async_from_config(hass, c) for c in validated]
                    except Exception as err:  # noqa: BLE001
                        rec["from_config_error"] = f"{type(err).__name__}: {err}"
                for step in case["steps"]:
                    if "error" in rec or "from_config_error" in rec:
                        break
                    calls.clear()
                    cb_logs.clear()
                    res = {"step": step}
                    if "set" in step:
                        for eid, (st, attrs) in step["set"].items():
                            hass.states.async_set(eid, st, attrs, context=ctx)
                    elif "advance" in step:
                        frozen.tick(timedelta(seconds=step["advance"]))
                        async_fire_time_changed(hass)
                    elif "remove" in step and remove is not None:
                        remove()
                        remove = None
                    elif "area" in step:
                        er.async_get(hass).async_update_entity(step["area"][0], area_id=step["area"][1])
                    elif "location" in step:
                        lat, lon = step["location"]
                        await hass.config.async_update(latitude=lat, longitude=lon)
                    elif "check" in step:
                        results = []
                        for c in checkers:
                            try:
                                results.append(c.async_check(variables=step["check"]))
                            except HomeAssistantError as err:
                                results.append(f"{type(err).__name__}: {err}")
                        res["results"] = results
                    await settle()
                    await hass.async_block_till_done()
                    if case["kind"] == "trigger":
                        res["calls"] = list(calls)
                        res["logs"] = list(cb_logs)
                    rec["steps"].append(res)
                if remove is not None:
                    remove()
                for c in checkers or []:
                    c.async_unload()
                await hass.async_stop(force=True)
        out.append(rec)
    return out


def enc_result(res):
    if res is None:
        return None
    conv = res.conversation_response
    variables = {k: v for k, v in res.variables.items() if k != "context"}
    return {
        "conversation_response": "!undefined" if conv is script.Undefined else conv,
        "service_response": enc(res.service_response),
        "variables": enc_run(variables),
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
                elif "fire" in step:
                    hass.bus.async_fire(step["fire"][0], step["fire"][1], context=ctx)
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
    conds = await record_conditions()
    with open(os.path.join(out_dir, "conditions.json"), "w") as f:
        json.dump(conds, f, indent=1, ensure_ascii=False)
        f.write("\n")
    cap = Capture()
    logging.getLogger().addHandler(cap)
    logging.getLogger().setLevel(logging.DEBUG)
    trigs = await record_triggers(cap)
    with open(os.path.join(out_dir, "triggers.json"), "w") as f:
        json.dump(trigs, f, indent=1, ensure_ascii=False)
        f.write("\n")
    ents = await record_entity(cap)
    with open(os.path.join(out_dir, "entity.json"), "w") as f:
        json.dump(ents, f, indent=1, ensure_ascii=False)
        f.write("\n")
    with english_translations(["homeassistant"]):
        runs = [await run_case(c, cap) for c in RUN_CASES]
    with open(os.path.join(out_dir, "runs.json"), "w") as f:
        json.dump(runs, f, indent=1, ensure_ascii=False)
        f.write("\n")


asyncio.run(main())
