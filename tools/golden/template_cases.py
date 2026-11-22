"""Record template integration goldens: python tools/golden/template_cases.py <out.json>.

Every case writes a configuration.yaml, sets the input states, sets up the
template integration on a stopped instance and starts it, then runs the
steps. After the start and after each step it records the states the
template entities own (every state but the inputs) and the log lines.

Steps:
    {"set": [entity_id, state, attributes?]}  hass.states.async_set
    {"remove": entity_id}                      hass.states.async_remove
    {"call": [domain, service, data]}          blocking service call
    {"advance": seconds}                       move the (frozen) clock forward
    {"reload": yaml}                           rewrite the file, template.reload

A case with "restore": [[entity_id, state, attributes, extra_data]] seeds
the restore cache as a previous run left it; "restored" then records the
states and logs after the setup, before the start.

Output: a list of {"name", "yaml", "inputs", "steps": [{"step", "error"?,
"logs": [...], "states": {entity_id: {"state", "attributes"}}}]}.
"""

import asyncio
from datetime import UTC, datetime, timedelta
import json
import logging
import os
import re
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
    mock_restore_cache_with_extra_data,
)

from homeassistant import config as conf_util  # noqa: E402
from homeassistant.core import Context, CoreState, State  # noqa: E402
from homeassistant.helpers import frame  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402

INPUTS = [
    ["sensor.c", "20"],
    ["input_boolean.b", "off"],
    ["input_text.t", "hello"],
    ["sensor.src", "7"],
]

CASES = [
    {
        "name": "sensor basic",
        "yaml": """
template:
  - sensor:
      - name: Temp F
        unique_id: temp_f
        state: "{{ states('sensor.c') | float * 9 / 5 + 32 }}"
        unit_of_measurement: "°F"
        device_class: temperature
        state_class: measurement
      - name: Plain
        state: "{{ states('sensor.c') }} degrees"
""",
        "steps": [
            {"set": ["sensor.c", "25.5"]},
            {"set": ["sensor.c", "abc"]},
            {"set": ["sensor.c", "10"]},
        ],
    },
    {
        "name": "sensor validation",
        "yaml": """
template:
  - sensor:
      - name: Numeric
        state: "{{ states('input_text.t') }}"
        state_class: measurement
      - name: Stamp
        state: "{{ states('input_text.t') }}"
        device_class: timestamp
      - name: Day
        state: "{{ states('input_text.t') }}"
        device_class: date
      - name: Total
        state: "{{ 5 }}"
        state_class: total
        last_reset: "{{ states('input_text.t') }}"
""",
        "steps": [
            {"set": ["input_text.t", "2024-01-02T03:04:05+00:00"]},
            {"set": ["input_text.t", "2024-01-02 03:04"]},
            {"set": ["input_text.t", "2024-01-02"]},
            {"set": ["input_text.t", "abc"]},
        ],
    },
    {
        "name": "binary sensor",
        "yaml": """
template:
  - binary_sensor:
      - name: Motion
        state: "{{ is_state('input_boolean.b', 'on') }}"
        device_class: motion
        icon: "{{ 'mdi:run' if is_state('input_boolean.b', 'on') else 'mdi:walk' }}"
        picture: "/local/{{ states('input_boolean.b') }}.png"
        attributes:
          source: "{{ states('input_boolean.b') }}"
          fixed: hello
          me: "{{ this.entity_id }}"
      - name: Words
        state: "{{ states('input_text.t') }}"
""",
        "steps": [
            {"set": ["input_boolean.b", "on"]},
            {"set": ["input_text.t", "yes"]},
            {"set": ["input_text.t", "0"]},
            {"set": ["input_boolean.b", "off"]},
        ],
    },
    {
        "name": "availability",
        "yaml": """
template:
  - sensor:
      - name: Avail
        state: "{{ states('sensor.src') | int * 2 }}"
        availability: "{{ has_value('sensor.src') }}"
        icon: mdi:numeric
      - name: Broken avail
        state: "1"
        availability: "{{ states.sensor.nope.state }}"
""",
        "steps": [
            {"set": ["sensor.src", "unavailable"]},
            {"set": ["sensor.src", "4"]},
            {"remove": "sensor.src"},
            {"set": ["sensor.src", "9"]},
        ],
    },
    {
        "name": "binary sensor delays",
        "yaml": """
template:
  - binary_sensor:
      - name: Delayed
        state: "{{ is_state('input_boolean.b', 'on') }}"
        delay_on: 5
        delay_off: "00:00:03"
      - name: Templated delay
        state: "{{ is_state('input_boolean.b', 'on') }}"
        delay_on: "{{ states('sensor.src') | int }}"
""",
        "steps": [
            {"set": ["input_boolean.b", "on"]},
            {"advance": 2},
            {"advance": 6},
            {"set": ["input_boolean.b", "off"]},
            {"advance": 1},
            {"set": ["input_boolean.b", "on"]},
            {"advance": 10},
            {"set": ["input_boolean.b", "off"]},
            {"advance": 4},
        ],
    },
    {
        "name": "switch",
        "yaml": """
template:
  - switch:
      - name: Optimistic
      - name: Follows
        state: "{{ is_state('input_boolean.b', 'on') }}"
      - name: Forced
        state: "{{ is_state('input_boolean.b', 'on') }}"
        optimistic: true
      - name: Words
        state: "{{ states('input_text.t') }}"
""",
        "steps": [
            {"call": ["switch", "turn_on", {"entity_id": "all"}]},
            {"set": ["input_boolean.b", "on"]},
            {"call": ["switch", "toggle", {"entity_id": ["switch.optimistic", "switch.follows", "switch.forced"]}]},
            {"set": ["input_text.t", "on"]},
            {"set": ["input_text.t", "maybe"]},
        ],
    },
    {
        "name": "names and ids",
        "yaml": """
template:
  - unique_id: sec
    sensor:
      - unique_id: a
        name: "{{ 'Dyn' ~ 'amic' }}"
        state: 1
      - state: 2
      - state: 3
      - default_entity_id: sensor.custom_id
        name: Custom
        state: 4
  - binary_sensor:
      name: Single
      state: "on"
template more:
  - switch:
      - name: Extra
        unique_id: extra
""",
        "steps": [],
    },
    {
        "name": "attributes and errors",
        "yaml": """
template:
  - sensor:
      - name: Attr template
        state: ok
        attributes: "{{ {'a': 1, 'c': states('sensor.c')} }}"
      - name: Attr bad
        state: ok
        attributes: "{{ [1, 2] }}"
      - name: Attr error
        state: ok
        attributes:
          x: "{{ states.sensor.missing.state }}"
      - name: State error
        state: "{{ states.sensor.missing.state }}"
      - name: Icon bad
        state: ok
        icon: "{{ 'bad icon' }}"
""",
        "steps": [
            {"set": ["sensor.c", "21"]},
            {"set": ["sensor.missing", "here"]},
        ],
    },
    {
        "name": "variables",
        "yaml": """
template:
  - variables:
      factor: 2
      label: "{{ 'L' ~ factor }}"
    sensor:
      - name: Scaled
        variables:
          offset: "{{ 10 }}"
        state: "{{ states('sensor.c') | float * factor + offset }}"
        attributes:
          label: "{{ label }}"
""",
        "steps": [
            {"set": ["sensor.c", "1"]},
        ],
    },
    {
        "name": "self reference",
        "yaml": """
template:
  - sensor:
      - name: Counter
        state: "{{ (this.state | int(0)) + 1 }}"
        attributes:
          seen: "{{ this.state }}"
""",
        "steps": [
            {"set": ["sensor.c", "1"]},
        ],
    },
    {
        "name": "config errors",
        "yaml": """
template:
  - sensor:
      - name: No state
  - sensor:
      - name: Bad class
        state: 1
        device_class: nope
  - binary_sensor:
      - name: Auto off
        state: "on"
        auto_off: 5
  - sensor:
      - name: Extra key
        state: 1
        colour: red
  - sensor:
      - name: Bad syntax
        state: "{{ x"
  - sensor:
      - name: Wrong domain
        state: 1
        default_entity_id: switch.x
  - switch:
      - name: Blocked
        attributes:
          device_class: outlet
  - sensor:
      - name: Reset
        state: 1
        last_reset: "{{ now() }}"
  - sensor:
      - name: Fine
        state: 1
  - trigger_variables:
      a: 1
    sensor:
      - state: 1
""",
        "steps": [],
    },
    {
        "name": "reload",
        "yaml": """
template:
  - sensor:
      - name: Kept
        unique_id: kept
        state: "{{ states('sensor.c') }}"
      - name: Dropped
        state: 1
""",
        "steps": [
            {"reload": """
template:
  - sensor:
      - name: Kept
        unique_id: kept
        state: "{{ states('sensor.c') | int + 100 }}"
      - name: Added
        state: 2
"""},
            {"set": ["sensor.c", "5"]},
            {"reload": "template:\n  - sensor:\n      - name: Broken\n"},
        ],
    },
    {
        "name": "number",
        "yaml": """
template:
  - number:
      - name: Level
        unique_id: level
        state: "{{ states('sensor.src') }}"
        min: "{{ 1 }}"
        max: "{{ states('sensor.c') }}"
        step: 0.5
        unit_of_measurement: "%"
        set_value: []
      - name: Opt
        set_value: []
        optimistic: true
        attributes:
          doubled: "{{ (this.state | float(0)) * 2 }}"
      - name: Bad
        state: "{{ 'x' }}"
        step: "{{ true }}"
        set_value: []
""",
        "steps": [
            {"set": ["sensor.src", "9"]},
            {"call": ["number", "set_value", {"entity_id": "number.opt", "value": 42}]},
            {"call": ["number", "set_value", {"entity_id": "number.level", "value": 3}]},
            {"call": ["number", "set_value", {"entity_id": "number.level", "value": 500}]},
            {"set": ["sensor.c", "50"]},
        ],
    },
    {
        "name": "select",
        "yaml": """
template:
  - select:
      - name: Mode
        state: "{{ states('input_text.t') }}"
        options: "{{ ['hello', 'bye'] }}"
        select_option: []
      - name: Opt
        options: "{{ ['a', 'b', 'c'] }}"
        select_option: []
      - name: Numbers
        state: "{{ 2 }}"
        options: "{{ [1, 2, 3] }}"
        optimistic: false
""",
        "steps": [
            {"set": ["input_text.t", "bye"]},
            {"set": ["input_text.t", "other"]},
            {"call": ["select", "select_option", {"entity_id": "select.opt", "option": "b"}]},
            {"call": ["select", "select_option", {"entity_id": "select.opt", "option": "z"}]},
            {"call": ["select", "select_next", {"entity_id": "select.opt"}]},
            {"call": ["select", "select_option", {"entity_id": "select.mode", "option": "hello"}]},
        ],
    },
    {
        "name": "button",
        "yaml": """
template:
  - button:
      - name: Ring
        unique_id: ring
        device_class: restart
        icon: mdi:bell
        press: []
      - press:
          - action: input_boolean.turn_on
            target:
              entity_id: input_boolean.b
""",
        "steps": [
            {"call": ["button", "press", {"entity_id": "button.ring"}]},
            {"advance": 5},
        ],
    },
    {
        "name": "platform config errors",
        "yaml": """
template:
  - number:
      - name: No set value
        state: 1
  - select:
      - name: No options
        state: a
  - button:
      - name: No press
  - number:
      - name: Blocked
        set_value: []
        attributes:
          min: 3
  - select:
      - name: Blocked select
        options: "{{ ['a'] }}"
        attributes:
          options: x
  - button:
      - name: Bad class
        press: []
        device_class: nope
  - number:
      - name: Bad number class
        set_value: []
        device_class: nope
  - select:
      - name: Fine
        options: "{{ ['a'] }}"
""",
        "steps": [],
    },
    {
        "name": "restore optimistic",
        "yaml": """
template:
  - switch:
      - name: Opt switch
        unique_id: opt_switch
        turn_on: []
        turn_off: []
    number:
      - name: Opt number
        set_value: []
        max: 50
    select:
      - name: Opt select
        options: "{{ ['a', 'b', 'c'] }}"
        select_option: []
    button:
      - name: Push
        icon: "{{ 'mdi:gesture-tap' }}"
        press: []
""",
        "restore": [
            ["switch.opt_switch", "on", {"friendly_name": "Old switch", "assumed_state": True}, None],
            [
                "number.opt_number",
                "42.0",
                {"friendly_name": "Opt number"},
                {
                    "native_max_value": 60.0,
                    "native_min_value": None,
                    "native_step": 2.0,
                    "native_unit_of_measurement": "km",
                    "native_value": 42.0,
                },
            ],
            ["select.opt_select", "z", {"options": ["x", "z"]}, {"current_option": "z", "options": ["x", "z"]}],
            ["button.push", "2026-06-14T10:00:00+00:00", {"icon": "mdi:old", "friendly_name": "Push"}, None],
        ],
        "steps": [
            {"call": ["switch", "turn_off", {"entity_id": "switch.opt_switch"}]},
        ],
    },
    {
        "name": "restore with templates",
        "yaml": """
template:
  - sensor:
      - name: Restored
        state: "{{ states('sensor.c') }}"
        icon: "{{ 'mdi:new' }}"
        attributes:
          foo: "{{ 'new' }}"
          bar: "{{ 2 }}"
    binary_sensor:
      - name: Door
        state: "{{ is_state('input_boolean.b', 'on') }}"
""",
        "restore": [
            [
                "sensor.restored",
                "99",
                {"foo": "old", "other": 1, "icon": "mdi:old", "friendly_name": "Old name"},
                {"native_value": 99, "native_unit_of_measurement": None},
            ],
            ["binary_sensor.door", "on", {"friendly_name": "Door"}, None],
        ],
        "steps": [],
    },
    {
        "name": "restore skipped",
        "yaml": """
template:
  - switch:
      - name: Unknown switch
        turn_on: []
        turn_off: []
    number:
      - name: No extra
        set_value: []
    select:
      - name: Bad extra
        options: "{{ ['a'] }}"
        select_option: []
    sensor:
      - name: Unavailable sensor
        state: "{{ 1 }}"
""",
        "restore": [
            ["switch.unknown_switch", "unknown", {}, None],
            ["number.no_extra", "5.0", {}, None],
            ["select.bad_extra", "a", {}, {"options": ["a"]}],
            ["sensor.unavailable_sensor", "unavailable", {}, {"native_value": 3, "native_unit_of_measurement": None}],
        ],
        "steps": [],
    },
    {
        "name": "light templates",
        "yaml": """
template:
  - light:
      - name: Lamp
        state: "{{ is_state('input_boolean.b', 'on') }}"
        level: "{{ states('sensor.src') | int * 10 }}"
        temperature: "{{ states('sensor.c') | int * 10 }}"
        turn_on: []
        turn_off: []
        set_level: []
        set_temperature: []
      - name: Hue
        state: "{{ true }}"
        hs: "{{ states('input_text.t') }}"
        turn_on: []
        turn_off: []
        set_hs: []
      - name: Rgb
        state: "{{ 'on' }}"
        rgb: "{{ [255, 0, states('sensor.src') | int] }}"
        rgbw: "{{ (1, 2, 3, 4) }}"
        turn_on: []
        turn_off: []
        set_rgb: []
        set_rgbw: []
      - name: Xy
        state: "{{ states('input_text.t') }}"
        xy: "{{ (0.3, 0.4) }}"
        supports_transition: "{{ is_state('input_boolean.b', 'on') }}"
        turn_on: []
        turn_off: []
        set_xy: []
      - name: Fx
        state: "{{ true }}"
        effect_list: "{{ ['rainbow', 'blink'] }}"
        effect: "{{ states('input_text.t') }}"
        turn_on: []
        turn_off: []
        set_effect: []
      - name: No effects
        state: "{{ true }}"
        effect_list: "{{ [] }}"
        effect: "{{ 'x' }}"
        turn_on: []
        turn_off: []
        set_effect: []
      - name: Mireds
        state: "{{ true }}"
        min_mireds: "{{ 200 }}"
        max_mireds: "{{ states('sensor.c') | int * 20 }}"
        temperature: "{{ 300 }}"
        turn_on: []
        turn_off: []
        set_temperature: []
""",
        "steps": [
            {"set": ["input_boolean.b", "on"]},
            {"set": ["sensor.c", "100"]},
            {"set": ["sensor.src", "30"]},
            {"set": ["input_text.t", "[400, 10]"]},
            {"set": ["input_text.t", "(200.5, 30.5)"]},
            {"set": ["input_text.t", "blink"]},
            {"set": ["input_text.t", "maybe"]},
            {"set": ["sensor.src", "12.7"]},
            {"set": ["sensor.c", "20"]},
        ],
    },
    {
        "name": "light optimistic",
        "yaml": """
template:
  - light:
      - name: Opt
        turn_on: []
        turn_off: []
        set_level: []
        set_temperature: []
        set_hs: []
        set_rgb: []
        set_effect: []
        effect_list: "{{ ['a', 'b'] }}"
        supports_transition: "{{ true }}"
      - name: Plain
        turn_on: []
        turn_off: []
      - name: Dimmer
        state: "{{ is_state('input_boolean.b', 'on') }}"
        turn_on: []
        turn_off: []
        set_level: []
""",
        "steps": [
            {"call": ["light", "turn_on", {"entity_id": "light.opt", "brightness": 100}]},
            {"call": ["light", "turn_on", {"entity_id": "light.opt", "hs_color": [30, 60]}]},
            {"call": ["light", "turn_on", {"entity_id": "light.opt", "color_temp_kelvin": 3000}]},
            {"call": ["light", "turn_on", {"entity_id": "light.opt", "rgb_color": [1, 2, 3]}]},
            {"call": ["light", "turn_on", {"entity_id": "light.opt", "effect": "b"}]},
            {"call": ["light", "turn_on", {"entity_id": "light.opt", "effect": "zzz"}]},
            {"call": ["light", "turn_off", {"entity_id": "light.opt", "transition": 2}]},
            {"call": ["light", "toggle", {"entity_id": "light.opt"}]},
            {"call": ["light", "turn_on", {"entity_id": "light.plain"}]},
            {"call": ["light", "turn_off", {"entity_id": "light.plain"}]},
            {"call": ["light", "turn_on", {"entity_id": "light.dimmer", "brightness": 50}]},
            {"call": ["light", "turn_off", {"entity_id": "light.dimmer"}]},
        ],
    },
    {
        "name": "light config errors",
        "yaml": """
template:
  - light:
      - name: No turn on
        turn_off: []
  - light:
      - name: Half effect
        effect_list: "{{ ['a'] }}"
        turn_on: []
        turn_off: []
  - light:
      - name: Blocked
        turn_on: []
        turn_off: []
        attributes:
          brightness: "{{ 1 }}"
  - light:
      - name: Fine
        turn_on: []
        turn_off: []
""",
        "steps": [],
    },
    {
        "name": "light restore",
        "yaml": """
template:
  - light:
      - name: Opt light
        turn_on: []
        turn_off: []
        set_hs: []
        set_level: []
      - name: Bad mode
        turn_on: []
        turn_off: []
      - name: Templated
        state: "{{ is_state('input_boolean.b', 'on') }}"
        level: "{{ 10 }}"
        turn_on: []
        turn_off: []
        set_level: []
""",
        "restore": [
            [
                "light.opt_light",
                "on",
                {"friendly_name": "Opt light"},
                {
                    "is_on": True,
                    "brightness": 100,
                    "color_mode": "hs",
                    "color_temp_kelvin": None,
                    "effect_list": None,
                    "effect": None,
                    "hs_color": [10.5, 20.5],
                    "max_color_temp_kelvin": 6535,
                    "min_color_temp_kelvin": 2000,
                    "rgb_color": None,
                    "rgbw_color": None,
                    "rgbww_color": None,
                    "supported_color_modes": ["hs"],
                    "xy_color": None,
                },
            ],
            [
                "light.bad_mode",
                "on",
                {},
                {
                    "is_on": True,
                    "brightness": None,
                    "color_mode": "nope",
                    "color_temp_kelvin": None,
                    "effect_list": None,
                    "effect": None,
                    "hs_color": None,
                    "max_color_temp_kelvin": 6535,
                    "min_color_temp_kelvin": 2000,
                    "rgb_color": None,
                    "rgbw_color": None,
                    "rgbww_color": None,
                    "supported_color_modes": None,
                    "xy_color": None,
                },
            ],
            [
                "light.templated",
                "on",
                {},
                {
                    "is_on": True,
                    "brightness": 200,
                    "color_mode": "brightness",
                    "color_temp_kelvin": None,
                    "effect_list": None,
                    "effect": None,
                    "hs_color": None,
                    "max_color_temp_kelvin": 6535,
                    "min_color_temp_kelvin": 2000,
                    "rgb_color": None,
                    "rgbw_color": None,
                    "rgbww_color": None,
                    "supported_color_modes": ["brightness"],
                    "xy_color": None,
                },
            ],
        ],
        "steps": [
            {"call": ["light", "turn_on", {"entity_id": "light.opt_light", "brightness": 20}]},
        ],
    },
    {
        "name": "cover templates",
        "yaml": """
template:
  - cover:
      - name: Garage
        device_class: garage
        state: "{{ states('input_text.t') }}"
        open_cover: []
        close_cover: []
        stop_cover: []
      - name: Blind
        position: "{{ states('sensor.src') }}"
        tilt: "{{ states('sensor.c') }}"
        set_cover_position: []
        set_cover_tilt_position: []
      - name: Both
        state: "{{ is_state('input_boolean.b', 'on') }}"
        position: "{{ states('sensor.src') }}"
        open_cover: []
        close_cover: []
        supported_speeds: [slow, fast]
""",
        "steps": [
            {"set": ["input_text.t", "open"]},
            {"set": ["input_text.t", " Closing "]},
            {"set": ["input_text.t", "on"]},
            {"set": ["input_text.t", "maybe"]},
            {"set": ["input_text.t", "closed"]},
            {"set": ["sensor.src", "40"]},
            {"set": ["sensor.c", "0"]},
            {"set": ["sensor.src", "150"]},
            {"set": ["sensor.src", "0"]},
            {"set": ["input_boolean.b", "on"]},
            {"set": ["sensor.c", "x"]},
            {"call": ["cover", "toggle", {"entity_id": "cover.garage"}]},
        ],
    },
    {
        "name": "cover optimistic",
        "yaml": """
template:
  - cover:
      - name: Opt
        open_cover: []
        close_cover: []
        stop_cover: []
        set_cover_position: []
        set_cover_tilt_position: []
      - name: Pos only
        set_cover_position: []
      - name: Tilt opt
        state: "{{ is_state('input_boolean.b', 'on') }}"
        tilt: "{{ 10 }}"
        tilt_optimistic: true
        open_cover: []
        close_cover: []
        set_cover_tilt_position: []
      - name: Positioned
        position: "{{ 30 }}"
        set_cover_position: []
        supported_speeds: slow
""",
        "steps": [
            {"call": ["cover", "open_cover", {"entity_id": "cover.opt"}]},
            {"call": ["cover", "set_cover_position", {"entity_id": "cover.opt", "position": "42"}]},
            {"call": ["cover", "toggle", {"entity_id": "cover.opt"}]},
            {"call": ["cover", "toggle", {"entity_id": "cover.opt"}]},
            {"call": ["cover", "set_cover_tilt_position", {"entity_id": "cover.opt", "tilt_position": 30}]},
            {"call": ["cover", "toggle_cover_tilt", {"entity_id": "cover.opt"}]},
            {"call": ["cover", "toggle_cover_tilt", {"entity_id": "cover.opt"}]},
            {"call": ["cover", "close_cover", {"entity_id": "cover.pos_only"}]},
            {"call": ["cover", "open_cover", {"entity_id": "cover.pos_only", "speed": "fast"}]},
            {"call": ["cover", "stop_cover", {"entity_id": "cover.pos_only"}]},
            {"call": ["cover", "open_cover_tilt", {"entity_id": "cover.tilt_opt"}]},
            {"call": ["cover", "close_cover_tilt", {"entity_id": "cover.tilt_opt"}]},
            {"call": ["cover", "set_cover_position", {"entity_id": "cover.positioned", "position": 101}]},
            {"call": ["cover", "set_cover_position", {"entity_id": "cover.positioned", "position": 5, "speed": "slow"}]},
        ],
    },
    {
        "name": "cover config errors",
        "yaml": """
template:
  - cover:
      - name: No action
        stop_cover: []
  - cover:
      - name: Half
        open_cover: []
  - cover:
      - name: Blocked
        set_cover_position: []
        attributes:
          current_position: "{{ 1 }}"
  - cover:
      - name: Bad class
        device_class: nope
        set_cover_position: []
  - cover:
      - name: Fine
        open_cover: []
        close_cover: []
""",
        "steps": [],
    },
    {
        "name": "cover restore",
        "yaml": """
template:
  - cover:
      - name: Opt cover
        open_cover: []
        close_cover: []
        set_cover_tilt_position: []
      - name: Missing key
        open_cover: []
        close_cover: []
      - name: Templated
        position: "{{ 70 }}"
        set_cover_position: []
""",
        "restore": [
            [
                "cover.opt_cover",
                "opening",
                {"friendly_name": "Opt cover"},
                {
                    "current_cover_position": 30,
                    "current_cover_tilt_position": 20,
                    "is_opening": True,
                    "is_closing": False,
                },
            ],
            [
                "cover.missing_key",
                "open",
                {},
                {"current_cover_position": 100, "is_opening": False, "is_closing": False},
            ],
            [
                "cover.templated",
                "open",
                {},
                {
                    "current_cover_position": 10,
                    "current_cover_tilt_position": None,
                    "is_opening": False,
                    "is_closing": False,
                },
            ],
        ],
        "steps": [
            {"call": ["cover", "close_cover", {"entity_id": "cover.opt_cover"}]},
        ],
    },
    {
        # Every action selects an option of an optimistic select, so what
        # the action ran (and its run variables) shows in a state.
        "name": "actions run",
        "yaml": """
template:
  - select:
      - name: Sink
        options: "{{ ['on', 'off', '5.0', '128-50', 'hs 30 60', 'pos 100', 'pos 0', 'pos 40', 'stop', 'tilt 100', 'pressed', 'opt-b', 'sw.sw'] }}"
        select_option: []
      - name: Pick
        options: "{{ ['a', 'b'] }}"
        select_option:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "opt-{{ option }}"}
  - switch:
      - name: Sw
        turn_on:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "on"}
        turn_off:
          - variables: {id: "{{ this.entity_id | replace('switch', 'sw') }}"}
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "{{ id }}"}
  - number:
      - name: Num
        min: 0
        max: 10
        step: 1
        set_value:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "{{ value }}"}
  - light:
      - name: Lt
        turn_on:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "on"}
        turn_off:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "off"}
        set_level:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "{{ brightness }}-{{ brightness_pct }}"}
        set_hs:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "hs {{ h }} {{ s }}"}
  - cover:
      - name: Cv
        set_cover_position:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "pos {{ position }}"}
        stop_cover:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: stop}
        set_cover_tilt_position:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "tilt {{ tilt }}"}
  - button:
      - name: Bt
        variables: {word: pressed}
        press:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "{{ word }}"}
""",
        "steps": [
            {"call": ["switch", "turn_on", {"entity_id": "switch.sw"}]},
            {"call": ["switch", "turn_off", {"entity_id": "switch.sw"}]},
            {"call": ["number", "set_value", {"entity_id": "number.num", "value": 5}]},
            {"call": ["light", "turn_on", {"entity_id": "light.lt", "brightness": 128}]},
            {"call": ["light", "turn_on", {"entity_id": "light.lt", "hs_color": [30, 60]}]},
            {"call": ["light", "turn_off", {"entity_id": "light.lt"}]},
            {"call": ["cover", "set_cover_position", {"entity_id": "cover.cv", "position": 40}]},
            {"call": ["cover", "open_cover", {"entity_id": "cover.cv"}]},
            {"call": ["cover", "close_cover", {"entity_id": "cover.cv"}]},
            {"call": ["cover", "stop_cover", {"entity_id": "cover.cv"}]},
            {"call": ["cover", "set_cover_tilt_position", {"entity_id": "cover.cv", "tilt_position": 100}]},
            {"call": ["button", "press", {"entity_id": "button.bt"}]},
            {"call": ["select", "select_option", {"entity_id": "select.pick", "option": "b"}]},
        ],
    },
    {
        "name": "trigger sensor basics",
        "yaml": """
template:
  - trigger_variables:
      prefix: trig
      a: from_tv
      b: from_tv
      trigger:
        id: shadowed_tv
    variables:
      b: from_vars
      c: "{{ a }}_{{ trigger.id }}"
      trigger:
        id: shadowed_vars
    triggers:
      - trigger: event
        event_type: "{{ prefix }}_go"
        id: ev
      - trigger: state
        entity_id: sensor.c
        id: st
    conditions:
      - condition: template
        value_template: "{{ trigger.id != 'ev' or trigger.event.data.ok | default(true) }}"
    actions:
      - variables:
          acted: "{{ c }}-acted"
    sensor:
      - name: "{{ acted | default('Dyn') }}"
        unique_id: dyn_sens
        icon: "{{ 'mdi:home' if states('sensor.c') != 'badicon' else 'invalid' }}"
        availability: "{{ states('input_boolean.b') != 'badavail' and states('sensor.c') != 'unavail' }}"
        state: "{{ states('sensor.c') | float * 2 if states('sensor.c') != 'err' else bad_var }}"
        variables:
          ev: "{{ acted }}-{{ trigger.id }}"
        attributes:
          ev: "{{ ev }}"
          base_a: "{{ a }}"
          base_b: "{{ b }}"
          prev: "{{ this.state | default('none') }}"
      - name: Attr Tpl
        state: "{{ trigger.id }}"
        attributes: "{{ {'k': b, 'n': states('sensor.c') | int(0)} }}"
        conditions:
          - condition: template
            value_template: "{{ trigger.id == 'ev' }}"
  - triggers:
      - trigger: homeassistant
        event: start
        id: ha_start
    sensor:
      - name: Started
        state: "{{ trigger.id }}"
""",
        "steps": [
            {"event": ["trig_go", {"ok": False}]},
            {"event": ["trig_go", {"ok": True}]},
            {"set": ["sensor.c", "badicon"]},
            {"set": ["sensor.c", "err"]},
            {"set": ["sensor.c", "10"]},
            {"set": ["sensor.c", "unavail"]},
            {"set": ["sensor.c", "20"]},
            {"set": ["input_boolean.b", "badavail"]},
        ],
    },
    {
        "name": "trigger binary_sensor delays and auto_off",
        "yaml": """
template:
  - triggers:
      - trigger: event
        event_type: motion
    binary_sensor:
      - name: Delayed Motion
        device_class: motion
        state: "{{ trigger.event.data.on }}"
        delay_on: "00:00:02"
        auto_off: '{{ {"seconds": 3} }}'
  - triggers:
      - trigger: state
        entity_id: input_boolean.b
    binary_sensor:
      - name: Retrig
        state: "{{ is_state('input_boolean.b', 'on') }}"
        delay_off: "00:00:04"
        auto_off: "00:00:05"
""",
        "steps": [
            {"event": ["motion", {"on": True}]},
            {"advance": 1},
            {"event": ["motion", {"on": True}]},
            {"advance": 1},
            {"advance": 3},
            {"set": ["input_boolean.b", "on"]},
            {"advance": 4},
            {"set": ["input_boolean.b", "on"]},
            {"set": ["input_boolean.b", "on"]},
            {"advance": 2},
        ],
    },
    {
        "name": "trigger binary_sensor restore",
        "yaml": """
template:
  - triggers:
      - trigger: event
        event_type: trig
    binary_sensor:
      - name: Restored Active
        device_class: motion
        auto_off: '{{ {"seconds": 5} }}'
        state: "{{ true }}"
      - name: Restored Expired
        device_class: motion
        auto_off: "00:00:05"
        state: "{{ true }}"
      - name: Restored Bad Key
        device_class: motion
        auto_off: "00:00:05"
        state: "{{ true }}"
      - name: Restored Bad Type
        device_class: motion
        auto_off: "00:00:05"
        state: "{{ true }}"
""",
        "restore": [
            [
                "binary_sensor.restored_active",
                "on",
                {"friendly_name": "Restored Active"},
                {"auto_off_time": {"__type": "<class 'datetime.datetime'>", "isoformat": "2026-06-15T12:00:04+00:00"}},
            ],
            [
                "binary_sensor.restored_expired",
                "on",
                {},
                {"auto_off_time": {"__type": "<class 'datetime.datetime'>", "isoformat": "2026-06-15T12:00:00+00:00"}},
            ],
            [
                "binary_sensor.restored_bad_key",
                "on",
                {},
                {"wrong_key": None},
            ],
            [
                "binary_sensor.restored_bad_type",
                "on",
                {},
                {"auto_off_time": {"_type": "<class 'datetime.datetime'>", "isoformat": "2026-06-15T12:00:04+00:00"}},
            ],
        ],
        "steps": [
            {"advance": 5},
        ],
    },
    {
        "name": "trigger action platforms",
        "yaml": """
template:
  - select:
      - name: Sink
        options: ["init"]
        state: "{{ states('select.sink') }}"
        select_option:
          - action: input_text.set_value
            target: {entity_id: input_text.t}
            data: {value: "{{ option }}"}
  - trigger_variables:
      tv: tv_val
      over: from_tv
    variables:
      over: from_vars
    triggers:
      - trigger: event
        event_type: act_trig
    switch:
      - name: Tr Sw
        state: "{{ trigger.event.data.on }}"
        turn_on:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "sw:{{ tv }}:{{ over }}"}
        turn_off: []
    number:
      - name: Tr Num
        min: 0
        max: 100
        step: 1
        state: "{{ trigger.event.data.num }}"
        set_value:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "num:{{ value }}:{{ over }}"}
    select:
      - name: Tr Sel
        options: "{{ ['a', 'b'] }}"
        state: "{{ trigger.event.data.sel }}"
        select_option:
          - action: select.select_option
            target: {entity_id: select.sink}
            data: {option: "sel:{{ option }}"}
    light:
      - name: Tr Light
        state: "{{ trigger.event.data.on }}"
        level: "{{ trigger.event.data.level }}"
        effect_list: "{{ ['none', 'pulse'] }}"
        effect: "{{ trigger.event.data.effect }}"
        turn_on: []
        turn_off: []
        set_level: []
        set_effect: []
    cover:
      - name: Tr Cover
        state: "{{ trigger.event.data.cover_state }}"
        position: "{{ trigger.event.data.pos }}"
        tilt: "{{ trigger.event.data.tilt }}"
        open_cover: []
        close_cover: []
        set_cover_position: []
        set_cover_tilt_position: []
""",
        "steps": [
            {"call": ["switch", "turn_on", {"entity_id": "switch.tr_sw"}]},
            {"event": ["act_trig", {"on": True, "num": 42, "sel": "b", "level": 128, "effect": "pulse", "cover_state": "opening", "pos": 50, "tilt": 25}]},
            {"call": ["switch", "turn_on", {"entity_id": "switch.tr_sw"}]},
            {"call": ["number", "set_value", {"entity_id": "number.tr_num", "value": 7}]},
            {"call": ["select", "select_option", {"entity_id": "select.tr_sel", "option": "a"}]},
        ],
    },
    {
        "name": "trigger reload",
        "yaml": """
template:
  - trigger_variables:
      ev: first_ev
    triggers:
      - trigger: event
        event_type: "{{ ev }}"
    actions:
      - variables:
          done_val: "{{ ev }}-acted"
    sensor:
      - name: Rel Sensor
        state: "{{ done_val }}"
""",
        "steps": [
            {"event": ["first_ev"]},
            {"reload": """
template:
  - trigger_variables:
      ev: second_ev
    triggers:
      - trigger: event
        event_type: "{{ ev }}"
    sensor:
      - name: Rel Sensor
        state: "{{ ev }}"
"""},
            {"event": ["first_ev"]},
            {"event": ["second_ev"]},
        ],
    },
]


class Capture(logging.Handler):
    """Collect log messages."""

    def __init__(self) -> None:
        super().__init__(logging.WARNING)
        self.lines: list[str] = []

    def emit(self, record: logging.LogRecord) -> None:
        msg = record.getMessage()
        # The event repr has random context ids.
        msg = re.sub(r"processing event: <Event .*>, skipping", "processing event: <event>, skipping", msg)
        self.lines.append(msg)


def snapshot(hass) -> dict:
    """The states the template entities own."""
    inputs = {i[0] for i in INPUTS} | {"sensor.missing"}
    out = {}
    for s in sorted(hass.states.async_all(), key=lambda s: s.entity_id):
        if s.entity_id in inputs:
            continue
        attrs = {}
        for k, v in s.attributes.items():
            attrs[k] = v.isoformat() if hasattr(v, "isoformat") else v
        out[s.entity_id] = {"state": s.state, "attributes": attrs}
    return out


START = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
CTX = "01J0000000000000000000000A"


async def run_case(case: dict, cap: Capture) -> dict:
    with tempfile.TemporaryDirectory() as cfg, freeze_time(START) as frozen:
        path = os.path.join(cfg, "configuration.yaml")
        with open(path, "w") as f:
            f.write(case["yaml"].lstrip())
        async with async_test_home_assistant(
            config_dir=cfg, initial_state=CoreState.not_running
        ) as hass:
            frame.async_setup(hass)
            for entity_id, state in INPUTS:
                hass.states.async_set(entity_id, state)
            restore = case.get("restore")
            if restore:
                stored = [
                    (State(eid, st, attrs, last_changed=START - timedelta(days=1), context=Context(id=CTX)), extra)
                    for eid, st, attrs, extra in restore
                ]
                mock_restore_cache_with_extra_data(hass, stored)
            cap.lines.clear()
            conf = await conf_util.async_hass_config_yaml(hass)
            await async_setup_component(hass, "template", conf)
            await hass.async_block_till_done()
            restored = None
            if restore:
                restored = {"logs": list(cap.lines), "states": snapshot(hass)}
                cap.lines.clear()
            await hass.async_start()
            await hass.async_block_till_done()
            steps = [{"step": None, "logs": list(cap.lines), "states": snapshot(hass)}]
            for step in case["steps"]:
                cap.lines.clear()
                rec: dict = {"step": step}
                try:
                    if "set" in step:
                        entity_id, state, *attrs = step["set"]
                        hass.states.async_set(entity_id, state, attrs[0] if attrs else None)
                    elif "remove" in step:
                        hass.states.async_remove(step["remove"])
                    elif "event" in step:
                        event_type, *edata = step["event"]
                        hass.bus.async_fire(event_type, edata[0] if edata else None)
                    elif "call" in step:
                        domain, service, data = step["call"]
                        await hass.services.async_call(domain, service, data, blocking=True)
                    elif "advance" in step:
                        frozen.tick(timedelta(seconds=step["advance"]))
                        async_fire_time_changed(hass)
                    elif "reload" in step:
                        with open(path, "w") as f:
                            f.write(step["reload"].lstrip())
                        await hass.services.async_call("template", "reload", {}, blocking=True)
                except Exception as err:  # noqa: BLE001
                    rec["error"] = f"{type(err).__name__}: {err}"
                await hass.async_block_till_done()
                rec["logs"] = list(cap.lines)
                rec["states"] = snapshot(hass)
                steps.append(rec)
            await hass.async_stop(force=True)
    out = {"name": case["name"], "yaml": case["yaml"].lstrip(), "inputs": INPUTS, "steps": steps}
    if restore:
        out["restore"] = restore
        out["restored"] = restored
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
