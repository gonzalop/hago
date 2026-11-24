"""Evaluate extracted Jinja templates against real Home Assistant on a temp copy.

Reads a JSON array of template strings from stdin and writes results JSON to
<out.json>. Never writes to <config_dir>.
"""

import asyncio
from datetime import UTC, datetime
import json
import os
import shutil
import sys
import tempfile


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


DOMAINS = [
    "zone", "person", "input_boolean", "input_button", "input_number",
    "input_text", "input_select", "input_datetime", "counter", "timer",
    "schedule", "tag", "group", "template", "scene", "script", "automation",
]


async def _no_pip(*_args, **_kwargs):
    return None


async def upgrade_storage(cfg):
    from homeassistant import bootstrap, config as conf_util, config_entries, loader
    from homeassistant.core import HomeAssistant
    from homeassistant.core_config import async_process_ha_core_config

    hass = HomeAssistant(cfg)
    hass.config.skip_pip = True
    loader.async_setup(hass)
    config = await conf_util.async_hass_config_yaml(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, config)
    await bootstrap.async_load_base_functionality(hass)
    await async_process_ha_core_config(hass, config.get("homeassistant", {}))
    await hass.async_stop(force=True)


async def eval_templates(cfg, template_list):
    from homeassistant import bootstrap, config as conf_util, config_entries, loader
    from homeassistant.core import HomeAssistant
    from homeassistant.core_config import async_process_ha_core_config
    from homeassistant.helpers.template import Template
    from homeassistant.setup import async_setup_component

    hass = HomeAssistant(cfg)
    hass.config.skip_pip = True
    loader.async_setup(hass)
    config = await conf_util.async_hass_config_yaml(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, config)
    await bootstrap.async_load_base_functionality(hass)
    await async_process_ha_core_config(hass, config.get("homeassistant", {}))
    for d in ("homeassistant", "persistent_notification"):
        await async_setup_component(hass, d, config)
    for d in DOMAINS:
        await async_setup_component(hass, d, config)
    await hass.async_block_till_done()
    await hass.async_start()
    await hass.async_block_till_done()

    rendered = []
    for src in template_list:
        rec = {"template": src}
        try:
            info = Template(src, hass).async_render_to_info()
            rec["result"] = plain(info.result())
        except Exception as err:  # noqa: BLE001
            rec["error"] = f"{type(err).__name__}: {err}"
        rendered.append(rec)

    await hass.async_stop(force=True)
    return rendered


def main():
    if len(sys.argv) < 4:
        sys.stderr.write("usage: ha_templates.py <config_dir> <out_json> <at_iso> [ha_core]\n")
        sys.exit(2)
    src_dir, out_path, at_iso = sys.argv[1], sys.argv[2], sys.argv[3]
    ha_core = sys.argv[4] if len(sys.argv) > 4 else ""

    if ha_core and os.path.isdir(os.path.join(ha_core, "homeassistant")):
        sys.path.insert(0, ha_core)
        pytest_ha = os.path.join(ha_core, "packages", "pytest-homeassistant")
        if os.path.isdir(pytest_ha):
            sys.path.insert(1, pytest_ha)

    template_list = json.loads(sys.stdin.read() or "[]")

    try:
        import pytest_homeassistant.patch_time  # noqa: F401
    except ImportError:
        pass

    from homeassistant import requirements
    requirements.RequirementsManager._async_process_integration = _no_pip
    requirements.RequirementsManager.async_process_requirements = _no_pip

    at = datetime.fromisoformat(at_iso) if at_iso else datetime(2026, 11, 18, 12, tzinfo=UTC)
    ignore = shutil.ignore_patterns(".ssh", "*.bin", "*.log*", ".cache", "deps", "tts", "www")

    with tempfile.TemporaryDirectory(prefix="hago-mcheck-ha-") as tmp:
        upgraded = os.path.join(tmp, "upgraded")
        run_cfg = os.path.join(tmp, "run")
        shutil.copytree(src_dir, upgraded, ignore=ignore, symlinks=True)

        ctx = None
        try:
            from freezegun import freeze_time
            ctx = freeze_time(at)
        except ImportError:
            ctx = None

        if ctx is not None:
            with ctx:
                asyncio.run(upgrade_storage(upgraded))
                shutil.copytree(upgraded, run_cfg, symlinks=True)
                rendered = asyncio.run(eval_templates(run_cfg, template_list))
        else:
            asyncio.run(upgrade_storage(upgraded))
            shutil.copytree(upgraded, run_cfg, symlinks=True)
            rendered = asyncio.run(eval_templates(run_cfg, template_list))

    with open(out_path, "w", encoding="utf-8") as f:
        json.dump({"templates": rendered}, f, indent=1, ensure_ascii=False)


if __name__ == "__main__":
    main()
