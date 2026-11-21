"""Record fan platform goldens: python tools/golden/platform_fan.py <out.json>.

Calls are recorded with their arguments by name (run(..., bind=True)): HA
passes async_turn_on's percentage and preset_mode positionally from the
service and nothing from toggle, and async_set_percentage positionally from
increase/decrease_speed.
"""

from platform_common import run

from homeassistant.components.fan import FanEntity, FanEntityDescription, FanEntityFeature


class Fan(FanEntity):
    """FanEntity with the spec's int features as FanEntityFeature (HA tests `in`)."""

    @property
    def supported_features(self) -> FanEntityFeature:
        return FanEntityFeature(self._attr_supported_features)

FULL = {
    "supported_features": 63,
    "percentage": 50,
    "speed_count": 3,
    "preset_modes": ["auto", "smart"],
    "preset_mode": None,
    "oscillating": True,
    "current_direction": "forward",
}
METHODS = {
    "async_turn_on": {"percentage": 100},
    "async_turn_off": {"percentage": 0, "preset_mode": None},
    "async_set_percentage": {"percentage": 66},
    "async_set_preset_mode": {"preset_mode": "auto"},
    "async_oscillate": {"oscillating": False},
    "async_set_direction": {"current_direction": "reverse"},
}

SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Full", "attrs": FULL},
            {"name": "Basic", "attrs": {"supported_features": 48, "percentage": 0}},
            {"name": "Preset", "attrs": {"supported_features": 8, "percentage": 0, "preset_mode": "auto",
                                         "preset_modes": ["auto"]}},
            {"name": "No modes", "attrs": {"supported_features": 1, "percentage": 25}},
            {"name": "Unknown", "attrs": {"supported_features": 1, "percentage": None}},
            {"name": "Desc", "attrs": {"percentage": 0}, "description": {"key": "d", "icon": "mdi:fan"}},
        ],
        "steps": [
            {"set": [0, {"percentage": 0}]},
            {"set": [0, {"preset_mode": "smart"}]},
            {"set": [1, {"percentage": 10}]},
            {"set": [3, {"speed_count": 7}]},
            {"set": [0, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {"name": "Full", "attrs": FULL, "methods": METHODS},
            {"name": "Bare", "attrs": {"supported_features": 63, "percentage": 25, "speed_count": 4}},
            {"name": "Stepper", "attrs": {"supported_features": 1, "percentage": 33, "speed_count": 3},
             "methods": {"async_set_percentage": {}}},
            {"name": "Limited", "attrs": {"supported_features": 32, "percentage": 0},
             "methods": {"async_turn_on": {"percentage": 100}}},
            {"name": "Broken", "attrs": {"supported_features": 63, "percentage": 0, "preset_modes": ["a"]},
             "raise": {"async_turn_on": "boom"}},
        ],
        "steps": [
            {"call": ["fan", "turn_on", {"entity_id": "fan.full"}]},
            {"call": ["fan", "turn_on", {"entity_id": "fan.full", "percentage": "40", "preset_mode": "smart"}]},
            {"call": ["fan", "turn_on", {"entity_id": "fan.full", "preset_mode": "bogus"}]},
            {"call": ["fan", "turn_off", {"entity_id": "fan.full"}]},
            {"call": ["fan", "toggle", {"entity_id": "fan.full"}]},
            {"call": ["fan", "toggle", {"entity_id": "fan.full"}]},
            {"call": ["fan", "set_percentage", {"entity_id": "fan.full", "percentage": 50}]},
            {"call": ["fan", "set_percentage", {"entity_id": "fan.bare", "percentage": 0}]},
            {"call": ["fan", "set_percentage", {"entity_id": "fan.bare", "percentage": 30}]},
            {"call": ["fan", "increase_speed", {"entity_id": "fan.stepper"}]},
            {"call": ["fan", "decrease_speed", {"entity_id": "fan.stepper"}]},
            {"call": ["fan", "decrease_speed", {"entity_id": "fan.stepper", "percentage_step": 10}]},
            {"call": ["fan", "increase_speed", {"entity_id": "fan.stepper", "percentage_step": 90}]},
            {"call": ["fan", "decrease_speed", {"entity_id": "fan.stepper", "percentage_step": 100}]},
            {"call": ["fan", "set_preset_mode", {"entity_id": "fan.full", "preset_mode": "auto"}]},
            {"call": ["fan", "set_preset_mode", {"entity_id": "fan.full", "preset_mode": "nope"}]},
            {"call": ["fan", "set_preset_mode", {"entity_id": "fan.bare", "preset_mode": "auto"}]},
            {"call": ["fan", "oscillate", {"entity_id": "fan.full", "oscillating": "on"}]},
            {"call": ["fan", "set_direction", {"entity_id": "fan.full", "direction": "reverse"}]},
            {"call": ["fan", "set_direction", {"entity_id": "fan.bare", "direction": "reverse"}]},
            {"call": ["fan", "turn_on", {"entity_id": "fan.limited"}]},
            {"call": ["fan", "toggle", {"entity_id": "fan.limited"}]},
            {"call": ["fan", "turn_off", {"entity_id": "fan.limited"}]},
            {"call": ["fan", "turn_on", {"entity_id": "fan.broken", "preset_mode": "a"}]},
            {"call": ["fan", "turn_on", {"entity_id": "fan.bare"}]},
            {"call": ["fan", "turn_on", {"entity_id": "all", "percentage": 10}]},
        ],
    },
]

if __name__ == "__main__":
    run("fan", Fan, SCENARIOS, FanEntityDescription, bind=True)
