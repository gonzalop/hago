"""Record light platform goldens: python tools/golden/platform_light.py <out.json>.

Entity 0 of a scenario may carry {"properties": {"profiles_csv": "..."}}:
that text is written to <config>/light_profiles.csv before the light
profiles load, so scenarios can exercise custom and default profiles.
"""

import platform_common
from platform_common import run

from homeassistant.components import light
from homeassistant.components.light import (
    ColorMode,
    LightEntity,
    LightEntityDescription,
    LightEntityFeature,
)

_MODES = {m.value for m in ColorMode}


class Light(LightEntity):
    """Light whose JSON-friendly _attr_s are converted as HA expects them."""

    @property
    def supported_color_modes(self):
        modes = self._attr_supported_color_modes
        if modes is None:
            return None
        return {ColorMode(m) if m in _MODES else m for m in modes}

    @property
    def supported_features(self):
        return LightEntityFeature(self._attr_supported_features)


# Custom light_profiles.csv per scenario.
_CSV = {"text": None}
_orig_load = light.Profiles._load_profile_data
_orig_run_scenario = platform_common.run_scenario


def _load_profile_data(self):
    if _CSV["text"] is not None:
        with open(self.hass.config.path("light_profiles.csv"), "w", encoding="utf8") as f:
            f.write(_CSV["text"])
    return _orig_load(self)


async def _run_scenario(domain, cls, desc_cls, scenario, config, bind=False):
    _CSV["text"] = scenario["entities"][0].get("properties", {}).get("profiles_csv")
    return await _orig_run_scenario(domain, cls, desc_cls, scenario, config, bind)


light.Profiles._load_profile_data = _load_profile_data
platform_common.run_scenario = _run_scenario

NOOP = {"async_turn_on": {}, "async_turn_off": {}}
ON = {"is_on": True}
OFF = {"is_on": False}
EFFECTS = {"async_turn_on": ON, "async_turn_off": OFF}
ALL_FEATURES = 4 | 8 | 32


def lamp(name, modes, on=True, mode=None, methods=NOOP, **attrs):
    a = {"supported_color_modes": modes, "is_on": on, "color_mode": mode or modes[0]}
    a.update(attrs)
    return {"name": name, "attrs": a, "methods": methods}


def calls(*datas, service="turn_on", target="all"):
    out = []
    for d in datas:
        data = {"entity_id": target}
        data.update(d)
        out.append({"call": ["light", service, data]})
    return out


# One light per supported colour mode combination; calls go to all of them
# and record the kwargs HA passes to async_turn_on / async_turn_off.
CONVERSION_LIGHTS = [
    lamp("Onoff", ["onoff"], on=False),
    lamp("Dimmer", ["brightness"], brightness=100),
    lamp("CT", ["color_temp"], brightness=50, color_temp_kelvin=3000,
         min_color_temp_kelvin=2700, max_color_temp_kelvin=6500),
    lamp("HS", ["hs"], on=False),
    lamp("XY", ["xy"], brightness=255, xy_color=[0.3, 0.3]),
    lamp("RGB", ["rgb"], brightness=1, rgb_color=[1, 2, 3]),
    lamp("RGBW", ["rgbw"], on=False),
    lamp("RGBWW", ["rgbww"], brightness=200, rgbww_color=[0, 0, 0, 100, 50]),
    lamp("RGBWW narrow", ["rgbww"], on=False, min_color_temp_kelvin=3000, max_color_temp_kelvin=3000),
    lamp("HS White", ["hs", "white"], mode="white", brightness=80),
    lamp("CT RGB", ["color_temp", "rgb"], on=False),
    lamp("CT RGBWW", ["color_temp", "rgbww"], mode="color_temp", brightness=10, color_temp_kelvin=4000),
    lamp("XY CT", ["xy", "color_temp"], on=False, min_color_temp_kelvin=2500, max_color_temp_kelvin=5000),
    lamp("Everything", ["color_temp", "hs", "xy", "rgb", "rgbw", "rgbww", "white"], mode="hs",
         brightness=128, hs_color=[10.0, 20.0], supported_features=ALL_FEATURES,
         effect_list=["colorloop", "random"], effect="random"),
    lamp("Featured", ["brightness"], on=False, supported_features=ALL_FEATURES, effect_list=[]),
]

BRIGHTNESS_CALLS = calls(
    {},
    {"brightness": 100},
    {"brightness": "42"},
    {"brightness_pct": 50},
    {"brightness_pct": 0.2},
    {"brightness_pct": 0.1},
    {"brightness_pct": 100},
    {"brightness_pct": 99.9},
    {"brightness_step": 30},
    {"brightness_step": -30},
    {"brightness_step": 255},
    {"brightness_step_pct": 10},
    {"brightness_step_pct": -10},
    {"brightness_step_pct": 33.3},
    {"brightness_step_pct": -100},
    {"brightness_step": 0},
    {"brightness": 0},
    {"brightness_pct": 0},
    {"brightness": 0, "transition": 2, "flash": "short", "hs_color": [1, 2]},
    {"brightness_step": 10, "color_name": "red", "transition": 1},
    {"brightness_step_pct": 20, "profile": "relax"},
)

COLOR_CALLS = calls(
    {"color_name": "red"},
    {"color_name": "Dark Sea Green"},
    {"color_name": "HOMEASSISTANT", "brightness": 10},
    {"color_name": "nope"},
    {"color_temp_kelvin": 1500},
    {"color_temp_kelvin": 3000},
    {"color_temp_kelvin": 3000, "brightness": 128},
    {"color_temp_kelvin": 10000},
    {"hs_color": [30, 60]},
    {"hs_color": [0, 0]},
    {"hs_color": [359.9, 100]},
    {"hs_color": ["120", "50.5"]},
    {"rgb_color": [255, 0, 0]},
    {"rgb_color": [255, 255, 255]},
    {"rgb_color": [0, 0, 0]},
    {"rgb_color": [12, 200, 77]},
    {"xy_color": [0.5, 0.4]},
    {"xy_color": [0.3, 0.1858]},
    {"xy_color": [0.0, 0.0]},
    {"xy_color": [0.17, 0.7]},
    {"rgbw_color": [255, 0, 0, 128]},
    {"rgbw_color": [0, 0, 0, 0]},
    {"rgbw_color": [10, 20, 30, 255]},
    {"rgbww_color": [255, 0, 0, 64, 128]},
    {"rgbww_color": [0, 0, 0, 255, 0]},
    {"rgbww_color": [0, 0, 0, 0, 0]},
    {"white": True},
    {"white": 128},
    {"white": 50, "brightness": 200},
    {"white": True, "brightness_pct": 10},
    {"white": 0},
    {"white": False},
)

FEATURE_CALLS = (
    calls(
        {"transition": 2},
        {"transition": -1},
        {"transition": 10000},
        {"flash": "short"},
        {"effect": "colorloop"},
        {"transition": 2.5, "flash": "long", "effect": "random", "brightness": 10},
        {"profile": "relax"},
        {"profile": "concentrate", "brightness": 10},
        {"profile": "energize", "transition": 5},
        {"profile": "nope"},
        {"brightness": 300},
        {"brightness_step": -500},
    )
    + calls({}, {"transition": 3}, {"flash": "long"}, {"transition": 1, "flash": "short"}, service="turn_off")
    + calls({}, {"brightness": 50, "transition": 1}, {"brightness": 0}, {"color_name": "blue"}, service="toggle")
)

SCHEMA_ERRORS = calls(
    {"brightness": 10, "brightness_pct": 20},
    {"brightness_step": 10, "brightness_step_pct": 20},
    {"hs_color": [400, 50]},
    {"hs_color": [40]},
    {"rgb_color": [1, 2]},
    {"rgb_color": [1, 2, 256]},
    {"rgbw_color": "red"},
    {"xy_color": [1.5, 0.5]},
    {"flash": "medium"},
    {"foo": 1},
    {"color_name": "red", "rgb_color": [1, 2, 3]},
    {"profile": "relax", "hs_color": [1, 2]},
    {"white": "yes"},
    {"color_temp_kelvin": 0},
    {"color_temp_kelvin": "warm"},
    {"brightness_pct": 101},
    {"transition": "slow"},
    {"effect": ["a"]},
) + calls({"brightness": 10}, {"foo": 1}, service="turn_off") + calls({"flash": 1}, service="toggle")

SCENARIOS = [
    {
        "name": "state attributes per color mode",
        "entities": [
            lamp("Onoff", ["onoff"]),
            lamp("Dimmer", ["brightness"], brightness=128),
            lamp("CT", ["color_temp"], brightness=200, color_temp_kelvin=3000),
            lamp("HS", ["hs"], brightness=255, hs_color=[30.123456, 60.98765]),
            lamp("XY", ["xy"], brightness=1, xy_color=[0.31234567, 0.4123456789]),
            lamp("RGB", ["rgb"], brightness=10, rgb_color=[255, 128, 0]),
            lamp("RGBW", ["rgbw"], brightness=10, rgbw_color=[255, 128, 0, 50]),
            lamp("RGBWW", ["rgbww"], brightness=10, rgbww_color=[255, 128, 0, 50, 100],
                 min_color_temp_kelvin=2700, max_color_temp_kelvin=6500),
            lamp("White", ["hs", "white"], mode="white", brightness=100, hs_color=[1.0, 2.0]),
            lamp("Off", ["hs", "color_temp"], on=False, brightness=10, hs_color=[1.0, 2.0]),
            lamp("Unknown", ["rgbw", "rgbww"], on=None),
            lamp("Desc", ["brightness"], brightness=5),
            lamp("Unavailable", ["xy"], xy_color=[0.1, 0.2], available=False),
        ],
        "steps": [
            {"set": [1, {"brightness": None}]},
            {"set": [2, {"color_temp_kelvin": 0}]},
            {"set": [2, {"color_temp_kelvin": 6535, "max_color_temp_kelvin": 7000}]},
            {"set": [3, {"hs_color": None}]},
            {"set": [3, {"hs_color": [0.0, 0.0]}]},
            {"set": [3, {"hs_color": [359.9999, 100.0]}]},
            {"set": [4, {"xy_color": [0.0, 0.0]}]},
            {"set": [4, {"xy_color": [1.0, 1.0]}]},
            {"set": [5, {"rgb_color": [0, 0, 0]}]},
            {"set": [5, {"rgb_color": None}]},
            {"set": [6, {"rgbw_color": [0, 0, 0, 255]}]},
            {"set": [7, {"rgbww_color": [0, 0, 0, 0, 0]}]},
            {"set": [7, {"rgbww_color": [10, 20, 30, 255, 0]}]},
            {"set": [9, {"is_on": True, "color_mode": "color_temp", "color_temp_kelvin": 2000}]},
            {"set": [9, {"color_mode": "hs"}]},
            {"set": [9, {"color_mode": "unknown"}]},
            {"set": [10, {"is_on": True, "color_mode": "rgbww", "rgbww_color": [1, 2, 3, 4, 5]}]},
            {"set": [10, {"color_mode": "rgbw", "rgbw_color": [1, 2, 3, 4]}]},
            {"set": [10, {"is_on": False}]},
            {"set": [12, {"available": True}]},
            {"set": [0, {"is_on": False}]},
        ],
    },
    {
        "name": "multi mode light",
        "entities": [
            lamp("Multi", ["color_temp", "hs", "xy", "rgb", "rgbw", "rgbww", "white"], mode="hs",
                 brightness=128, hs_color=[120.5, 45.25], xy_color=[0.2, 0.3], rgb_color=[1, 2, 3],
                 rgbw_color=[4, 5, 6, 7], rgbww_color=[8, 9, 10, 11, 12], color_temp_kelvin=5000),
        ],
        "steps": [
            {"set": [0, {"color_mode": mode}]}
            for mode in ["xy", "rgb", "rgbw", "rgbww", "color_temp", "white", "unknown", "hs"]
        ]
        + [
            {"set": [0, {"min_color_temp_kelvin": 1000, "max_color_temp_kelvin": 10000}]},
            {"set": [0, {"color_mode": "rgbww"}]},
            {"set": [0, {"is_on": False}]},
        ],
    },
    {
        "name": "effects and features",
        "entities": [
            lamp("Effect", ["hs"], brightness=10, hs_color=[1.0, 2.0], supported_features=4,
                 effect_list=["colorloop", "random"], effect="colorloop"),
            lamp("Effect onoff", ["hs"], mode="onoff", supported_features=4, effect="colorloop"),
            lamp("Effect brightness", ["rgb", "color_temp"], mode="brightness", brightness=99,
                 supported_features=4 | 8, effect="random"),
            lamp("Effect none", ["brightness"], brightness=3, supported_features=4),
            lamp("Effect off", ["onoff"], supported_features=4, effect="off", effect_list=["off"]),
            lamp("Features", ["onoff"], supported_features=32 | 8),
            lamp("Effect not supported", ["brightness"], brightness=3, effect="ignored",
                 effect_list=["ignored"]),
        ],
        "steps": [
            {"set": [0, {"is_on": False}]},
            {"set": [0, {"is_on": True, "effect": None}]},
            {"set": [0, {"effect_list": None}]},
            {"set": [1, {"effect": "off", "color_mode": "hs", "hs_color": [5.0, 6.0]}]},
            {"set": [2, {"color_mode": "onoff"}]},
            {"set": [3, {"effect": "something"}]},
        ],
    },
    {
        "name": "turn_on brightness",
        "entities": CONVERSION_LIGHTS,
        "steps": BRIGHTNESS_CALLS,
    },
    {
        "name": "turn_on colors",
        "entities": CONVERSION_LIGHTS,
        "steps": COLOR_CALLS,
    },
    {
        "name": "features, profiles, turn_off and toggle",
        "entities": CONVERSION_LIGHTS,
        "steps": FEATURE_CALLS,
    },
    {
        "name": "schema errors",
        "entities": [lamp("Lamp", ["hs"])],
        "steps": SCHEMA_ERRORS,
    },
    {
        "name": "state changes through services",
        "entities": [
            lamp("A", ["hs", "color_temp"], on=False, methods=EFFECTS),
            lamp("B", ["brightness"], brightness=200, methods={
                "async_turn_on": {"is_on": True, "brightness": 210},
                "async_turn_off": OFF,
            }),
            lamp("C", ["onoff"], on=None, methods=EFFECTS),
            {"name": "Raises", "attrs": {"supported_color_modes": ["onoff"], "is_on": False},
             "methods": {"async_turn_off": {}}, "raise": {"async_turn_on": "boom"}},
            lamp("Gone", ["onoff"], on=False, available=False),
        ],
        "steps": [
            {"call": ["light", "turn_on", {"entity_id": "light.a", "hs_color": [10, 20]}]},
            {"call": ["light", "toggle", {"entity_id": ["light.a", "light.b", "light.c"]}]},
            {"call": ["light", "toggle", {"entity_id": ["light.a", "light.b", "light.c"]}]},
            {"call": ["light", "turn_on", {"entity_id": "light.b", "brightness_step": 20}]},
            {"call": ["light", "turn_on", {"entity_id": "light.b", "brightness_step_pct": -50}]},
            {"call": ["light", "turn_off", {"entity_id": "all"}]},
            {"call": ["light", "turn_on", {"entity_id": "light.raises"}]},
            {"call": ["light", "turn_on", {"entity_id": "light.gone"}]},
            {"call": ["light", "turn_on", {}]},
            {"call": ["light", "turn_on", {"entity_id": "light.a"}, True]},
        ],
    },
    {
        "name": "custom and default profiles",
        "entities": [
            {**lamp("Profiled", ["hs", "color_temp"], on=False, supported_features=32),
             "properties": {"profiles_csv": (
                 "id,x,y,brightness,transition\n"
                 "relax,0.1,0.2,10,3\n"
                 "custom,0.4,0.4,,\n"
                 "nocolor,,,77\n"
                 "slow,,,,7.5\n"
                 "light.profiled.default,0.3,0.3,30,2\n"
                 "group.all_lights.default,0.5,0.4,200\n"
                 "light.on_default.default,,,,4\n"
                 "toolong,0.1,0.1,1,1,1\n"
                 "afterbad,0.2,0.2,2\n"
             )}},
            lamp("Other", ["rgb"], on=False, supported_features=32),
            lamp("On default", ["brightness"], brightness=10, supported_features=32),
        ],
        "steps": calls(
            {},
            {"brightness": 50},
            {"transition": 9},
            {"profile": "relax"},
            {"profile": "custom", "brightness": 5},
            {"profile": "nocolor"},
            {"profile": "slow"},
            {"profile": "afterbad"},
            {"profile": "concentrate"},
            {"profile": "light.profiled.default"},
        )
        + calls({}, {"transition": 1}, service="turn_off")
        + calls({}, service="toggle"),
    },
    {
        "name": "profile parse errors",
        "entities": [
            {**lamp("P", ["hs"], on=False),
             "properties": {"profiles_csv": (
                 "id,x,y,brightness\n"
                 "bad,1.5,0.2,10\n"
                 "skipped,0.1,0.1,1\n"
             )}},
        ],
        "steps": calls({"profile": "bad"}, {"profile": "skipped"}, {"profile": "relax"}),
    },
    {
        "name": "zero kelvin range",
        "entities": [
            lamp("Zero", ["rgbww"], on=False, min_color_temp_kelvin=0),
            lamp("Zero CT", ["color_temp"], on=False, min_color_temp_kelvin=0, max_color_temp_kelvin=0),
        ],
        "steps": calls(
            {"hs_color": [10, 20]},
            {"color_temp_kelvin": 3000},
            {"rgb_color": [1, 2, 3]},
            {"xy_color": [0.3, 0.3]},
            target="light.zero",
        )
        + calls({"rgbww_color": [1, 2, 3, 4, 5]}, {"xy_color": [0.4, 0.4]}, target="light.zero_ct"),
    },
    {
        "name": "description",
        "entities": [
            {**lamp("Desc", ["brightness"], brightness=7),
             "description": {"key": "k", "icon": "mdi:lamp", "translation_key": "t"}},
        ],
        "steps": [],
    },
]

if __name__ == "__main__":
    run("light", Light, SCENARIOS, LightEntityDescription)
