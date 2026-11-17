"""Record binary_sensor platform goldens: python tools/golden/platform_binary_sensor.py <out.json>."""

from platform_common import run

from homeassistant.components.binary_sensor import (
    BinarySensorEntity,
    BinarySensorEntityDescription,
)

SCENARIOS = [
    {
        "name": "states and device class",
        "entities": [
            {"name": "Door", "attrs": {"is_on": True, "device_class": "door"}},
            {"name": "Motion", "attrs": {"is_on": False, "device_class": "motion"}},
            {"name": "Unknown"},
            {"name": "Desc", "description": {"key": "d", "device_class": "smoke", "icon": "mdi:fire"}},
            {"name": "Attr wins", "attrs": {"device_class": "window"}, "description": {"key": "d", "device_class": "door"}},
            {"name": "Attr none", "attrs": {"device_class": None, "is_on": True}, "description": {"key": "d", "device_class": "door"}},
            {"name": "Diag", "attrs": {"is_on": True, "entity_category": "diagnostic"}},
            {"name": "Extra", "attrs": {"is_on": False, "extra_state_attributes": {"a": 1}}},
        ],
        "steps": [
            {"set": [0, {"is_on": False}]},
            {"set": [2, {"is_on": True}]},
            {"set": [2, {"is_on": None}]},
            {"set": [1, {"available": False}]},
            {"set": [1, {"available": True, "is_on": True}]},
        ],
    },
    {
        "name": "config category rejected",
        "entities": [
            {"name": "Config", "attrs": {"is_on": True, "entity_category": "config"}},
            {"name": "Ok", "attrs": {"is_on": True}},
        ],
    },
]

if __name__ == "__main__":
    run("binary_sensor", BinarySensorEntity, SCENARIOS, BinarySensorEntityDescription)
