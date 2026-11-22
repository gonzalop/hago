"""Stage 3 exit check: what the pinned Home Assistant makes of a config dir.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/exitcheck.py <config dir> <out.json> [<frozen time>]

The config dir is copied first; nothing is written to it. The copy is
started once with the pinned release's storage (its stores migrated, as
when a user upgrades before switching) and kept as <out>.config for hago.
Three results, each from a fresh copy of that:

- check: scripts/check_config.check (res["except"], res["warn"] and the
  ERROR lines it logs), without installing requirements;
- states: the registries, core config and restore state are loaded as at
  a real start, then only the integrations hago has that make entities
  (zone, person, the helpers, tag, group, template, script,
  automation) are set up and hass
  starts, with time frozen; every state and the WARNING+ log lines;
- templates: every string in configuration.yaml (with its includes and
  packages) that is a template, rendered as the template dev tool does
  (async_render_to_info) against those states.

Nothing else is set up: no config entries, HTTP or devices, so a copy of a
real house's config dir reaches no network. internal/bootstrap's
TestExitCheck replays it.
"""

import asyncio
from datetime import UTC, datetime
import json
import logging
import os
import re
import shutil
import sys
import tempfile

sys.path.insert(0, ".")

import pytest_homeassistant.patch_time  # noqa: E402, F401

from freezegun import freeze_time  # noqa: E402

from homeassistant import bootstrap, config as conf_util, config_entries, loader, requirements  # noqa: E402
from homeassistant.core import HomeAssistant  # noqa: E402
from homeassistant.core_config import async_process_ha_core_config  # noqa: E402
from homeassistant.helpers.template import Template  # noqa: E402
from homeassistant.scripts import check_config  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402

check_config.color = lambda _color, *args, reset=None: " ".join(args)


async def _no_pip(*_args, **_kwargs):
    return None


# No pip (hass.config.skip_pip for every instance, check_config's too): an
# integration whose requirements are missing fails as it would offline;
# the replay only compares the integrations hago has.
requirements.RequirementsManager._async_process_integration = _no_pip
requirements.RequirementsManager.async_process_requirements = _no_pip

DOMAINS = [
    "zone", "person", "input_boolean", "input_button", "input_number", "input_text", "input_select",
    "input_datetime", "counter", "timer", "schedule", "tag", "group", "template", "scene", "script", "automation",
]
TEMPLATE = re.compile(r"\{\{|\{%|\{#")


class Capture(logging.Handler):
    def __init__(self, level):
        super().__init__(level)
        self.lines = []

    def emit(self, record):
        self.lines.append([record.levelname, record.name, record.getMessage()])


def plain(v):
    if isinstance(v, dict):
        return {str(k): plain(x) for k, x in v.items()}
    if isinstance(v, (list, tuple, set)):
        return [plain(x) for x in v]
    if isinstance(v, (str, int, float, bool)) or v is None:
        return v
    if hasattr(v, "isoformat"):
        return v.isoformat()
    return str(v)


def templates(v, out):
    """The template strings of a loaded config, in document order."""
    if isinstance(v, dict):
        for x in v.values():
            templates(x, out)
    elif isinstance(v, list):
        for x in v:
            templates(x, out)
    elif isinstance(v, str) and TEMPLATE.search(v) and v not in out:
        out.append(v)


async def states(cfg, at):
    hass = HomeAssistant(cfg)
    hass.config.skip_pip = True
    cap = Capture(logging.WARNING)
    logging.getLogger().addHandler(cap)
    try:
        loader.async_setup(hass)
        config = await conf_util.async_hass_config_yaml(hass)
        hass.config_entries = config_entries.ConfigEntries(hass, config)
        if not await bootstrap.async_load_base_functionality(hass):
            raise RuntimeError("base functionality failed")
        await async_process_ha_core_config(hass, config.get("homeassistant", {}))
        for d in ("homeassistant", "persistent_notification"):
            await async_setup_component(hass, d, config)
        for d in DOMAINS:
            await async_setup_component(hass, d, config)
        await hass.async_block_till_done()
        await hass.async_start()
        await hass.async_block_till_done()
        out = {}
        for s in sorted(hass.states.async_all(), key=lambda s: s.entity_id):
            out[s.entity_id] = {"state": s.state, "attributes": plain(dict(s.attributes))}
        rendered = []
        found = []
        templates(config, found)
        for src in found:
            rec = {"template": src}
            try:
                info = Template(src, hass).async_render_to_info()
                rec["result"] = plain(info.result())
            except Exception as err:  # noqa: BLE001
                rec["error"] = f"{type(err).__name__}: {err}"
            rendered.append(rec)
        await hass.async_stop(force=True)
        logs = [[lv, n, m.replace(cfg, "<config>")] for lv, n, m in cap.lines]
        return out, rendered, logs
    finally:
        logging.getLogger().removeHandler(cap)


async def upgrade(cfg):
    """Start the pinned release's storage once: the stores it loads are
    migrated and written back (hago does not migrate older storage)."""
    hass = HomeAssistant(cfg)
    hass.config.skip_pip = True
    loader.async_setup(hass)
    config = await conf_util.async_hass_config_yaml(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, config)
    if not await bootstrap.async_load_base_functionality(hass):
        raise RuntimeError("base functionality failed")
    await async_process_ha_core_config(hass, config.get("homeassistant", {}))
    await hass.async_stop(force=True)


def main():
    src, out_path = sys.argv[1], sys.argv[2]
    at = datetime.fromisoformat(sys.argv[3]) if len(sys.argv) > 3 else datetime(2026, 11, 18, 12, tzinfo=UTC)
    ignore = shutil.ignore_patterns(".ssh", "*.bin", "*.log*", ".cache", "deps", "tts", "www")
    # The upgraded copy is kept next to the output: hago starts from it.
    upgraded = os.path.splitext(out_path)[0] + ".config"
    shutil.rmtree(upgraded, ignore_errors=True)
    shutil.copytree(src, upgraded, ignore=ignore, symlinks=True)
    with freeze_time(at):
        asyncio.run(upgrade(upgraded))
    with tempfile.TemporaryDirectory() as tmp:
        cfg = os.path.join(tmp, "config")
        shutil.copytree(upgraded, cfg, symlinks=True)
        cap = Capture(logging.ERROR)
        logging.getLogger().addHandler(cap)
        res = check_config.check(cfg)
        logging.getLogger().removeHandler(cap)
        # HA only logs some problems (invalid template sections): hago
        # reports them as warnings.
        check = {"errors": plain(res["except"]), "warnings": plain(res["warn"]),
                 "logs": [m.replace(cfg, "<config>") for _, _, m in cap.lines]}
        shutil.rmtree(cfg)
        shutil.copytree(upgraded, cfg, symlinks=True)
        with freeze_time(at):
            st, rendered, logs = asyncio.run(states(cfg, at))
    text = json.dumps({"time": at.isoformat(), "check": check, "states": st, "logs": logs, "templates": rendered},
                      indent=1, ensure_ascii=False).replace(cfg, "<config>")
    with open(out_path, "w") as f:
        f.write(text + "\n")


main()
