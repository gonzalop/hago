"""Record climate platform goldens: python tools/golden/platform_climate.py <out.json>.

Uses platform_sensor's extended driver (unit systems, translations, logs);
see its docstring. Temperatures are floats, as integrations report them;
the int defaults (min/max temperature and humidity) show as ints.
"""

from platform_sensor import run_ext

from homeassistant.components.climate import ClimateEntity, ClimateEntityDescription, ClimateEntityFeature


class Climate(ClimateEntity):
    """ClimateEntity with the spec's int features as ClimateEntityFeature (HA tests `in`)."""

    @property
    def supported_features(self) -> ClimateEntityFeature:
        return ClimateEntityFeature(self._attr_supported_features)


ALL = 1 | 2 | 4 | 8 | 16 | 32 | 128 | 256 | 512
MODES = ["off", "heat", "cool", "heat_cool", "auto", "dry", "fan_only"]
FULL = {
    "supported_features": ALL,
    "native_temperature_unit": "°C",
    "hvac_modes": MODES,
    "hvac_mode": "heat",
    "hvac_action": "heating",
    "native_current_temperature": 20.46,
    "native_target_temperature": 21.25,
    "native_target_temperature_high": 24.0,
    "native_target_temperature_low": 18.0,
    "target_temperature_step": 0.5,
    "current_humidity": 45.0,
    "target_humidity": 50.0,
    "target_humidity_step": 5,
    "fan_mode": "auto",
    "fan_modes": ["auto", "low", "high"],
    "preset_mode": "home",
    "preset_modes": ["home", "away", "eco"],
    "swing_mode": "off",
    "swing_modes": ["on", "off"],
    "swing_horizontal_mode": "on",
    "swing_horizontal_modes": ["on", "off"],
}
BARE = {"native_temperature_unit": "°C", "hvac_modes": [], "hvac_mode": None}
F = {
    "supported_features": 1 | 2,
    "native_temperature_unit": "°F",
    "hvac_modes": ["off", "heat_cool"],
    "hvac_mode": "heat_cool",
    "native_current_temperature": 68.7,
    "native_target_temperature": 70.0,
    "native_target_temperature_high": 75.0,
    "native_target_temperature_low": 65.0,
}
SETTERS = {
    "async_set_temperature": {},
    "async_set_humidity": {},
    "async_set_fan_mode": {},
    "async_set_hvac_mode": {},
    "async_set_swing_mode": {},
    "async_set_swing_horizontal_mode": {},
    "async_set_preset_mode": {},
}


def hvac(*modes, features=128 | 256, mode="off", **attrs):
    return {"supported_features": features, "native_temperature_unit": "°C", "hvac_modes": list(modes),
            "hvac_mode": mode, **attrs}


SET_MODE = {"async_set_hvac_mode": {}}

SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Full", "attrs": FULL},
            {"name": "Bare", "attrs": BARE},
            {"name": "Fahrenheit", "attrs": F},
            {"name": "Halves", "attrs": {**F, "precision": 0.5, "hvac_mode": "off"}},
            {"name": "Whole", "attrs": {**FULL, "precision": 1.0, "min_temp": 5.0, "max_temp": 30.5,
                                         "min_humidity": 20.0, "max_humidity": 80.0, "target_humidity_step": None,
                                         "target_temperature_step": None, "hvac_action": None}},
            {"name": "Kelvin", "attrs": {"supported_features": 1, "native_temperature_unit": "K",
                                          "hvac_modes": ["auto"], "hvac_mode": "auto",
                                          "native_current_temperature": 293.15, "native_target_temperature": None}},
            {"name": "Desc", "attrs": BARE, "description": {"key": "d", "icon": "mdi:thermostat"}},
        ],
        "steps": [
            {"set": [0, {"hvac_mode": "cool", "hvac_action": "cooling", "native_current_temperature": None}]},
            {"set": [0, {"supported_features": 0}]},
            {"set": [1, {"current_humidity": 33.0, "hvac_action": "idle"}]},
            {"set": [2, {"native_current_temperature": 32.0}]},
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
            {"name": "Two", "attrs": hvac("off", "dry"), "methods": SET_MODE},
            {"name": "Fake", "attrs": hvac("off", "cool", "heat", "fan_only"), "methods": SET_MODE},
            {"name": "None", "attrs": hvac("fan_only", "dry", mode="dry"), "methods": SET_MODE},
            {"name": "Own", "attrs": hvac("off", "heat"),
             "methods": {"async_turn_on": {"hvac_mode": "heat"}, "async_turn_off": {"hvac_mode": "off"}}},
            {"name": "Limited", "attrs": hvac("off", "heat", features=1, mode="heat",
                                              native_target_temperature=20.0), "methods": SETTERS},
            {"name": "Broken", "attrs": hvac("off", "heat", features=128 | 256), "raise": {"async_set_hvac_mode": "boom"}},
        ],
        "steps": [
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "temperature": 22}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "temperature": "23.5",
                                                     "hvac_mode": "cool"}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "target_temp_low": 17,
                                                     "target_temp_high": 25}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "target_temp_high": 25,
                                                     "target_temp_low": 17, "hvac_mode": "heat_cool"}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "temperature": 3}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "temperature": 36}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "temperature": 35.04}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "temperature": 6.96}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "target_temp_low": 26,
                                                     "target_temp_high": 25}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "target_temp_low": 0,
                                                     "target_temp_high": -5}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full"}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "target_temp_low": 20}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "temperature": 20,
                                                     "target_temp_low": 18, "target_temp_high": 22}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "temperature": "warm"}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.full", "temperature": 20,
                                                     "hvac_mode": "blast"}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.limited", "temperature": 21}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.limited", "target_temp_low": 18,
                                                     "target_temp_high": 22}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.bare", "temperature": 21}]},
            {"call": ["climate", "set_humidity", {"entity_id": "climate.full", "humidity": "55"}]},
            {"call": ["climate", "set_humidity", {"entity_id": "climate.full", "humidity": 20}]},
            {"call": ["climate", "set_humidity", {"entity_id": "climate.full", "humidity": 100}]},
            {"call": ["climate", "set_humidity", {"entity_id": "climate.full", "humidity": 45.7}]},
            {"call": ["climate", "set_humidity", {"entity_id": "climate.bare", "humidity": 50}]},
            {"call": ["climate", "set_hvac_mode", {"entity_id": "climate.full", "hvac_mode": "dry"}]},
            {"call": ["climate", "set_hvac_mode", {"entity_id": "climate.two", "hvac_mode": "heat"}]},
            {"call": ["climate", "set_hvac_mode", {"entity_id": "climate.full", "hvac_mode": "boost"}]},
            {"call": ["climate", "set_hvac_mode", {"entity_id": "climate.limited", "hvac_mode": "heat"}]},
            {"call": ["climate", "set_hvac_mode", {"entity_id": "climate.bare", "hvac_mode": "heat"}]},
            {"call": ["climate", "set_hvac_mode", {"entity_id": "climate.broken", "hvac_mode": "heat"}]},
            {"call": ["climate", "set_fan_mode", {"entity_id": "climate.full", "fan_mode": "low"}]},
            {"call": ["climate", "set_fan_mode", {"entity_id": "climate.full", "fan_mode": "turbo"}]},
            {"call": ["climate", "set_swing_mode", {"entity_id": "climate.full", "swing_mode": "on"}]},
            {"call": ["climate", "set_swing_mode", {"entity_id": "climate.full", "swing_mode": "both"}]},
            {"call": ["climate", "set_swing_horizontal_mode", {"entity_id": "climate.full",
                                                               "swing_horizontal_mode": "off"}]},
            {"call": ["climate", "set_swing_horizontal_mode", {"entity_id": "climate.full",
                                                               "swing_horizontal_mode": "left"}]},
            {"call": ["climate", "set_preset_mode", {"entity_id": "climate.full", "preset_mode": "eco"}]},
            {"call": ["climate", "set_preset_mode", {"entity_id": "climate.full", "preset_mode": "boost"}]},
            {"call": ["climate", "set_preset_mode", {"entity_id": "climate.bare", "preset_mode": "eco"}]},
            {"call": ["climate", "turn_on", {"entity_id": "climate.two"}]},
            {"call": ["climate", "turn_on", {"entity_id": "climate.fake"}]},
            {"call": ["climate", "turn_on", {"entity_id": "climate.none"}]},
            {"call": ["climate", "turn_on", {"entity_id": "climate.own"}]},
            {"call": ["climate", "turn_off", {"entity_id": "climate.fake"}]},
            {"call": ["climate", "turn_off", {"entity_id": "climate.none"}]},
            {"call": ["climate", "turn_off", {"entity_id": "climate.own"}]},
            {"call": ["climate", "toggle", {"entity_id": "climate.two"}]},
            {"call": ["climate", "toggle", {"entity_id": "climate.two"}]},
            {"call": ["climate", "toggle", {"entity_id": "climate.own"}]},
            {"call": ["climate", "turn_on", {"entity_id": "climate.limited"}]},
            {"call": ["climate", "turn_on", {"entity_id": "climate.broken"}]},
        ],
    },
    {
        "name": "services us customary",
        "units": "us_customary",
        "entities": [
            {"name": "C", "attrs": FULL, "methods": SETTERS},
            {"name": "F", "attrs": {**F, "supported_features": 1 | 2}, "methods": SETTERS},
        ],
        "steps": [
            {"call": ["climate", "set_temperature", {"entity_id": "climate.c", "temperature": 70}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.c", "temperature": 44.6}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.c", "temperature": 44}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.c", "temperature": 95.1}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.c", "temperature": 95.4}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.c", "target_temp_low": 60,
                                                     "target_temp_high": 80}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.f", "temperature": 72}]},
            {"call": ["climate", "set_temperature", {"entity_id": "climate.f", "temperature": 44}]},
        ],
    },
]

if __name__ == "__main__":
    run_ext("climate", Climate, SCENARIOS, ClimateEntityDescription)
