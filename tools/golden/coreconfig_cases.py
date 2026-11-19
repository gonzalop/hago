"""Record core.config goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/coreconfig_cases.py <out.json> <pinned core.config>

A fresh homeassistant.core_config.Config is driven through a list of steps:
loading the pinned core.config file, async_update calls, then
async_process_ha_core_config calls with a homeassistant section (the
"yaml_" steps, which also keep the customize values of a few entities). After each
step the golden keeps the core_config_updated event data, the stored file
(raw), the core issues that exist and Config.as_dict() (minus the parts
that depend on the machine: config_dir, allowlists, components, logging).
hago's internal/coreconfig tests replay it.
"""

import asyncio
import json
import os
import shutil
import sys
import tempfile

sys.path.insert(0, ".")

from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from homeassistant.const import EVENT_CORE_CONFIG_UPDATE  # noqa: E402
import probatio  # noqa: E402

from homeassistant.core_config import (  # noqa: E402
    DATA_CUSTOMIZE,
    Config,
    async_process_ha_core_config,
)
from homeassistant.helpers import issue_registry as ir  # noqa: E402
from homeassistant.helpers.json import json_bytes  # noqa: E402

DROP = {
    "allowlist_external_dirs",
    "allowlist_external_urls",
    "whitelist_external_dirs",
    "components",
    "config_dir",
    "logging",
}

# (name, kwargs) for async_update; "load" loads the pinned file instead.
STEPS = [
    ("defaults", None),
    ("load", None),
    ("currency_historic", {"currency": "DEM"}),
    ("currency_back", {"currency": "USD"}),
    ("country_none", {"country": None}),
    ("country_set", {"country": "US"}),
    (
        "location",
        {
            "latitude": 40.7128,
            "longitude": -74.006,
            "elevation": 10,
            "radius": 200,
            "location_name": "New York",
        },
    ),
    ("time_zone", {"time_zone": "America/New_York"}),
    ("us_customary", {"unit_system": "us_customary"}),
    ("unit_system_bogus", {"unit_system": "bogus"}),
    ("urls", {"external_url": "https://example.com", "internal_url": "http://10.0.0.2:8123"}),
    ("urls_none", {"external_url": None, "internal_url": None}),
    ("language", {"language": "es"}),
    ("time_zone_bad", {"time_zone": "Not/AZone"}),
    ("empty", {}),
    (
        "yaml_full",
        {
            "name": "Cabin",
            "latitude": "45.5",
            "longitude": 7,
            "elevation": "300",
            "radius": 50,
            "time_zone": "Europe/Rome",
            "unit_system": "imperial",
            "currency": "ITL",
            "country": "IT",
            "language": "it",
            "external_url": "https://x.example.com",
            "internal_url": "http://10.0.0.5:8123",
            "debug": True,
            "customize": {"light.a": {"friendly_name": "A", "icon": "mdi:a"}},
            "customize_domain": {"light": {"icon": "mdi:d", "x": 1}},
            "customize_glob": {"light.k*": {"icon": "mdi:g"}, "*_1": {"y": 2}},
            "packages": {
                "p": {"homeassistant": {"customize": {"light.b": {"icon": "mdi:p"}}}},
                "q": {"homeassistant": {"customize": 5}},
            },
        },
    ),
    ("yaml_customize_only", {"customize": {"switch.x": {"assumed_state": "yes"}}}),
    ("yaml_invalid", {"latitude": 100}),
    ("yaml_us_customary", {"unit_system": "us_customary", "country": "US"}),
    ("yaml_empty", {}),
]

CUSTOMIZED = ["light.a", "light.b", "light.kitchen_1", "switch.x", "sensor.t_1"]


def issues(hass):
    out = []
    for (domain, issue_id), i in sorted(ir.async_get(hass).issues.items()):
        if domain != "homeassistant":
            continue
        out.append(
            {
                "issue_id": issue_id,
                "is_fixable": i.is_fixable,
                "learn_more_url": i.learn_more_url,
                "severity": i.severity,
                "translation_key": i.translation_key,
                "translation_placeholders": i.translation_placeholders,
            }
        )
    return out


async def main(out: str, pinned: str) -> None:
    steps = []
    with tempfile.TemporaryDirectory() as cfg:
        os.makedirs(os.path.join(cfg, ".storage"))
        async with async_test_home_assistant(config_dir=cfg) as hass:
            events = []
            hass.bus.async_listen(
                EVENT_CORE_CONFIG_UPDATE, lambda e: events.append(dict(e.data))
            )
            conf = Config(hass, cfg)
            conf.async_initialize()
            # async_process_ha_core_config works on hass.config.
            hass.config = conf
            path = os.path.join(cfg, ".storage", "core.config")
            for name, kwargs in STEPS:
                events.clear()
                step = {"name": name}
                error = None
                if name == "load":
                    shutil.copy(pinned, path)
                    await conf.async_load()
                elif name.startswith("yaml_"):
                    step["yaml"] = kwargs
                    try:
                        await async_process_ha_core_config(hass, kwargs)
                    except probatio.Invalid as err:
                        error = str(err)
                elif kwargs is not None:
                    step["kwargs"] = kwargs
                    try:
                        await conf.async_update(**kwargs)
                    except ValueError as err:
                        error = str(err)
                await hass.async_block_till_done()
                step["error"] = error
                step["events"] = list(events)
                if os.path.exists(path):
                    with open(path, encoding="utf-8") as f:
                        step["stored"] = f.read()
                else:
                    step["stored"] = None
                step["issues"] = issues(hass)
                if name.startswith("yaml_"):
                    step["customize"] = {
                        e: hass.data[DATA_CUSTOMIZE].get(e) for e in CUSTOMIZED
                    }
                d = json.loads(json_bytes(conf.as_dict()))
                step["as_dict"] = {k: v for k, v in d.items() if k not in DROP}
                steps.append(step)
            await hass.async_stop(force=True)
    with open(out, "w", encoding="utf-8") as f:
        json.dump({"steps": steps}, f, indent=1, ensure_ascii=False)
        f.write("\n")


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1], sys.argv[2]))
