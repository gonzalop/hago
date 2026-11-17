"""Record light colour mode validation goldens.

python tools/golden/platform_light_validation.py <out.json>

HA raises HomeAssistantError from LightEntity.capability_attributes /
state_attributes when a light reports invalid colour modes. Each case
builds a light from _attr_ values (as platform_light.py does), reads both
properties and records the error message (or null).
"""

import json
import sys

from platform_light import Light

CASES = [
    {"supported_color_modes": None},
    {"supported_color_modes": []},
    {"supported_color_modes": ["unknown"]},
    {"supported_color_modes": ["brightness", "hs"]},
    {"supported_color_modes": ["onoff", "hs"]},
    {"supported_color_modes": ["onoff", "brightness"]},
    {"supported_color_modes": ["white"]},
    {"supported_color_modes": ["white", "color_temp"]},
    {"supported_color_modes": ["white", "rgbww"]},
    {"supported_color_modes": ["bogus"], "is_on": True, "color_mode": "bogus"},
    {"supported_color_modes": ["hs", "bogus"], "is_on": True, "color_mode": "bogus"},
    {"supported_color_modes": ["hs"], "is_on": True, "color_mode": None},
    {"supported_color_modes": ["hs"], "is_on": False, "color_mode": None},
    {"supported_color_modes": ["hs"], "is_on": None, "color_mode": "rgb"},
    {"supported_color_modes": ["hs"], "is_on": True, "color_mode": "rgb"},
    {"supported_color_modes": ["hs", "color_temp"], "is_on": True, "color_mode": "brightness"},
    {"supported_color_modes": ["hs"], "is_on": True, "color_mode": "unknown"},
    {"supported_color_modes": ["onoff"], "is_on": True, "color_mode": "brightness",
     "supported_features": 4, "effect": "fx"},
    {"supported_color_modes": ["onoff"], "is_on": True, "color_mode": "onoff",
     "supported_features": 4, "effect": "fx"},
    {"supported_color_modes": ["hs"], "is_on": True, "color_mode": "rgb",
     "supported_features": 4, "effect": "fx"},
    {"supported_color_modes": ["hs"], "is_on": True, "color_mode": "brightness",
     "supported_features": 4, "effect": "fx"},
    {"supported_color_modes": ["hs"], "is_on": True, "color_mode": "brightness",
     "supported_features": 4, "effect": "off"},
    {"supported_color_modes": ["hs"], "is_on": True, "color_mode": "brightness",
     "supported_features": 0, "effect": "fx"},
    {"supported_color_modes": ["rgbw", "rgbww", "xy"], "is_on": True, "color_mode": "white",
     "supported_features": 4, "effect": "fx"},
    {"supported_color_modes": ["brightness"], "is_on": True, "color_mode": "onoff",
     "supported_features": 4, "effect": "fx"},
]


def record(attrs):
    entity = Light()
    entity.entity_id = "light.test"
    for k, v in attrs.items():
        setattr(entity, "_attr_" + k, v)
    try:
        entity.capability_attributes
        entity.state_attributes
    except Exception as err:  # noqa: BLE001
        return f"{type(err).__name__}: {err}"
    return None


if __name__ == "__main__":
    out = [{"attrs": c, "error": record(c)} for c in CASES]
    with open(sys.argv[1], "w") as f:
        json.dump(out, f, indent=1)
        f.write("\n")
