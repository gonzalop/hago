"""Record device_tracker platform goldens: python tools/golden/platform_device_tracker.py <out.json>.

Uses platform_sensor's extended driver (seeded zone states, state steps,
registry options, repair issues, logs); see its docstring. Entities pick
their class with "class": tracker (TrackerEntity), base_scanner
(BaseScannerEntity) or scanner (ScannerEntity). The classes read the
deprecated battery_level and location_name, and is_connected, from
_attr_ values.
"""

from platform_sensor import run_ext

from homeassistant.components.device_tracker import (
    BaseScannerEntity,
    ScannerEntity,
    TrackerEntity,
    TrackerEntityDescription,
)


class Tracker(TrackerEntity):
    _attr_battery_level = None

    @property
    def battery_level(self):
        return self._attr_battery_level

    @property
    def location_name(self):
        return self._attr_location_name


class BaseScanner(BaseScannerEntity):
    _attr_battery_level = None
    _attr_is_connected = None

    @property
    def battery_level(self):
        return self._attr_battery_level

    @property
    def is_connected(self):
        return self._attr_is_connected


class Scanner(ScannerEntity):
    _attr_is_connected = None

    @property
    def is_connected(self):
        return self._attr_is_connected


CLASSES = {"tracker": Tracker, "base_scanner": BaseScanner, "scanner": Scanner}


def zone(eid, name, lat, lon, radius, passive=False, state="0"):
    return [eid, state, {"latitude": lat, "longitude": lon, "radius": radius, "passive": passive, "friendly_name": name}]


# zone.home is the test instance's: 32.87336, -117.22743, radius 100.
HOME = (32.87336, -117.22743)
WORK = (32.88, -117.23)
ZONES = [
    zone("zone.work", "Work", *WORK, 200.0),
    zone("zone.big", "Big", 32.875, -117.228, 5000.0),
    zone("zone.shop", "Shop", 32.8733, -117.2274, 50.0, passive=True),
    zone("zone.down", "Down", *HOME, 1000.0, state="unavailable"),
]


def at(p, **kw):
    return {"latitude": p[0], "longitude": p[1], **kw}


SCENARIOS = [
    {
        "name": "tracker",
        "states": ZONES,
        "seed_domains": ["zone"],
        "entities": [
            {"class": "tracker", "name": "Home", "attrs": at(HOME, location_accuracy=10, battery_level=80)},
            {"class": "tracker", "name": "Work", "attrs": at(WORK, location_accuracy=5.5)},
            {"class": "tracker", "name": "Far", "attrs": at((33.5, -117.0))},
            {"class": "tracker", "name": "Edge", "attrs": at((32.87471, -117.22743), location_accuracy=60)},
            {"class": "tracker", "name": "Named", "attrs": at(HOME, location_name="Office")},
            {"class": "tracker", "name": "Unknown"},
            {"class": "tracker", "name": "Zones", "attrs": {"in_zones": ["zone.big", "zone.missing", "zone.work", "zone.shop"]}},
            {"class": "tracker", "name": "Empty zones", "attrs": {"in_zones": []}},
            {"class": "tracker", "name": "Passive", "attrs": {"in_zones": ["zone.shop"]}},
            {"class": "tracker", "name": "Off", "attrs": at(HOME, available=False)},
            {"class": "tracker", "name": "Int", "attrs": at((33, -117))},
            {"class": "tracker", "name": "Router", "attrs": at(HOME, source_type="router")},
            {"class": "tracker", "name": "Lat only", "attrs": {"latitude": 32.87336}},
            {"class": "tracker", "name": "Down", "attrs": {"in_zones": ["zone.down"]}},
            {"class": "tracker", "name": "Caps", "attrs": {"capability_attributes": {"x": 1}}},
        ],
        "steps": [
            {"set": [2, at(WORK)]},
            {"set": [4, {"location_name": None}]},
            {"set": [6, {"in_zones": None}]},
            {"state": zone("zone.work", "Work", *WORK, 200.0, passive=True)},
            {"write": 1},
            {"remove": "zone.work"},
            {"write": 1},
            {"state": zone("zone.big", "Big", 32.875, -117.228, 5000.0, state="unavailable")},
            {"write": 1},
            {"set": [9, {"available": True}]},
            {"set": [0, {"battery_level": None, "location_accuracy": 0.5}]},
        ],
    },
    {
        "name": "scanner",
        "states": ZONES,
        "seed_domains": ["zone"],
        "issues": True,
        "registry": [
            {"unique_id": "b9", "object_id": "preset", "options": {"device_tracker": {"associated_zone": "zone.missing"}}},
        ],
        "entities": [
            {"class": "base_scanner", "name": "Beacon", "unique_id": "b1",
             "attrs": {"source_type": "bluetooth_le", "is_connected": True}},
            {"class": "base_scanner", "name": "Away", "unique_id": "b2",
             "attrs": {"source_type": "bluetooth", "is_connected": False, "battery_level": 5}},
            {"class": "base_scanner", "name": "Unknown", "unique_id": "b3", "attrs": {"source_type": "router"}},
            {"class": "base_scanner", "name": "Preset", "unique_id": "b9",
             "attrs": {"source_type": "bluetooth_le", "is_connected": True}},
            {"class": "scanner", "name": "Lan", "attrs": {"mac_address": "AA:BB:CC:DD:EE:FF", "ip_address": "10.0.0.1", "is_connected": True}},
            {"class": "scanner", "name": "Lan2", "attrs": {"ip_address": "10.0.0.2", "hostname": "lan2", "is_connected": True}},
            {"class": "scanner", "name": "Lan3", "attrs": {"ip_address": "", "is_connected": False}},
        ],
        "steps": [
            {"options": [0, "device_tracker", {"associated_zone": "zone.work"}]},
            {"options": [0, "device_tracker", {"associated_zone": "zone.nope"}]},
            {"state": zone("zone.nope", "Nope", *WORK, 10.0)},
            {"remove": "zone.nope"},
            {"options": [0, "device_tracker", None]},
            {"options": [0, "device_tracker", {"associated_zone": ""}]},
            {"set": [1, {"is_connected": True}]},
            {"state": zone("zone.missing", "Missing", *WORK, 10.0)},
            {"options": [1, "device_tracker", {"associated_zone": "zone.work"}]},
            {"state": zone("zone.work", "Work 2", *WORK, 200.0)},
            {"set": [2, {"is_connected": True}]},
        ],
    },
    {
        "name": "no source type",
        "entities": [
            {"class": "base_scanner", "name": "No source", "attrs": {"is_connected": True}},
            {"class": "base_scanner", "name": "No source off", "attrs": {"is_connected": True, "available": False}},
        ],
        "steps": [
            {"set": [1, {"available": True}]},
        ],
    },
]

if __name__ == "__main__":
    run_ext("device_tracker", CLASSES, SCENARIOS, TrackerEntityDescription)
