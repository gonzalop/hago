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

import datetime
import ipaddress
import json
import logging
import os
import re
import sys
import tempfile

sys.path.insert(0, ".")

from homeassistant.scripts import check_config  # noqa: E402

# The fatal error path prints with colorlog, which the venv lacks.
check_config.color = lambda _color, *args, reset=None: " ".join(args)

# The sections whose validated config the golden keeps.
SECTIONS = ("frontend", "lovelace", "http", "logger", "system_log", "sensor", "binary_sensor", "switch", "light", "cover", "text", "recorder")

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
    "template_platforms": "template:\n  - number:\n      - name: N\n        set_value: []\n        step: 0.5\n"
    + "    select:\n      - name: S\n        options: \"{{ ['a'] }}\"\n    button:\n      - press: []\n"
    + "        device_class: restart\n  - number:\n      - name: Bad\n",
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
    "core_ok": "homeassistant:\n  name: 5\n  latitude: '52.5'\n  longitude: 4\n  elevation: '12'\n"
    + "  radius: 50\n  unit_system: imperial\n  time_zone: Europe/Amsterdam\n  currency: DEM\n"
    + "  country: NL\n  language: nl\n  internal_url: http://10.0.0.2:8123\n"
    + "  external_url: https://x.example.com/path\n  allowlist_external_dirs: /tmp\n"
    + "  whitelist_external_dirs: [/tmp]\n  allowlist_external_urls: http://a.example.com\n"
    + "  media_dirs:\n    local: /tmp\n  temperature_unit: C\n  legacy_templates: false\n  debug: 'yes'\n"
    + "  webrtc:\n    ice_servers:\n      url: stun:stun.example.com\n"
    + "  customize:\n    Light.A:\n      friendly_name: 7\n      assumed_state: 'on'\n      icon: mdi:x\n"
    + "  customize_domain:\n    light:\n      hidden: true\n"
    + "  customize_glob:\n    'light.*':\n      icon: mdi:y\n",
    "core_bad_values": "homeassistant:\n  latitude: 100\n  longitude: x\n  elevation: x\n  radius: -1\n"
    + "  unit_system: bogus\n  time_zone: Not/AZone\n  currency: XYZ\n  country: ZZ\n  language: zz\n"
    + "  internal_url: ftp://x\n  debug: maybe\n  temperature_unit: K\n  bogus: 1\n"
    + "  packages:\n    p:\n      group:\n",
    "core_bad_dirs": "homeassistant:\n  allowlist_external_dirs: [/tmp, /nonexistent_xyz]\n"
    + "  allowlist_external_urls: [nope]\n  media_dirs:\n    Bad Key: /tmp\n"
    + "  webrtc:\n    ice_servers:\n      - url: http://x\n",
    "core_bad_customize": "homeassistant:\n  customize:\n    notanentity: {}\n    light.a: 5\n"
    + "    light.b:\n      assumed_state: maybe\n  customize_domain: 5\n",
    "core_auth": "homeassistant:\n  auth_providers:\n    - type: homeassistant\n"
    + "  auth_mfa_modules:\n    - type: totp\n",
    "frontend_ok": "frontend:\n  themes:\n    happy:\n      primary-color: red\n      text: 5\n"
    + "      modes:\n        dark:\n          primary-color: black\n    legacy:\n      a: b\n    7: {}\n"
    + "  extra_module_url: /local/a.js\n  extra_js_url_es5: [/local/b.js, 3]\n"
    + "  development_pr: '12'\n  github_token: abc\n  javascript_version: latest\n  extra_html_url: [x]\n",
    "frontend_null": "frontend:\n",
    "frontend_theme_modes": "frontend:\n  themes:\n    empty_modes:\n      modes: {}\n"
    + "    bad_mode:\n      modes:\n        dusk: {}\n    ok:\n      x: y\n",
    "frontend_theme_bad": "frontend:\n  themes:\n    a:\n      x: y\n    nested:\n      b:\n        c: d\n    num: 5\n",
    "frontend_themes_list": "frontend:\n  themes: [a]\n",
    "frontend_bad": "frontend:\n  development_pr: 3\n  development_repo: /nonexistent_xyz\n"
    + "  extra_module_url:\n    a: 1\n  bogus: 1\n",
    "lovelace_ok": "frontend:\nlovelace:\n  mode: yaml\n  resource_mode: YAML\n"
    + "  resources:\n    - url: /local/x.js\n      type: module\n"
    + "  dashboards:\n    lovelace-test:\n      mode: yaml\n      filename: dash.yaml\n      title: T\n"
    + "      icon: mdi:x\n      show_in_sidebar: no\n    lovelace:\n      mode: yaml\n      title: 5\n"
    + "      filename: ui.yaml\n      require_admin: 'on'\n",
    "lovelace_bad": "frontend:\nlovelace:\n  resource_mode: other\n  resources:\n    - type: x\n      url: y\n    - 5\n"
    + "  dashboards:\n    nohyphen:\n      mode: yaml\n      title: A\n      filename: a.yaml\n",
    "lovelace_bad_slug": "lovelace:\n  dashboards:\n    Bad-Slug:\n      mode: yaml\n      title: A\n      filename: a.yaml\n",
    "lovelace_bad_dashboard": "default_config:\nlovelace:\n  dashboards:\n    my-dash:\n      mode: storage\n"
    + "      filename: ../x\n      title: A\n      icon: nope\n      bogus: 1\n    other-dash: 5\n",
    "lovelace_null": "lovelace:\n",
    "lovelace_empty": "lovelace: {}\n",
    "http_ok": "http:\n  server_host: 0.0.0.0\n  server_port: '8124'\n  base_url: http://x\n"
    + "  ssl_certificate: /etc/passwd\n  cors_allowed_origins: https://a.example.com\n"
    + "  use_x_forwarded_for: true\n  trusted_proxies: [10.0.0.0/24, '::1']\n"
    + "  login_attempts_threshold: 5\n  ip_ban_enabled: no\n  ssl_profile: intermediate\n"
    + "  use_x_frame_options: false\n",
    "http_bad": "frontend:\nhttp:\n  server_host: []\n  server_port: 0\n  ssl_key: /nonexistent_xyz\n"
    + "  use_x_forwarded_for: maybe\n  trusted_proxies: [nope]\n  login_attempts_threshold: 0\n"
    + "  ssl_profile: old\n  bogus: 1\n",
    "http_bad_values": "http:\n  server_port: 8080.5\n  ssl_peer_certificate: /tmp\n  cors_allowed_origins: {a: 1}\n",
    "http_proxy_alone": "http:\n  trusted_proxies: 10.0.0.1/24\n",
    "http_null": "http:\n",
    "logger_ok": "logger:\n  default: warning\n  logs:\n    homeassistant.components.x: debug\n    httpx: info\n"
    + "  filters:\n    httpcore:\n      - 'a+'\n",
    "logger_bad": "frontend:\nlogger:\n  default: loud\n  logs:\n    x: 5\n  filters:\n    y: '[('\n"
    + "    z:\n      - '[('\n      - 3\n  bogus: 1\n",
    "logger_null": "logger:\n",
    "logbook_null": "logbook:\n",
    "logbook_ok": "logbook:\n  include:\n    domains: light\n    entity_globs: [sensor.x_*]\n"
    + "  exclude:\n    entities: [Light.A, light.b]\n",
    "logbook_bad": "logbook:\n  include:\n    entities: nope\n    bogus: 1\n  exclude: 5\n  other: 1\n",
    "logbook_not_dict": "logbook: 5\n",
    "recorder_null": "recorder:\n",
    "recorder_ok": "recorder:\n  db_url: mysql://hago:pw@db.lan:3307/ha?charset=utf8mb4\n  commit_interval: '1'\n"
    + "  purge_keep_days: 3\n  auto_purge: no\n  db_max_retries: 2\n  db_retry_wait: 1\n"
    + "  include:\n    domains: light\n    entity_globs: [sensor.x_*]\n"
    + "  exclude:\n    entities: [light.a]\n    event_types: call_service\n",
    "recorder_bad": "recorder:\n  purge_keep_days: 0\n  commit_interval: -1\n  auto_repack: maybe\n  bogus: 1\n"
    + "  exclude:\n    entities: nope\n    event_types: [1, {a: 1}]\n",
    "recorder_bad_url": "recorder:\n  db_url: not a url\n",
    "recorder_bad_port": "recorder:\n  db_url: mysql://u@h:abc/db\n",
    "recorder_memory": "recorder:\n  db_url: 'sqlite://'\n",
    "recorder_memory_named": "recorder:\n  db_url: 'sqlite:///:memory:'\n",
    "recorder_sqlite_host": "recorder:\n  db_url: sqlite://user@host/x.db\n",
    "recorder_empty_url": "recorder:\n  db_url: ''\n",
    "recorder_deprecated": "recorder:\n  purge_interval: 2\n  db_integrity_check: false\n",
    "recorder_not_dict": "recorder: 5\n",
    "system_log_ok": "system_log:\n  max_entries: '10'\n  fire_event: yes\n",
    "system_log_bad": "default_config:\nsystem_log:\n  max_entries: -1\n  fire_event: maybe\n  x: 1\n",
    "system_log_null": "system_log:\n",
    "platform_template": "sensor:\n  - platform: template\n    sensors:\n      a:\n        value_template: '{{ 1 }}'\n"
    + "binary_sensor:\n  - platform: template\n",
    "platform_unknown": "sensor:\n  - platform: nonexistent_xyz\n",
    "platform_missing": "sensor:\n  - name: x\n  - platform: [a]\n",
    "platform_scan_interval": "switch:\n  - platform: template\n    scan_interval: abc\n    entity_namespace: 5\n"
    + "  - platform: template\n    scan_interval: 30\n    entity_namespace: ns\n",
    "platform_numbered": "sensor:\n  platform: template\nsensor 2:\n  - platform: template\n    scan_interval: '00:01'\n"
    + "sensor 3:\n",
    "platform_cover": "cover:\n  - platform: template\n    covers: {}\n  - name: x\n",
    "platform_no_module": "text:\n  - platform: template\nlight:\n  - platform: template\n    lights: {}\n",
    "scene_ok": "scene:\n  - name: Evening\n    entities:\n      light.kitchen: 'on'\n      switch.fan:\n        state: 'off'\n",
    "scene_bad": "scene:\n  - entities:\n      light.kitchen: 'on'\n",
    "automation_ok": "automation:\n  - id: a1\n    alias: Ping\n    triggers:\n      - trigger: state\n        entity_id: input_boolean.a\n        to: 'on'\n    conditions:\n      - condition: state\n        entity_id: input_boolean.a\n        state: 'on'\n    actions:\n      - action: input_boolean.turn_off\n        target:\n          entity_id: input_boolean.a\n",
    "automation_bad": "automation:\n  - id: bad1\n    alias: Bad\n    triggers: []\n    actions:\n      - condition: state\n",
    "script_ok": "script:\n  hello:\n    alias: Hello\n    fields:\n      who:\n        selector:\n          text: {}\n    sequence:\n      - delay: 1\n",
    "script_bad": "script:\n  reload:\n    sequence: []\n  bad:\n    alias: Bad Script\n    sequence:\n      - condition: state\n",
    "stage5_empty": "device_automation:\ntrace:\n  bad: 1\n",
}


def plain(v):
    if isinstance(v, datetime.timedelta):
        return str(v)
    if isinstance(v, re.Pattern):
        return v.pattern
    if isinstance(v, (ipaddress.IPv4Network, ipaddress.IPv6Network)):
        return str(v)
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
        capture.lines = [ln.replace(d, "<config>") for ln in capture.lines]
        out.append(
            {
                "name": name,
                "yaml": yaml,
                "errors": plain(res["except"]),
                "warnings": plain(res["warn"]),
                "components": [str(k) for k in res.get("components", {})],
                "core": plain(res.get("components", {}).get("homeassistant")),
                "sections": {
                    k: plain(res["components"][k])
                    for k in SECTIONS
                    if k in res.get("components", {})
                },
                "logs": capture.lines,
            }
        )
    with open(sys.argv[1], "w") as f:
        json.dump(out, f, indent=1)
        f.write("\n")


main()
