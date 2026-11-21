"""Record sensor platform goldens: python tools/golden/platform_sensor.py <out.json>.

Extends platform_common's driver (run_ext, also used by platform_number.py):

* values {"__dt": iso}, {"__date": iso} and {"__dec": str} in specs and
  steps become datetime, date and Decimal; valid device and state class
  strings become the enum members, as integrations use them;
* a scenario may set "units" (the unit system key) and pre-register
  entities: "registry": [{"unique_id", "object_id", "unit_of_measurement",
  "options": {domain: {...}}}];
* extra steps: {"options": [index, domain, options]} updates the entity's
  registry options, {"unit_system": key} switches the unit system and
  calls sensor.async_update_suggested_units;
* every step records the registry entries (unit and options) of the
  domain's entities and the WARNING+ records of the domain's logger;
* cls may map names to classes, picked by an entity's "class";
* "states": [[entity_id, state, attrs]] are set before the entities are
  added, and the states of the scenario's "seed_domains" are then recorded
  (for the replay to set); steps {"state": [entity_id, state, attrs]} and
  {"remove": entity_id} set and remove a state;
* with "issues", every step records the domain's repair issues.
"""

import asyncio
from datetime import date, datetime
from decimal import Decimal
import json
import logging
import sys
import tempfile
from typing import Any

from platform_common import jsonable, make_entity, snapshot
from pytest_homeassistant.common import async_test_home_assistant

from homeassistant.components import sensor
from homeassistant.components.sensor import (
    SensorDeviceClass,
    SensorEntity,
    SensorEntityDescription,
    SensorStateClass,
)
from homeassistant.const import EntityCategory
from homeassistant.helpers import entity_registry as er, frame, issue_registry as ir
from homeassistant.setup import async_setup_component
from homeassistant.util.enum import try_parse_enum
from homeassistant.util.unit_system import get_unit_system


def decode(v: Any) -> Any:
    """Decode tagged values."""
    if isinstance(v, dict):
        if "__dt" in v:
            return datetime.fromisoformat(v["__dt"])
        if "__date" in v:
            return date.fromisoformat(v["__date"])
        if "__dec" in v:
            return Decimal(v["__dec"])
        return {k: decode(x) for k, x in v.items()}
    if isinstance(v, list):
        return [decode(x) for x in v]
    return v


def out_value(v: Any) -> Any:
    """Make recorded values JSON-able."""
    if isinstance(v, datetime):
        return {"__dt": v.isoformat()}
    if isinstance(v, date):
        return {"__date": v.isoformat()}
    if isinstance(v, Decimal):
        return {"__dec": str(v)}
    if isinstance(v, dict):
        return {str(k): out_value(x) for k, x in v.items()}
    if isinstance(v, (list, tuple)):
        return [out_value(x) for x in v]
    return jsonable(v)


class Capture(logging.Handler):
    """Collect log records."""

    def __init__(self) -> None:
        super().__init__(logging.WARNING)
        self.records: list = []

    def emit(self, record: logging.LogRecord) -> None:
        self.records.append([record.levelname, record.getMessage()])


def enums_for(domain: str) -> dict:
    if domain == "sensor":
        return {"device_class": SensorDeviceClass, "state_class": SensorStateClass, "entity_category": EntityCategory}
    from homeassistant.components.number import NumberDeviceClass, NumberMode

    return {"device_class": NumberDeviceClass, "mode": NumberMode, "entity_category": EntityCategory}


def convert(domain: str, values: dict) -> dict:
    out = {}
    for k, v in values.items():
        v = decode(v)
        enum = enums_for(domain).get(k)
        if enum is not None and isinstance(v, str) and (m := try_parse_enum(enum, v)):
            v = m
        out[k] = v
    return out


def issues_snapshot(hass, domain: str) -> dict:
    """The domain's active issues; registry ids in issue ids become {entity_id}."""
    ids = {e.id: e.entity_id for e in er.async_get(hass).entities.values()}

    def issue_id(i: str) -> str:
        for rid, eid in ids.items():
            i = i.replace(rid, "{" + eid + "}")
        return i

    out = {
        issue_id(i.issue_id): {
            "translation_key": i.translation_key,
            "translation_placeholders": i.translation_placeholders,
            "severity": str(i.severity),
            "is_fixable": i.is_fixable,
        }
        for (d, _), i in ir.async_get(hass).issues.items()
        if d == domain and i.active
    }
    return dict(sorted(out.items()))


def registry_snapshot(hass, domain: str) -> dict:
    reg = er.async_get(hass)
    return {
        e.entity_id: {"unit_of_measurement": e.unit_of_measurement, "options": out_value(dict(e.options))}
        for e in sorted(reg.entities.values(), key=lambda e: e.entity_id)
        if e.domain == domain
    }


async def run_scenario(domain, cls, desc_cls, scenario) -> dict:
    with tempfile.TemporaryDirectory() as cfg:
        async with async_test_home_assistant(config_dir=cfg) as hass:
            frame.async_setup(hass)
            if "units" in scenario:
                hass.config.units = get_unit_system(scenario["units"])
            assert await async_setup_component(hass, domain, {})
            await hass.async_block_till_done()
            reg = er.async_get(hass)
            for r in scenario.get("registry", []):
                entry = reg.async_get_or_create(
                    domain,
                    domain,
                    r["unique_id"],
                    suggested_object_id=r.get("object_id"),
                    unit_of_measurement=r.get("unit_of_measurement"),
                )
                for d, o in r.get("options", {}).items():
                    reg.async_update_entity_options(entry.entity_id, d, o)
            for eid, st, attrs in scenario.get("states", []):
                hass.states.async_set(eid, st, attrs)
            await hass.async_block_till_done()
            seed = {}
            for d in scenario.get("seed_domains", []):
                seed |= snapshot(hass, d)
            capture = Capture()
            logger = logging.getLogger(f"homeassistant.components.{domain}")
            logger.addHandler(capture)
            component = hass.data[domain]
            calls: list = []
            entities = []
            for i, spec in enumerate(scenario["entities"]):
                s = dict(spec)
                s["attrs"] = convert(domain, spec.get("attrs", {}))
                c = cls[spec["class"]] if isinstance(cls, dict) else cls
                ent = make_entity(c, desc_cls, {k: v for k, v in s.items() if k != "description"}, i, calls)
                if "description" in spec:
                    ent.entity_description = desc_cls(**convert(domain, spec["description"]))
                entities.append(ent)
            await component.async_add_entities(entities)
            await hass.async_block_till_done()
            steps = [
                {
                    "step": None,
                    "calls": [],
                    "states": snapshot(hass, domain),
                    "registry": registry_snapshot(hass, domain),
                    "logs": list(capture.records),
                }
            ]
            if scenario.get("issues"):
                steps[0]["issues"] = issues_snapshot(hass, domain)
            for step in scenario.get("steps", []):
                del calls[:]
                del capture.records[:]
                rec: dict[str, Any] = {"step": step}
                try:
                    if "set" in step:
                        idx, values = step["set"]
                        for k, v in convert(domain, values).items():
                            setattr(entities[idx], "_attr_" + k, v)
                        entities[idx].async_write_ha_state()
                    elif "write" in step:
                        entities[step["write"]].async_write_ha_state()
                    elif "options" in step:
                        idx, d, o = step["options"]
                        reg.async_update_entity_options(entities[idx].entity_id, d, o)
                    elif "unit_system" in step:
                        hass.config.units = get_unit_system(step["unit_system"])
                        sensor.async_update_suggested_units(hass)
                    elif "state" in step:
                        eid, st, attrs = step["state"]
                        hass.states.async_set(eid, st, attrs)
                    elif "remove" in step:
                        hass.states.async_remove(step["remove"])
                    elif "call" in step:
                        dom, service, data, *rest = step["call"]
                        await hass.services.async_call(dom, service, data, blocking=True)
                except Exception as err:  # noqa: BLE001
                    rec["error"] = f"{type(err).__name__}: {err}"
                    if getattr(err, "translation_domain", None) and err.translation_key:
                        rec["translation"] = [
                            err.translation_domain,
                            err.translation_key,
                            jsonable(err.translation_placeholders),
                        ]
                await hass.async_block_till_done()
                rec["calls"] = list(calls)
                rec["states"] = snapshot(hass, domain)
                rec["registry"] = registry_snapshot(hass, domain)
                rec["logs"] = list(capture.records)
                if scenario.get("issues"):
                    rec["issues"] = issues_snapshot(hass, domain)
                steps.append(rec)
            logger.removeHandler(capture)
            await hass.async_stop(force=True)
            out = {
                "name": scenario["name"],
                "units": scenario.get("units"),
                "registry": scenario.get("registry", []),
                "entities": scenario["entities"],
                "steps": steps,
            }
            if seed:
                out["seed"] = seed
            return out


def run_ext(domain: str, cls, scenarios: list, desc_cls, extra=None) -> None:
    """Record the scenarios (and extra data) to sys.argv[1]."""

    async def main():
        out = {"scenarios": [await run_scenario(domain, cls, desc_cls, s) for s in scenarios]}
        if extra:
            out |= extra()
        with open(sys.argv[1], "w") as f:
            json.dump(out, f, indent=1, ensure_ascii=False)
            f.write("\n")

    asyncio.run(main())


# Scenarios.

DT = {"__dt": "2026-06-15T10:30:15.123456+02:00"}
NAIVE = {"__dt": "2026-06-15T10:30:15"}
DAY = {"__date": "2026-06-15"}


def numeric_device_class_entities():
    """One sensor per numeric device class, in its first unit."""
    ents = []
    for dc in SensorDeviceClass:
        if dc in sensor.NON_NUMERIC_DEVICE_CLASSES:
            continue
        units = sensor.DEVICE_CLASS_UNITS.get(dc, {None})
        unit = sorted(units, key=lambda u: (u is None, str(u)))[0]
        ents.append(
            {"name": f"S {dc.value}", "attrs": {"device_class": dc.value, "native_unit_of_measurement": unit, "native_value": 12.5}}
        )
    return ents


def converted_entities():
    """Sensors with a unit converter, suggesting each valid unit."""
    ents = []
    for dc, conv in sensor.UNIT_CONVERTERS.items():
        valid = sorted(u for u in conv.VALID_UNITS if u is not None)
        native = valid[0]
        for target in valid[1:4]:
            ents.append(
                {
                    "name": f"C {dc} {target}",
                    "attrs": {
                        "device_class": dc,
                        "native_unit_of_measurement": native,
                        "suggested_unit_of_measurement": target,
                        "native_value": 3.75,
                    },
                }
            )
    return ents


SCENARIOS = [
    {
        "name": "plain values",
        "entities": [
            {"name": "Text", "attrs": {"native_value": "hello"}},
            {"name": "Int", "attrs": {"native_value": 5}},
            {"name": "Float", "attrs": {"native_value": 1.1}},
            {"name": "Long float", "attrs": {"native_value": 0.1 + 0.2}},
            {"name": "None"},
            {"name": "Bool", "attrs": {"native_value": True}},
            {"name": "Custom dc", "attrs": {"device_class": "my_class", "native_value": "x"}},
            {"name": "Unit", "attrs": {"native_unit_of_measurement": "apples", "native_value": "12"}},
            {"name": "Precision", "attrs": {"suggested_display_precision": 2, "native_value": "1e3"}},
            {"name": "Decimal", "attrs": {"native_unit_of_measurement": "W", "native_value": {"__dec": "1.50"}}},
            {"name": "Unavailable", "attrs": {"native_value": 1, "available": False}},
            {"description": {"key": "k", "device_class": "power", "native_unit_of_measurement": "kW", "state_class": "measurement", "suggested_display_precision": 1}, "attrs": {"native_value": 3}},
            {"name": "Attr over desc", "description": {"key": "k", "native_unit_of_measurement": "kW", "state_class": "total"}, "attrs": {"native_unit_of_measurement": "W", "state_class": None, "native_value": 2}},
        ],
        "steps": [
            {"set": [0, {"native_value": None}]},
            {"set": [1, {"native_value": "7"}]},
            {"set": [7, {"native_value": " 1_000 "}]},
            {"set": [7, {"native_value": "1E5"}]},
            {"set": [7, {"native_value": "nan"}]},
            {"set": [7, {"native_value": "inf"}]},
            {"set": [7, {"native_value": "abc"}]},
            {"set": [7, {"native_value": [1, 2]}]},
            {"set": [7, {"native_value": 1e300}]},
            {"set": [8, {"native_value": DAY}]},
            {"set": [9, {"native_value": {"__dec": "NaN"}}]},
            {"set": [2, {"native_value": 2.5, "state_class": "measurement"}]},
            {"set": [10, {"available": True}]},
        ],
    },
    {
        "name": "numeric device classes",
        "entities": numeric_device_class_entities(),
    },
    {
        "name": "suggested unit conversion",
        "entities": converted_entities(),
    },
    {
        "name": "temperature",
        "entities": [
            {"name": "C", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°C", "native_value": 21.5}},
            {"name": "F", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°F", "native_value": 70}},
            {"name": "K", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "K", "native_value": 300}},
            {"name": "F to K", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°F", "suggested_unit_of_measurement": "K", "native_value": 70}},
            {"name": "No dc", "attrs": {"native_unit_of_measurement": "°F", "native_value": 70}},
            {"name": "Bad suggested", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°C", "suggested_unit_of_measurement": "W", "native_value": 1}},
        ],
        "steps": [
            {"set": [0, {"native_value": -40}]},
            {"set": [1, {"native_value": "98.6"}]},
        ],
    },
    {
        "name": "us customary",
        "units": "us_customary",
        "entities": [
            {"name": "C", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°C", "native_value": 21.5}},
            {"name": "Dist", "attrs": {"device_class": "distance", "native_unit_of_measurement": "km", "native_value": 10}},
            {"name": "Dist id", "unique_id": "d1", "attrs": {"device_class": "distance", "native_unit_of_measurement": "km", "native_value": 10}},
            {"name": "Pres id", "unique_id": "p1", "attrs": {"device_class": "pressure", "native_unit_of_measurement": "hPa", "native_value": 1013.25}},
            {"name": "Wind id", "unique_id": "w1", "attrs": {"device_class": "wind_speed", "native_unit_of_measurement": "m/s", "native_value": 14}},
        ],
    },
    {
        "name": "non numeric device classes",
        "entities": [
            {"name": "Ts", "attrs": {"device_class": "timestamp", "native_value": DT}},
            {"name": "Ts naive", "attrs": {"device_class": "timestamp", "native_value": NAIVE}},
            {"name": "Ts str", "attrs": {"device_class": "timestamp", "native_value": "2026-06-15"}},
            {"name": "Date", "attrs": {"device_class": "date", "native_value": DAY}},
            {"name": "Date dt", "attrs": {"device_class": "date", "native_value": DT}},
            {"name": "Date int", "attrs": {"device_class": "date", "native_value": 5}},
            {"name": "Date unit", "attrs": {"device_class": "date", "native_unit_of_measurement": "d", "native_value": DAY}},
            {"name": "Uptime", "attrs": {"device_class": "uptime", "native_value": DT}},
            {"name": "Enum", "attrs": {"device_class": "enum", "options": ["a", "b"], "native_value": "a"}},
            {"name": "Enum bad", "attrs": {"device_class": "enum", "options": ["a", "b"], "native_value": "c"}},
            {"name": "Options no dc", "attrs": {"options": ["a"], "native_value": "a"}},
            {"name": "Options power", "attrs": {"device_class": "power", "options": ["a"], "native_value": "a"}},
            {"name": "Enum no options", "attrs": {"device_class": "enum", "native_value": "zzz"}},
            {"name": "Ts date", "attrs": {"device_class": "timestamp", "native_value": DAY}},
        ],
        "steps": [
            {"set": [7, {"native_value": {"__dt": "2026-06-15T08:30:45+00:00"}}]},
            {"set": [7, {"native_value": {"__dt": "2026-06-15T08:31:40+00:00"}}]},
            {"set": [7, {"native_value": None}]},
            {"set": [7, {"native_value": {"__dt": "2026-06-15T08:31:50+00:00"}}]},
            {"set": [0, {"native_value": {"__dt": "2026-06-15T23:59:59.999999-05:00"}}]},
            {"set": [8, {"native_value": "b"}]},
            {"set": [8, {"native_value": "x"}]},
        ],
    },
    {
        "name": "state class and last reset",
        "entities": [
            {"name": "Total", "attrs": {"state_class": "total", "native_unit_of_measurement": "kWh", "device_class": "energy", "native_value": 1, "last_reset": DT}},
            {"name": "Meas reset", "attrs": {"state_class": "measurement", "native_value": 1, "last_reset": DT}},
            {"name": "Bad sc", "attrs": {"state_class": "total_increasing", "device_class": "temperature", "native_unit_of_measurement": "°C", "native_value": 1}},
            {"name": "Bad sc date", "attrs": {"state_class": "measurement", "device_class": "date", "native_value": DAY}},
            {"name": "Angle", "attrs": {"state_class": "measurement_angle", "native_unit_of_measurement": "°", "native_value": 90}},
            {"name": "Angle bad", "attrs": {"state_class": "measurement_angle", "native_unit_of_measurement": "rad", "native_value": 1}},
            {"name": "Bad unit", "attrs": {"device_class": "power", "native_unit_of_measurement": "W/h", "native_value": 1}},
            {"name": "No unit", "attrs": {"device_class": "power", "native_value": 1}},
            {"name": "Ambiguous", "attrs": {"device_class": "voltage", "native_unit_of_measurement": "µV", "native_value": 1, "suggested_unit_of_measurement": "mV"}},
            {"name": "Inverse", "attrs": {"device_class": "energy_distance", "native_unit_of_measurement": "kWh/100km", "suggested_unit_of_measurement": "km/kWh", "native_value": 0}},
            {"name": "Inverse 2", "attrs": {"device_class": "energy_distance", "native_unit_of_measurement": "kWh/100km", "suggested_unit_of_measurement": "mi/kWh", "native_value": 16}},
        ],
        "steps": [
            {"set": [0, {"state_class": "total_increasing"}]},
            {"set": [0, {"state_class": "total", "last_reset": None}]},
            {"write": 2},
            {"set": [6, {"native_value": 2}]},
        ],
    },
    {
        "name": "registry options",
        "entities": [
            {"name": "Energy", "unique_id": "e1", "attrs": {"device_class": "energy", "native_unit_of_measurement": "Wh", "native_value": 1234.5678}},
            {"name": "Power prec", "unique_id": "p1", "attrs": {"device_class": "power", "native_unit_of_measurement": "W", "suggested_display_precision": 2, "native_value": 1500.123}},
            {"name": "Temp", "unique_id": "t1", "attrs": {"device_class": "temperature", "native_unit_of_measurement": "°C", "native_value": 20.25}},
            {"name": "Sugg", "unique_id": "s1", "attrs": {"device_class": "distance", "native_unit_of_measurement": "m", "suggested_unit_of_measurement": "km", "native_value": 1500}},
            {"name": "No dc", "unique_id": "n1", "attrs": {"native_unit_of_measurement": "W", "native_value": 1}},
            {"name": "Data", "unique_id": "d1", "attrs": {"device_class": "data_size", "native_unit_of_measurement": "B", "native_value": 123456789}},
            {"name": "Config cat", "unique_id": "c1", "attrs": {"entity_category": "config", "native_value": 1}},
            {"name": "Bad sugg", "unique_id": "b1", "attrs": {"device_class": "power", "native_unit_of_measurement": "W", "suggested_unit_of_measurement": "km", "native_value": 1}},
            {"name": "Weight", "unique_id": "m1", "attrs": {"device_class": "weight", "native_unit_of_measurement": "g", "native_value": 1}},
        ],
        "steps": [
            {"options": [0, "sensor", {"unit_of_measurement": "kWh"}]},
            {"options": [0, "sensor", {"unit_of_measurement": "MWh", "display_precision": 4}]},
            {"options": [0, "sensor", {"unit_of_measurement": "bogus"}]},
            {"options": [0, "sensor", None]},
            {"options": [1, "sensor", {"unit_of_measurement": "kW"}]},
            {"options": [2, "sensor", {"unit_of_measurement": "°F"}]},
            {"options": [2, "sensor", {"unit_of_measurement": "K"}]},
            {"options": [3, "sensor", {"unit_of_measurement": "mi"}]},
            {"options": [3, "sensor.private", None]},
            {"options": [3, "sensor", None]},
            {"options": [4, "sensor", {"unit_of_measurement": "kW"}]},
            {"options": [5, "sensor", {"unit_of_measurement": "MiB"}]},
            {"options": [8, "sensor", {"unit_of_measurement": "oz"}]},
            {"set": [0, {"native_value": 99}]},
            {"unit_system": "us_customary"},
            {"unit_system": "metric"},
        ],
    },
    {
        "name": "registered before add",
        "registry": [
            {"unique_id": "e1", "object_id": "energy", "unit_of_measurement": "kWh"},
            {"unique_id": "e2", "object_id": "energy_2", "unit_of_measurement": "kWh", "options": {"sensor": {"unit_of_measurement": "MWh"}}},
            {"unique_id": "e3", "object_id": "energy_3", "unit_of_measurement": "bogus"},
            {"unique_id": "e4", "object_id": "energy_4", "unit_of_measurement": "kWh", "options": {"sensor.private": {"suggested_unit_of_measurement": "GWh", "refresh_initial_entity_options": True}}},
            {"unique_id": "e5", "object_id": "energy_5", "unit_of_measurement": "Wh"},
        ],
        "entities": [
            {"name": "Energy", "unique_id": "e1", "attrs": {"device_class": "energy", "native_unit_of_measurement": "Wh", "native_value": 1500}},
            {"name": "Energy 2", "unique_id": "e2", "attrs": {"device_class": "energy", "native_unit_of_measurement": "Wh", "native_value": 1500}},
            {"name": "Energy 3", "unique_id": "e3", "attrs": {"device_class": "energy", "native_unit_of_measurement": "Wh", "native_value": 1500}},
            {"name": "Energy 4", "unique_id": "e4", "attrs": {"device_class": "energy", "native_unit_of_measurement": "Wh", "native_value": 1500}},
            {"name": "Energy 5", "unique_id": "e5", "attrs": {"device_class": "energy", "native_unit_of_measurement": "Wh", "native_value": 1500}},
        ],
    },
]


def stored_data_cases():
    """SensorExtraStoredData as_dict / from_dict."""
    values = [
        None, 5, 1.5, "abc", True,
        datetime.fromisoformat("2026-06-15T10:30:15.5+02:00"),
        datetime.fromisoformat("2026-06-15T10:30:15"),
        date(2026, 6, 15), Decimal("1.50"),
    ]
    as_dict = [
        out_value(sensor.SensorExtraStoredData(v, u).as_dict())
        for v in values
        for u in (None, "W")
    ]
    dicts = [
        {},
        {"native_value": 1},
        {"native_value": 1, "native_unit_of_measurement": "W"},
        {"native_value": "x", "native_unit_of_measurement": None},
        {"native_value": [1], "native_unit_of_measurement": None},
        {"native_value": {"a": 1}, "native_unit_of_measurement": None},
        {"native_value": {"__type": "other", "x": 1}, "native_unit_of_measurement": None},
        {"native_value": {"__type": "<class 'datetime.datetime'>", "isoformat": "2026-06-15T10:30:15+02:00"}, "native_unit_of_measurement": None},
        {"native_value": {"__type": "<class 'datetime.datetime'>", "isoformat": "2026-06-15 10:30"}, "native_unit_of_measurement": None},
        {"native_value": {"__type": "<class 'datetime.datetime'>", "isoformat": "garbage"}, "native_unit_of_measurement": None},
        {"native_value": {"__type": "<class 'datetime.datetime'>"}, "native_unit_of_measurement": None},
        {"native_value": {"__type": "<class 'datetime.date'>", "isoformat": "2026-06-15"}, "native_unit_of_measurement": "d"},
        {"native_value": {"__type": "<class 'datetime.date'>", "isoformat": "2026-13-15"}, "native_unit_of_measurement": "d"},
        {"native_value": {"__type": "<class 'decimal.Decimal'>", "decimal_str": "12.340"}, "native_unit_of_measurement": "W"},
        {"native_value": {"__type": "<class 'decimal.Decimal'>", "decimal_str": "abc"}, "native_unit_of_measurement": "W"},
        {"native_value": {"__type": "<class 'decimal.Decimal'>"}, "native_unit_of_measurement": "W"},
    ]
    from_dict = []
    for d in dicts:
        r = sensor.SensorExtraStoredData.from_dict(d)
        from_dict.append([d, None if r is None else out_value([r.native_value, r.native_unit_of_measurement])])
    return {"as_dict": as_dict, "from_dict": from_dict}


def rounded_cases():
    """The formatting of async_rounded_state."""
    out = []
    for value in ["1.2345", "-0.0001", "abc", "1e3", "nan", "-inf", "12", "0.5", "1.005", "-0"]:
        for precision in (0, 1, 2, 4):
            try:
                r = f"{float(value):z.{precision}f}"
            except ValueError:
                r = value
            out.append([value, precision, r])
    return out


def parse_cases():
    """sensor.helpers.async_parse_date_datetime."""
    from homeassistant.components.sensor.helpers import async_parse_date_datetime

    capture = Capture()
    logger = logging.getLogger("homeassistant.components.sensor.helpers")
    logger.addHandler(capture)
    out = []
    for dc in ("timestamp", "uptime", "date", None):
        for value in [
            "2026-06-15T10:30:15+02:00", "2026-06-15 10:30:15Z", "2026-06-15T10:30",
            "2026-06-15", "20260615", "garbage", "2026-02-30",
        ]:
            del capture.records[:]
            r = async_parse_date_datetime(value, "sensor.x", dc)
            out.append([dc, value, out_value(r), list(capture.records)])
    logger.removeHandler(capture)
    return out


def extra():
    return {"stored_data": stored_data_cases(), "rounded": rounded_cases(), "parse": parse_cases()}


if __name__ == "__main__":
    run_ext("sensor", SensorEntity, SCENARIOS, SensorEntityDescription, extra)
