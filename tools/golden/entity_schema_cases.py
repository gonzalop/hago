"""Record HA's entity service schema results (cv.make_entity_service_schema).

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/entity_schema_cases.py <out.json>

Each case is [service data, extra schema kind]; the extra schema is either
none (BASE_ENTITY_SCHEMA) or {"brightness": int}. The output holds the
validated data or str() of the error.
"""

import json
import sys

sys.path.insert(0, ".")

import probatio  # noqa: E402

from homeassistant.helpers import config_validation as cv  # noqa: E402

SCHEMAS = {
    "base": cv.make_entity_service_schema(None),
    "brightness": cv.make_entity_service_schema({probatio.Optional("brightness"): int}),
    "option": cv.make_entity_service_schema({probatio.Required("option"): cv.string, probatio.Optional("cycle", default=True): cv.boolean}),
    "extra": cv.make_entity_service_schema({}, extra=probatio.ALLOW_EXTRA),
}

CASES = [
    [{"entity_id": "light.a"}, "base"],
    [{"entity_id": "Light.A, light.b"}, "base"],
    [{"entity_id": ["light.a", "LIGHT.B"]}, "base"],
    [{"entity_id": "all"}, "base"],
    [{"entity_id": "ALL"}, "base"],
    [{"entity_id": "none"}, "base"],
    [{"entity_id": "bad"}, "base"],
    [{"entity_id": None}, "base"],
    [{"entity_id": 5}, "base"],
    [{"device_id": "d1"}, "base"],
    [{"device_id": ["d1", "d2"]}, "base"],
    [{"device_id": "none"}, "base"],
    [{"area_id": "kitchen", "floor_id": ["f1"], "label_id": "l"}, "base"],
    [{"area_id": 3}, "base"],
    [{}, "base"],
    [{"brightness": 5}, "base"],
    [{"entity_id": "light.a", "brightness": 5}, "base"],
    [{"entity_id": "light.a", "brightness": 5}, "brightness"],
    [{"entity_id": "light.a", "brightness": "x"}, "brightness"],
    [{"brightness": 5}, "brightness"],
    [{"entity_id": "light.a", "metadata": {"x": 1}}, "base"],
    [{"entity_id": "light.a", "exclude": {"entity_id": "light.b"}}, "base"],
    [{"area_id": "a", "exclude": {"device_id": ["d"], "label_id": "l"}}, "base"],
    [{"entity_id": "light.a", "exclude": {"foo": 1}}, "base"],
    [{"exclude": {"entity_id": "light.b"}}, "base"],
    [{"entity_id": "light.a", "exclude": {"entity_id": "Light.B"}}, "base"],
    [{"entity_id": "light.a", "exclude": {"entity_id": "light.b, light.c"}}, "base"],
    [{"device_id": [1]}, "base"],
    [{"device_id": None}, "base"],
    [{"entity_id": ["light.a", None]}, "base"],
    [{"entity_id": "light.a,"}, "base"],
    [{"zzz": 1, "entity_id": "bad"}, "base"],
    [{"entity_id": "bad", "zzz": 1}, "base"],
    [{"entity_id": "bad", "area_id": 3}, "base"],
    [{"area_id": 3, "entity_id": "bad"}, "base"],
    [{"brightness": "x", "entity_id": "bad"}, "brightness"],
    [{"label_id": "l", "entity_id": "light.a", "brightness": 1}, "brightness"],
    [{"entity_id": "select.a"}, "option"],
    [{"entity_id": "select.a", "option": "x"}, "option"],
    [{"entity_id": "select.a", "option": 5, "cycle": "no"}, "option"],
    [{"entity_id": "select.a", "option": None}, "option"],
    [{"entity_id": "select.a", "zzz": [1]}, "extra"],
    [{"zzz": [1]}, "extra"],
    [{"entity_id": "light.a", "exclude": "x"}, "base"],
]


def main() -> None:
    out = []
    for data, kind in CASES:
        try:
            result = {"ok": SCHEMAS[kind](data)}
        except probatio.Invalid as err:
            result = {"error": str(err)}
        out.append({"data": data, "schema": kind, **result})
    with open(sys.argv[1], "w", encoding="utf-8") as f:
        json.dump(out, f, indent=1)
        f.write("\n")


main()
