"""Record target expansion goldens (helpers/target.py) from the pinned HA.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/target_cases.py <out.json>

Builds the registry fixture described by FIXTURE, then resolves each
selection with async_extract_referenced_entity_ids. Device ids are replaced
by device names. internal/entity/target_test.go builds the same fixture.
"""

import asyncio
import json
import sys
import tempfile
from typing import Any

sys.path.insert(0, ".")

from pytest_homeassistant.common import (  # noqa: E402
    MockConfigEntry,
    async_test_home_assistant,
)

from homeassistant.const import EntityCategory  # noqa: E402
from homeassistant.helpers import (  # noqa: E402
    area_registry as ar,
    device_registry as dr,
    entity_registry as er,
    floor_registry as fr,
    frame,
    label_registry as lr,
    target,
)

FIXTURE: dict[str, Any] = {
    "floors": ["Ground", "Upstairs"],
    "labels": ["Red", "Blue"],
    "areas": [
        {"name": "Kitchen", "floor_id": "ground", "labels": ["red"]},
        {"name": "Living", "floor_id": "ground"},
        {"name": "Bedroom", "floor_id": "upstairs"},
        {"name": "Garage"},
    ],
    "devices": [
        {"name": "Hub", "area_id": "kitchen", "labels": ["blue"]},
        {"name": "Lamp", "area_id": "living"},
        {"name": "Sensor"},
    ],
    "entities": [
        {"entity_id": "sensor.hub_temp", "device": "Hub"},
        {"entity_id": "sensor.hub_diag", "device": "Hub", "entity_category": "diagnostic"},
        {"entity_id": "sensor.hub_hidden", "device": "Hub", "hidden_by": "user"},
        {"entity_id": "sensor.hub_moved", "device": "Hub", "area_id": "bedroom"},
        {"entity_id": "light.lamp", "device": "Lamp"},
        {"entity_id": "sensor.loose", "area_id": "garage", "labels": ["red"]},
        {"entity_id": "sensor.noarea", "device": "Sensor"},
        {"entity_id": "sensor.hidden_label", "labels": ["red"], "hidden_by": "integration"},
        {"entity_id": "sensor.disabled", "device": "Hub", "disabled_by": "user"},
        {"entity_id": "sensor.blue_diag", "labels": ["blue"], "entity_category": "config"},
    ],
    "states": {
        "group.g": ["light.lamp", "sensor.loose", "group.inner", "group.g"],
        "group.inner": ["sensor.noarea"],
    },
}

SELECTIONS: list[dict[str, Any]] = [
    {"target": {"entity_id": ["sensor.x", "light.lamp"]}},
    {"target": {"device_id": ["Hub"]}},
    {"target": {"device_id": ["unknown_device"]}},
    {"target": {"area_id": ["kitchen"]}},
    {"target": {"area_id": ["bedroom"]}},
    {"target": {"area_id": ["garage", "nope"]}},
    {"target": {"floor_id": ["ground"]}},
    {"target": {"floor_id": ["upstairs", "nofloor"]}},
    {"target": {"label_id": ["red"]}},
    {"target": {"label_id": ["blue"]}},
    {"target": {"label_id": ["nolabel"]}},
    {"target": {"entity_id": ["group.g"]}},
    {"target": {"entity_id": ["group.g"]}, "expand_group": False},
    {"target": {"entity_id": "none"}},
    {"target": {"device_id": "none", "area_id": ["living"]}},
    {"target": {"area_id": ["kitchen"], "exclude": {"entity_id": ["sensor.hub_temp"]}}},
    {"target": {"floor_id": ["ground"], "exclude": {"area_id": ["kitchen"]}}},
    {"target": {"label_id": ["red"], "exclude": {"label_id": ["red"]}}},
    {"target": {"area_id": ["kitchen"]}, "primary_entities_only": False},
    {"target": {"label_id": ["blue"]}, "primary_entities_only": False},
    {"target": {"device_id": ["Hub"], "exclude": {"entity_id": ["group.g"]}}},
    {"target": {"exclude": {"entity_id": ["sensor.loose"]}}},
]


async def run() -> list[Any]:
    with tempfile.TemporaryDirectory() as config_dir:
        async with async_test_home_assistant(config_dir=config_dir) as hass:
            frame.async_setup(hass)
            entry = MockConfigEntry(domain="demo", entry_id="e1")
            entry.add_to_hass(hass)
            floor_reg, label_reg = fr.async_get(hass), lr.async_get(hass)
            area_reg, dev_reg, ent_reg = ar.async_get(hass), dr.async_get(hass), er.async_get(hass)
            for name in FIXTURE["floors"]:
                floor_reg.async_create(name)
            for name in FIXTURE["labels"]:
                label_reg.async_create(name)
            for a in FIXTURE["areas"]:
                area_reg.async_create(a["name"], floor_id=a.get("floor_id"), labels=set(a.get("labels", [])))
            devices = {}
            for d in FIXTURE["devices"]:
                dev = dev_reg.async_get_or_create(
                    config_entry_id=entry.entry_id, identifiers={("demo", d["name"])}, name=d["name"]
                )
                dev = dev_reg.async_update_device(dev.id, area_id=d.get("area_id"), labels=set(d.get("labels", [])))
                devices[d["name"]] = dev.id
            names = {v: k for k, v in devices.items()}
            for i, e in enumerate(FIXTURE["entities"]):
                domain = e["entity_id"].split(".")[0]
                entry_ = ent_reg.async_get_or_create(
                    domain, "demo", f"u{i}", config_entry=entry,
                    device_id=devices.get(e.get("device")),
                    entity_category=EntityCategory(e["entity_category"]) if "entity_category" in e else None,
                    hidden_by=er.RegistryEntryHider(e["hidden_by"]) if "hidden_by" in e else None,
                    disabled_by=er.RegistryEntryDisabler(e["disabled_by"]) if "disabled_by" in e else None,
                )
                ent_reg.async_update_entity(
                    entry_.entity_id, new_entity_id=e["entity_id"],
                    name=e["entity_id"].split(".")[1],
                    area_id=e.get("area_id"), labels=set(e.get("labels", [])),
                )
            for entity_id, members in FIXTURE["states"].items():
                hass.states.async_set(entity_id, "on", {"entity_id": members})

            out = []
            for sel in SELECTIONS:
                tgt = dict(sel["target"])
                for key in ("device_id",):
                    if isinstance(tgt.get(key), list):
                        tgt[key] = [devices.get(x, x) for x in tgt[key]]
                result = target.async_extract_referenced_entity_ids(
                    hass, target.TargetSelection(tgt), sel.get("expand_group", True),
                    primary_entities_only=sel.get("primary_entities_only", True),
                )
                out.append({
                    **sel,
                    "result": {
                        k: sorted(names.get(x, x) for x in getattr(result, k))
                        for k in (
                            "referenced", "indirectly_referenced", "missing_devices",
                            "missing_areas", "missing_floors", "missing_labels",
                            "referenced_devices", "referenced_areas",
                        )
                    },
                })
            await hass.async_stop(force=True)
            return out


async def main() -> None:
    out = {"fixture": FIXTURE, "cases": await run()}
    with open(sys.argv[1], "w", encoding="utf-8") as f:
        json.dump(out, f, indent=1)
        f.write("\n")


asyncio.run(main())
