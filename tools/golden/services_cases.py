"""Record services.yaml as Home Assistant loads it, for hago's selectors.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/services_cases.py <out.json> <hago metadata dir>

For every domain hago embeds a services.yaml for (internal/metadata/data),
the checkout's file goes through helpers.service._SERVICES_SCHEMA (selector
config defaults, filter enum names resolved, anchors dropped). The output
maps each domain to the result's orjson text; internal/wsapi's test loads
hago's embedded copy and compares.
"""

import json
from pathlib import Path
import sys

sys.path.insert(0, ".")

from homeassistant.helpers.json import json_bytes  # noqa: E402
from homeassistant.helpers.service import _SERVICES_SCHEMA  # noqa: E402
from homeassistant.util.yaml import load_yaml_dict  # noqa: E402


def main() -> int:
    out_path, data = sys.argv[1], Path(sys.argv[2])
    out = {}
    for d in sorted(p.name for p in data.iterdir() if (p / "services.yaml").exists()):
        if d == "_core":
            continue
        path = Path("homeassistant/components") / d / "services.yaml"
        out[d] = json_bytes(_SERVICES_SCHEMA(load_yaml_dict(str(path)))).decode()
    Path(out_path).write_text(json.dumps(out, indent=1, ensure_ascii=False) + "\n")
    return 0


if __name__ == "__main__":
    sys.exit(main())
