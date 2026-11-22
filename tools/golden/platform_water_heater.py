"""Record water_heater platform goldens: python tools/golden/platform_water_heater.py <out.json>.

Uses platform_sensor's extended driver (unit systems, translations, logs);
temperatures are floats as integrations report them, while unconverted
Fahrenheit default limits (110, 140) stay ints.
"""

from platform_sensor import run_ext

from homeassistant.components.water_heater import (
    WaterHeaterEntity,
    WaterHeaterEntityDescription,
    WaterHeaterEntityFeature,
)


class WaterHeater(WaterHeaterEntity):
    """WaterHeaterEntity with the spec's int features as WaterHeaterEntityFeature."""

    @property
    def supported_features(self) -> WaterHeaterEntityFeature:
        return WaterHeaterEntityFeature(self._attr_supported_features)


ALL = 1 | 2 | 4 | 8
MODES = ["eco", "electric", "performance", "high_demand", "heat_pump", "gas", "off"]
FULL = {
    "supported_features": ALL,
    "native_temperature_unit": "°C",
    "operation_list": MODES,
    "current_operation": "eco",
    "native_current_temperature": 45.46,
    "native_target_temperature": 55.25,
    "native_target_temperature_high": 60.0,
    "native_target_temperature_low": 40.0,
    "target_temperature_step": 0.5,
    "is_away_mode_on": False,
}
BARE = {"native_temperature_unit": "°C", "current_operation": None}
F = {
    "supported_features": 1 | 2 | 4,
    "native_temperature_unit": "°F",
    "operation_list": ["off", "eco", "electric"],
    "current_operation": "electric",
    "native_current_temperature": 115.7,
    "native_target_temperature": 120.0,
    "is_away_mode_on": True,
}
SETTERS = {
    "async_set_temperature": {},
    "async_set_operation_mode": {},
    "async_turn_on": {},
    "async_turn_off": {},
    "async_turn_away_mode_on": {},
    "async_turn_away_mode_off": {},
}

SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Full", "attrs": FULL},
            {"name": "Bare", "attrs": BARE},
            {"name": "Fahrenheit", "attrs": F},
            {"name": "Halves", "attrs": {**F, "precision": 0.5, "current_operation": "off", "is_away_mode_on": None}},
            {
                "name": "Whole",
                "attrs": {
                    **FULL,
                    "precision": 1.0,
                    "min_temp": 30.0,
                    "max_temp": 70.5,
                    "target_temperature_step": None,
                    "is_away_mode_on": True,
                },
            },
            {
                "name": "Kelvin",
                "attrs": {
                    "supported_features": 1,
                    "native_temperature_unit": "K",
                    "current_operation": "eco",
                    "native_current_temperature": 318.15,
                    "native_target_temperature": None,
                },
            },
            {"name": "NoOps", "attrs": {"supported_features": 2, "native_temperature_unit": "°C", "operation_list": None}},
            {"name": "Desc", "attrs": BARE, "description": {"key": "d", "icon": "mdi:water-boiler"}},
        ],
        "steps": [
            {"set": [0, {"current_operation": "performance", "native_current_temperature": None, "is_away_mode_on": True}]},
            {"set": [0, {"supported_features": 0}]},
            {"set": [2, {"native_current_temperature": 122.0, "is_away_mode_on": False}]},
            {"set": [0, {"available": False}]},
        ],
    },
    {
        "name": "us customary",
        "units": "us_customary",
        "entities": [
            {"name": "Full", "attrs": FULL},
            {"name": "Fahrenheit", "attrs": F},
            {"name": "Halves", "attrs": {**FULL, "precision": 0.5}},
        ],
    },
    {
        "name": "services",
        "entities": [
            {"name": "Full", "attrs": FULL, "methods": SETTERS},
            {"name": "Bare", "attrs": {**FULL, "supported_features": ALL}},
            {
                "name": "NoList",
                "attrs": {"supported_features": 2, "native_temperature_unit": "°C", "operation_list": None},
                "methods": SETTERS,
            },
            {
                "name": "Limited",
                "attrs": {"supported_features": 1 | 2, "native_temperature_unit": "°C", "operation_list": ["eco", "off"]},
                "methods": SETTERS,
            },
            {
                "name": "Broken",
                "attrs": {"supported_features": ALL, "native_temperature_unit": "°C", "operation_list": ["eco", "off"]},
                "raise": {"async_set_operation_mode": "boom", "async_turn_on": "boom"},
            },
        ],
        "steps": [
            {"call": ["water_heater", "set_temperature", {"entity_id": "water_heater.full", "temperature": 50}]},
            {"call": ["water_heater", "set_temperature", {"entity_id": "water_heater.full", "temperature": "52.5", "operation_mode": "gas"}]},
            {"call": ["water_heater", "set_temperature", {"entity_id": "water_heater.full", "temperature": "warm"}]},
            {"call": ["water_heater", "set_temperature", {"entity_id": "water_heater.bare", "temperature": 50}]},
            {"call": ["water_heater", "set_operation_mode", {"entity_id": "water_heater.full", "operation_mode": "heat_pump"}]},
            {"call": ["water_heater", "set_operation_mode", {"entity_id": "water_heater.full", "operation_mode": "turbo"}]},
            {"call": ["water_heater", "set_operation_mode", {"entity_id": "water_heater.nolist", "operation_mode": "eco"}]},
            {"call": ["water_heater", "set_operation_mode", {"entity_id": "water_heater.bare", "operation_mode": "eco"}]},
            {"call": ["water_heater", "set_operation_mode", {"entity_id": "water_heater.broken", "operation_mode": "eco"}]},
            {"call": ["water_heater", "set_away_mode", {"entity_id": "water_heater.full", "away_mode": True}]},
            {"call": ["water_heater", "set_away_mode", {"entity_id": "water_heater.full", "away_mode": "off"}]},
            {"call": ["water_heater", "set_away_mode", {"entity_id": "water_heater.bare", "away_mode": True}]},
            {"call": ["water_heater", "set_away_mode", {"entity_id": "water_heater.bare", "away_mode": False}]},
            {"call": ["water_heater", "set_away_mode", {"entity_id": "water_heater.limited", "away_mode": True}]},
            {"call": ["water_heater", "turn_on", {"entity_id": "water_heater.full"}]},
            {"call": ["water_heater", "turn_off", {"entity_id": "water_heater.full"}]},
            {"call": ["water_heater", "turn_on", {"entity_id": "water_heater.bare"}]},
            {"call": ["water_heater", "turn_off", {"entity_id": "water_heater.bare"}]},
            {"call": ["water_heater", "turn_on", {"entity_id": "water_heater.limited"}]},
            {"call": ["water_heater", "turn_on", {"entity_id": "water_heater.broken"}]},
        ],
    },
    {
        "name": "services us customary",
        "units": "us_customary",
        "entities": [
            {"name": "C", "attrs": FULL, "methods": SETTERS},
            {"name": "F", "attrs": F, "methods": SETTERS},
        ],
        "steps": [
            {"call": ["water_heater", "set_temperature", {"entity_id": "water_heater.c", "temperature": 122}]},
            {"call": ["water_heater", "set_temperature", {"entity_id": "water_heater.c", "temperature": 131, "operation_mode": "eco"}]},
            {"call": ["water_heater", "set_temperature", {"entity_id": "water_heater.f", "temperature": 125}]},
        ],
    },
]

if __name__ == "__main__":
    run_ext("water_heater", WaterHeater, SCENARIOS, WaterHeaterEntityDescription)
