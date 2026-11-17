"""Record switch platform goldens: python tools/golden/platform_switch.py <out.json>."""

from platform_common import run

from homeassistant.components.switch import SwitchEntity, SwitchEntityDescription

ON = {"is_on": True}
OFF = {"is_on": False}
METHODS = {"async_turn_on": ON, "async_turn_off": OFF}

SCENARIOS = [
    {
        "name": "states and device class",
        "entities": [
            {"name": "Plug", "attrs": {"is_on": True, "device_class": "outlet"}},
            {"name": "Relay", "attrs": {"is_on": False}},
            {"name": "Unknown"},
            {"name": "Desc", "description": {"key": "d", "device_class": "switch", "icon": "mdi:power"}},
            {"name": "Attr wins", "attrs": {"device_class": "outlet"}, "description": {"key": "d", "device_class": "switch"}},
        ],
        "steps": [
            {"set": [1, {"is_on": True}]},
            {"set": [2, {"is_on": False}]},
            {"set": [0, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {"name": "A", "attrs": {"is_on": False}, "methods": METHODS},
            {"name": "B", "attrs": {"is_on": True}, "methods": METHODS},
            {"name": "C", "methods": METHODS},
            {"name": "Broken", "attrs": {"is_on": False}, "raise": {"async_turn_on": "boom"}},
        ],
        "steps": [
            {"call": ["switch", "turn_on", {"entity_id": "switch.a"}]},
            {"call": ["switch", "turn_off", {"entity_id": ["switch.a", "switch.b"]}]},
            {"call": ["switch", "toggle", {"entity_id": "switch.a"}]},
            {"call": ["switch", "toggle", {"entity_id": "switch.c"}]},
            {"call": ["switch", "toggle", {"entity_id": "all"}]},
            {"call": ["switch", "turn_on", {"entity_id": "switch.broken"}]},
            {"call": ["switch", "turn_on", {"entity_id": "switch.a", "brightness": 5}]},
            {"call": ["switch", "turn_on", {}]},
        ],
    },
]

if __name__ == "__main__":
    run("switch", SwitchEntity, SCENARIOS, SwitchEntityDescription)
