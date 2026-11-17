"""Record button platform goldens: python tools/golden/platform_button.py <out.json>.

The press time is HA's utcnow, frozen to the replay clock.
"""

from datetime import UTC, datetime
from unittest.mock import patch

from platform_common import run

from homeassistant.components.button import ButtonEntity, ButtonEntityDescription

NOW = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
PRESS = {"async_press": {}}

SCENARIOS = [
    {
        "name": "states and device class",
        "entities": [
            {"name": "Restart", "attrs": {"device_class": "restart"}},
            {"name": "Plain"},
            {"name": "Desc", "description": {"key": "d", "device_class": "identify", "icon": "mdi:eye"}},
            {"name": "Attr wins", "attrs": {"device_class": "update"}, "description": {"key": "d", "device_class": "restart"}},
            {"name": "Config", "attrs": {"entity_category": "config"}},
        ],
        "steps": [
            {"set": [1, {"available": False}]},
            {"set": [1, {"available": True}]},
        ],
    },
    {
        "name": "press",
        "entities": [
            {"name": "A", "methods": PRESS},
            {"name": "B", "methods": PRESS},
            {"name": "Broken", "raise": {"async_press": "boom"}},
            {"name": "Off", "methods": PRESS, "attrs": {"available": False}},
        ],
        "steps": [
            {"call": ["button", "press", {"entity_id": "button.a"}]},
            {"call": ["button", "press", {"entity_id": "button.a"}]},
            {"call": ["button", "press", {"entity_id": ["button.b", "button.off"]}]},
            {"call": ["button", "press", {"entity_id": "button.broken"}]},
            {"call": ["button", "press", {"entity_id": "all"}]},
            {"call": ["button", "press", {"entity_id": "button.a", "extra": 1}]},
            {"call": ["button", "press", {}]},
            {"set": [3, {"available": True}]},
        ],
    },
]

if __name__ == "__main__":
    with patch("homeassistant.components.button.entity.dt_util.utcnow", return_value=NOW):
        run("button", ButtonEntity, SCENARIOS, ButtonEntityDescription)
