"""Record helpers/selector results for hago's internal/selector.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/selector_cases.py <out.json>

HA's own tests/helpers/test_selector.py cases are replayed without pytest:
each parametrized test of a ported selector type is called with its
parameters while `_test_selector` is replaced by a recorder. A case holds
the selector config, the normalized config (or the config error), and for
every valid and invalid selection the validated output or str() of the
error raised by probatio.Schema({"selection": selector}). Config-only tests
(`*_schema_error`, `*_validate_schema`, `*_invalid_config`) record the
config result alone.
"""

import asyncio
import json
import math
import sys

sys.path.insert(0, ".")

import probatio  # noqa: E402

from homeassistant.core import HomeAssistant  # noqa: E402
from homeassistant.helpers import config_validation as cv, selector  # noqa: E402
from tests.helpers import test_selector as ts  # noqa: E402

# Selector type -> the tests that exercise it.
TESTS = {
    "action": ["test_action_selector_schema"],
    "boolean": ["test_boolean_selector_schema"],
    "constant": ["test_constant_selector_schema", "test_constant_selector_schema_error"],
    "device": ["test_device_selector_schema", "test_device_selector_schema_error"],
    "device_class": ["test_device_class_selector_schema"],
    "duration": ["test_duration_selector_schema", "test_duration_selector_invalid_config"],
    "entity": ["test_entity_selector_schema", "test_entity_selector_schema_error"],
    "file": ["test_file_selector_schema"],
    "number": ["test_number_selector_schema", "test_number_selector_schema_error"],
    "select": ["test_select_selector_schema", "test_select_selector_schema_error"],
    "state_class": ["test_state_class_selector_schema", "test_state_class_selector_validate_schema"],
    "template": ["test_template_selector_schema"],
    "text": ["test_text_selector_schema"],
    "unit_of_measurement": ["test_uom_selector_schema", "test_uom_selector_validate_schema"],
}


def jsonable(v):
    """Return v as plain JSON (tuples as lists, non-finite floats as strings)."""
    if isinstance(v, dict):
        return {str(k): jsonable(x) for k, x in v.items()}
    if isinstance(v, (list, tuple, set, frozenset)):
        return [jsonable(x) for x in v]
    if isinstance(v, float) and not math.isfinite(v):
        return repr(v)
    if v is None or isinstance(v, (bool, int, float, str)):
        return v
    return {"$repr": repr(v)}


def config_result(typ, config):
    try:
        out = selector.validate_selector({typ: config})
    except (probatio.Invalid, ValueError, KeyError, TypeError) as err:
        return {"config_error": str(err)}
    return {"serialized": jsonable(selector.selector({typ: config}).serialize()), "normalized": jsonable(out)}


def selection(sel, value):
    try:
        out = probatio.Schema({"selection": sel})({"selection": value})
    except probatio.Invalid as err:
        return {"value": jsonable(value), "error": str(err)}
    return {"value": jsonable(value), "ok": jsonable(out["selection"])}


CASES = []
CURRENT = []


def record(selector_type, schema, valid_selections, invalid_selections, converter=None):
    case = {"test": CURRENT[0], "type": selector_type, "config": jsonable(schema)}
    case.update(config_result(selector_type, schema))
    sel = selector.selector({selector_type: schema})
    case["valid"] = [selection(sel, v) for v in valid_selections]
    case["invalid"] = [selection(sel, v) for v in invalid_selections]
    CASES.append(case)


ts._test_selector = record


def params(fn):
    """Yield the keyword arguments of every parametrization of fn."""
    marks = [m for m in getattr(fn, "pytestmark", []) if m.name == "parametrize"]
    if not marks:
        yield {}
        return
    names, values = marks[0].args[0], marks[0].args[1]
    if isinstance(names, str):
        names = [n.strip() for n in names.split(",")]
    for v in values:
        if type(v).__name__ == "ParameterSet":  # pytest.param
            v = v.values
        if len(names) == 1:
            v = (v,) if not isinstance(v, tuple) or len(v) != 1 else v
        yield dict(zip(names, v))


async def main() -> None:
    # cv.template needs an instance; templates are only compiled.
    cv._hass.hass = HomeAssistant(".")
    for typ, tests in TESTS.items():
        for name in tests:
            fn = getattr(ts, name)
            for kw in params(fn):
                CURRENT[:] = [name]
                if name.endswith("_selector_schema"):
                    fn(**kw)
                    continue
                # Config-only tests: the config passes or raises.
                case = {"test": name, "type": typ, "config": jsonable(kw["schema"])}
                case.update(config_result(typ, kw["schema"]))
                CASES.append(case)
    with open(sys.argv[1], "w") as f:
        json.dump(CASES, f, indent=1, ensure_ascii=False)
        f.write("\n")
    print(len(CASES), "cases", file=sys.stderr)


asyncio.run(main())
