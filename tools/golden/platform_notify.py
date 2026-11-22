"""Record notify platform goldens: python tools/golden/platform_notify.py <out.json>.

The notification time is HA's utcnow, frozen to the replay clock.
Calls are recorded with their arguments by name (bind=True).
"""

from datetime import UTC, datetime
from unittest.mock import patch

from platform_common import run

from homeassistant.components.notify import (
    NotifyEntity,
    NotifyEntityDescription,
    NotifyEntityFeature,
)


class Notify(NotifyEntity):
    """NotifyEntity with int features as NotifyEntityFeature."""

    @property
    def supported_features(self) -> NotifyEntityFeature:
        return NotifyEntityFeature(self._attr_supported_features)


NOW = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
SEND = {"async_send_message": {}}

SCENARIOS = [
    {
        "name": "states and features",
        "entities": [
            {"name": "Plain"},
            {"name": "Titled", "attrs": {"supported_features": 1}},
            {"name": "Desc", "description": {"key": "d", "icon": "mdi:bell"}},
            {"name": "Config", "attrs": {"entity_category": "config"}},
        ],
        "steps": [
            {"set": [1, {"available": False}]},
            {"set": [1, {"available": True}]},
        ],
    },
    {
        "name": "send_message",
        "entities": [
            {"name": "A", "attrs": {"supported_features": 1}, "methods": SEND},
            {"name": "B", "methods": SEND},
            {"name": "Broken", "raise": {"async_send_message": "boom"}},
            {"name": "Unimpl"},
            {"name": "Off", "methods": SEND, "attrs": {"available": False}},
        ],
        "steps": [
            {"call": ["notify", "send_message", {"entity_id": "notify.a", "message": "hello"}]},
            {"call": ["notify", "send_message", {"entity_id": "notify.a", "message": "hi", "title": "T"}]},
            {"call": ["notify", "send_message", {"entity_id": "notify.b", "message": "hi", "title": "T"}]},
            {"call": ["notify", "send_message", {"entity_id": ["notify.b", "notify.off"], "message": "multi"}]},
            {"call": ["notify", "send_message", {"entity_id": "notify.broken", "message": "x"}]},
            {"call": ["notify", "send_message", {"entity_id": "notify.unimpl", "message": "x"}]},
            {"call": ["notify", "send_message", {"entity_id": "all", "message": "all"}]},
            {"call": ["notify", "send_message", {"entity_id": "notify.a"}]},
            {"call": ["notify", "send_message", {"entity_id": "notify.a", "message": "x", "extra": 1}]},
            {"call": ["notify", "send_message", {}]},
            {"set": [4, {"available": True}]},
        ],
    },
]

if __name__ == "__main__":
    with patch("homeassistant.components.notify.entity.dt_util.utcnow", return_value=NOW):
        run("notify", Notify, SCENARIOS, NotifyEntityDescription, bind=True)
