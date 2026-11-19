"""Record check_config goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/check_config_cases.py <out.json>

Each case writes a configuration.yaml (or none) to a fresh config dir and
runs scripts/check_config.check, as `hass --script check_config` does. The
golden keeps the grouped errors and warnings (res["except"], res["warn"]),
the validated component names and the ERROR log lines (HA only logs some
problems, such as invalid template sections). hago's internal/checkconfig
tests replay it.
"""

import json
import logging
import os
import sys
import tempfile

sys.path.insert(0, ".")

from homeassistant.scripts import check_config  # noqa: E402

# The fatal error path prints with colorlog, which the venv lacks.
check_config.color = lambda _color, *args, reset=None: " ".join(args)

PKG = "homeassistant:\n  packages:\n"

CASES = {
    "missing": None,
    "empty": "",
    "not_dict": "- 1\n",
    "invalid_domain": 'group:\n"hue ": 1\n',
    "unknown": "nonexistent_xyz:\ngroup:\n",
    "group_ok": "group:\n  g:\n    name: G\n    entities: [light.a, light.b]\n",
    "group_bad": "group:\n  g:\n    entities: 5\n    bogus: 1\n  h:\n    icon: 3\n",
    "group_suffix": "group:\n  g:\n    entities: light.a\ngroup 2:\n  h: {}\n",
    "core_not_dict": "homeassistant: 5\n",
    "packages_not_dict": PKG.replace("\n  packages:\n", "\n  packages: 5\n"),
    "package_int": PKG + "    p: 4\n",
    "package_bad_slug": PKG + "    Bad Name: {}\n",
    "package_not_found": PKG + "    p:\n      nonexistent_xyz: {}\n",
    "package_comp_not_dict": PKG + "    p:\n      input_boolean: [1]\n",
    "package_duplicate": "group:\n  a:\n    entities: [x.y]\n"
    + PKG
    + "    p:\n      group:\n        a:\n          entities: [z.w]\n",
    "package_group_bad": PKG + "    p:\n      group:\n        g:\n          entities: 5\n",
    "empty_schema": "api:\n  foo: 1\n  bar: 2\nconfig:\ndefault_config:\n",
    "empty_schema_list": "webhook:\n  - a: 1\n  - b: 2\n",
    "template_ok": "template:\n  - sensor:\n      - name: S\n        state: '{{ 1 }}'\n",
    "template_bad": "template:\n  - sensor:\n      - name: S\n        state: '{{ x'\n"
    + "  - binary_sensor:\n      - state: 1\n        bogus: 2\n",
    "template_dict": "template:\n  sensor:\n    - name: S\n      state: 1\n      device_class: nope\n",
    "zone_ok": "zone:\n  - name: Work\n    latitude: 52.1\n    longitude: '4.3'\n    radius: '200'\n"
    + "  - name: Gym\n    latitude: 1\n    longitude: 2\n    passive: yes\n    icon: mdi:dumbbell\n",
    "zone_empty": "zone: {}\n",
    "zone_single": "zone:\n  name: One\n  latitude: 1\n  longitude: 2\n",
    "zone_bad": "zone:\n  - name: Bad\n    latitude: 100\n    longitude: 4\n    bogus: 1\n  - latitude: 1\n    longitude: 2\n",
    "person_ok": "person:\n  - id: ann\n    name: Ann\n    device_trackers: device_tracker.phone\n  -\n"
    + "  - id: bob\n    name: Bob\n    user_id: nope\n    picture: /local/bob.png\n",
    "person_bad": "person:\n  - id: ann\n    device_trackers: [light.x]\n    bogus: 1\n  - name: 5\n",
    "person_not_list": "person:\n  id: ann\n  name: Ann\n",
    "helpers_ok": "input_boolean:\n  a:\n    name: A\n    initial: 'on'\n  b:\ninput_button:\n  a:\n    icon: mdi:x\n"
    + "input_number:\n  a:\n    min: 0\n    max: '10'\n    step: 0.5\n    unit_of_measurement: '%'\n"
    + "input_text:\n  a:\n    initial: hi\n    max: 5\n  b: ''\n"
    + "input_select:\n  a:\n    options: [x, y, x]\n    initial: y\n  b:\n    options: z\n"
    + "input_datetime:\n  a:\n    has_date: true\n    initial: '2024-01-02'\n  b:\n    has_time: true\n    initial: '07:30'\n"
    + "counter:\n  a:\n  b:\n    initial: '3'\n    maximum: 9\n    step: 2\n"
    + "timer:\n  a:\n    duration: 90\n  b:\n    duration: '01:02:03.5'\n    restore: true\n  c:\n"
    + "schedule:\n  a:\n    name: A\n    monday:\n      - from: '07:00'\n        to: '24:00'\n",
    "helpers_bad": "input_boolean:\n  Bad Key: {}\ninput_button:\n  a:\n    initial: 1\n"
    + "input_number:\n  a:\n    min: 5\n    max: 1\n  b:\n    max: 1\n  c:\n    min: 0\n    max: 9\n    initial: 10\n"
    + "input_text:\n  a:\n    min: 5\n    max: 2\n  b:\n    max: 2\n    initial: long\n"
    + "input_select:\n  a:\n    options: [x]\n    initial: y\n  b:\n    options: []\n"
    + "input_datetime:\n  a:\n    name: A\n  b:\n    has_date: true\n    initial: nope\n"
    + "counter:\n  a:\n    step: -1\n  b: 5\n"
    + "timer:\n  a:\n    duration: abc\n"
    + "schedule:\n  a:\n    icon: mdi:x\n  b:\n    name: B\n    monday:\n      - from: '09:00'\n        to: '08:00'\n",
    "helpers_not_dict": "input_boolean: 5\ncounter: [1]\ninput_select:\n  a:\n",
}


def plain(v):
    if isinstance(v, dict):
        return {str(k): plain(x) for k, x in v.items()}
    if isinstance(v, list):
        return [plain(x) for x in v]
    return v


class Capture(logging.Handler):
    def __init__(self):
        super().__init__(logging.ERROR)
        self.lines = []

    def emit(self, record):
        self.lines.append(record.getMessage())


def main():
    out = []
    capture = Capture()
    logging.getLogger().addHandler(capture)
    for name, yaml in CASES.items():
        capture.lines = []
        with tempfile.TemporaryDirectory() as d:
            if yaml is not None:
                with open(os.path.join(d, "configuration.yaml"), "w") as f:
                    f.write(yaml)
            res = check_config.check(d)
        out.append(
            {
                "name": name,
                "yaml": yaml,
                "errors": plain(res["except"]),
                "warnings": plain(res["warn"]),
                "components": [str(k) for k in res.get("components", {})],
                "logs": capture.lines,
            }
        )
    with open(sys.argv[1], "w") as f:
        json.dump(out, f, indent=1)
        f.write("\n")


main()
