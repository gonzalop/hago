"""Record the http: YAML migration goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/http_config_cases.py <out.json>

Each case starts a fresh config dir with an optional .storage/http and
optional http issues (pre_issues), validates an optional http: section with the
integration's CONFIG_SCHEMA and runs async_load_config, as async_setup
does. The golden keeps the returned config, the stored file, the http
issues and the http log lines. The clock is fixed at 2026-11-17 12:00 UTC.
"""

import asyncio
from datetime import UTC, datetime
import json
import logging
import os
import sys
import tempfile

sys.path.insert(0, ".")

from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from homeassistant.helpers import issue_registry as ir  # noqa: E402
from homeassistant.util import dt as dt_util  # noqa: E402

NOW = datetime(2026, 11, 17, 12, 0, tzinfo=UTC)
dt_util.utcnow = lambda: NOW

from homeassistant.components import http  # noqa: E402
from homeassistant.components.http.config import (  # noqa: E402
    _DEFAULT_CONFIG,
    async_load_config,
)

# The default config took created_at when http was imported; hago takes it
# when it loads the store.
DEFAULT_CREATED_AT = _DEFAULT_CONFIG["created_at"]

CERT = "<config>/cert.pem"


def stored(**kw):
    stable = {
        "server_port": 8123,
        "cors_allowed_origins": ["https://cast.home-assistant.io"],
        "login_attempts_threshold": -1,
        "ip_ban_enabled": True,
        "ssl_profile": "intermediate_v6",
        "use_x_frame_options": True,
        "created_at": "2026-01-01T00:00:00+00:00",
        "error": None,
        "error_message": None,
    }
    stable.update(kw.pop("stable", {}))
    data = {"stable": stable, "pending": None, "yaml_migration_done": False}
    data.update(kw)
    return {"version": 3, "minor_version": 1, "key": "http", "data": data}


CASES = [
    {"name": "fresh_no_yaml"},
    {
        "name": "fresh_yaml",
        "yaml": {
            "server_port": "8124",
            "base_url": "http://x",
            "use_x_forwarded_for": True,
            "trusted_proxies": ["10.0.0.0/24", "::1"],
            "ssl_profile": "modern",
            "cors_allowed_origins": "https://a.example.com",
        },
    },
    {"name": "fresh_yaml_default", "yaml": {}},
    {
        "name": "yaml_ssl",
        "cert": True,
        "yaml": {"ssl_certificate": CERT, "ssl_key": CERT, "ssl_profile": "intermediate"},
    },
    {"name": "store_no_yaml", "store": stored(stable={"server_port": 8200})},
    {
        "name": "store_yaml_same",
        "store": stored(stable={"server_port": 8200}),
        "yaml": {"server_port": 8200},
    },
    {
        "name": "done_yaml_present",
        "store": stored(yaml_migration_done=True),
        "yaml": {"server_port": 9000},
    },
    {
        "name": "done_no_yaml_clears",
        "store": stored(yaml_migration_done=True),
        "pre_issues": ["deprecated_yaml", "deprecated_yaml_import_error", "yaml_still_present_after_migration"],
    },
    {
        "name": "lost_masks",
        "store": stored(stable={"use_x_forwarded_for": True, "trusted_proxies": ["10.0.0.0/32"]}),
        "yaml": {"use_x_forwarded_for": True, "trusted_proxies": ["10.0.0.0/24"]},
    },
    {
        "name": "migrate_error",
        "cert": True,
        "remove_cert": True,
        "yaml": {"ssl_certificate": CERT},
    },
]


class Capture(logging.Handler):
    def __init__(self):
        super().__init__(logging.INFO)
        self.lines = []

    def emit(self, record):
        self.lines.append([record.levelname, record.getMessage()])


def http_issues(hass):
    out = []
    for (domain, issue_id), i in sorted(ir.async_get(hass).issues.items()):
        if domain != "http":
            continue
        out.append(
            {
                "issue_id": issue_id,
                "breaks_in_ha_version": i.breaks_in_ha_version,
                "is_fixable": i.is_fixable,
                "severity": i.severity,
                "translation_key": i.translation_key,
            }
        )
    return out


def sub(v, cfg):
    if isinstance(v, str):
        return v.replace("<config>", cfg)
    if isinstance(v, dict):
        return {k: sub(x, cfg) for k, x in v.items()}
    if isinstance(v, list):
        return [sub(x, cfg) for x in v]
    return v


def unsub(v, cfg):
    if v == DEFAULT_CREATED_AT:
        return NOW.isoformat()
    if isinstance(v, str):
        return v.replace(cfg, "<config>")
    if isinstance(v, dict):
        return {k: unsub(x, cfg) for k, x in v.items()}
    if isinstance(v, list):
        return [unsub(x, cfg) for x in v]
    return v


async def run(case, capture):
    with tempfile.TemporaryDirectory() as cfg:
        os.makedirs(os.path.join(cfg, ".storage"))
        path = os.path.join(cfg, ".storage", "http")
        if case.get("cert"):
            with open(os.path.join(cfg, "cert.pem"), "w") as f:
                f.write("x")
        if (store := case.get("store")) is not None:
            with open(path, "w") as f:
                json.dump(sub(store, cfg), f)
        async with async_test_home_assistant(config_dir=cfg) as hass:
            for issue_id in case.get("pre_issues", []):
                ir.async_create_issue(
                    hass, "http", issue_id, is_fixable=False,
                    severity=ir.IssueSeverity.WARNING, translation_key=issue_id,
                )
            config = {}
            if "yaml" in case:
                config = http.CONFIG_SCHEMA({"http": sub(case["yaml"], cfg)})
            if case.get("remove_cert"):
                os.remove(os.path.join(cfg, "cert.pem"))
            capture.lines = []
            conf = await async_load_config(hass, config)
            await hass.async_block_till_done()
            result = {
                "conf": unsub(json.loads(json.dumps(conf)), cfg),
                "issues": http_issues(hass),
                "logs": [[lv, unsub(m, cfg)] for lv, m in capture.lines],
            }
            if os.path.exists(path):
                with open(path, encoding="utf-8") as f:
                    result["stored"] = unsub(json.load(f), cfg)
            else:
                result["stored"] = None
            await hass.async_stop(force=True)
    return result


async def main(out):
    capture = Capture()
    logging.getLogger("homeassistant.components.http").addHandler(capture)
    logging.getLogger("homeassistant.components.http").setLevel(logging.INFO)
    results = []
    for case in CASES:
        results.append({**case, **await run(case, capture)})
    with open(out, "w", encoding="utf-8") as f:
        json.dump(results, f, indent=1)
        f.write("\n")


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1]))
