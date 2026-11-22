"""Record time platform goldens: python tools/golden/platform_time.py <out.json>.

Specs give native_value as an ISO string; the entity class parses it.
"""

from datetime import time

from platform_common import run

from homeassistant.components.time import TimeEntity

SET = {"async_set_value": {"native_value": "10:30:00"}}


class Time(TimeEntity):
    @property
    def native_value(self):
        v = self._attr_native_value
        return time.fromisoformat(v) if isinstance(v, str) else v


def call(entity_id, **data):
    return {"call": ["time", "set_value", {"entity_id": entity_id, **data}]}


SCENARIOS = [
    {
        "name": "states",
        "entities": [
            {"name": "Plain", "attrs": {"native_value": "07:05:00"}},
            {"name": "Micro", "attrs": {"native_value": "23:59:59.250000"}},
            {"name": "Offset", "attrs": {"native_value": "10:00:00+02:00"}},
            {"name": "Default"},
            {"name": "Icon", "attrs": {"native_value": "00:00:00", "icon": "mdi:clock", "device_class": "x"}},
        ],
        "steps": [
            {"set": [0, {"native_value": "12:34:56"}]},
            {"set": [3, {"native_value": "01:02:03.000004"}]},
            {"set": [0, {"native_value": None}]},
            {"set": [4, {"available": False}]},
        ],
    },
    {
        "name": "set_value",
        "entities": [
            {"name": "A", "methods": SET},
            {"name": "B", "attrs": {"native_value": "01:00:00"}, "methods": SET},
            {"name": "Broken", "raise": {"async_set_value": "boom"}},
            {"name": "Bare"},
        ],
        "steps": [
            call("time.a", time="10:30"),
            call("time.a", time="10:30:15"),
            call("time.a", time=" 7: 5 "),
            call("time.a", time="10:30:15.5"),
            call("time.a", time="1:2:3:4"),
            call("time.a", time="24:00"),
            call("time.a", time="10"),
            call("time.a", time=1030),
            call("time.a", time=None),
            call("time.a"),
            call("time.a", time="10:30", extra=1),
            call(["time.a", "time.b"], time="11:00"),
            call("time.broken", time="10:30"),
            call("time.bare", time="10:30"),
            call("all", time="12:00"),
        ],
    },
]

if __name__ == "__main__":
    run("time", Time, SCENARIOS)
