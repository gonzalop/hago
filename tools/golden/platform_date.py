"""Record date platform goldens: python tools/golden/platform_date.py <out.json>.

Specs give native_value as an ISO string; the entity class parses it.
"""

from datetime import date

from platform_common import run

from homeassistant.components.date import DateEntity

SET = {"async_set_value": {"native_value": "2026-03-04"}}


class Date(DateEntity):
    @property
    def native_value(self):
        v = self._attr_native_value
        return date.fromisoformat(v) if isinstance(v, str) else v


def call(entity_id, **data):
    return {"call": ["date", "set_value", {"entity_id": entity_id, **data}]}


SCENARIOS = [
    {
        "name": "states",
        "entities": [
            {"name": "Plain", "attrs": {"native_value": "2026-01-02"}},
            {"name": "Unknown", "attrs": {"native_value": None}},
            {"name": "Icon", "attrs": {"native_value": "1999-12-31", "icon": "mdi:calendar", "device_class": "x"}},
            # Not added: _attr_native_value is missing.
            {"name": "Missing"},
        ],
        "steps": [
            {"set": [0, {"native_value": "2026-12-31"}]},
            {"set": [1, {"native_value": "0001-01-01"}]},
            {"set": [0, {"native_value": None}]},
            {"set": [2, {"available": False}]},
        ],
    },
    {
        "name": "set_value",
        "entities": [
            {"name": "A", "attrs": {"native_value": None}, "methods": SET},
            {"name": "B", "attrs": {"native_value": "2026-01-01"}, "methods": SET},
            {"name": "Broken", "attrs": {"native_value": None}, "raise": {"async_set_value": "boom"}},
            {"name": "Bare", "attrs": {"native_value": None}},
        ],
        "steps": [
            call("date.a", date="2026-03-04"),
            call("date.a", date="2026-3-4"),
            call("date.a", date="2026-02-30"),
            call("date.a", date="2026-03-04T10:00:00"),
            call("date.a", date="bad"),
            call("date.a", date=20260304),
            call("date.a", date=None),
            call("date.a"),
            call("date.a", date="2026-03-04", extra=1),
            call(["date.a", "date.b"], date="2027-01-01"),
            call("date.broken", date="2026-03-04"),
            call("date.bare", date="2026-03-04"),
            call("all", date="2026-05-06"),
        ],
    },
]

if __name__ == "__main__":
    run("date", Date, SCENARIOS)
