"""Record probatio / config_validation results for hago's internal/schema.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/schema_cases.py <out.json>

Each case is [schema name, value]. The output holds the validated value
(tuples as lists) or str() of the error and its path. The schemas are the
validators the stage-1 base platforms use; internal/schema/golden_test.go
builds the same schemas by name.
"""

import json
import sys

sys.path.insert(0, ".")

import probatio  # noqa: E402

from homeassistant.components.light.const import (  # noqa: E402
    LIGHT_TURN_OFF_SCHEMA,
    LIGHT_TURN_ON_SCHEMA,
)
from homeassistant.helpers import config_validation as cv  # noqa: E402

SCHEMAS = {
    "string": cv.string,
    "boolean": cv.boolean,
    "byte": cv.byte,
    "small_float": cv.small_float,
    "positive_int": cv.positive_int,
    "positive_float": cv.positive_float,
    "bool": probatio.Schema(bool),
    "str": probatio.Schema(str),
    "int": probatio.Schema(int),
    "float": probatio.Schema(float),
    "coerce_float": probatio.Coerce(float),
    "coerce_int": probatio.Coerce(int),
    "coerce_str": probatio.Coerce(str),
    "coerce_tuple": probatio.Coerce(tuple),
    "range": probatio.Range(min=0, max=360),
    "range_excl": probatio.Range(min=0, max=10, min_included=False, max_included=False),
    "clamp": probatio.All(probatio.Coerce(int), probatio.Clamp(min=0, max=255)),
    "percentage": probatio.All(probatio.Coerce(float), probatio.Percentage()),
    "in": probatio.In(["short", "long"]),
    "lower_in": probatio.All(probatio.Lower, probatio.In(["a", "b"])),
    "any_true": probatio.Any(True, probatio.All(probatio.Coerce(int), probatio.Clamp(min=0, max=255))),
    "any_float": probatio.Any(probatio.Coerce(float)),
    "exact": probatio.All(probatio.Coerce(tuple), probatio.ExactSequence((cv.byte,) * 3)),
    "exact_hs": probatio.All(
        probatio.Coerce(tuple),
        probatio.ExactSequence(
            (
                probatio.All(probatio.Coerce(float), probatio.Range(min=0, max=360)),
                probatio.All(probatio.Coerce(float), probatio.Percentage()),
            )
        ),
    ),
    "ensure_list_nonempty": probatio.All(probatio.EnsureList(), probatio.NonEmpty(), [str]),
    "list_str": probatio.Schema([str]),
    "dict": probatio.Schema(
        {
            probatio.Required("a"): int,
            probatio.Optional("b", default=True): bool,
            probatio.Optional("c"): cv.string,
        }
    ),
    "dict_extra": probatio.Schema({probatio.Required("a"): int}, extra=probatio.ALLOW_EXTRA),
    "dict_remove": probatio.Schema({probatio.Required("a"): int}, extra=probatio.REMOVE_EXTRA),
    "exclusive": probatio.Schema(
        {
            probatio.Exclusive("x", "g"): int,
            probatio.Exclusive("y", "g"): int,
            probatio.Optional("z"): int,
        }
    ),
    "inclusive": probatio.Schema(
        {probatio.Inclusive("lat", "loc"): float, probatio.Inclusive("lon", "loc"): float}
    ),
    "at_least_one": probatio.All(
        {probatio.Optional("x"): int, probatio.Optional("y"): int},
        cv.has_at_least_one_key("x", "y"),
    ),
    "light_turn_on": cv.make_entity_service_schema(LIGHT_TURN_ON_SCHEMA),
    "light_turn_off": cv.make_entity_service_schema(LIGHT_TURN_OFF_SCHEMA),
    "number_set_value": cv.make_entity_service_schema(
        {probatio.Required("value"): probatio.Coerce(float)}
    ),
    "select_previous": cv.make_entity_service_schema(
        {probatio.Optional("cycle", default=True): bool}
    ),
}

SCALARS = [None, True, False, 0, 1, -1, 2, 255, 256, 1.5, -0.5, 360.5, 100.0, "", "x", "Short", "short", "1", "1.5", " 2 ", "1e3", "nan", "inf", "on", "OFF", "yes", [1], {"a": 1}]

CASES = []
for name in [
    "string", "boolean", "byte", "small_float", "positive_int", "positive_float",
    "bool", "str", "int", "float", "coerce_float", "coerce_int", "coerce_str",
    "range", "range_excl", "clamp", "percentage", "in", "lower_in", "any_true", "any_float",
]:
    CASES += [[name, v] for v in SCALARS]
CASES += [
    ["coerce_tuple", [1, 2]], ["coerce_tuple", "ab"], ["coerce_tuple", 5], ["coerce_tuple", {"a": 1}],
    ["exact", [1, 2, 3]], ["exact", ["1", 2.0, 255]], ["exact", [1, 2]], ["exact", [1, 2, 3, 4]],
    ["exact", [1, 300, 3]], ["exact", "abc"], ["exact", 5], ["exact", None],
    ["exact_hs", [30, 50]], ["exact_hs", [400, 50]], ["exact_hs", [30, 150]], ["exact_hs", ["x", 1]],
    ["ensure_list_nonempty", "a"], ["ensure_list_nonempty", ["a", "b"]], ["ensure_list_nonempty", []],
    ["ensure_list_nonempty", None], ["ensure_list_nonempty", [1]],
    ["list_str", ["a"]], ["list_str", ["a", 1]], ["list_str", "a"], ["list_str", []],
    ["dict", {"a": 1}], ["dict", {"a": 1, "b": False, "c": 5}], ["dict", {}], ["dict", {"a": "x"}],
    ["dict", {"z": 1, "a": 1}], ["dict", {"a": 1, "z": 1}], ["dict", {"c": None, "a": 1}],
    ["dict", {"b": 1, "a": "x"}], ["dict", None], ["dict", [1]], ["dict", {"c": [1]}],
    ["dict_extra", {"a": 1, "z": [1]}], ["dict_extra", {"z": 1}],
    ["dict_remove", {"a": 1, "z": [1]}],
    ["exclusive", {"x": 1}], ["exclusive", {"x": 1, "y": 2}], ["exclusive", {"y": 1, "z": 2, "x": 3}],
    ["exclusive", {"x": "a", "y": 2}],
    ["inclusive", {}], ["inclusive", {"lat": 1.0, "lon": 2.0}], ["inclusive", {"lat": 1.0}],
    ["at_least_one", {"x": 1}], ["at_least_one", {}], ["at_least_one", {"y": "q"}],
]
L = {"entity_id": "light.a"}
for params in [
    {}, {"brightness": 300}, {"brightness": "128"}, {"brightness": 1.7}, {"brightness": -5},
    {"brightness_pct": 50}, {"brightness_pct": 150}, {"brightness": 1, "brightness_pct": 2},
    {"brightness_step": -300}, {"brightness_step_pct": 20.5}, {"transition": 7000}, {"transition": "2"},
    {"transition": -1}, {"flash": "short"}, {"flash": "medium"}, {"effect": 5}, {"profile": "relax"},
    {"color_name": "red"}, {"color_temp_kelvin": 2700}, {"color_temp_kelvin": -1}, {"color_temp_kelvin": "3000"},
    {"hs_color": [300, 70]}, {"hs_color": [300]}, {"hs_color": "300,70"}, {"rgb_color": [255, 0, 0]},
    {"rgb_color": [255, 0, 256]}, {"rgbw_color": [1, 2, 3, 4]}, {"rgbww_color": [1, 2, 3, 4, 5]},
    {"xy_color": [0.3, 0.4]}, {"xy_color": [0.3, 1.5]}, {"white": True}, {"white": 100}, {"white": False},
    {"rgb_color": [1, 2, 3], "hs_color": [1, 2]}, {"color_name": "red", "profile": "relax"},
    {"brightness": 5, "zzz": 1},
]:
    CASES.append(["light_turn_on", {**L, **params}])
CASES += [
    ["light_turn_off", {**L, "transition": 2}], ["light_turn_off", {**L, "brightness": 2}],
    ["number_set_value", {**L, "value": "1.5"}], ["number_set_value", {**L, "value": "x"}],
    ["number_set_value", L], ["select_previous", L], ["select_previous", {**L, "cycle": "no"}],
    ["select_previous", {**L, "cycle": False}],
]


def jsonable(v):
    if isinstance(v, (tuple, list)):
        return [jsonable(x) for x in v]
    if isinstance(v, dict):
        return {str(k): jsonable(x) for k, x in v.items()}
    if isinstance(v, float) and v != v:
        return "NaN"
    if isinstance(v, float) and v in (float("inf"), float("-inf")):
        return "Infinity" if v > 0 else "-Infinity"
    return v


def main() -> None:
    out = []
    for name, value in CASES:
        try:
            result = {"ok": jsonable(SCHEMAS[name](value))}
        except probatio.Invalid as err:
            result = {"error": str(err), "path": [str(p) if not isinstance(p, int) else p for p in err.path]}
        out.append({"schema": name, "value": value, **result})
    with open(sys.argv[1], "w") as f:
        json.dump(out, f, indent=1, ensure_ascii=False)
        f.write("\n")


if __name__ == "__main__":
    main()
