"""Record event platform goldens: python tools/golden/platform_event.py <out.json>.

The event time is HA's utcnow, frozen to the replay clock: events in a row
are 1 ms apart (EventEntity forces the time to increase).
"""

from datetime import UTC, datetime
from unittest.mock import patch

from platform_common import run

from homeassistant.components.event import EventEntity, EventEntityDescription

NOW = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)


def trigger(idx, event_type, attrs=None):
    return {"method": [idx, "_trigger_event", [event_type, attrs]]}


SCENARIOS = [
    {
        "name": "states and events",
        "entities": [
            {"name": "Plain", "attrs": {"event_types": ["a", "b"]}},
            {"name": "Desc", "description": {"key": "d", "device_class": "button", "event_types": ["x"]}},
            {"name": "Attr wins", "attrs": {"event_types": ["y"], "device_class": "motion"},
             "description": {"key": "d", "device_class": "button", "event_types": ["x"]}},
            {"name": "Bell", "attrs": {"event_types": ["ring"], "device_class": "doorbell"}},
            {"name": "Bell no ring", "attrs": {"event_types": ["press"], "device_class": "doorbell"}},
            {"attrs": {"event_types": ["m"], "device_class": "motion", "has_entity_name": True}},
            {"name": "Empty", "attrs": {"event_types": []}},
        ],
        "steps": [
            trigger(0, "a"),
            trigger(0, "b", {"press_count": 2}),
            trigger(0, "c"),
            trigger(0, "a", {}),
            trigger(1, "x", {"event_type": "override", "n": 1}),
            trigger(2, "x"),
            trigger(2, "y"),
            trigger(3, "ring", {"nested": {"k": [1, 2]}}),
            trigger(6, "a"),
            {"set": [0, {"available": False}]},
            {"set": [0, {"available": True}]},
            {"set": [0, {"event_types": ["z"]}]},
        ],
    },
]

if __name__ == "__main__":
    with patch("homeassistant.components.event.entity.dt_util.utcnow", return_value=NOW):
        run("event", EventEntity, SCENARIOS, EventEntityDescription)
