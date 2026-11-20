"""Record config flow form schemas for hago's internal/form.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/form_cases.py <out.json>

Each named schema uses the constructs the group, template and MQTT config
flows build (cv types, In, Maybe, All with bounds, constants, selectors,
sections, secret keys, descriptions). A case records the schema as the flow
views send it (probatio.to_field_list with cv.custom_serializer), the same
after add_suggested_values_to_schema, and user inputs through the schema:
the output, or the schema_errors FlowManager._async_configure builds.
internal/form/golden_test.go builds the same schemas by name.
"""

import asyncio
import json
import math
import sys

sys.path.insert(0, ".")

import probatio  # noqa: E402

from homeassistant import data_entry_flow  # noqa: E402
from homeassistant.core import HomeAssistant  # noqa: E402
from homeassistant.helpers import config_validation as cv, selector  # noqa: E402

SCHEMAS = {
    "basic": probatio.Schema(
        {
            probatio.Required("name"): cv.string,
            probatio.Optional("enabled", default=True): cv.boolean,
            probatio.Optional("count"): probatio.All(probatio.Coerce(int), probatio.Range(min=1, max=10)),
            probatio.Optional("ratio", default=0.5): probatio.All(
                probatio.Coerce(float), probatio.Range(min=0), probatio.Clamp(min=0.1, max=1)
            ),
            probatio.Required("mode", default="a"): probatio.In(["a", "b"]),
            probatio.Optional("labelled"): probatio.In({"x": "Ex", "y": "Why"}),
            probatio.Optional("maybe"): probatio.Maybe(probatio.Coerce(int)),
            probatio.Optional("plain_str"): str,
            probatio.Optional("plain_int"): int,
            probatio.Optional("plain_bool"): bool,
            probatio.Optional("plain_float"): float,
            probatio.Optional("const"): "fixed",
            probatio.Optional("length"): probatio.All(str, probatio.Length(min=2, max=5)),
            probatio.Optional("positive"): cv.positive_int,
            probatio.Optional("host", description={"suggested_value": "localhost"}): str,
        }
    ),
    "selectors": probatio.Schema(
        {
            probatio.Required("entities"): selector.EntitySelector(
                selector.EntitySelectorConfig(domain="sensor", multiple=True)
            ),
            probatio.Optional("hide_members", default=False): selector.BooleanSelector(),
            probatio.Required("type"): selector.SelectSelector(
                selector.SelectSelectorConfig(
                    options=["min", "max", "mean"], translation_key="type", mode=selector.SelectSelectorMode.DROPDOWN
                )
            ),
            probatio.Optional("round_digits", default=2): selector.NumberSelector(
                selector.NumberSelectorConfig(min=0, max=6, mode=selector.NumberSelectorMode.BOX)
            ),
            probatio.Optional("state"): selector.TemplateSelector(),
            probatio.Optional("delay"): selector.DurationSelector(),
            probatio.Optional("device_class"): selector.DeviceClassSelector(
                selector.DeviceClassSelectorConfig(domain="sensor")
            ),
            probatio.Optional("unit"): selector.UnitOfMeasurementSelector(),
            probatio.Optional("state_class"): selector.StateClassSelector(),
            probatio.Optional("device_id"): selector.DeviceSelector(),
            probatio.Optional("press"): selector.ActionSelector(),
        }
    ),
    "sections": probatio.Schema(
        {
            probatio.Required("broker"): str,
            probatio.Optional("port", default=1883): cv.positive_int,
            probatio.Optional("username"): selector.TextSelector(),
            probatio.Required(probatio.Secret("password")): selector.TextSelector(
                selector.TextSelectorConfig(type=selector.TextSelectorType.PASSWORD)
            ),
            probatio.Optional("advanced"): data_entry_flow.section(
                probatio.Schema(
                    {
                        probatio.Optional("keepalive", default=60): probatio.All(
                            probatio.Coerce(int), probatio.Range(min=15)
                        ),
                        probatio.Optional(probatio.Secret("client_key")): selector.FileSelector(
                            selector.FileSelectorConfig(accept=".key,application/pkcs8")
                        ),
                    }
                ),
                {"collapsed": True},
            ),
            probatio.Required("other"): data_entry_flow.section(
                probatio.Schema({probatio.Optional("discovery", default=True): cv.boolean}),
            ),
        }
    ),
    "empty": probatio.Schema({}),
}

SUGGESTED = {
    "basic": [{"name": "Kitchen", "count": 3, "unknown": 1, "host": "h"}, None, {}],
    "selectors": [{"entities": ["sensor.a"], "state": "{{ 1 }}"}],
    "sections": [
        {"broker": "mqtt.local", "password": "pw", "advanced": {"keepalive": 30}, "other": {}},
        {"advanced": None},
    ],
}

INPUTS = {
    "basic": [
        {"name": "n"},
        {"name": "n", "count": "4", "ratio": 2, "maybe": None, "labelled": "y", "const": "fixed"},
        {"name": 5},
        {},
        {"name": "n", "extra": 1},
        {"name": "n", "count": 0, "mode": "c", "plain_int": "1", "length": "x", "positive": -1},
        {"name": "n", "const": "other", "maybe": "x", "plain_bool": 1, "plain_float": 1},
    ],
    "selectors": [
        {"entities": ["sensor.a", "sensor.b"], "type": "min"},
        {"entities": "sensor.a", "type": "median"},
        {"entities": ["light.a"], "type": "max", "round_digits": 9, "state": "{{ x "},
        {"entities": [], "type": "mean", "delay": {"seconds": 5}, "device_class": "temperature",
         "unit": "°C", "state_class": "measurement", "device_id": "abc", "press": [{"action": "x.y"}]},
        {"entities": [], "type": "mean", "delay": {}, "device_class": "nope", "state_class": "x"},
    ],
    "sections": [
        {"broker": "b", "password": "p", "other": {}},
        {"broker": "b", "password": "p", "advanced": {"keepalive": 5}, "other": {"discovery": "no"}},
        {"broker": "b", "password": "p", "advanced": {"client_key": "nope"}, "other": {"x": 1}},
        {"broker": "b", "password": "p"},
        {"password": 1, "other": {}},
    ],
    "empty": [{}, {"a": 1}],
}


def jsonable(v):
    """Return v as plain JSON (tuples as lists, non-finite floats as strings)."""
    if isinstance(v, dict):
        return {str(k): jsonable(x) for k, x in v.items()}
    if isinstance(v, (list, tuple)):
        return [jsonable(x) for x in v]
    if isinstance(v, float) and not math.isfinite(v):
        return repr(v)
    if v is None or isinstance(v, (bool, int, float, str)):
        return v
    return {"$repr": repr(v)}


def serialize(schema):
    return jsonable(probatio.to_field_list(schema, custom_serializer=cv.custom_serializer))


def configure(schema, user_input):
    """FlowManager._async_configure's validation of user_input."""
    try:
        return {"ok": jsonable(schema(user_input))}
    except probatio.Invalid as ex:
        raised = ex.errors if isinstance(ex, probatio.MultipleInvalid) else [ex]
        schema_errors = {}
        for error in raised:
            try:
                data_entry_flow._map_error_to_schema_errors(schema_errors, error, schema)
            except ValueError:
                schema_errors.setdefault("base", []).append(str(error))
        return {"error": str(ex), "schema_errors": jsonable(schema_errors)}


async def main() -> None:
    # cv.template needs an instance; templates are only compiled.
    cv._hass.hass = HomeAssistant(".")
    flow = data_entry_flow.FlowHandler()
    cases = []
    for name, schema in SCHEMAS.items():
        case = {"schema": name, "serialized": serialize(schema)}
        case["suggested"] = [
            {"values": s, "serialized": serialize(flow.add_suggested_values_to_schema(schema, s))}
            for s in SUGGESTED.get(name, [])
        ]
        case["inputs"] = [{"input": i, **configure(schema, i)} for i in INPUTS[name]]
        cases.append(case)
    with open(sys.argv[1], "w") as f:
        json.dump(cases, f, indent=1, ensure_ascii=False)
        f.write("\n")


asyncio.run(main())
