"""Record the entity platform section goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/platform_cases.py <out.json>

Each case writes a configuration.yaml to a fresh config dir, loads it as
bootstrap does and sets up every entity domain it names
(async_setup_component), which validates the platform sections and sets
their platforms up. The golden keeps the WARNING and ERROR log lines, the
homeassistant repair issues (with English exception translations, as a
release ships them), the persistent notifications and the
components with a platform (or the template integration). hago's
internal/components/platforms tests replay it.
"""

import asyncio
import json
import logging
import os
import sys
import tempfile

sys.path.insert(0, ".")

from onboarding_transcript import english_translations  # noqa: E402
from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from homeassistant import config as conf_util  # noqa: E402
from homeassistant.components import persistent_notification  # noqa: E402
from homeassistant.helpers import config_validation as cv  # noqa: E402
from homeassistant.helpers import issue_registry as ir  # noqa: E402
from homeassistant.helpers import translation  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402

DOMAINS = ("sensor", "binary_sensor", "switch", "light", "cover", "button", "number", "select", "text")

CASES = {
    "template": "sensor:\n  - platform: template\n    sensors:\n      a:\n        value_template: '{{ 1 }}'\n"
    + "  - platform: template\nbinary_sensor:\n  - platform: template\n",
    "template_with_section": "template:\n  - sensor:\n      - name: S\n        state: '{{ 1 }}'\n"
    + "switch:\n  - platform: template\n",
    "unknown": "sensor:\n  - platform: nonexistent_xyz\n",
    "invalid": "sensor:\n  - name: x\n  - platform: template\n    scan_interval: abc\n",
    "numbered": "light:\n  platform: template\nlight 2:\n  - platform: template\nlight 3:\nbutton:\n",
    "no_module": "text:\n  - platform: template\n",
    "empty": "number:\nselect: []\n",
    "cover": "cover:\n  - platform: template\n    covers: {}\n  - platform: nonexistent_xyz\n",
}


class Capture(logging.Handler):
    def __init__(self):
        super().__init__(logging.WARNING)
        self.lines = []

    def emit(self, record):
        self.lines.append([record.levelname, record.name, record.getMessage()])


def issues(hass):
    out = []
    for (domain, issue_id), i in ir.async_get(hass).issues.items():
        if domain != "homeassistant":
            continue
        out.append(
            {
                "issue_id": issue_id,
                "issue_domain": i.issue_domain,
                "is_fixable": i.is_fixable,
                "learn_more_url": i.learn_more_url,
                "severity": i.severity,
                "translation_key": i.translation_key,
                "translation_placeholders": i.translation_placeholders,
            }
        )
    return out


async def run(yaml, capture):
    with tempfile.TemporaryDirectory() as cfg:
        with open(os.path.join(cfg, "configuration.yaml"), "w") as f:
            f.write(yaml)
        async with async_test_home_assistant(config_dir=cfg) as hass:
            # As after a real start's core setup: the exception messages
            # come from the loaded integrations' translations.
            hass.config.components.add("homeassistant")
            await translation.async_load_integrations(hass, {"homeassistant"})
            config = await conf_util.async_hass_config_yaml(hass)
            capture.lines = []
            seen = []
            for key in config:
                domain = cv.domain_key(key)
                if domain in DOMAINS and domain not in seen:
                    seen.append(domain)
                    await async_setup_component(hass, domain, config)
            await hass.async_block_till_done()
            notes = persistent_notification._async_get_or_create_notifications(hass)
            result = {
                "logs": [[lv, n, m.replace(cfg, "<config>")] for lv, n, m in capture.lines],
                "issues": issues(hass),
                "notifications": {k: {"title": v["title"], "message": v["message"]} for k, v in notes.items()},
                "components": sorted(
                    c for c in hass.config.components if "." in c or c == "template" or c in DOMAINS
                ),
            }
            await hass.async_stop(force=True)
    return result


async def main(out):
    capture = Capture()
    logging.getLogger().addHandler(capture)
    results = []
    with english_translations(["homeassistant"]):
        for name, yaml in CASES.items():
            results.append({"name": name, "yaml": yaml, **await run(yaml, capture)})
    with open(out, "w", encoding="utf-8") as f:
        json.dump(results, f, indent=1)
        f.write("\n")


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1]))
