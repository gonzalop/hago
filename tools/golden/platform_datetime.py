"""Record datetime platform goldens: python tools/golden/platform_datetime.py <out.json>.

Specs give native_value as an ISO string; the entity class parses it. The
test instance's time zone is US/Pacific.
"""

from datetime import datetime

from platform_common import run

from homeassistant.components.datetime import DateTimeEntity

SET = {"async_set_value": {"native_value": "2026-03-04T10:00:00+00:00"}}


class DateTime(DateTimeEntity):
    @property
    def native_value(self):
        v = self._attr_native_value
        return datetime.fromisoformat(v) if isinstance(v, str) else v


def call(entity_id, **data):
    return {"call": ["datetime", "set_value", {"entity_id": entity_id, **data}]}


SCENARIOS = [
    {
        "name": "states",
        "entities": [
            {"name": "UTC", "attrs": {"native_value": "2026-01-02T10:00:00+00:00"}},
            {"name": "Offset", "attrs": {"native_value": "2026-01-02T01:30:00+02:00"}},
            {"name": "Micro", "attrs": {"native_value": "2026-01-02T10:00:00.999999-05:00"}},
            {"name": "Unknown", "attrs": {"native_value": None}},
            {"name": "Icon", "attrs": {"native_value": None, "icon": "mdi:calendar-clock", "device_class": "x"}},
            # Not added: _attr_native_value is missing, or naive.
            {"name": "Missing"},
            {"name": "Naive", "attrs": {"native_value": "2026-01-02T10:00:00"}},
        ],
        "steps": [
            {"set": [0, {"native_value": "2026-12-31T23:59:59+00:00"}]},
            {"set": [3, {"native_value": "2026-06-15T12:00:00-07:00"}]},
            {"set": [0, {"native_value": None}]},
            {"set": [4, {"available": False}]},
        ],
    },
    {
        "name": "set_value",
        "entities": [
            {"name": "A", "attrs": {"native_value": None}, "methods": SET},
            {"name": "B", "attrs": {"native_value": None}, "methods": SET},
            {"name": "Broken", "attrs": {"native_value": None}, "raise": {"async_set_value": "boom"}},
            {"name": "Bare", "attrs": {"native_value": None}},
        ],
        "steps": [
            call("datetime.a", datetime="2026-03-04T10:00:00"),
            call("datetime.a", datetime="2026-07-04 10:00"),
            call("datetime.a", datetime="2026-03-04T10:00:00Z"),
            call("datetime.a", datetime="2026-03-04T10:00:00.5+02:00"),
            call("datetime.a", datetime="2026-03-04"),
            call("datetime.a", datetime="2026-02-30T10:00:00"),
            call("datetime.a", datetime="bad"),
            call("datetime.a", datetime=1),
            call("datetime.a", datetime=None),
            call("datetime.a"),
            call("datetime.a", datetime="2026-03-04T10:00:00", extra=1),
            call(["datetime.a", "datetime.b"], datetime="2027-01-01T00:00:00+00:00"),
            call("datetime.broken", datetime="2026-03-04T10:00:00"),
            call("datetime.bare", datetime="2026-03-04T10:00:00"),
            call("all", datetime="2026-05-06T07:08:09-03:00"),
        ],
    },
]

if __name__ == "__main__":
    run("datetime", DateTime, SCENARIOS)
