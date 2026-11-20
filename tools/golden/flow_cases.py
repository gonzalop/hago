"""Record config, options and subentry flow goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/flow_cases.py <out.json>

Two mock integrations:

- golden: a config flow (forms with errors, a menu, an external step, a
  progress step, unique ids with a confirm step, reauth, reconfigure), an
  options flow with automatic reload and a "thing" subentry flow. An entry
  whose data host is "auth" fails setup with ConfigEntryAuthFailed until
  it has a password.
- golden_single: single_config_entry, its user step creates the entry.

The group_* scenarios use the real group integration's helper flows and
group/start_preview (through a websocket ActiveConnection). Their steps
also record the binary_sensor/switch/button/light/cover/sensor states
(timestamps as {ts}), the golden and group entity registry entries, the
call_service events (a set of entity ids sorted), the group issues and the
websocket messages that came after a command's result (wsev).

Each scenario runs steps against the flow views
(components/config/config_entries.py, the views' own result preparation
and error mapping) and websocket commands, with config_entries/flow/subscribe
open. A step records the reply, the config flows in progress, the golden
entries as the API sends them (without timestamps), the reauth issues, the
data_entry_flow events and the subscription's events. Flow, entry and
subentry ids are replaced by {idN} in order of appearance. Arguments
starting with "@" refer to earlier results: @last is the last flow_id,
@progress:N the Nth config flow in progress, @entry:N the Nth golden
entry, @subentry:N:M its Mth subentry, @upload:N the Nth uploaded file.

The mqtt scenario runs the real MQTT config and options flows with
try_connection patched (it fails for broker "bad" or password "wrong"),
the files uploaded from testdata/golden/flow/mqtt as file_upload stores
them, reauth started on the entry and the entry's client never connecting.
internal/bootstrap's TestFlowGolden replays them over HTTP and websocket.
"""

import asyncio
import json
import logging
import os
import re
import sys
import tempfile
from types import SimpleNamespace
from typing import Any

sys.path.insert(0, ".")

import pytest_homeassistant.patch_time  # noqa: E402, F401

import probatio  # noqa: E402
from pytest_homeassistant.common import MockModule, mock_integration, mock_platform  # noqa: E402

from homeassistant import bootstrap, config_entries, data_entry_flow, loader  # noqa: E402
from homeassistant.components import websocket_api  # noqa: E402
from homeassistant.components.config import config_entries as views  # noqa: E402
from homeassistant.components.websocket_api import commands as ws_commands, messages  # noqa: E402
from homeassistant.components.websocket_api.connection import ActiveConnection  # noqa: E402
from homeassistant.const import EVENT_CALL_SERVICE  # noqa: E402
from homeassistant.core import HomeAssistant, callback  # noqa: E402
from homeassistant.exceptions import ConfigEntryAuthFailed  # noqa: E402
from homeassistant.helpers import config_validation as cv, entity_registry as er, issue_registry as ir  # noqa: E402
from homeassistant.helpers.json import json_bytes  # noqa: E402
from homeassistant.util.json import json_loads  # noqa: E402
from homeassistant.util.ulid import ulid_hex  # noqa: E402

USER_SCHEMA = probatio.Schema({
    probatio.Required("host"): str,
    probatio.Optional("port", default=1883): cv.positive_int,
})
OPTIONS_SCHEMA = probatio.Schema({probatio.Optional("opt"): int})
THING_SCHEMA = probatio.Schema({probatio.Required("name"): str})

STATE = SimpleNamespace(release=None, tasks=[])
MQTT_FIXTURES = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..", "..", "testdata", "golden", "flow", "mqtt")


def fake_try_connection(data):
    return data.get("broker") != "bad" and data.get("password") != "wrong"


async def fake_connect(self, client_available):
    """MQTT.async_connect without a broker: no connection and no reconnect
    loop (block_till_done would wait for it)."""
    if not client_available.done():
        client_available.set_result(False)


class GoldenFlow(config_entries.ConfigFlow):
    VERSION = 1
    MINOR_VERSION = 2

    def __init__(self):
        self.task = None
        self.host = None

    @staticmethod
    @callback
    def async_get_options_flow(config_entry):
        return GoldenOptions()

    @classmethod
    @callback
    def async_get_supported_subentry_types(cls, config_entry):
        return {"thing": ThingFlow}

    async def async_step_user(self, user_input=None):
        errors = None
        if user_input is not None:
            host = user_input["host"]
            if host == "bad":
                errors = {"base": "cannot_connect"}
            elif host == "menu":
                return await self.async_step_menu()
            elif host == "ext":
                return await self.async_step_ext()
            elif host == "progress":
                return await self.async_step_progress()
            elif host.startswith("confirm:"):
                await self.async_set_unique_id(host)
                self._abort_if_unique_id_configured()
                self.host = host
                return await self.async_step_confirm()
            else:
                await self.async_set_unique_id(host)
                self._abort_if_unique_id_configured()
                return self.async_create_entry(title=host, data=user_input, options={"opt": 1})
        return self.async_show_form(step_id="user", data_schema=USER_SCHEMA, errors=errors,
                                    description_placeholders={"docs": "https://example.com"})

    async def async_step_confirm(self, user_input=None):
        if user_input is None:
            return self.async_show_form(step_id="confirm", last_step=True)
        return self.async_create_entry(title=self.host, data={"host": self.host})

    async def async_step_menu(self, user_input=None):
        return self.async_show_menu(step_id="menu", menu_options=["finish", "user"])

    async def async_step_finish(self, user_input=None):
        return self.async_create_entry(title="Finished", data={}, description="done")

    async def async_step_ext(self, user_input=None):
        if user_input is None:
            return self.async_external_step(step_id="ext", url="https://example.com/auth")
        return self.async_external_step_done(next_step_id="finish")

    async def async_step_progress(self, user_input=None):
        if self.task is None:
            self.task = asyncio.get_running_loop().create_task(STATE.release.wait())
            STATE.tasks.append(self.task)
            self.async_update_progress(0.5)
        if not self.task.done():
            return self.async_show_progress(step_id="progress", progress_action="wait", progress_task=self.task)
        return self.async_show_progress_done(next_step_id="finish")

    async def async_step_reauth(self, entry_data):
        return await self.async_step_reauth_confirm()

    async def async_step_reauth_confirm(self, user_input=None):
        if user_input is None:
            return self.async_show_form(step_id="reauth_confirm",
                                        data_schema=probatio.Schema({probatio.Required("password"): str}))
        return self.async_update_reload_and_abort(self._get_reauth_entry(), data_updates=user_input)

    async def async_step_reconfigure(self, user_input=None):
        if user_input is None:
            return self.async_show_form(step_id="reconfigure",
                                        data_schema=probatio.Schema({probatio.Required("host"): str}))
        await self.async_set_unique_id(user_input["host"])
        self._abort_if_unique_id_mismatch()
        return self.async_update_reload_and_abort(self._get_reconfigure_entry(), data_updates=user_input)


class GoldenOptions(config_entries.OptionsFlowWithReload):
    async def async_step_init(self, user_input=None):
        if user_input is None:
            return self.async_show_form(
                step_id="init",
                data_schema=self.add_suggested_values_to_schema(OPTIONS_SCHEMA, self.config_entry.options))
        return self.async_create_entry(data=user_input)


class ThingFlow(config_entries.ConfigSubentryFlow):
    async def async_step_user(self, user_input=None):
        if user_input is None:
            return self.async_show_form(step_id="user", data_schema=THING_SCHEMA)
        return self.async_create_entry(title=user_input["name"], data=user_input, unique_id=user_input["name"])

    async def async_step_reconfigure(self, user_input=None):
        if user_input is None:
            return self.async_show_form(
                step_id="reconfigure",
                data_schema=self.add_suggested_values_to_schema(THING_SCHEMA, self._get_reconfigure_subentry().data))
        return self.async_update_and_abort(self._get_entry(), self._get_reconfigure_subentry(),
                                           title=user_input["name"], data=user_input)


class SingleFlow(config_entries.ConfigFlow):
    VERSION = 1

    async def async_step_user(self, user_input=None):
        return self.async_create_entry(title="Single", data={})


async def setup_entry(hass, entry):
    if entry.data.get("host") == "auth" and "password" not in entry.data:
        raise ConfigEntryAuthFailed("bad credentials")


async def unload_entry(hass, entry):
    return None


SCENARIOS: dict[str, list[dict[str, Any]]] = {
    "user": [
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "post", "path": "flow/@last", "body": {"port": "x"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "bad"}},
        {"op": "get", "path": "flow/@last"},
        {"op": "post", "path": "flow/@last", "body": {"host": "h1", "port": 1884}},
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "h1"}},
        {"op": "post", "path": "flow", "body": {"handler": "nope"}},
        {"op": "get", "path": "flow"},
        {"op": "post", "path": "flow/0123456789abcdef0123456789abcdef", "body": {}},
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "ws", "msg": {"type": "config_entries/flow/progress"}},
        {"op": "delete", "path": "flow/@last"},
        {"op": "delete", "path": "flow/@last"},
    ],
    "steps": [
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "menu"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "nope"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "user"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "ext"}},
        {"op": "post", "path": "flow/@last", "body": {"done": True}},
        {"op": "get", "path": "flow/@last"},
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "progress"}},
        {"op": "get", "path": "flow/@last"},
        {"op": "release"},
        {"op": "get", "path": "flow/@last"},
    ],
    "unique": [
        {"op": "post", "path": "flow", "body": {"handler": "golden_single"}},
        {"op": "post", "path": "flow", "body": {"handler": "golden_single"}},
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "confirm:x"}},
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "confirm:x"}},
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "confirm:y"}},
        {"op": "post", "path": "flow/@progress:0", "body": {}},
        {"op": "ws", "msg": {"type": "config_entries/ignore_flow", "flow_id": "@progress:0", "title": "Ignored"}},
        {"op": "ws", "msg": {"type": "config_entries/ignore_flow", "flow_id": "nope", "title": "x"}},
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "ws", "msg": {"type": "config_entries/ignore_flow", "flow_id": "@last", "title": "x"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "confirm:y"}},
        {"op": "post", "path": "flow/@last", "body": {}},
    ],
    "reauth": [
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "auth"}},
        {"op": "ws", "msg": {"type": "config_entries/flow/progress"}},
        {"op": "get", "path": "flow/@progress:0"},
        {"op": "post", "path": "flow/@progress:0", "body": {"password": "pw"}},
        {"op": "post", "path": "flow", "body": {"handler": "golden", "entry_id": "@entry:0"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "auth"}},
        {"op": "post", "path": "flow", "body": {"handler": "golden", "entry_id": "@entry:0"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "other"}},
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "auth2"}},
        {"op": "update", "entry": "@entry:1", "data": {"host": "auth"}},
        {"op": "reload", "entry": "@entry:1"},
        {"op": "reload", "entry": "@entry:1"},
        {"op": "remove", "entry": "@entry:1"},
    ],
    "options": [
        {"op": "post", "path": "flow", "body": {"handler": "golden"}},
        {"op": "post", "path": "flow/@last", "body": {"host": "h1"}},
        {"op": "post", "path": "options/flow", "body": {"handler": "@entry:0"}},
        {"op": "post", "path": "options/flow/@last", "body": {"opt": "x"}},
        {"op": "post", "path": "options/flow/@last", "body": {"opt": 5}},
        {"op": "post", "path": "flow", "body": {"handler": "golden_single"}},
        {"op": "post", "path": "options/flow", "body": {"handler": "@entry:1"}},
        {"op": "post", "path": "subentries/flow", "body": {"handler": ["@entry:0", "thing"]}},
        {"op": "post", "path": "subentries/flow/@last", "body": {"name": "a"}},
        {"op": "post", "path": "subentries/flow", "body": {"handler": ["@entry:0", "thing"]}},
        {"op": "post", "path": "subentries/flow/@last", "body": {"name": "a"}},
        {"op": "post", "path": "subentries/flow", "body": {"handler": ["@entry:0", "nope"]}},
        {"op": "post", "path": "subentries/flow",
         "body": {"handler": ["@entry:0", "thing"], "subentry_id": "@subentry:0:0"}},
        {"op": "get", "path": "subentries/flow/@last"},
        {"op": "post", "path": "subentries/flow/@last", "body": {"name": "b"}},
        {"op": "ws", "msg": {"type": "config_entries/subentries/list", "entry_id": "@entry:0"}},
        {"op": "delete", "path": "options/flow/nope"},
    ],
    "group_binary_sensor": [
        {"op": "register", "entity_id": "binary_sensor.a"},
        {"op": "register", "entity_id": "binary_sensor.b"},
        {"op": "state", "entity_id": "binary_sensor.a", "state": "on"},
        {"op": "state", "entity_id": "binary_sensor.b", "state": "off"},
        {"op": "ws", "msg": {"type": "group/start_preview", "flow_id": "x", "flow_type": "config_flow",
                             "user_input": {}}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "binary_sensor"}},
        {"op": "ws", "msg": {"type": "group/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Doors", "entities": ["binary_sensor.a", "binary_sensor.b"]}}},
        {"op": "state", "entity_id": "binary_sensor.b", "state": "on"},
        {"op": "ws", "msg": {"type": "unsubscribe_events", "subscription": "@prevws"}},
        {"op": "state", "entity_id": "binary_sensor.b", "state": "unavailable"},
        {"op": "ws", "msg": {"type": "group/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Doors"}}},
        {"op": "ws", "msg": {"type": "group/start_preview", "flow_id": "nope", "flow_type": "config_flow",
                             "user_input": {}}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Doors", "entities": ["binary_sensor.a", "binary_sensor.b"],
                                                      "hide_members": True, "all": True}},
        {"op": "state", "entity_id": "binary_sensor.b", "state": "off"},
        {"op": "state", "entity_id": "binary_sensor.b", "state": "on"},
        {"op": "post", "path": "options/flow", "body": {"handler": "@entry:0"}},
        {"op": "ws", "msg": {"type": "group/start_preview", "flow_id": "@last", "flow_type": "options_flow",
                             "user_input": {"entities": ["binary_sensor.a"], "hide_members": False}}},
        {"op": "post", "path": "options/flow/@last", "body": {"entities": ["binary_sensor.a"], "hide_members": True,
                                                              "all": False}},
        {"op": "state", "entity_id": "binary_sensor.a", "state": "off"},
        {"op": "remove", "entry": "@entry:0"},
    ],
    "group_switch_button": [
        {"op": "state", "entity_id": "switch.s1", "state": "on", "attributes": {"assumed_state": True}},
        {"op": "state", "entity_id": "switch.s2", "state": "off"},
        {"op": "state", "entity_id": "button.b1", "state": "unknown"},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "switch"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Sw", "entities": ["switch.s1", "switch.s2"]}},
        {"op": "service", "domain": "switch", "service": "turn_off", "data": {"entity_id": "switch.sw"}},
        {"op": "state", "entity_id": "switch.s1", "state": "unavailable"},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "button"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Bt", "entities": ["button.b1"]}},
        {"op": "service", "domain": "button", "service": "press", "data": {"entity_id": "button.bt"}},
        {"op": "post", "path": "options/flow", "body": {"handler": "@entry:0"}},
        {"op": "post", "path": "options/flow/@last", "body": {"entities": ["switch.s2"], "all": True}},
        {"op": "state", "entity_id": "switch.s2", "state": "on"},
    ],
    "group_light": [
        {"op": "state", "entity_id": "light.l1", "state": "on", "attributes": {
            "brightness": 100, "color_mode": "hs", "hs_color": [10, 50], "rgb_color": [255, 100, 50],
            "xy_color": [0.5, 0.4], "color_temp_kelvin": 3000, "supported_color_modes": ["hs", "color_temp"],
            "effect_list": ["b", "None", "a"], "effect": "a", "supported_features": 44,
            "min_color_temp_kelvin": 2500, "max_color_temp_kelvin": 6000}},
        {"op": "state", "entity_id": "light.l2", "state": "on", "attributes": {
            "brightness": 51, "color_mode": "hs", "hs_color": [350, 70], "supported_color_modes": ["brightness"],
            "effect_list": ["off", "c"], "effect": "c", "supported_features": 20, "assumed_state": True,
            "max_color_temp_kelvin": 6800}},
        {"op": "state", "entity_id": "light.l3", "state": "off", "attributes": {
            "supported_color_modes": ["rgbw"], "min_color_temp_kelvin": 2200}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "light"}},
        {"op": "ws", "msg": {"type": "group/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Lights", "entities": ["light.l1", "light.l2"]}}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Lights",
                                                      "entities": ["light.l1", "light.l2", "light.l3"]}},
        {"op": "service", "domain": "light", "service": "turn_on",
         "data": {"entity_id": "light.lights", "brightness_pct": 50, "transition": 2, "rgb_color": [255, 0, 0],
                  "effect": "a", "flash": "short"}},
        {"op": "service", "domain": "light", "service": "turn_on",
         "data": {"entity_id": "light.lights", "color_temp_kelvin": 3500}},
        {"op": "service", "domain": "light", "service": "turn_off",
         "data": {"entity_id": "light.lights", "transition": 1, "flash": "long"}},
        {"op": "state", "entity_id": "light.l1", "state": "on", "attributes": {
            "brightness": 255, "color_mode": "rgb", "rgb_color": [255, 100, 51],
            "supported_color_modes": ["rgb", "onoff"], "effect": "b"}},
        {"op": "state", "entity_id": "light.l2", "state": "on", "attributes": {
            "brightness": 0, "color_mode": "rgb", "rgb_color": [100, 0, 0], "supported_color_modes": ["rgb"],
            "effect": "b"}},
        {"op": "state", "entity_id": "light.l3", "state": "on", "attributes": {
            "color_mode": "rgbw", "rgbw_color": [10, 20, 30, 41], "supported_color_modes": ["rgbw"]}},
        {"op": "state", "entity_id": "light.l1", "state": "on", "attributes": {
            "color_mode": "onoff", "supported_color_modes": ["onoff"]}},
        {"op": "state", "entity_id": "light.l2", "state": "on", "attributes": {
            "color_mode": "color_temp", "color_temp_kelvin": 2700, "supported_color_modes": ["color_temp"]}},
        {"op": "state", "entity_id": "light.l3", "state": "unknown"},
        {"op": "post", "path": "options/flow", "body": {"handler": "@entry:0"}},
        {"op": "ws", "msg": {"type": "group/start_preview", "flow_id": "@last", "flow_type": "options_flow",
                             "user_input": {"entities": ["light.l1", "light.l3"], "hide_members": False,
                                            "all": True}}},
        {"op": "post", "path": "options/flow/@last", "body": {"entities": ["light.l1", "light.l2", "light.l3"],
                                                              "all": True}},
        {"op": "state", "entity_id": "light.l3", "state": "off"},
        {"op": "state", "entity_id": "light.l1", "state": "unavailable"},
        {"op": "state", "entity_id": "light.l2", "state": "unavailable"},
        {"op": "state", "entity_id": "light.l3", "state": "unavailable"},
    ],
    "group_cover": [
        {"op": "state", "entity_id": "cover.c1", "state": "open",
         "attributes": {"current_position": 30, "supported_features": 15}},
        {"op": "state", "entity_id": "cover.c2", "state": "closed",
         "attributes": {"current_position": 80, "current_tilt_position": 40, "supported_features": 179}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "cover"}},
        {"op": "ws", "msg": {"type": "group/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Covers", "entities": ["cover.c1", "cover.c2"]}}},
        {"op": "state", "entity_id": "cover.c2", "state": "closed",
         "attributes": {"current_position": 80, "current_tilt_position": 40, "supported_features": 4}},
        {"op": "state", "entity_id": "cover.c2", "state": "closed",
         "attributes": {"current_position": 81, "current_tilt_position": 40, "supported_features": 4}},
        {"op": "ws", "msg": {"type": "unsubscribe_events", "subscription": "@prevws"}},
        {"op": "state", "entity_id": "cover.c2", "state": "closed",
         "attributes": {"current_position": 80, "current_tilt_position": 40, "supported_features": 179}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Covers", "entities": ["cover.c1", "cover.c2"]}},
        {"op": "service", "domain": "cover", "service": "open_cover", "data": {"entity_id": "cover.covers"}},
        {"op": "service", "domain": "cover", "service": "close_cover", "data": {"entity_id": "cover.covers"}},
        {"op": "service", "domain": "cover", "service": "stop_cover", "data": {"entity_id": "cover.covers"}},
        {"op": "service", "domain": "cover", "service": "set_cover_position",
         "data": {"entity_id": "cover.covers", "position": 50}},
        {"op": "service", "domain": "cover", "service": "open_cover_tilt", "data": {"entity_id": "cover.covers"}},
        {"op": "service", "domain": "cover", "service": "close_cover_tilt", "data": {"entity_id": "cover.covers"}},
        {"op": "service", "domain": "cover", "service": "set_cover_tilt_position",
         "data": {"entity_id": "cover.covers", "tilt_position": 10}},
        {"op": "service", "domain": "cover", "service": "toggle", "data": {"entity_id": "cover.covers"}},
        {"op": "state", "entity_id": "cover.c1", "state": "opening",
         "attributes": {"current_position": 35, "supported_features": 15}},
        {"op": "state", "entity_id": "cover.c2", "state": "closing",
         "attributes": {"current_tilt_position": 41, "supported_features": 128, "assumed_state": True}},
        {"op": "service", "domain": "cover", "service": "toggle", "data": {"entity_id": "cover.covers"}},
        {"op": "state", "entity_id": "cover.c1", "state": "closed",
         "attributes": {"current_position": 0, "supported_features": 15}},
        {"op": "state", "entity_id": "cover.c2", "state": "unknown", "attributes": {"supported_features": 128}},
        {"op": "state", "entity_id": "cover.c1", "state": "unavailable"},
        {"op": "state", "entity_id": "cover.c2", "state": "unavailable"},
        {"op": "post", "path": "options/flow", "body": {"handler": "@entry:0"}},
        {"op": "post", "path": "options/flow/@last", "body": {"entities": ["cover.c1"]}},
        {"op": "state", "entity_id": "cover.c1", "state": "open",
         "attributes": {"current_position": 60, "supported_features": 15}},
    ],
    "group_sensor": [
        {"op": "state", "entity_id": "sensor.t1", "state": "20.5", "attributes": {
            "unit_of_measurement": "°C", "device_class": "temperature", "state_class": "measurement"}},
        {"op": "state", "entity_id": "sensor.t2", "state": "68", "attributes": {
            "unit_of_measurement": "°F", "device_class": "temperature", "state_class": "measurement"}},
        {"op": "state", "entity_id": "number.n1", "state": "19.25", "attributes": {
            "unit_of_measurement": "°C", "device_class": "temperature", "state_class": "measurement"}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "ws", "msg": {"type": "group/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Temp", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                            "type": "mean"}}},
        {"op": "state", "entity_id": "sensor.t2", "state": "abc", "attributes": {
            "unit_of_measurement": "°F", "device_class": "temperature", "state_class": "measurement"}},
        {"op": "ws", "msg": {"type": "unsubscribe_events", "subscription": "@prevws"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Temp", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "bogus"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Temp", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "mean"}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "S last", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "last"}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "S first_available", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "first_available"}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Sensor Group", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "max"}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "S median", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "median"}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "S min", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "min"}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "S product", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "product"}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "S range", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "range"}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "S stdev", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "stdev"}},
        {"op": "post", "path": "flow", "body": {"handler": "group"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "S sum", "entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                      "type": "sum"}},
        {"op": "state", "entity_id": "sensor.t2", "state": "68", "attributes": {
            "unit_of_measurement": "°F", "device_class": "temperature", "state_class": "measurement"}},
        {"op": "state", "entity_id": "number.n1", "state": "21.75", "attributes": {
            "unit_of_measurement": "°C", "device_class": "temperature", "state_class": "total"}},
        {"op": "state", "entity_id": "number.n1", "state": "21.75", "attributes": {
            "unit_of_measurement": "°C", "device_class": "humidity", "state_class": "measurement"}},
        {"op": "state", "entity_id": "number.n1", "state": "21.75", "attributes": {
            "unit_of_measurement": "W", "device_class": "temperature", "state_class": "measurement"}},
        {"op": "state", "entity_id": "number.n1", "state": "21.75", "attributes": {
            "unit_of_measurement": "°C", "device_class": "temperature", "state_class": "measurement"}},
        {"op": "state", "entity_id": "sensor.t1", "state": "1", "attributes": {"unit_of_measurement": "W"}},
        {"op": "state", "entity_id": "sensor.t2", "state": "2", "attributes": {"unit_of_measurement": "kW"}},
        {"op": "state", "entity_id": "number.n1", "state": "3", "attributes": {"unit_of_measurement": "W"}},
        {"op": "state", "entity_id": "sensor.t2", "state": "2", "attributes": {"unit_of_measurement": "W"}},
        {"op": "state", "entity_id": "sensor.t1", "state": "unknown", "attributes": {"unit_of_measurement": "W"}},
        {"op": "post", "path": "options/flow", "body": {"handler": "@entry:0"}},
        {"op": "ws", "msg": {"type": "group/start_preview", "flow_id": "@last", "flow_type": "options_flow",
                             "user_input": {"entities": ["sensor.t2", "number.n1"], "hide_members": False,
                                            "type": "sum"}}},
        {"op": "post", "path": "options/flow/@last", "body": {"entities": ["sensor.t1", "sensor.t2", "number.n1"],
                                                              "type": "mean", "ignore_non_numeric": False}},
        {"op": "state", "entity_id": "sensor.t1", "state": "x", "attributes": {"unit_of_measurement": "W"}},
        {"op": "state", "entity_id": "sensor.t1", "state": "unavailable"},
        {"op": "state", "entity_id": "sensor.t2", "state": "unavailable"},
        {"op": "state", "entity_id": "number.n1", "state": "unavailable"},
    ],
    "template_sensor": [
        {"op": "state", "entity_id": "sensor.src", "state": "5"},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "x", "flow_type": "config_flow",
                             "user_input": {"name": "X"}}},
        {"op": "post", "path": "flow", "body": {"handler": "template"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "sensor"}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Double", "state": "{{ states('sensor.src') | float * 2 }}",
                                            "unit_of_measurement": "W", "device_class": "power"}}},
        {"op": "state", "entity_id": "sensor.src", "state": "7"},
        {"op": "ws", "msg": {"type": "unsubscribe_events", "subscription": "@prevws"}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Bad", "state": "{{ 1 }}", "device_class": "power",
                                            "unit_of_measurement": "nope", "state_class": "total"}}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Bad", "state": "{{ 1 }}", "device_class": "date",
                                            "state_class": "measurement"}}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Zero", "state": "{{ 1 / 0 }}"}}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Long", "state": "{{ 'x' * 300 }}"}}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Me", "state": "{{ this.entity_id }}",
                                            "additional_options": {"availability": "{{ is_state('sensor.src', '7') }}"}}}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Double", "state": "{{ states('sensor.src') | float * 2 }}",
                                                      "unit_of_measurement": "W", "device_class": "power",
                                                      "state_class": "measurement",
                                                      "additional_options": {"availability": "{{ states('sensor.src') != '0' }}"}}},
        {"op": "state", "entity_id": "sensor.src", "state": "8"},
        {"op": "state", "entity_id": "sensor.src", "state": "0"},
        {"op": "post", "path": "options/flow", "body": {"handler": "@entry:0"}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "options_flow",
                             "user_input": {"state": "{{ this.entity_id }} {{ states('sensor.src') }}"}}},
        {"op": "ws", "msg": {"type": "unsubscribe_events", "subscription": "@prevws"}},
        {"op": "post", "path": "options/flow/@last", "body": {"state": "{{ states('sensor.src') | int + 1 }}",
                                                              "unit_of_measurement": "kW", "device_class": "power"}},
        {"op": "state", "entity_id": "sensor.src", "state": "3"},
        {"op": "remove", "entry": "@entry:0"},
    ],
    "template_platforms": [
        {"op": "state", "entity_id": "sensor.src", "state": "40"},
        {"op": "post", "path": "flow", "body": {"handler": "template"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "binary_sensor"}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Hot", "state": "{{ states('sensor.src') | int > 30 }}",
                                            "device_class": "heat"}}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Hot", "state": "{{ states('sensor.src') | int > 30 }}",
                                                      "device_class": "heat"}},
        {"op": "post", "path": "flow", "body": {"handler": "template"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "switch"}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Sw", "value_template": "{{ states('sensor.src') == '40' }}"}}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Sw", "value_template": "{{ states('sensor.src') == '40' }}"}},
        {"op": "post", "path": "flow", "body": {"handler": "template"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "switch"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Opt"}},
        {"op": "service", "domain": "switch", "service": "turn_on", "data": {"entity_id": "switch.opt"}},
        {"op": "post", "path": "flow", "body": {"handler": "template"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "number"}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Num", "state": "{{ states('sensor.src') }}", "min": 0, "max": 50,
                                            "step": 0.5, "set_value": []}}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Num", "state": "{{ states('sensor.src') }}",
                                                      "min": 0, "max": 50, "step": 0.5, "set_value": [],
                                                      "unit_of_measurement": "°C", "device_class": "temperature"}},
        {"op": "post", "path": "flow", "body": {"handler": "template"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "select"}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Sel", "state": "b", "options": "{{ ['a', 'b'] }}"}}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Sel", "state": "b", "options": "{{ ['a', 'b'] }}"}},
        {"op": "post", "path": "flow", "body": {"handler": "template"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "button"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Btn", "press": [], "device_class": "restart"}},
        {"op": "post", "path": "flow", "body": {"handler": "template"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "light"}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Lamp", "state": "{{ true }}", "level": "{{ 128 }}",
                                            "turn_on": [], "turn_off": [], "set_level": []}}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Lamp", "state": "{{ true }}", "level": "{{ 128 }}",
                                                      "hs": "{{ (120.5, 50.5) }}", "turn_on": [], "turn_off": [],
                                                      "set_level": [], "set_hs": []}},
        {"op": "post", "path": "flow", "body": {"handler": "template"}},
        {"op": "post", "path": "flow/@last", "body": {"next_step_id": "cover"}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Blind", "state": "open"}},
        {"op": "ws", "msg": {"type": "template/start_preview", "flow_id": "@last", "flow_type": "config_flow",
                             "user_input": {"name": "Blind", "position": "{{ states('sensor.src') }}",
                                            "set_cover_position": []}}},
        {"op": "post", "path": "flow/@last", "body": {"name": "Blind", "position": "{{ states('sensor.src') }}",
                                                      "open_cover": [], "close_cover": [], "set_cover_position": [],
                                                      "device_class": "blind"}},
        {"op": "state", "entity_id": "sensor.src", "state": "20"},
        {"op": "post", "path": "options/flow", "body": {"handler": "@entry:3"}},
        {"op": "post", "path": "options/flow/@last", "body": {"state": "{{ states('sensor.src') }}", "min": 10,
                                                              "max": 30, "step": 1, "set_value": []}},
        {"op": "reload", "entry": "@entry:0"},
    ],
}

MQTT_OTHER = {"set_client_cert": False, "set_ca_cert": "off"}
SCENARIOS["mqtt"] = [
    {"op": "post", "path": "flow", "body": {"handler": "mqtt"}},
    {"op": "post", "path": "flow/@last", "body": {"broker": "bad", "username": "u", "password": "p",
                                                  "other_settings": MQTT_OTHER}},
    {"op": "upload", "file": "client.pem"},
    {"op": "post", "path": "flow/@last", "body": {"broker": "127.0.0.1", "other_settings": {
        "set_client_cert": True, "client_cert": "@upload:0", "set_ca_cert": "off"}}},
    {"op": "upload", "file": "bad.pem"},
    {"op": "post", "path": "flow/@last", "body": {"broker": "127.0.0.1", "other_settings": {
        "set_client_cert": False, "set_ca_cert": "custom", "certificate": "@upload:1"}}},
    {"op": "upload", "file": "other.key"},
    {"op": "post", "path": "flow/@last", "body": {"broker": "127.0.0.1", "other_settings": {
        "set_client_cert": True, "client_cert": "@upload:0", "client_key": "@upload:2", "set_ca_cert": "off"}}},
    {"op": "post", "path": "flow/@last", "body": {"broker": "127.0.0.1", "other_settings": {
        "set_client_cert": False, "set_ca_cert": "auto", "transport": "websockets", "ws_headers": "[1]"}}},
    {"op": "upload", "file": "ca.der"},
    {"op": "upload", "file": "client_key.der"},
    {"op": "post", "path": "flow/@last", "body": {"broker": "127.0.0.1", "port": 1, "protocol": "3.1.1",
                                                  "username": "u", "password": "p", "other_settings": {
        "client_id": "hago", "keepalive": 30, "set_client_cert": True, "client_cert": "@upload:0",
        "client_key": "@upload:4", "set_ca_cert": "custom", "certificate": "@upload:3", "tls_insecure": True,
        "transport": "websockets", "ws_path": "/mqtt", "ws_headers": "{\"X-A\": \"b\"}"}}},
    {"op": "post", "path": "flow", "body": {"handler": "mqtt", "entry_id": "@entry:0"}},
    {"op": "post", "path": "flow/@last", "body": {"broker": "127.0.0.1", "port": 2, "protocol": "5", "username": "u",
                                                  "password": "__**password_not_changed**__", "other_settings": {
        "set_client_cert": True, "set_ca_cert": "custom", "transport": "tcp", "ws_path": "/x"}}},
    {"op": "reauth", "entry": "@entry:0"},
    {"op": "get", "path": "flow/@progress:0"},
    {"op": "post", "path": "flow/@progress:0", "body": {"username": "u", "password": "wrong"}},
    {"op": "post", "path": "flow/@progress:0", "body": {"username": "u2",
                                                        "password": "__**password_not_changed**__"}},
    {"op": "post", "path": "options/flow", "body": {"handler": "@entry:0"}},
    {"op": "post", "path": "options/flow/@last", "body": {"discovery": True, "discovery_prefix": "a/#",
                                                          "birth_enable": True, "birth_topic": "b", "will_enable": False}},
    {"op": "post", "path": "options/flow/@last", "body": {
        "discovery": False, "discovery_prefix": "ha", "discovery_qos": 1, "birth_enable": True,
        "birth_topic": "hago/birth", "birth_payload": "up", "birth_qos": 1, "birth_retain": True,
        "will_enable": False, "will_topic": "x"}},
    {"op": "post", "path": "options/flow", "body": {"handler": "@entry:0"}},
    {"op": "post", "path": "options/flow/@last", "body": {"birth_enable": True, "birth_topic": "b/+",
                                                          "will_enable": True}},
    {"op": "remove", "entry": "@entry:0"},
]

GROUP_DOMAINS = ("binary_sensor", "switch", "button", "light", "cover", "sensor", "number", "select")
TS = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?\+00:00")


def plain(v):
    return json_loads(json_bytes(v))


class Conn:
    """A websocket connection the command handlers write to."""

    def __init__(self):
        self.user = SimpleNamespace(is_admin=True, id="user")
        self.subscriptions = {}
        self.msgs = []

    def send_result(self, msg_id, result=None):
        self.msgs.append(plain(messages.result_message(msg_id, result)))

    def send_error(self, msg_id, code, message):
        self.msgs.append(plain(messages.error_message(msg_id, code, message)))

    def send_message(self, msg):
        if isinstance(msg, (bytes, str)):
            self.msgs.append(json_loads(msg))
        else:
            self.msgs.append(plain(msg))

    def async_handle_exception(self, msg, err):
        self.msgs.append({"id": msg["id"], "exception": f"{type(err).__name__}: {err}"})

    def take(self):
        out, self.msgs = self.msgs, []
        return out


WS = {
    "config_entries/flow/progress": views.config_entries_flow_progress,
    "config_entries/flow/subscribe": views.config_entries_flow_subscribe,
    "config_entries/ignore_flow": views.ignore_config_flow,
    "config_entries/subentries/list": views.config_subentry_list,
}


def view_json(view, result):
    return plain(view._prepare_result_json(result))


async def rest(hass, method, path, body):
    """A flow view's reply: (status, JSON or text)."""
    ce = hass.config_entries
    parts = path.split("/")
    kind = {"flow": "config", "options": "options", "subentries": "subentries"}[parts[0]]
    if kind == "config":
        index, resource = views.ConfigManagerFlowIndexView(ce.flow), views.ConfigManagerFlowResourceView(ce.flow)
        flow_id = parts[1] if len(parts) > 1 else None
    else:
        mgr = ce.options if kind == "options" else ce.subentries
        cls = (views.OptionManagerFlowIndexView, views.OptionManagerFlowResourceView) if kind == "options" else \
            (views.SubentryManagerFlowIndexView, views.SubentryManagerFlowResourceView)
        index, resource = cls[0](mgr), cls[1](mgr)
        flow_id = parts[2] if len(parts) > 2 else None
    if flow_id is None:
        if method == "GET":
            return 405, "405: Method Not Allowed"
        data = dict(body)
        if kind == "subentries":
            data["handler"] = tuple(data["handler"])
        try:
            result = await index._flow_mgr.async_init(data["handler"], context=index.get_context(data))
        except data_entry_flow.UnknownHandler:
            return 404, {"message": "Invalid handler specified"}
        except data_entry_flow.UnknownStep as err:
            return 400, {"message": str(err)}
        return 200, view_json(index, result)
    try:
        if method == "DELETE":
            resource._flow_mgr.async_abort(flow_id)
            return 200, {"message": "Flow aborted"}
        result = await resource._flow_mgr.async_configure(flow_id, body if method == "POST" else None)
    except data_entry_flow.UnknownFlow:
        return 404, {"message": "Invalid flow specified"}
    except data_entry_flow.InvalidData as ex:
        return 400, {"errors": plain(ex.schema_errors)}
    return 200, view_json(resource, result)


ID = re.compile(r"[0-9A-HJKMNP-TV-Z]{26}|[0-9a-f]{32}")
DROP = {"created_at", "modified_at"}


def normalize(v, ids):
    """v with ids as {idN} in order of appearance and timestamps dropped."""
    if isinstance(v, dict):
        return {normalize(k, ids): normalize(x, ids) for k, x in v.items() if k not in DROP}
    if isinstance(v, list):
        return [normalize(x, ids) for x in v]
    if isinstance(v, str):
        return ID.sub(lambda m: ids.setdefault(m.group(0), "{id%d}" % (len(ids) + 1)), v)
    return v


HELPERS = ("group", "template")


def golden_entries(hass):
    return [e for e in hass.config_entries.async_entries()
            if e.domain.startswith("golden") or e.domain in HELPERS or e.domain == "mqtt"]


def sorted_ids(data):
    """data with a set of entity ids (the cover group's) as a sorted list."""
    if isinstance(data.get("entity_id"), (set, frozenset)):
        return {**data, "entity_id": sorted(data["entity_id"])}
    return data


def group_records(hass, calls):
    states = sorted([s.entity_id, TS.sub("{ts}", s.state), plain(s.attributes)] for s in hass.states.async_all()
                    if s.domain in GROUP_DOMAINS)
    reg = sorted([e.entity_id, e.platform, e.hidden_by and str(e.hidden_by), e.config_entry_id]
                 for e in er.async_get(hass).entities.values() if e.platform in ("golden", *HELPERS))
    issues = sorted([i.domain, i.issue_id, i.translation_key, str(i.severity), i.is_fixable, i.is_persistent,
                     i.translation_placeholders, i.config_entry_id]
                    for i in ir.async_get(hass).issues.values() if i.domain in HELPERS)
    out = {"states": states, "registry": reg, "calls": list(calls), "group_issues": issues}
    calls.clear()
    return out


def resolve(v, refs, hass):  # noqa: C901
    """v with @ references replaced."""
    if isinstance(v, dict):
        return {k: resolve(x, refs, hass) for k, x in v.items()}
    if isinstance(v, list):
        return [resolve(x, refs, hass) for x in v]
    if not isinstance(v, str):
        return v
    out = []
    for part in v.split("/"):
        if part == "@last":
            part = refs["last"]
        elif part.startswith("@progress:"):
            part = hass.config_entries.flow.async_progress()[int(part.split(":")[1])]["flow_id"]
        elif part.startswith("@entry:"):
            part = golden_entries(hass)[int(part.split(":")[1])].entry_id
        elif part.startswith("@subentry:"):
            _, n, m = part.split(":")
            part = list(golden_entries(hass)[int(n)].subentries)[int(m)]
        elif part.startswith("@upload:"):
            part = refs["uploads"][int(part.split(":")[1])]
        out.append(part)
    return "/".join(out)


async def upload(hass, name, refs):
    """FileUploadView.post of a fixture file."""
    from homeassistant.components import file_upload  # noqa: PLC0415

    if file_upload._DATA not in hass.data:
        hass.data[file_upload._DATA] = await file_upload.FileUploadData.create(hass)
    data = hass.data[file_upload._DATA]
    fid = ulid_hex()
    with open(os.path.join(MQTT_FIXTURES, name), "rb") as f:
        content = f.read()

    def write():
        data.file_dir(fid).mkdir()
        (data.file_dir(fid) / name).write_bytes(content)

    await hass.async_add_executor_job(write)
    data.files[fid] = name
    refs["uploads"].append(fid)
    return {"status": 200, "body": {"file_id": fid}}


async def run(steps, config_dir, group):
    from homeassistant.components import mqtt  # noqa: PLC0415
    from homeassistant.components.mqtt import config_flow as mqtt_flow  # noqa: PLC0415

    from homeassistant.components.mqtt import client as mqtt_client  # noqa: PLC0415

    mqtt.try_connection = mqtt_flow.try_connection = fake_try_connection
    mqtt_client.MQTT.async_connect = fake_connect
    hass = HomeAssistant(config_dir)
    hass.config.skip_pip = True
    await hass.config.async_set_time_zone("UTC")
    loader.async_setup(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, {})
    if not await bootstrap.async_load_base_functionality(hass):
        raise RuntimeError("base functionality failed")
    STATE.release = asyncio.Event()
    STATE.tasks = []
    mock_integration(hass, MockModule("golden", async_setup_entry=setup_entry, async_unload_entry=unload_entry))
    mock_platform(hass, "golden.config_flow")
    config_entries.HANDLERS["golden"] = GoldenFlow
    mock_integration(hass, MockModule("golden_single", async_setup_entry=setup_entry,
                                      partial_manifest={"single_config_entry": True}))
    mock_platform(hass, "golden_single.config_flow")
    config_entries.HANDLERS["golden_single"] = SingleFlow
    ws_commands.async_register_commands(hass, websocket_api.async_register_command)
    # mqtt's dependencies: the bare instance has no http server; the
    # uploads are stored directly (upload()).
    hass.config.components.update({"http", "file_upload"})
    wsev = []

    def ws_send(msg):
        m = json_loads(msg) if isinstance(msg, (bytes, str)) else plain(msg)
        # template/start_preview's listeners are sets.
        if isinstance(ls := (m.get("event") or {}).get("listeners"), dict):
            for k in ("entities", "domains"):
                ls[k] = sorted(ls[k])
        wsev.append(m)

    real = ActiveConnection(logging.getLogger("golden.ws"), hass, ws_send,
                            SimpleNamespace(is_admin=True, id="user", name="user"), None, None)
    calls = []
    hass.bus.async_listen(EVENT_CALL_SERVICE, callback(
        lambda e: calls.append([e.data["domain"], e.data["service"], plain(sorted_ids(e.data["service_data"]))])))
    await hass.async_start()
    events = []
    for typ in (data_entry_flow.EVENT_DATA_ENTRY_FLOW_PROGRESSED, data_entry_flow.EVENT_DATA_ENTRY_FLOW_PROGRESS_UPDATE):
        hass.bus.async_listen(typ, callback(lambda e: events.append([e.event_type, plain(e.data)])))
    sub = Conn()
    views.config_entries_flow_subscribe(hass, sub, {"id": 1, "type": "config_entries/flow/subscribe"})
    iss = ir.async_get(hass)
    ids: dict[str, str] = {}
    refs = {"last": None, "prevws": None, "uploads": []}
    out = [{"step": {"op": "subscribe"}, "sub": normalize(sub.take(), ids)}]
    conn = Conn()
    msg_id = 1
    for step in steps:
        op = step["op"]
        rec: dict[str, Any] = {}
        try:
            if op in ("post", "get", "delete"):
                body = resolve(step.get("body"), refs, hass)
                status, reply = await rest(hass, op.upper(), resolve(step["path"], refs, hass), body)
                rec["result"] = {"status": status, "body": reply}
                if isinstance(reply, dict) and "flow_id" in reply:
                    refs["last"] = reply["flow_id"]
            elif op == "ws":
                msg_id += 1
                msg = {"id": msg_id, **resolve(step["msg"], refs, hass)}
                if msg.get("subscription") == "@prevws":
                    msg["subscription"] = refs["prevws"]
                refs["prevws"] = msg_id
                if msg["type"] in WS:
                    WS[msg["type"]](hass, conn, msg)
                    await hass.async_block_till_done(wait_background_tasks=True)
                    rec["result"] = conn.take()
                else:
                    real.async_handle(msg)
                    await hass.async_block_till_done(wait_background_tasks=True)
                    n = next((i + 1 for i, m in enumerate(wsev) if m.get("id") == msg_id and m["type"] == "result"),
                             len(wsev))
                    rec["result"], wsev[:] = wsev[:n], wsev[n:]
            elif op == "register":
                domain, object_id = step["entity_id"].split(".")
                er.async_get(hass).async_get_or_create(domain, "golden", object_id, suggested_object_id=object_id)
            elif op == "state":
                hass.states.async_set(step["entity_id"], step["state"], step.get("attributes"))
            elif op == "service":
                await hass.services.async_call(step["domain"], step["service"], step["data"], blocking=True)
            elif op == "release":
                STATE.release.set()
                for t in STATE.tasks:
                    await t
            elif op == "update":
                e = hass.config_entries.async_get_known_entry(resolve(step["entry"], refs, hass))
                rec["result"] = hass.config_entries.async_update_entry(e, data=step["data"])
            elif op == "upload":
                rec["result"] = await upload(hass, step["file"], refs)
            elif op == "reauth":
                hass.config_entries.async_get_known_entry(resolve(step["entry"], refs, hass)).async_start_reauth(hass)
            elif op == "reload":
                rec["result"] = await hass.config_entries.async_reload(resolve(step["entry"], refs, hass))
            elif op == "remove":
                rec["result"] = await hass.config_entries.async_remove(resolve(step["entry"], refs, hass))
            else:
                raise ValueError(op)
        except Exception as err:  # noqa: BLE001
            rec["result"] = f"{type(err).__name__}: {err}"
        await hass.async_block_till_done(wait_background_tasks=True)
        rec["progress"] = plain(hass.config_entries.flow.async_progress())
        rec["entries"] = [plain(e.as_json_fragment) for e in golden_entries(hass)]
        if mq := [[plain(dict(e.data)), plain(dict(e.options))] for e in golden_entries(hass) if e.domain == "mqtt"]:
            rec["mqtt_data"] = mq
        rec["issues"] = sorted([i.issue_id, i.translation_key, i.issue_domain, i.severity and str(i.severity),
                                i.is_fixable, plain(i.data), i.translation_placeholders]
                               for i in iss.issues.values() if i.issue_id.startswith("config_entry_reauth"))
        rec["events"] = list(events)
        events.clear()
        rec["sub"] = sub.take()
        if group:
            rec.update(group_records(hass, calls))
            rec["wsev"] = list(wsev)
            wsev.clear()
        out.append({"step": step, **normalize(rec, ids)})
    await hass.async_stop(force=True)
    return out


async def main_async():
    result = {}
    only = os.environ.get("GOLDEN_ONLY")
    for name, steps in SCENARIOS.items():
        if only and name != only:
            continue
        with tempfile.TemporaryDirectory() as tmp:
            if name == "mqtt":  # its entry setup reads configuration.yaml
                with open(os.path.join(tmp, "configuration.yaml"), "w", encoding="utf-8") as f:
                    f.write("")
            result[name] = await run(steps, tmp, name.startswith(HELPERS))
    with open(sys.argv[1], "w", encoding="utf-8") as f:
        json.dump(result, f, indent=1, ensure_ascii=False)
        f.write("\n")


asyncio.run(main_async())
