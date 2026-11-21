"""Record valve platform goldens: python tools/golden/platform_valve.py <out.json>.

Calls are recorded with their arguments by name (run(..., bind=True)): HA
passes the position positionally to async_set_valve_position.
"""

from platform_common import run

from homeassistant.components.valve import ValveEntity, ValveEntityDescription, ValveEntityFeature


class Valve(ValveEntity):
    """ValveEntity with the spec's int features as ValveEntityFeature (HA tests `in`)."""

    @property
    def supported_features(self) -> ValveEntityFeature:
        return ValveEntityFeature(self._attr_supported_features)


POS = {"reports_position": True}
BOOL = {"reports_position": False}

SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Pos", "attrs": {**POS, "current_valve_position": 50, "device_class": "water"}},
            {"name": "Zero", "attrs": {**POS, "current_valve_position": 0, "is_closed": False}},
            {"name": "Pos none", "attrs": POS},
            {"name": "Bool", "attrs": {**BOOL, "is_closed": True, "current_valve_position": 40}},
            {"name": "Bool none", "attrs": BOOL},
            {"name": "Moving", "attrs": {**BOOL, "is_closed": True, "is_opening": True, "is_closing": True}},
            {"name": "Desc", "attrs": {"current_valve_position": 30},
             "description": {"key": "d", "reports_position": True, "device_class": "gas"}},
            {"name": "Attr wins", "attrs": {**BOOL, "is_closed": False},
             "description": {"key": "d", "reports_position": True}},
        ],
        "steps": [
            {"set": [5, {"is_opening": False}]},
            {"set": [5, {"is_closing": False}]},
            {"set": [0, {"current_valve_position": 0}]},
            {"set": [2, {"current_valve_position": 100}]},
            {"set": [4, {"is_closed": False}]},
            {"set": [0, {"reports_position": False}]},
            {"set": [1, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {"name": "Full", "attrs": {**POS, "supported_features": 15, "current_valve_position": 50},
             "methods": {"async_set_valve_position": {}, "async_stop_valve": {},
                         "async_open_valve": {}, "async_close_valve": {}}},
            {"name": "Simple", "attrs": {**BOOL, "supported_features": 11, "is_closed": False},
             "methods": {"async_open_valve": {"is_closed": False}, "async_close_valve": {"is_closed": True},
                         "async_stop_valve": {"is_opening": False, "is_closing": False}}},
            {"name": "Bare", "attrs": {**BOOL, "supported_features": 15, "is_closed": False}},
            {"name": "Moving", "attrs": {**BOOL, "supported_features": 3, "is_closed": False, "is_opening": True},
             "methods": {"async_open_valve": {}, "async_close_valve": {}}},
            {"name": "Broken", "attrs": {**BOOL, "supported_features": 3, "is_closed": True},
             "raise": {"async_open_valve": "boom"}},
        ],
        "steps": [
            {"call": ["valve", "open_valve", {"entity_id": "valve.full"}]},
            {"call": ["valve", "close_valve", {"entity_id": "valve.full"}]},
            {"call": ["valve", "set_valve_position", {"entity_id": "valve.full", "position": "30"}]},
            {"call": ["valve", "set_valve_position", {"entity_id": "valve.full", "position": 101}]},
            {"call": ["valve", "stop_valve", {"entity_id": "valve.full"}]},
            {"call": ["valve", "toggle", {"entity_id": "valve.full"}]},
            {"call": ["valve", "toggle", {"entity_id": "valve.simple"}]},
            {"call": ["valve", "toggle", {"entity_id": "valve.simple"}]},
            {"set": [1, {"is_closing": True}]},
            {"call": ["valve", "toggle", {"entity_id": "valve.simple"}]},
            {"call": ["valve", "toggle", {"entity_id": "valve.simple"}]},
            {"set": [1, {"is_closing": True}]},
            {"set": [1, {"is_closing": False}]},
            {"call": ["valve", "toggle", {"entity_id": "valve.simple"}]},
            {"call": ["valve", "set_valve_position", {"entity_id": "valve.simple", "position": 10}]},
            {"call": ["valve", "open_valve", {"entity_id": "valve.bare"}]},
            {"call": ["valve", "close_valve", {"entity_id": "valve.bare"}]},
            {"call": ["valve", "stop_valve", {"entity_id": "valve.bare"}]},
            {"call": ["valve", "toggle", {"entity_id": "valve.moving"}]},
            {"call": ["valve", "stop_valve", {"entity_id": "valve.moving"}]},
            {"call": ["valve", "toggle", {"entity_id": "valve.broken"}]},
            {"call": ["valve", "open_valve", {"entity_id": "all"}]},
        ],
    },
]

if __name__ == "__main__":
    run("valve", Valve, SCENARIOS, ValveEntityDescription, bind=True)
