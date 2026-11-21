"""Record siren platform goldens: python tools/golden/platform_siren.py <out.json>.

JSON has no int keys, so a dict of available tones given as {"1": ...}
gets int keys (descriptions only use lists).
"""

from platform_common import run

from homeassistant.components.siren import SirenEntity, SirenEntityDescription


def int_keys(tones):
    if isinstance(tones, dict):
        return {int(k): v for k, v in tones.items()}
    return tones


class Siren(SirenEntity):
    def __setattr__(self, name, value):
        if name == "_attr_available_tones":
            value = int_keys(value)
        super().__setattr__(name, value)


ON = {"is_on": True}
OFF = {"is_on": False}
METHODS = {"async_turn_on": ON, "async_turn_off": OFF}
ALL = 31
TONES = ["ding", "dong", 3]
NAMED = {"1": "fire", "2": "police"}

SCENARIOS = [
    {
        "name": "states and tones",
        "entities": [
            {"name": "On", "attrs": {"is_on": True, "supported_features": ALL, "available_tones": TONES}},
            {"name": "Off", "attrs": {"is_on": False, "supported_features": 3, "available_tones": TONES}},
            {"name": "Unknown"},
            {"name": "Named", "attrs": {"supported_features": 4, "available_tones": NAMED}},
            {"name": "Desc", "attrs": {"supported_features": 4},
             "description": {"key": "d", "available_tones": ["a", "b"], "icon": "mdi:bell"}},
            {"name": "Attr wins", "attrs": {"supported_features": 4, "available_tones": ["x"]},
             "description": {"key": "d", "available_tones": ["a"]}},
            {"name": "None wins", "attrs": {"supported_features": 4, "available_tones": None},
             "description": {"key": "d", "available_tones": ["a"]}},
            {"name": "Empty", "attrs": {"supported_features": 4, "available_tones": []}},
            {"name": "No tones", "attrs": {"supported_features": 4}},
        ],
        "steps": [
            {"set": [2, {"is_on": True}]},
            {"set": [1, {"supported_features": 7}]},
            {"set": [0, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {"name": "Full", "attrs": {"is_on": False, "supported_features": ALL, "available_tones": TONES},
             "methods": METHODS},
            {"name": "Plain", "attrs": {"is_on": False, "supported_features": 3}, "methods": METHODS},
            {"name": "On only", "attrs": {"is_on": False, "supported_features": 1}, "methods": METHODS},
            {"name": "Named", "attrs": {"is_on": True, "supported_features": 7, "available_tones": NAMED},
             "methods": METHODS},
            {"name": "Empty", "attrs": {"supported_features": 5, "available_tones": []}, "methods": METHODS},
            {"name": "Untoned", "attrs": {"supported_features": 5}, "methods": METHODS},
            {"name": "Broken", "attrs": {"is_on": False, "supported_features": 3}, "raise": {"async_turn_on": "boom"}},
            {"name": "Bare", "attrs": {"supported_features": 3}},
        ],
        "steps": [
            {"call": ["siren", "turn_on", {"entity_id": "siren.full", "tone": "dong", "duration": 5,
                                           "volume_level": 0.5}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.full", "tone": "3"}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.full", "tone": "nope"}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.full", "tone": None}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.plain", "tone": "x", "duration": "7",
                                           "volume_level": 1}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.named", "tone": "police"}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.named", "tone": 1}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.named", "tone": "1"}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.named", "tone": "fire2"}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.empty", "tone": "a"}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.untoned", "tone": "a"}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.full", "volume_level": 2}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.full", "duration": -1}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.full", "brightness": 5}]},
            {"call": ["siren", "turn_off", {"entity_id": "siren.on_only"}]},
            {"call": ["siren", "toggle", {"entity_id": "siren.on_only"}]},
            {"call": ["siren", "turn_off", {"entity_id": "all"}]},
            {"call": ["siren", "toggle", {"entity_id": "all"}]},
            {"call": ["siren", "toggle", {"entity_id": "siren.named"}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.broken"}]},
            {"call": ["siren", "turn_on", {"entity_id": "siren.bare"}]},
            {"call": ["siren", "turn_off", {"entity_id": "siren.plain", "tone": "x"}]},
        ],
    },
]

if __name__ == "__main__":
    run("siren", Siren, SCENARIOS, SirenEntityDescription)
