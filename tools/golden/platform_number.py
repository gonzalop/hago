"""Record number platform goldens: python tools/golden/platform_number.py <out.json>.

Uses platform_sensor's extended driver (registry options, unit systems,
logs); see its docstring.
"""

from platform_sensor import run_ext

from homeassistant.components import number
from homeassistant.components.number import NumberEntity, NumberEntityDescription
from homeassistant.components.number.entity import ceil_decimal, floor_decimal

SET = {"async_set_native_value": {}}


def setter(value):
    return {"async_set_native_value": {"native_value": value}}


SCENARIOS = [
    {
        "name": "capabilities",
        "entities": [
            {"name": "Default"},
            {"name": "Value", "attrs": {"native_value": 5.0}},
            {"name": "Small range", "attrs": {"native_min_value": 0.0, "native_max_value": 0.5}},
            {"name": "Tiny range", "attrs": {"native_min_value": 1.0, "native_max_value": 1.001}},
            {"name": "Empty range", "attrs": {"native_min_value": 3.0, "native_max_value": 3.0}},
            {"name": "Step", "attrs": {"native_step": 0.25, "mode": "slider", "native_value": 0.75}},
            {"name": "Step none", "attrs": {"native_step": None, "native_max_value": 1.0}},
            {"name": "Box", "attrs": {"mode": "box", "native_unit_of_measurement": "apples", "native_value": 1e-7}},
            {"description": {"key": "d", "native_min_value": -10.0, "native_max_value": 10.0, "native_step": 0.5, "mode": "box", "native_unit_of_measurement": "W", "device_class": "power"}, "attrs": {"native_value": 2.5}},
            {"name": "Attr over desc", "description": {"key": "d", "native_max_value": 10.0, "mode": "box"}, "attrs": {"native_max_value": 20.0, "mode": "slider"}},
            {"name": "Unavailable", "attrs": {"available": False, "native_value": 1.0}},
            {"name": "Bad unit", "attrs": {"device_class": "power", "native_unit_of_measurement": "W/h", "native_value": 1.0}},
            {"name": "Ambiguous", "attrs": {"device_class": "voltage", "native_unit_of_measurement": "µV", "native_value": 1.0}},
            {"name": "Huge", "attrs": {"native_value": 1e20, "native_max_value": 1e300}},
        ],
        "steps": [
            {"set": [1, {"native_value": None}]},
            {"set": [1, {"native_value": 0.1 + 0.2}]},
            {"set": [11, {"native_value": 2.0}]},
            {"set": [10, {"available": True}]},
        ],
    },
    {
        "name": "temperature",
        "entities": [
            {"name": "F", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°F", "native_min_value": 32.0, "native_max_value": 212.5, "native_value": 98.6}},
            {"name": "C", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°C", "native_min_value": 7.0, "native_max_value": 35.0, "native_step": 0.5, "native_value": 21.5}},
            {"name": "K", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "K", "native_value": 300.15}},
            {"name": "F prec", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°F", "native_min_value": 40.123, "native_max_value": 90.98765, "native_value": 70.12345}},
            {"name": "No dc", "attrs": {"native_unit_of_measurement": "°F", "native_value": 70.0}},
        ],
        "steps": [
            {"set": [0, {"native_value": -40.0}]},
            {"set": [0, {"native_value": 1.5e-05}]},
        ],
    },
    {
        "name": "us customary",
        "units": "us_customary",
        "entities": [
            {"name": "C", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°C", "native_min_value": 7.0, "native_max_value": 35.0, "native_value": 21.5}, "methods": SET},
            {"name": "F", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°F", "native_value": 70.0}},
        ],
        "steps": [
            {"call": ["number", "set_value", {"entity_id": "number.c", "value": 80}]},
            {"call": ["number", "set_value", {"entity_id": "number.c", "value": 95.0}]},
            {"call": ["number", "set_value", {"entity_id": "number.c", "value": 44.6}]},
            {"call": ["number", "set_value", {"entity_id": "number.c", "value": 44.5}]},
        ],
    },
    {
        "name": "registry options",
        "entities": [
            {"name": "Dist", "unique_id": "d1", "attrs": {"device_class": "distance", "native_unit_of_measurement": "km", "native_min_value": 0.0, "native_max_value": 100.0, "native_step": 0.1, "native_value": 12.345}, "methods": SET},
            {"name": "Temp", "unique_id": "t1", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°C", "native_value": 20.0}},
            {"name": "No dc", "unique_id": "n1", "attrs": {"native_unit_of_measurement": "km", "native_value": 1.0}},
            {"name": "Ratio", "unique_id": "r1", "attrs": {"device_class": "power_factor", "native_unit_of_measurement": None, "native_min_value": -1.0, "native_max_value": 1.0, "native_value": 0.95}},
            {"name": "Inverse", "unique_id": "i1", "attrs": {"device_class": "energy_distance", "native_unit_of_measurement": "kWh/100km", "native_min_value": 5.0, "native_max_value": 40.0, "native_value": 16.0}},
        ],
        "steps": [
            {"options": [0, "number", {"unit_of_measurement": "mi"}]},
            {"call": ["number", "set_value", {"entity_id": "number.dist", "value": 10}]},
            {"call": ["number", "set_value", {"entity_id": "number.dist", "value": 62.2}]},
            {"call": ["number", "set_value", {"entity_id": "number.dist", "value": 62.1}]},
            {"options": [0, "number", {"unit_of_measurement": "bogus"}]},
            {"options": [0, "number", {"unit_of_measurement": "m"}]},
            {"options": [0, "number", None]},
            {"options": [1, "number", {"unit_of_measurement": "°F"}]},
            {"options": [1, "number", {"unit_of_measurement": "K"}]},
            {"options": [2, "number", {"unit_of_measurement": "m"}]},
            {"options": [3, "number", {"unit_of_measurement": "%"}]},
            {"options": [4, "number", {"unit_of_measurement": "km/kWh"}]},
            {"set": [4, {"native_min_value": 0.0}]},
            {"options": [4, "number", None]},
        ],
    },
    {
        "name": "set value",
        "entities": [
            {"name": "A", "attrs": {"native_value": 5.0}, "methods": setter(42.0)},
            {"name": "No setter", "attrs": {"native_value": 5.0}},
            {"name": "Broken", "attrs": {"native_value": 5.0}, "raise": {"async_set_native_value": "boom"}},
            {"name": "Neg", "attrs": {"native_min_value": -50.0, "native_max_value": -10.0}, "methods": SET},
        ],
        "steps": [
            {"call": ["number", "set_value", {"entity_id": "number.a", "value": 42}]},
            {"call": ["number", "set_value", {"entity_id": "number.a", "value": "7.5"}]},
            {"call": ["number", "set_value", {"entity_id": "number.a", "value": 100.5}]},
            {"call": ["number", "set_value", {"entity_id": "number.a", "value": -0.5}]},
            {"call": ["number", "set_value", {"entity_id": "number.a", "value": "abc"}]},
            {"call": ["number", "set_value", {"entity_id": "number.a"}]},
            {"call": ["number", "set_value", {"entity_id": "number.no_setter", "value": 1}]},
            {"call": ["number", "set_value", {"entity_id": "number.broken", "value": 1}]},
            {"call": ["number", "set_value", {"entity_id": "number.neg", "value": -10}]},
            {"call": ["number", "set_value", {"entity_id": "number.neg", "value": 0}]},
            {"call": ["number", "set_value", {"entity_id": ["number.a", "number.neg"], "value": -20}]},
        ],
    },
]


def extra():
    data = [
        number.NumberExtraStoredData(100.0, 0.0, None, None, None),
        number.NumberExtraStoredData(10.5, -1.0, 0.5, "W", 3.25),
    ]
    dicts = [
        {},
        {"native_max_value": 1.0, "native_min_value": 0.0, "native_step": None, "native_unit_of_measurement": "W"},
        {"native_max_value": 1.0, "native_min_value": 0.0, "native_step": 0.1, "native_unit_of_measurement": "W", "native_value": 0.5},
        {"native_max_value": None, "native_min_value": None, "native_step": None, "native_unit_of_measurement": None, "native_value": None},
    ]
    from_dict = []
    for d in dicts:
        r = number.NumberExtraStoredData.from_dict(d)
        from_dict.append([d, None if r is None else r.as_dict()])
    decimals = []
    for v in (0.0, 1.05, -1.05, 12.3456, 99.99, 1e-7, 123456.789, -0.1):
        for p in (0, 1, 2, 3):
            decimals.append([v, p, floor_decimal(v, p), ceil_decimal(v, p)])
    return {
        "stored_data": {"as_dict": [d.as_dict() for d in data], "from_dict": from_dict},
        "decimals": decimals,
    }


if __name__ == "__main__":
    run_ext("number", NumberEntity, SCENARIOS, NumberEntityDescription, extra)
