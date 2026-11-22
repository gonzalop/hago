"""Record scene integration goldens: python tools/golden/scene_cases.py <out.json>.

Every case writes configuration.yaml (and its "files"), registers mock
services for target domains whose states scenes reproduce, sets up
scene (and optionally automation for scene.activated triggers) on a
stopped instance, starts it, and runs steps. After start and each step
it records scene states, captured target service calls, scene_reloaded
and test_event events, WARNING+ logs (config dir as <config>), and for
editor steps status/body/file.

Steps:
    {"set": [entity_id, state, attrs?]}       set a state in StateMachine
    {"call": [domain, service, data]}        blocking service call
    {"advance": seconds}                     move frozen clock forward
    {"reload": yaml}                         rewrite configuration.yaml, scene.reload
    {"edit": [method, key, body]}            EditSceneConfigView on scenes.yaml

Output: list of {"name", "yaml", "files"?, "restore"?, "steps": [...]}.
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

import pytest_homeassistant.patch_time  # noqa: E402, F401

from freezegun import freeze_time  # noqa: E402
from pytest_homeassistant.common import (  # noqa: E402
    async_fire_time_changed,
    async_test_home_assistant,
    mock_restore_cache,
)

from homeassistant.components.config import scene as config_scene  # noqa: E402
from homeassistant.components.http import KEY_HASS  # noqa: E402
from homeassistant.core import Context, CoreState, State, callback  # noqa: E402
from homeassistant.exceptions import HomeAssistantError  # noqa: E402
from homeassistant.helpers import translation  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402
from onboarding_transcript import english_translations  # noqa: E402

START = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
CTX = "01J0000000000000000000000A"
EVENTS = ["scene_reloaded", "test_event"]
DOMAINS = ("scene",)

# Mock target domain services recorded when reproduce_state calls them.
MOCK_SERVICES = {
    "alarm_control_panel": [
        "alarm_arm_away",
        "alarm_arm_custom_bypass",
        "alarm_arm_home",
        "alarm_arm_night",
        "alarm_arm_vacation",
        "alarm_disarm",
        "alarm_trigger",
    ],
    "automation": ["turn_on", "turn_off"],
    "climate": [
        "set_hvac_mode",
        "set_temperature",
        "set_preset_mode",
        "set_swing_mode",
        "set_swing_horizontal_mode",
        "set_fan_mode",
        "set_humidity",
    ],
    "counter": ["set_value"],
    "cover": [
        "open_cover",
        "close_cover",
        "set_cover_position",
        "open_cover_tilt",
        "close_cover_tilt",
        "set_cover_tilt_position",
    ],
    "fan": ["turn_on", "turn_off", "set_percentage", "set_preset_mode", "set_direction", "oscillate"],
    "humidifier": ["turn_on", "turn_off", "set_mode", "set_humidity"],
    "input_boolean": ["turn_on", "turn_off"],
    "input_datetime": ["set_datetime"],
    "input_number": ["set_value"],
    "input_select": ["set_options", "select_option"],
    "input_text": ["set_value"],
    "light": ["turn_on", "turn_off"],
    "lock": ["lock", "unlock", "open"],
    "number": ["set_value"],
    "select": ["select_option"],
    "switch": ["turn_on", "turn_off"],
    "text": ["set_value"],
    "timer": ["start", "pause", "cancel"],
    "vacuum": ["start", "return_to_base", "stop", "pause", "set_fan_speed"],
    "water_heater": ["turn_on", "turn_off", "set_operation_mode", "set_temperature", "set_away_mode"],
}

CASES = [
    {
        "name": "basic_yaml_and_turn_on",
        "yaml": (
            "scene:\n"
            "  - id: movie\n"
            "    name: Movie\n"
            "    icon: mdi:movie\n"
            "    entities:\n"
            "      light.tv:\n"
            "        state: \"on\"\n"
            "        brightness: 150\n"
            "        color_mode: brightness\n"
            "      switch.amp: true\n"
            "  - platform: homeassistant\n"
            "    states:\n"
            "      - name: Night\n"
            "        entities:\n"
            "          light.tv: false\n"
            "          switch.amp: \"off\"\n"
        ),
        "restore": [
            ["scene.movie", "2026-06-14T10:00:00+00:00", {}],
            ["scene.night", "unavailable", {}],
        ],
        "steps": [
            {"set": ["light.tv", "off", {}]},
            {"set": ["switch.amp", "off", {}]},
            {"call": ["scene", "turn_on", {"entity_id": "scene.movie", "transition": 2.5}]},
            {"advance": 5},
            {"set": ["light.tv", "on", {"brightness": 150, "color_mode": "brightness"}]},
            {"set": ["switch.amp", "on", {}]},
            {"call": ["scene", "turn_on", {"entity_id": "scene.movie"}]},
            {"call": ["scene", "turn_on", {"entity_id": "scene.night"}]},
        ],
    },
    {
        "name": "create_apply_delete",
        "yaml": (
            "scene:\n"
            "  - id: fixed\n"
            "    name: Fixed\n"
            "    entities:\n"
            "      switch.a: \"on\"\n"
        ),
        "steps": [
            {"set": ["light.snap", "on", {"brightness": 200, "color_mode": "hs", "hs_color": [120, 80]}]},
            {"set": ["switch.a", "off", {}]},
            # Validation errors on scene.create
            {"call": ["scene", "create", {"scene_id": "empty_err"}]},
            {"call": ["scene", "create", {"scene_id": "overlap", "entities": {"light.snap": "off"}, "snapshot_entities": ["light.snap"]}]},
            # Snapshot missing entity only -> empty warning, no scene created
            {"call": ["scene", "create", {"scene_id": "missing_only", "snapshot_entities": ["light.nope"]}]},
            # Create combining entities + snapshot_entities
            {"call": ["scene", "create", {"scene_id": "dyn", "entities": {"switch.a": "on"}, "snapshot_entities": ["light.snap", "light.nope"]}]},
            # Overwrite dynamic scene
            {"call": ["scene", "create", {"scene_id": "dyn", "entities": {"switch.a": "off"}}]},
            # Attempt overwrite YAML scene -> warning
            {"call": ["scene", "create", {"scene_id": "fixed", "entities": {"switch.a": "off"}}]},
            # Activate dynamic scene
            {"call": ["scene", "turn_on", {"entity_id": "scene.dyn"}]},
            # Delete validation errors
            {"call": ["scene", "delete", {"entity_id": "scene.missing"}]},
            {"call": ["scene", "delete", {"entity_id": "scene.fixed"}]},
            # Delete dynamic scene
            {"call": ["scene", "delete", {"entity_id": "scene.dyn"}]},
            # Apply directly with transition
            {"set": ["light.snap", "off", {}]},
            {"call": ["scene", "apply", {"transition": 1.5, "entities": {"light.snap": {"state": "on", "brightness": 120, "hs_color": [30, 50]}, "switch.a": "on"}}]},
        ],
    },
    {
        "name": "reload_and_invalid_configs",
        "yaml": (
            "scene:\n"
            "  - id: s1\n"
            "    name: One\n"
            "    entities:\n"
            "      switch.a: \"on\"\n"
            "  - name: Bad state\n"
            "    entities:\n"
            "      switch.a: 123\n"
        ),
        "steps": [
            {"reload": "scene:\n  - id: s2\n    name: Two\n    entities:\n      switch.a: \"off\"\n"},
            {"reload": "scene:\n  - broken\n"},
            {"reload": "scene: [\n"},
            {"reload": "group:\n"},
        ],
    },
    {
        "name": "editor_views",
        "yaml": "scene: !include scenes.yaml\n",
        "files": {"scenes.yaml": "- id: existing\n  name: Existing\n  entities:\n    switch.a: 'on'\n"},
        "steps": [
            {"edit": ["GET", "existing", None]},
            {"edit": ["GET", "missing", None]},
            {"edit": ["POST", "new_one", '{"name": "New One", "icon": "mdi:lamp", "entities": {"switch.a": "off"}}']},
            {"edit": ["POST", "existing", '{"name": "Broken"}']},
            {"edit": ["POST", "existing", "not json"]},
            {"edit": ["POST", "existing", '{"name": "Existing Renamed", "entities": {"switch.a": "on"}}']},
            {"edit": ["DELETE", "new_one", None]},
            {"edit": ["DELETE", "new_one", None]},
        ],
    },
    {
        "name": "reproduce_all_domains",
        "yaml": "scene:\n",
        "steps": [
            {"set": ["alarm_control_panel.a", "disarmed", {}]},
            {"set": ["automation.a", "off", {}]},
            {"set": ["climate.a", "off", {}]},
            {"set": ["counter.a", "1", {}]},
            {"set": ["cover.a", "closed", {"supported_features": 1 | 2 | 4 | 16 | 32 | 128, "current_position": 0, "current_tilt_position": 0}]},
            {"set": ["cover.no_feat", "open", {"current_position": 100}]},
            {"set": ["fan.a", "off", {"direction": "forward", "oscillating": False}]},
            {"set": ["fan.on", "on", {"percentage": 25, "direction": "forward", "oscillating": False}]},
            {"set": ["group.g", "off", {"entity_id": ["switch.g1", "group.nested"]}]},
            {"set": ["group.nested", "off", {"entity_id": ["switch.g2"]}]},
            {"set": ["switch.g1", "off", {}]},
            {"set": ["switch.g2", "on", {}]},
            {"set": ["humidifier.a", "off", {"mode": "normal", "humidity": 40}]},
            {"set": ["input_boolean.a", "off", {}]},
            {"set": ["input_datetime.dt", "2026-01-01 00:00:00", {"has_date": True, "has_time": True}]},
            {"set": ["input_datetime.d", "2026-01-01", {"has_date": True, "has_time": False}]},
            {"set": ["input_datetime.t", "08:00:00", {"has_date": False, "has_time": True}]},
            {"set": ["input_number.a", "10.0", {}]},
            {"set": ["input_select.a", "one", {"options": ["one", "two"]}]},
            {"set": ["input_text.a", "hello", {}]},
            {"set": ["light.rgb", "on", {"color_mode": "rgb", "rgb_color": [1, 2, 3], "brightness": 100}]},
            {"set": ["light.white", "off", {}]},
            {"set": ["light.missing_cm", "off", {}]},
            {"set": ["lock.a", "locked", {}]},
            {"set": ["number.a", "1", {}]},
            {"set": ["select.a", "x", {"options": ["x", "y"]}]},
            {"set": ["text.a", "a", {}]},
            {"set": ["timer.a", "idle", {"duration": "0:01:00"}]},
            {"set": ["vacuum.a", "docked", {"fan_speed": "low"}]},
            {"set": ["water_heater.a", "off", {"temperature": 50, "away_mode": "off"}]},
            {"set": ["sensor.s", "1", {}]},
            {"call": ["scene", "apply", {"entities": {
                "alarm_control_panel.a": "armed_home",
                "alarm_control_panel.bad": "disarmed",
                "alarm_control_panel.a": "armed_away",
                "automation.a": "on",
                "climate.a": {"state": "heat", "temperature": 21, "preset_mode": "eco", "fan_mode": "low", "swing_mode": "on", "swing_horizontal_mode": "auto", "humidity": 55},
                "counter.a": "5",
                "cover.a": {"state": "open", "current_position": 60, "current_tilt_position": 40},
                "cover.no_feat": {"state": "closed", "current_position": 0},
                "fan.a": {"state": "on", "percentage": 50, "direction": "reverse", "oscillating": True},
                "fan.on": {"state": "on", "percentage": 75, "direction": "forward", "oscillating": False},
                "group.g": "on",
                "humidifier.a": {"state": "on", "mode": "boost", "humidity": 65},
                "input_boolean.a": "on",
                "input_datetime.dt": "2026-06-15 12:30:00",
                "input_datetime.d": "2026-06-15",
                "input_datetime.t": "18:45:00",
                "input_number.a": "42",
                "input_select.a": {"state": "three", "options": ["two", "three"]},
                "input_text.a": "world",
                "light.rgb": {"state": "on", "color_mode": "hs", "hs_color": [10, 20], "brightness": 100},
                "light.white": {"state": "on", "color_mode": "white", "brightness": 180},
                "light.missing_cm": {"state": "on", "color_mode": "rgb"},
                "lock.a": "unlocked",
                "number.a": "9",
                "select.a": "y",
                "select.bad": "z",
                "text.a": "b",
                "timer.a": {"state": "active", "duration": "0:05:00"},
                "vacuum.a": {"state": "cleaning", "fan_speed": "turbo"},
                "water_heater.a": {"state": "performance", "temperature": 60, "away_mode": "on"},
                "sensor.s": "2",
                "no_such_domain.x": "on",
            }}]},
        ],
    },
]


class Capture(logging.Handler):
    def __init__(self) -> None:
        super().__init__(logging.WARNING)
        self.lines: list[str] = []
        self.config_dir = ""

    def emit(self, record: logging.LogRecord) -> None:
        msg = record.getMessage().replace(self.config_dir, "<config>")
        self.lines.append(f"{record.levelname} {record.name}: {msg}")


def jsonable(v):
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


class FakeRequest:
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
        cap.lines = []
        for rel, body in case.get("files", {}).items():
            with open(os.path.join(cfg, rel), "w") as f:
                f.write(body)
        with open(os.path.join(cfg, "configuration.yaml"), "w") as f:
            f.write(case["yaml"])

        async with async_test_home_assistant(config_dir=cfg) as hass:
            hass.set_state(CoreState.not_running)
            if restore := case.get("restore"):
                mock_restore_cache(
                    hass,
                    [State(eid, st, attrs) for eid, st, attrs in restore],
                )
            hass.config.components.add("homeassistant")
            await translation.async_load_integrations(hass, {"homeassistant", "scene"})

            calls = []
            for dom, svcs in MOCK_SERVICES.items():
                for svc in svcs:
                    def make_handler(d, s):
                        async def handler(call):
                            calls.append([d, s, jsonable(dict(call.data))])
                        return handler
                    hass.services.async_register(dom, svc, make_handler(dom, svc))

            from homeassistant import config as conf_util
            config = await conf_util.async_hass_config_yaml(hass)
            await async_setup_component(hass, "scene", config)
            await hass.async_block_till_done()

            hass.http = types.SimpleNamespace(register_view=lambda v: views.append(v))
            views = []
            config_scene.async_setup(hass)
            scene_view = views[0]

            events = []
            ctx_ids = set()

            @callback
            def on_event(ev):
                if ev.event_type in EVENTS:
                    events.append({
                        "type": ev.event_type,
                        "data": jsonable(dict(ev.data)),
                        "descends": ev.context.id in ctx_ids or ev.context.parent_id in ctx_ids,
                    })

            for et in EVENTS:
                hass.bus.async_listen(et, on_event)

            await hass.async_start()
            await hass.async_block_till_done()

            out_steps = [{
                "step": None,
                "logs": cap.lines[:],
                "events": events[:],
                "states": states(hass),
                "calls": calls[:],
            }]

            for step in case["steps"]:
                cap.lines.clear()
                events.clear()
                calls.clear()
                ctx = Context(id=CTX)
                ctx_ids = {CTX}
                err = None
                entry = {"step": step}

                if "set" in step:
                    s_args = step["set"]
                    attrs = s_args[2] if len(s_args) > 2 else {}
                    hass.states.async_set(s_args[0], s_args[1], attrs, context=ctx)
                elif "call" in step:
                    d, s, data = step["call"]
                    try:
                        await hass.services.async_call(d, s, data, blocking=True, context=ctx)
                    except HomeAssistantError as ex:
                        err = str(ex)
                    except Exception as ex:  # voluptuous / ValueError
                        err = str(ex)
                elif "advance" in step:
                    frozen.tick(timedelta(seconds=step["advance"]))
                    async_fire_time_changed(hass)
                elif "reload" in step:
                    with open(os.path.join(cfg, "configuration.yaml"), "w") as f:
                        f.write(step["reload"])
                    try:
                        await hass.services.async_call("scene", "reload", {}, blocking=True, context=ctx)
                    except HomeAssistantError as ex:
                        err = str(ex)
                elif "edit" in step:
                    method, key, body = step["edit"]
                    req = FakeRequest(hass, body)
                    fn = getattr(scene_view, method.lower())
                    resp = await fn(req, key)
                    entry["status"] = resp.status
                    entry["body"] = json.loads(resp.text)
                    path = os.path.join(cfg, "scenes.yaml")
                    if os.path.exists(path):
                        with open(path) as f:
                            entry["file"] = f.read()
                    await hass.async_block_till_done()

                await hass.async_block_till_done()
                if err is not None:
                    entry["error"] = err
                entry["logs"] = cap.lines[:]
                entry["events"] = events[:]
                entry["states"] = states(hass)
                entry["calls"] = calls[:]
                out_steps.append(entry)

            await hass.async_stop(force=True)
            return {
                "name": case["name"],
                "yaml": case["yaml"],
                **({"files": case["files"]} if "files" in case else {}),
                **({"restore": case["restore"]} if "restore" in case else {}),
                "steps": out_steps,
            }


async def main(out: str) -> None:
    cap = Capture()
    logging.getLogger().addHandler(cap)
    with english_translations(["homeassistant", "scene"]):
        results = [await run_case(c, cap) for c in CASES]
    with open(out, "w", encoding="utf-8") as f:
        json.dump(results, f, indent=1)
        f.write("\n")


asyncio.run(main(sys.argv[1]))
