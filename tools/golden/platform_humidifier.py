"""Record humidifier platform goldens: python tools/golden/platform_humidifier.py <out.json>.

Calls are recorded with their arguments by name (bind=True): HA passes
async_set_humidity's humidity and async_set_mode's mode positionally.
"""

from platform_common import run

from homeassistant.components.humidifier import (
    HumidifierEntity,
    HumidifierEntityDescription,
    HumidifierEntityFeature,
)


class Humidifier(HumidifierEntity):
    """HumidifierEntity with int features as HumidifierEntityFeature."""

    @property
    def supported_features(self) -> HumidifierEntityFeature:
        return HumidifierEntityFeature(self._attr_supported_features)


MODES = ["normal", "auto", "away"]
METHODS = {
    "async_turn_on": {"is_on": True},
    "async_turn_off": {"is_on": False},
    "async_set_humidity": {},
    "async_set_mode": {},
}

SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Unknown"},
            {
                "name": "Full",
                "attrs": {
                    "is_on": True,
                    "supported_features": 1,
                    "action": "humidifying",
                    "current_humidity": 42,
                    "target_humidity": 50,
                    "mode": "auto",
                    "available_modes": MODES,
                    "min_humidity": 20.0,
                    "max_humidity": 80.0,
                    "target_humidity_step": 5,
                    "device_class": "humidifier",
                },
            },
            {
                "name": "OffAction",
                "attrs": {"is_on": False, "action": "drying", "device_class": "dehumidifier"},
            },
            {
                "name": "UnknownAction",
                "attrs": {"action": "idle"},
            },
            {
                "name": "ModesNil",
                "attrs": {"is_on": True, "supported_features": 1, "available_modes": None, "mode": None},
            },
            {
                "name": "Desc",
                "attrs": {"is_on": False},
                "description": {"key": "d", "device_class": "dehumidifier", "icon": "mdi:air-humidifier"},
            },
        ],
        "steps": [
            {"set": [1, {"is_on": False}]},
            {"set": [1, {"is_on": True, "action": "idle", "current_humidity": 45.5, "target_humidity": 55}]},
            {"set": [1, {"supported_features": 0}]},
            {"set": [2, {"is_on": True}]},
            {"set": [3, {"is_on": True}]},
            {"set": [1, {"action": None, "current_humidity": None, "target_humidity": None}]},
            {"set": [0, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {
                "name": "Full",
                "attrs": {
                    "is_on": False,
                    "supported_features": 1,
                    "available_modes": MODES,
                    "mode": "normal",
                    "min_humidity": 20,
                    "max_humidity": 80,
                },
                "methods": METHODS,
            },
            {
                "name": "DefaultBounds",
                "attrs": {"is_on": True, "supported_features": 0},
                "methods": METHODS,
            },
            {
                "name": "NoModes",
                "attrs": {"is_on": False, "supported_features": 0},
                "methods": METHODS,
            },
            {
                "name": "Bare",
                "attrs": {
                    "is_on": False,
                    "supported_features": 1,
                    "available_modes": MODES,
                    "mode": "normal",
                    "min_humidity": 30,
                    "max_humidity": 70,
                },
            },
            {
                "name": "Broken",
                "attrs": {"is_on": True, "supported_features": 1, "available_modes": MODES, "mode": "normal"},
                "raise": {"async_set_mode": "boom"},
            },
        ],
        "steps": [
            {"call": ["humidifier", "turn_on", {"entity_id": "humidifier.full"}]},
            {"call": ["humidifier", "turn_off", {"entity_id": "humidifier.full"}]},
            {"call": ["humidifier", "toggle", {"entity_id": "humidifier.full"}]},
            {"call": ["humidifier", "toggle", {"entity_id": "humidifier.full"}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.full", "humidity": 50}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.full", "humidity": 45.8}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.full", "humidity": "60"}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.full", "humidity": 20}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.full", "humidity": 80}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.full", "humidity": 19}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.full", "humidity": 81}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.full", "humidity": -1}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.full", "humidity": 101}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.defaultbounds", "humidity": 0}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.defaultbounds", "humidity": 100}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.bare", "humidity": 29}]},
            {"call": ["humidifier", "set_humidity", {"entity_id": "humidifier.bare", "humidity": 50}]},
            {"call": ["humidifier", "set_mode", {"entity_id": "humidifier.full", "mode": "auto"}]},
            {"call": ["humidifier", "set_mode", {"entity_id": "humidifier.full", "mode": "custom"}]},
            {"call": ["humidifier", "set_mode", {"entity_id": "humidifier.nomodes", "mode": "auto"}]},
            {"call": ["humidifier", "set_mode", {"entity_id": "humidifier.bare", "mode": "auto"}]},
            {"call": ["humidifier", "set_mode", {"entity_id": "humidifier.broken", "mode": "away"}]},
            {"call": ["humidifier", "turn_on", {"entity_id": "humidifier.bare"}]},
            {"call": ["humidifier", "toggle", {"entity_id": "all"}]},
        ],
    },
]

if __name__ == "__main__":
    run("humidifier", Humidifier, SCENARIOS, HumidifierEntityDescription, bind=True)
