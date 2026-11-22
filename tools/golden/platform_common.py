"""Shared driver for base-platform goldens (tools/golden/platform_<domain>.py).

A domain script calls ``run(domain, entity_class, scenarios)``. For every
scenario the driver sets up the real component (``async_setup_component``),
creates entities from specs and runs steps, recording after each step the
domain's states (without times and context) and the entity method calls.

Entity spec:
    {"name": "Lamp", "attrs": {"is_on": true, ...},     # _attr_<name>
     "description": {"key": "x", "device_class": ...},  # entity_description
     "methods": {"async_turn_on": {"is_on": true}},      # recorded; the dict
                                                         # is applied as
                                                         # _attr_ updates and
                                                         # the state written
     "raise": {"async_turn_off": "boom"},                # method raises
                                                         # HomeAssistantError
     "properties": {"some_prop": 1}}                     # plain attributes
                                                         # (non _attr_)

Steps:
    {"set": [index, {attr: value}]}   set _attr_s and write the state
    {"call": [domain, service, data, return_response?]}
    {"write": index}                  write the state again
    {"options": [index, domain, opts]} update the entity's registry options
                                      (the entity needs a unique_id)
    {"method": [index, name, args]}   call the entity's method and write
                                      the state

Output (one JSON file per domain): a list of scenarios, each
{"name", "entities": [...], "steps": [{"step", "error"?, "response"?,
"calls": [[entity_index, method, kwargs]], "states": {entity_id:
{"state", "attributes"}}}]}.

hago's per-domain golden test replays the same scenarios.
"""

import asyncio
from datetime import date, time
import inspect
import json
import sys
import tempfile
from typing import Any

sys.path.insert(0, ".")

from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from homeassistant.exceptions import HomeAssistantError  # noqa: E402
from homeassistant.helpers import entity_registry as er, frame  # noqa: E402
from homeassistant.helpers.entity import EntityDescription  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402


def jsonable(v: Any) -> Any:
    """Make a value JSON-able: enums to values, tuples to lists, dates and
    times to ISO strings."""
    if isinstance(v, (date, time)):
        return v.isoformat()
    if isinstance(v, dict):
        return {str(k): jsonable(x) for k, x in v.items()}
    if isinstance(v, (list, tuple, set, frozenset)):
        items = [jsonable(x) for x in v]
        return sorted(items, key=repr) if isinstance(v, (set, frozenset)) else items
    if hasattr(v, "value") and not isinstance(v, (int, float, str, bool)):
        return jsonable(v.value)
    if isinstance(v, float) and v != v:
        return "NaN"
    return v


def bound_args(cls, name: str, args: tuple, kwargs: dict) -> dict:
    """The call's arguments by name (as kwargs), however they were passed."""
    ba = inspect.signature(getattr(cls, name)).bind(None, *args, **kwargs)
    out = dict(ba.arguments)
    out.pop("self")
    out.update(out.pop("kwargs", {}))
    return out


def make_entity(cls, desc_cls, spec: dict, index: int, calls: list, bind: bool = False):
    """Build an entity of cls from a spec. With bind, calls are recorded
    with their arguments by name."""

    attrs = dict(spec.get("attrs", {}))
    methods = spec.get("methods", {})
    raises = spec.get("raise", {})

    def recorder(name, effect):
        async def method(self, *args, **kwargs):
            if bind:
                calls.append([index, name, jsonable(bound_args(cls, name, args, kwargs))])
            else:
                calls.append([index, name, jsonable(list(args)) if args else jsonable(kwargs)])
            if name in raises:
                raise HomeAssistantError(raises[name])
            for k, v in (effect or {}).items():
                setattr(self, "_attr_" + k, v)
            self.async_write_ha_state()

        return method

    namespace = {name: recorder(name, effect) for name, effect in methods.items()}
    for name in raises:
        namespace.setdefault(name, recorder(name, None))
    for k, v in spec.get("properties", {}).items():
        namespace[k] = v
    klass = type("Golden" + cls.__name__, (cls,), namespace)
    entity = klass()
    entity._attr_should_poll = False
    if "name" in spec:
        entity._attr_name = spec["name"]
    if "unique_id" in spec:
        entity._attr_unique_id = spec["unique_id"]
    if "description" in spec:
        entity.entity_description = desc_cls(**spec["description"])
    for k, v in attrs.items():
        setattr(entity, "_attr_" + k, v)
    return entity


def snapshot(hass, domain: str) -> dict:
    """The domain's states without times and context."""
    return {
        s.entity_id: {"state": s.state, "attributes": jsonable(dict(s.attributes))}
        for s in sorted(hass.states.async_all(domain), key=lambda s: s.entity_id)
    }


async def run_scenario(domain, cls, desc_cls, scenario, config, bind=False) -> dict:
    with tempfile.TemporaryDirectory() as cfg:
        async with async_test_home_assistant(config_dir=cfg) as hass:
            frame.async_setup(hass)
            assert await async_setup_component(hass, domain, config or {})
            await hass.async_block_till_done()
            component = hass.data[domain]
            calls: list = []
            entities = [
                make_entity(cls, desc_cls, spec, i, calls, bind)
                for i, spec in enumerate(scenario["entities"])
            ]
            await component.async_add_entities(entities)
            await hass.async_block_till_done()
            steps = [{"step": None, "calls": [], "states": snapshot(hass, domain)}]
            for step in scenario.get("steps", []):
                del calls[:]
                rec: dict[str, Any] = {"step": step}
                try:
                    if "set" in step:
                        idx, values = step["set"]
                        for k, v in values.items():
                            setattr(entities[idx], "_attr_" + k, v)
                        entities[idx].async_write_ha_state()
                    elif "write" in step:
                        entities[step["write"]].async_write_ha_state()
                    elif "method" in step:
                        idx, name, args = step["method"]
                        getattr(entities[idx], name)(*args)
                        entities[idx].async_write_ha_state()
                    elif "options" in step:
                        idx, d, o = step["options"]
                        er.async_get(hass).async_update_entity_options(entities[idx].entity_id, d, o)
                    elif "call" in step:
                        dom, service, data, *rest = step["call"]
                        ret = bool(rest and rest[0])
                        resp = await hass.services.async_call(
                            dom, service, data, blocking=True, return_response=ret
                        )
                        if ret:
                            rec["response"] = jsonable(resp)
                except Exception as err:  # noqa: BLE001
                    rec["error"] = f"{type(err).__name__}: {err}"
                await hass.async_block_till_done()
                rec["calls"] = list(calls)
                rec["states"] = snapshot(hass, domain)
                steps.append(rec)
            await hass.async_stop(force=True)
            return {"name": scenario["name"], "entities": scenario["entities"], "steps": steps}


def run(domain: str, cls, scenarios: list, desc_cls=EntityDescription, config=None, bind=False) -> None:
    """Record the scenarios to sys.argv[1]."""

    async def main():
        out = [await run_scenario(domain, cls, desc_cls, s, config, bind) for s in scenarios]
        with open(sys.argv[1], "w") as f:
            json.dump(out, f, indent=1, ensure_ascii=False, sort_keys=False)
            f.write("\n")

    asyncio.run(main())
