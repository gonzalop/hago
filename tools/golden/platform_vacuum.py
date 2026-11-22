"""Record vacuum platform goldens: python tools/golden/platform_vacuum.py <out.json>."""

from platform_common import run

from homeassistant.components.vacuum import (
    StateVacuumEntity,
    StateVacuumEntityDescription,
    VacuumEntityFeature,
)


class Vacuum(StateVacuumEntity):
    """StateVacuumEntity with int features as VacuumEntityFeature."""

    @property
    def supported_features(self) -> VacuumEntityFeature:
        return VacuumEntityFeature(self._attr_supported_features)


ALL = (
    VacuumEntityFeature.PAUSE
    | VacuumEntityFeature.STOP
    | VacuumEntityFeature.RETURN_HOME
    | VacuumEntityFeature.FAN_SPEED
    | VacuumEntityFeature.SEND_COMMAND
    | VacuumEntityFeature.LOCATE
    | VacuumEntityFeature.CLEAN_SPOT
    | VacuumEntityFeature.MAP
    | VacuumEntityFeature.STATE
    | VacuumEntityFeature.START
    | VacuumEntityFeature.CLEAN_AREA
)

METHODS = {
    "async_start": {"activity": "cleaning"},
    "async_pause": {"activity": "paused"},
    "async_stop": {"activity": "idle"},
    "async_return_to_base": {"activity": "returning"},
    "async_clean_spot": {"activity": "cleaning"},
    "async_locate": {},
    "async_set_fan_speed": {},
    "async_send_command": {},
    "async_clean_segments": {"activity": "cleaning"},
}

SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Unknown"},
            {
                "name": "Full",
                "attrs": {
                    "activity": "docked",
                    "supported_features": int(ALL),
                    "fan_speed_list": ["low", "medium", "high"],
                    "fan_speed": "medium",
                },
            },
            {
                "name": "NoFanList",
                "attrs": {
                    "activity": "idle",
                    "supported_features": int(VacuumEntityFeature.FAN_SPEED | VacuumEntityFeature.STATE),
                    "fan_speed_list": None,
                    "fan_speed": None,
                },
            },
            {
                "name": "Desc",
                "attrs": {"activity": "cleaning"},
                "description": {"key": "d", "icon": "mdi:robot-vacuum"},
            },
        ],
        "steps": [
            {"set": [1, {"activity": "cleaning", "fan_speed": "high"}]},
            {"set": [1, {"activity": "paused"}]},
            {"set": [1, {"activity": "returning"}]},
            {"set": [1, {"activity": "idle"}]},
            {"set": [1, {"activity": "error"}]},
            {"set": [1, {"activity": "docked", "supported_features": int(VacuumEntityFeature.STATE)}]},
            {"set": [1, {"activity": None}]},
            {"set": [0, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {
                "name": "Full",
                "unique_id": "v1",
                "attrs": {
                    "activity": "docked",
                    "supported_features": int(ALL),
                    "fan_speed_list": ["low", "high"],
                    "fan_speed": "low",
                },
                "methods": METHODS,
            },
            {
                "name": "Subset",
                "unique_id": "v2",
                "attrs": {
                    "activity": "idle",
                    "supported_features": int(VacuumEntityFeature.START | VacuumEntityFeature.RETURN_HOME | VacuumEntityFeature.CLEAN_AREA),
                },
                "methods": METHODS,
            },
            {
                "name": "Bare",
                "attrs": {"activity": "docked", "supported_features": int(ALL), "fan_speed_list": ["low"]},
            },
            {
                "name": "Broken",
                "attrs": {"activity": "cleaning", "supported_features": int(ALL), "fan_speed_list": ["low"]},
                "raise": {"async_stop": "boom"},
            },
        ],
        "steps": [
            {"call": ["vacuum", "start", {"entity_id": "vacuum.full"}]},
            {"call": ["vacuum", "pause", {"entity_id": "vacuum.full"}]},
            {"call": ["vacuum", "return_to_base", {"entity_id": "vacuum.full"}]},
            {"call": ["vacuum", "clean_spot", {"entity_id": "vacuum.full"}]},
            {"call": ["vacuum", "locate", {"entity_id": "vacuum.full"}]},
            {"call": ["vacuum", "stop", {"entity_id": "vacuum.full"}]},
            {"call": ["vacuum", "set_fan_speed", {"entity_id": "vacuum.full", "fan_speed": "high"}]},
            {"call": ["vacuum", "send_command", {"entity_id": "vacuum.full", "command": "zone", "params": {"x": 1}}]},
            {"call": ["vacuum", "send_command", {"entity_id": "vacuum.full", "command": "reset"}]},
            {"call": ["vacuum", "clean_area", {"entity_id": "vacuum.full", "cleaning_area_id": ["living"]}]},
            {"options": [0, "vacuum", {"area_mapping": {"living": ["1", "2"], "kitchen": ["3"]}}]},
            {"call": ["vacuum", "clean_area", {"entity_id": "vacuum.full", "cleaning_area_id": ["living", "kitchen"]}]},
            {"call": ["vacuum", "clean_area", {"entity_id": "vacuum.full", "cleaning_area_id": ["missing"]}]},
            {"call": ["vacuum", "pause", {"entity_id": "vacuum.subset"}]},
            {"call": ["vacuum", "start", {"entity_id": "vacuum.bare"}]},
            {"call": ["vacuum", "stop", {"entity_id": "vacuum.broken"}]},
            {"call": ["vacuum", "start", {"entity_id": "all"}]},
        ],
    },
]

if __name__ == "__main__":
    run("vacuum", Vacuum, SCENARIOS, StateVacuumEntityDescription)
