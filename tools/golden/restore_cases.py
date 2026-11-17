"""Record restore-state goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/restore_cases.py <out_dir>

Writes into <out_dir>:
  core.entity_registry   the registry the stored states refer to
  core.restore_state.in  a core.restore_state file as HA writes it, with a
                         legacy item (no entity_registry_id), a renamed
                         entity, an orphan with extra data, expired items and
                         an invalid entity id
  core.restore_state.out what HA's RestoreStateData writes after loading
                         .in at NOW with none of the entities present
  lookups.json           async_get_stored_state for some entity ids

hago's internal/entity/restore_test.go loads the same files and must write
.out byte for byte.
"""

import asyncio
from datetime import datetime, timedelta, UTC
import json
import os
import random
import shutil
import sys
import tempfile
from unittest.mock import patch

sys.path.insert(0, ".")

from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from homeassistant.core import Context, State  # noqa: E402
from homeassistant.helpers import (  # noqa: E402
    entity_registry as er,
    frame,
    restore_state as rs,
)
from homeassistant.helpers.json import json_bytes  # noqa: E402

NOW = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
FIXED = "2026-06-01T00:00:00+00:00"


def state(entity_id, value, attrs, changed, updated=None, reported=None, ctx=None):
    return State(
        entity_id,
        value,
        attrs,
        last_changed=changed,
        last_updated=updated or changed,
        last_reported=reported or updated or changed,
        context=ctx or Context(id="01J0000000000000000000000A"),
        validate_entity_id=False,
    )


async def main(out: str) -> None:
    with tempfile.TemporaryDirectory() as cfg:
        async with async_test_home_assistant(config_dir=cfg) as hass:
            frame.async_setup(hass)
            ent_reg = er.async_get(hass)
            # Registry ids come from random.getrandbits (captured by attrs).
            random.seed(1)
            ent_reg.async_get_or_create(
                "sensor", "hago_test", "legacy", suggested_object_id="legacy"
            )
            renamed = ent_reg.async_get_or_create(
                "light", "hago_test", "renamed", suggested_object_id="renamed_new"
            )
            reg_data = json.loads(json_bytes(ent_reg._data_to_save()))
            for e in reg_data["entities"]:
                e["created_at"] = e["modified_at"] = FIXED
            for e in reg_data["deleted_entities"]:
                e["created_at"] = e["modified_at"] = FIXED
            with open(os.path.join(out, "core.entity_registry"), "wb") as f:
                f.write(
                    json.dumps(
                        {
                            "version": er.STORAGE_VERSION_MAJOR,
                            "minor_version": er.STORAGE_VERSION_MINOR,
                            "key": er.STORAGE_KEY,
                            "data": reg_data,
                        },
                        indent=2,
                        ensure_ascii=False,
                    ).encode()
                )

            t1 = datetime(2026, 6, 14, 8, 30, 15, 123456, tzinfo=UTC)
            t2 = t1 + timedelta(seconds=1, microseconds=5)
            items = [
                rs.StoredState(
                    state("sensor.legacy", "21.5", {"unit_of_measurement": "°C", "friendly_name": "Legacy"}, t1),
                    None,
                    t2,
                ),
                rs.StoredState(
                    state(
                        "light.renamed_old",
                        "on",
                        {"brightness": 128, "rgb_color": [255, 10, 0], "supported_features": 0},
                        t1,
                        t2,
                        t2 + timedelta(minutes=1),
                        Context(id="01J0000000000000000000000B", user_id="abc", parent_id="01J0000000000000000000000C"),
                    ),
                    None,
                    t2,
                    renamed.id,
                ),
                rs.StoredState(
                    state(
                        "switch.orphan",
                        "off",
                        {"friendly_name": "Orphan", "list": [1, 2.5, "x", None, True], "nested": {"a": None, "b": {"c": -0.1}}},
                        t1,
                    ),
                    rs.RestoredExtraData({"native_value": 1.5, "native_unit_of_measurement": "W", "when": "2026-06-14T08:30:15+00:00"}),
                    NOW - timedelta(days=1),
                ),
                rs.StoredState(state("sensor.expired", "1", {}, t1), None, NOW - timedelta(days=8)),
                rs.StoredState(state("sensor.expired_reg", "1", {}, t1), None, NOW - timedelta(days=7, seconds=1), "ffffffffffffffffffffffffffffffff"),
                rs.StoredState(state("sensor.edge", "2", {}, t1), None, NOW - timedelta(days=7)),
                rs.StoredState(state("sensor.bad", "1", {}, t1), None, t2),
            ]
            data = [json.loads(json_bytes(s.as_dict())) for s in items]
            del data[0]["entity_registry_id"]
            data[-1]["state"]["entity_id"] = "bad id"
            store = rs.async_get(hass).store
            await store.async_save(data)
            shutil.copy(store.path, os.path.join(out, "core.restore_state.in"))

            restore = rs.async_get(hass)
            await restore.async_load()
            with patch("homeassistant.helpers.restore_state.dt_util.utcnow", return_value=NOW):
                await restore.async_dump_states()
            shutil.copy(store.path, os.path.join(out, "core.restore_state.out"))

            lookups = {}
            for eid in ["sensor.legacy", "light.renamed_new", "light.renamed_old", "switch.orphan", "sensor.nope"]:
                s = restore.async_get_stored_state(eid)
                lookups[eid] = None if s is None else json.loads(json_bytes(s.as_dict()))
            with open(os.path.join(out, "lookups.json"), "w") as f:
                json.dump({"now": NOW.isoformat(), "lookups": lookups}, f, indent=2, ensure_ascii=False)
            await hass.async_stop(force=True)


if __name__ == "__main__":
    os.makedirs(sys.argv[1], exist_ok=True)
    asyncio.run(main(sys.argv[1]))
