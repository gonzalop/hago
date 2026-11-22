"""Record lawn_mower platform goldens: python tools/golden/platform_lawn_mower.py <out.json>."""

from platform_common import run

from homeassistant.components.lawn_mower import (
    LawnMowerEntity,
    LawnMowerEntityEntityDescription,
    LawnMowerEntityFeature,
)


class LawnMower(LawnMowerEntity):
    """LawnMowerEntity with int features as LawnMowerEntityFeature."""

    @property
    def supported_features(self) -> LawnMowerEntityFeature:
        return LawnMowerEntityFeature(self._attr_supported_features)


METHODS = {
    "async_start_mowing": {"activity": "mowing"},
    "async_pause": {"activity": "paused"},
    "async_dock": {"activity": "docked"},
    "async_stop": {"activity": "idle"},
}

SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Unknown"},
            {"name": "Mower", "attrs": {"activity": "mowing", "supported_features": 15}},
            {
                "name": "Desc",
                "attrs": {"activity": "docked"},
                "description": {"key": "d", "icon": "mdi:robot-mower"},
            },
        ],
        "steps": [
            {"set": [1, {"activity": "paused"}]},
            {"set": [1, {"activity": "returning"}]},
            {"set": [1, {"activity": "docked"}]},
            {"set": [1, {"activity": "idle"}]},
            {"set": [1, {"activity": "error", "supported_features": 5}]},
            {"set": [1, {"activity": None}]},
            {"set": [0, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {"name": "Full", "attrs": {"activity": "docked", "supported_features": 15}, "methods": METHODS},
            {"name": "Subset", "attrs": {"activity": "idle", "supported_features": 5}, "methods": METHODS},
            {"name": "Bare", "attrs": {"activity": "docked", "supported_features": 15}},
            {
                "name": "Broken",
                "attrs": {"activity": "mowing", "supported_features": 15},
                "raise": {"async_dock": "boom"},
            },
        ],
        "steps": [
            {"call": ["lawn_mower", "start_mowing", {"entity_id": "lawn_mower.full"}]},
            {"call": ["lawn_mower", "pause", {"entity_id": "lawn_mower.full"}]},
            {"call": ["lawn_mower", "dock", {"entity_id": "lawn_mower.full"}]},
            {"call": ["lawn_mower", "stop", {"entity_id": "lawn_mower.full"}]},
            {"call": ["lawn_mower", "start_mowing", {"entity_id": "lawn_mower.subset"}]},
            {"call": ["lawn_mower", "pause", {"entity_id": "lawn_mower.subset"}]},
            {"call": ["lawn_mower", "dock", {"entity_id": "lawn_mower.subset"}]},
            {"call": ["lawn_mower", "stop", {"entity_id": "lawn_mower.subset"}]},
            {"call": ["lawn_mower", "start_mowing", {"entity_id": "lawn_mower.bare"}]},
            {"call": ["lawn_mower", "dock", {"entity_id": "lawn_mower.broken"}]},
            {"call": ["lawn_mower", "start_mowing", {"entity_id": "all"}]},
        ],
    },
]

if __name__ == "__main__":
    run("lawn_mower", LawnMower, SCENARIOS, LawnMowerEntityEntityDescription)
