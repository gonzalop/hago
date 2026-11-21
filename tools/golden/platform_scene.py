"""Record scene platform goldens: python tools/golden/platform_scene.py <out.json>.

The activation time is HA's utcnow, frozen to the replay clock.
"""

from datetime import UTC, datetime
from unittest.mock import patch

from platform_common import run

from homeassistant.components.scene import Scene

NOW = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
ACTIVATE = {"async_activate": {}}

SCENARIOS = [
    {
        "name": "states",
        "entities": [
            {"name": "Plain"},
            {"name": "Icon", "attrs": {"icon": "mdi:palette"}},
        ],
        "steps": [
            {"set": [0, {"available": False}]},
            {"set": [0, {"available": True}]},
        ],
    },
    {
        "name": "turn_on",
        "entities": [
            {"name": "A", "methods": ACTIVATE},
            {"name": "B", "methods": ACTIVATE},
            {"name": "Broken", "raise": {"async_activate": "boom"}},
            {"name": "Off", "methods": ACTIVATE, "attrs": {"available": False}},
            {"name": "Bare"},
        ],
        "steps": [
            {"call": ["scene", "turn_on", {"entity_id": "scene.a"}]},
            {"call": ["scene", "turn_on", {"entity_id": "scene.a", "transition": "2.5"}]},
            {"call": ["scene", "turn_on", {"entity_id": "scene.a", "transition": 9000}]},
            {"call": ["scene", "turn_on", {"entity_id": "scene.a", "transition": -1}]},
            {"call": ["scene", "turn_on", {"entity_id": "scene.a", "transition": "x"}]},
            {"call": ["scene", "turn_on", {"entity_id": ["scene.b", "scene.off"]}]},
            {"call": ["scene", "turn_on", {"entity_id": "scene.broken"}]},
            {"call": ["scene", "turn_on", {"entity_id": "scene.bare"}]},
            {"call": ["scene", "turn_on", {"entity_id": "all"}]},
            {"call": ["scene", "turn_on", {"entity_id": "scene.a", "extra": 1}]},
            {"set": [3, {"available": True}]},
        ],
    },
]

if __name__ == "__main__":
    with patch("homeassistant.components.scene.entity.dt_util.utcnow", return_value=NOW):
        run("scene", Scene, SCENARIOS)
