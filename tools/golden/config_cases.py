"""Record configuration.yaml loading goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/config_cases.py <out.json>

Each case writes a configuration.yaml to a fresh config dir and runs
config.async_hass_config_yaml (loading, domain key checks, package merge).
The golden keeps the homeassistant.config log lines and the repr of the
result with OrderedDicts made plain, plus find_annotation lines for a few
merged paths. hago's internal/config tests replay it.
"""

import asyncio
import json
import logging
import os
import sys
import tempfile
from collections import OrderedDict

sys.path.insert(0, ".")

from homeassistant import config, loader  # noqa: E402
from homeassistant.core import HomeAssistant  # noqa: E402

PKG = "homeassistant:\n  packages:\n"

CASES = {
    "invalid_domains": 'group:\nfoo: []\n12: x\n"hue ": 1\nsensor 2: {}\n',
    "packages_not_dict": PKG.replace("\n  packages:\n", "\n  packages: 5\n"),
    "packages_none": PKG,
    "package_int": PKG + "    p: 4\n    q: 5\n",
    "package_bad_slug": PKG + "    Bad Name: {}\n",
    "package_list": PKG + "    p: [1]\n",
    "package_comp_int": PKG + "    p:\n      input_boolean: 5\n      timer: 6\n",
    "package_bad_domain": PKG + '    p:\n      "hue ": {}\n',
    "package_not_found": PKG + "    p:\n      nonexistent_xyz: {}\n",
    "merge_dict": "input_boolean:\n  b:\n    name: B\n"
    + PKG
    + "    p:\n      input_boolean:\n        a:\n          name: A\n"
    + "    q:\n      input_boolean:\n        c:\n",
    "duplicate": "input_boolean:\n  a:\n    name: X\n"
    + PKG
    + "    p:\n      input_boolean:\n        a:\n          name: Y\n          icon: mdi:x\n",
    "merge_list": "sensor:\n  - platform: a\n"
    + PKG
    + "    p:\n      sensor:\n        platform: b\n      zone: []\n"
    + "      person: {name: z, id: z}\n",
    "list_falsy": "zone:\n  - name: a\n"
    + PKG
    + "    p:\n      zone:\n        - \n        - name: b\n        - ''\n",
    "package_comp_not_dict": PKG + "    p:\n      input_boolean: [1]\n",
    "main_not_dict": "input_text: 5\n" + PKG + "    p:\n      input_text:\n        a: {}\n",
    "none_sections": PKG + "    p:\n      input_boolean:\n      timer: {}\n",
    "nested": "group:\n  g:\n    entities: [a.b]\n"
    + PKG
    + "    p:\n      group:\n        g:\n          entities: [c.d]\n          name: G\n"
    + "        h: x\n",
    "suffix": PKG + "    p:\n      sensor 2: {platform: x}\n      input_boolean 2: {a: }\n",
    "homeassistant_skipped": PKG
    + "    p:\n      homeassistant:\n        customize: {}\n      timer:\n        t: {}\n",
}


# find_annotation probes on the merged config: [path, ...] per case.
PROBES = {
    "merge_dict": [["input_boolean", "a"], ["input_boolean", "a", "name"], ["input_boolean", "c"]],
    "merge_list": [["sensor", 1], ["sensor", 1, "platform"], ["person", 0], ["person"]],
    "list_falsy": [["zone", 1, "name"]],
    "nested": [["group", "g", "entities", 1], ["group", "h"], ["group", "g", "name"]],
    "suffix": [["sensor 2", 0], ["input_boolean 2", "a"]],
}


def plain(v):
    if isinstance(v, dict):
        return {k: plain(x) for k, x in v.items()}
    if isinstance(v, list):
        return [plain(x) for x in v]
    return v


class Capture(logging.Handler):
    def __init__(self):
        super().__init__()
        self.lines = []

    def emit(self, record):
        if record.name == "homeassistant.config":
            self.lines.append(record.getMessage())


async def run(yaml):
    with tempfile.TemporaryDirectory() as d:
        with open(os.path.join(d, "configuration.yaml"), "w") as f:
            f.write(yaml)
        hass = HomeAssistant(d)
        loader.async_setup(hass)
        try:
            return await config.async_hass_config_yaml(hass)
        finally:
            await hass.async_stop(force=True)


def main():
    out = []
    capture = Capture()
    logging.getLogger().addHandler(capture)
    logging.getLogger().setLevel(logging.INFO)
    for name, yaml in CASES.items():
        capture.lines = []
        conf = asyncio.run(run(yaml))
        probes = []
        for path in PROBES.get(name, []):
            ann = config.find_annotation(conf, path)
            probes.append({"path": path, "line": ann[1] if ann else 0})
        out.append(
            {
                "name": name,
                "yaml": yaml,
                "logs": capture.lines,
                "config": repr(plain(conf)),
                "annotations": probes,
            }
        )
    with open(sys.argv[1], "w") as f:
        json.dump(out, f, indent=1)
        f.write("\n")


main()
