"""Record Z-Wave JS config flow, registry, entity state, and service goldens from pinned HA.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/zwave_js_cases.py <out.json>
"""

import asyncio
import copy
import dataclasses
import enum
import json
import logging
import os
import re
import sys
import tempfile
from pathlib import Path
from types import SimpleNamespace
from typing import Any
from unittest.mock import AsyncMock, MagicMock, patch

sys.path.insert(0, ".")
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

import pytest_homeassistant.patch_time  # noqa: E402, F401
from pytest_homeassistant.common import MockConfigEntry, MockModule, mock_integration  # noqa: E402
from zwave_js_server.exceptions import (  # noqa: E402
    CannotConnect,
    InvalidServerVersion,
)
from zwave_js_server.model.driver import Driver  # noqa: E402
from zwave_js_server.model.node import Node  # noqa: E402
from zwave_js_server.version import VersionInfo  # noqa: E402

from homeassistant import bootstrap, config_entries, data_entry_flow, loader  # noqa: E402
from homeassistant.components.config import config_entries as views  # noqa: E402
from homeassistant.components.zwave_js.const import (  # noqa: E402
    CONF_INTEGRATION_CREATED_ADDON,
    CONF_USE_ADDON,
    DOMAIN,
)
from homeassistant.const import CONF_URL  # noqa: E402
from homeassistant.core import HomeAssistant  # noqa: E402
from homeassistant.helpers import (  # noqa: E402
    device_registry as dr,
    entity_registry as er,
    translation,
)
from homeassistant.helpers.service_info.zeroconf import ZeroconfServiceInfo  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402

ID = re.compile(r"[0-9A-HJKMNP-TV-Z]{26}|[0-9a-f]{32}")
DROP_FLOW_KEYS = {"created_at", "modified_at"}

FAKE_HOME_ID = 3245146787
FIXTURES_DIR = Path("tests/components/zwave_js/fixtures")

# Curated fixtures covering all 15 Z-Wave JS entity platforms:
# binary_sensor, button, climate, cover, event, fan, humidifier, light, lock,
# number, select, sensor, siren, switch, update.
FIXTURE_CASES: list[dict[str, Any]] = [
    {
        "name": "aeon_smart_switch_6",
        "fixture": "aeon_smart_switch_6_state.json",
        "service_calls": [
            {"domain": "switch", "service": "turn_on", "entity_domain": "switch"},
            {"domain": "button", "service": "press", "entity_domain": "button", "unique_id_suffix": ".ping"},
        ],
    },
    {
        "name": "fibaro_fgms001",
        "fixture": "fibaro_fgms001_v2_8_state.json",
        "service_calls": [],
    },
    {
        "name": "bulb_6_multi_color",
        "fixture": "bulb_6_multi_color_state.json",
        "service_calls": [
            {
                "domain": "light",
                "service": "turn_on",
                "entity_domain": "light",
                "data": {"brightness": 128},
            },
        ],
    },
    {
        "name": "cover_fibaro_fgr223",
        "fixture": "cover_fibaro_fgr223_state.json",
        "service_calls": [
            {
                "domain": "cover",
                "service": "set_cover_position",
                "entity_domain": "cover",
                "data": {"position": 50},
            },
        ],
    },
    {
        "name": "lock_august_asl03",
        "fixture": "lock_august_asl03_state.json",
        "service_calls": [
            {"domain": "lock", "service": "lock", "entity_domain": "lock"},
        ],
    },
    {
        "name": "climate_adc_t3000",
        "fixture": "climate_adc_t3000_state.json",
        "service_calls": [
            {
                "domain": "climate",
                "service": "set_hvac_mode",
                "entity_domain": "climate",
                "data": {"hvac_mode": "heat"},
            },
            {
                "domain": "humidifier",
                "service": "set_humidity",
                "entity_domain": "humidifier",
                "data": {"humidity": 45},
            },
        ],
    },
    {
        "name": "fan_hs_fc200",
        "fixture": "fan_hs_fc200_state.json",
        "service_calls": [
            {
                "domain": "fan",
                "service": "set_percentage",
                "entity_domain": "fan",
                "data": {"percentage": 50},
            },
        ],
    },
    {
        "name": "aeotec_zw164_siren",
        "fixture": "aeotec_zw164_siren_state.json",
        "service_calls": [
            {"domain": "siren", "service": "turn_on", "entity_domain": "siren"},
        ],
    },
    {
        "name": "central_scene_node",
        "fixture": "central_scene_node_state.json",
        "service_calls": [],
    },
]


def plain(v: Any) -> Any:
    if isinstance(v, enum.Enum):
        return plain(v.value)
    if dataclasses.is_dataclass(v):
        return {k: plain(val) for k, val in dataclasses.asdict(v).items()}
    if isinstance(v, dict):
        return {str(k): plain(val) for k, val in v.items()}
    if isinstance(v, (list, tuple)):
        return [plain(x) for x in v]
    if isinstance(v, set):
        return sorted(plain(x) for x in v)
    if type(v).__name__ == "Fragment":
        import orjson  # noqa: PLC0415

        return json.loads(orjson.dumps(v))
    if isinstance(v, bytes):
        return v.decode("utf-8", errors="replace")
    return json.loads(json.dumps(v, default=str))


def normalize(v: Any, ids: dict[str, str]) -> Any:
    if isinstance(v, dict):
        return {
            normalize(k, ids): normalize(x, ids)
            for k, x in v.items()
            if k not in DROP_FLOW_KEYS
        }
    if isinstance(v, list):
        return [normalize(x, ids) for x in v]
    if isinstance(v, str):
        return ID.sub(lambda m: ids.setdefault(m.group(0), f"{{id{len(ids)}}}"), v)
    return v


def view_json(view, result):
    return plain(view._prepare_result_json(result))


async def rest(hass: HomeAssistant, method: str, path: str, body=None) -> tuple[int, Any]:
    ce = hass.config_entries
    parts = [p for p in path.split("/") if p]
    index, resource = (
        views.ConfigManagerFlowIndexView(ce.flow),
        views.ConfigManagerFlowResourceView(ce.flow),
    )
    flow_id = parts[1] if len(parts) > 1 else None
    if flow_id is None:
        data = dict(body)
        result = await index._flow_mgr.async_init(
            data["handler"], context=index.get_context(data)
        )
        return 200, view_json(index, result)
    try:
        result = await resource._flow_mgr.async_configure(
            flow_id, body if method == "POST" else None
        )
    except data_entry_flow.UnknownFlow:
        return 404, {"message": "Invalid flow specified"}
    except data_entry_flow.InvalidData as ex:
        return 400, {"errors": plain(ex.schema_errors)}
    return 200, view_json(resource, result)


async def new_hass(tmp: str) -> HomeAssistant:
    os.makedirs(os.path.join(tmp, ".storage"), exist_ok=True)
    hass = HomeAssistant(tmp)
    hass.config.skip_pip = True
    await hass.config.async_set_time_zone("UTC")
    loader.async_setup(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, {})
    if not await bootstrap.async_load_base_functionality(hass):
        raise RuntimeError("base functionality failed")
    await hass.config_entries.async_initialize()
    hass.config.components.update({"homeassistant", "http"})
    hass.http = SimpleNamespace(register_view=lambda *_a, **_kw: None)
    await translation.async_load_integrations(hass, {"homeassistant", "zwave_js"})
    for dep in ("usb", "zeroconf", "hassio", "repairs"):
        mock_integration(hass, MockModule(dep, async_setup=AsyncMock(return_value=True)))
        hass.config.components.add(dep)
    assert await async_setup_component(hass, "network", {})
    assert await async_setup_component(hass, "websocket_api", {})
    hass.config_entries._async_schedule_save = lambda: None
    dr.async_get(hass).async_schedule_save = lambda: None
    er.async_get(hass).async_schedule_save = lambda: None
    return hass


async def record_flows(tmp: str) -> list[dict[str, Any]]:
    cases: list[dict[str, Any]] = []

    def ver_info(home_id: int = FAKE_HOME_ID) -> VersionInfo:
        return VersionInfo(
            driver_version="15.0.0",
            server_version="3.0.0",
            home_id=home_id,
            min_schema_version=0,
            max_schema_version=45,
        )

    # Patch hassio.is_hassio -> False so user flow goes straight to manual URL step.
    with (
        patch("homeassistant.components.zwave_js.config_flow.is_hassio", return_value=False),
        patch("homeassistant.components.zwave_js.async_setup_entry", return_value=None),
        patch("homeassistant.components.zwave_js.async_unload_entry", return_value=True),
    ):
        # 1. user_manual_success_and_errors
        hass = await new_hass(os.path.join(tmp, "flow_user"))
        try:
            ids: dict[str, str] = {}
            steps: list[dict[str, Any]] = []
            st, r0 = await rest(hass, "POST", "flow", {"handler": DOMAIN})
            steps.append({"step": "init", "status": st, "body": normalize(r0, ids)})
            fid = r0["flow_id"]

            # invalid_ws_url
            st, r_bad = await rest(hass, "POST", f"flow/{fid}", {CONF_URL: "http://127.0.0.1:3000"})
            steps.append({"step": "invalid_ws_url", "status": st, "body": normalize(r_bad, ids)})

            # cannot_connect
            with patch(
                "homeassistant.components.zwave_js.helpers.get_server_version",
                side_effect=TimeoutError("boom"),
            ):
                st, r1 = await rest(hass, "POST", f"flow/{fid}", {CONF_URL: "ws://127.0.0.1:1"})
                steps.append({"step": "cannot_connect", "status": st, "body": normalize(r1, ids)})

            # success
            with patch(
                "homeassistant.components.zwave_js.helpers.get_server_version",
                return_value=ver_info(FAKE_HOME_ID),
            ):
                st, r3 = await rest(hass, "POST", f"flow/{fid}", {CONF_URL: "ws://127.0.0.1:3000"})
                steps.append({"step": "success", "status": st, "body": normalize(r3, ids)})

            # duplicate already_configured
            st, r4 = await rest(hass, "POST", "flow", {"handler": DOMAIN})
            fid2 = r4["flow_id"]
            with patch(
                "homeassistant.components.zwave_js.helpers.get_server_version",
                return_value=ver_info(FAKE_HOME_ID),
            ):
                st, r5 = await rest(hass, "POST", f"flow/{fid2}", {CONF_URL: "ws://127.0.0.1:3000"})
                steps.append({"step": "already_configured", "status": st, "body": normalize(r5, ids)})

            cases.append({"name": "user_manual", "steps": steps})
        finally:
            await hass.async_stop()

        # 2. zeroconf discovery -> confirm -> create_entry
        hass = await new_hass(os.path.join(tmp, "flow_zeroconf"))
        try:
            ids = {}
            steps = []
            info = ZeroconfServiceInfo(
                ip_address="127.0.0.1",
                ip_addresses=["127.0.0.1"],
                hostname="zwavejs.local.",
                name="zwavejs._zwave-js-server._tcp.local.",
                port=3000,
                properties={"homeId": str(FAKE_HOME_ID)},
                type="_zwave-js-server._tcp.local.",
            )
            r0 = await hass.config_entries.flow.async_init(
                DOMAIN, context={"source": config_entries.SOURCE_ZEROCONF}, data=info
            )
            idx = views.ConfigManagerFlowIndexView(hass.config_entries.flow)
            steps.append({"step": "zeroconf_init", "status": 200, "body": normalize(view_json(idx, r0), ids)})
            fid = r0["flow_id"]

            with patch(
                "homeassistant.components.zwave_js.helpers.get_server_version",
                return_value=ver_info(FAKE_HOME_ID),
            ):
                st, r1 = await rest(hass, "POST", f"flow/{fid}", {})
                steps.append({"step": "zeroconf_confirm", "status": st, "body": normalize(r1, ids)})

            cases.append({"name": "zeroconf", "steps": steps})
        finally:
            await hass.async_stop()

        # 3. reconfigure: different_device + success
        hass = await new_hass(os.path.join(tmp, "flow_reconfigure"))
        try:
            ids = {}
            steps = []
            entry = MockConfigEntry(
                domain=DOMAIN,
                unique_id=str(FAKE_HOME_ID),
                title="Z-Wave JS",
                data={
                    CONF_URL: "ws://127.0.0.1:3000",
                    CONF_USE_ADDON: False,
                    CONF_INTEGRATION_CREATED_ADDON: False,
                },
            )
            entry.add_to_hass(hass)
            r0 = await hass.config_entries.flow.async_init(
                DOMAIN,
                context={
                    "source": config_entries.SOURCE_RECONFIGURE,
                    "entry_id": entry.entry_id,
                },
            )
            idx = views.ConfigManagerFlowIndexView(hass.config_entries.flow)
            # HA shows a menu (manual_reconfigure vs migrate_adapter); advance to manual_reconfigure.
            if r0.get("type") == "menu":
                st, r0 = await rest(hass, "POST", f"flow/{r0['flow_id']}", {"next_step_id": "intent_reconfigure"})
                steps.append({"step": "reconfigure_init", "status": st, "body": normalize(r0, ids)})
            else:
                steps.append({"step": "reconfigure_init", "status": 200, "body": normalize(view_json(idx, r0), ids)})
            fid = r0["flow_id"]

            # different_device abort
            with patch(
                "homeassistant.components.zwave_js.helpers.get_server_version",
                return_value=ver_info(999999999),
            ):
                st, r1 = await rest(hass, "POST", f"flow/{fid}", {CONF_URL: "ws://127.0.0.1:3001"})
                steps.append({"step": "different_device", "status": st, "body": normalize(r1, ids)})

            # reconfigure success
            r2 = await hass.config_entries.flow.async_init(
                DOMAIN,
                context={
                    "source": config_entries.SOURCE_RECONFIGURE,
                    "entry_id": entry.entry_id,
                },
            )
            fid2 = r2["flow_id"]
            if r2.get("type") == "menu":
                _, r2 = await rest(hass, "POST", f"flow/{fid2}", {"next_step_id": "intent_reconfigure"})
            with patch(
                "homeassistant.components.zwave_js.helpers.get_server_version",
                return_value=ver_info(FAKE_HOME_ID),
            ):
                st, r3 = await rest(hass, "POST", f"flow/{fid2}", {CONF_URL: "ws://127.0.0.1:3002"})
                steps.append({"step": "reconfigure_success", "status": st, "body": normalize(r3, ids)})

            cases.append({"name": "reconfigure", "steps": steps})
        finally:
            await hass.async_stop()

    return cases


async def record_fixture_case(tmp: str, spec: dict[str, Any]) -> dict[str, Any]:
    hass = await new_hass(os.path.join(tmp, f"fix_{spec['name']}"))
    try:
        controller_state = json.loads((FIXTURES_DIR / "controller_state.json").read_text())
        controller_state["controller"]["homeId"] = FAKE_HOME_ID
        controller_node_state = json.loads((FIXTURES_DIR / "controller_node_state.json").read_text())
        node_state = json.loads((FIXTURES_DIR / spec["fixture"]).read_text())
        log_config_state = {
            "enabled": True,
            "level": "info",
            "logToFile": False,
            "filename": "",
            "forceConsole": False,
        }
        version_state = {
            "type": "version",
            "driverVersion": "15.0.0",
            "serverVersion": "3.0.0",
            "homeId": FAKE_HOME_ID,
            "minSchemaVersion": 0,
            "maxSchemaVersion": 45,
        }

        listen_block = asyncio.Event()
        sent_commands: list[dict[str, Any]] = []

        with (
            patch("homeassistant.components.zwave_js.ZwaveClient", autospec=True) as client_cls,
            patch("homeassistant.components.zwave_js.config_flow.Client", client_cls),
        ):
            client = client_cls.return_value

            async def connect():
                listen_block.clear()
                await asyncio.sleep(0)
                client.connected = True

            async def listen(driver_ready: asyncio.Event) -> None:
                driver_ready.set()
                await listen_block.wait()

            async def disconnect():
                listen_block.set()
                client.connected = False

            client.connect = AsyncMock(side_effect=connect)
            client.listen = AsyncMock(side_effect=listen)
            client.disconnect = AsyncMock(side_effect=disconnect)
            client.disable_server_logging = MagicMock()
            client.driver = Driver(client, copy.deepcopy(controller_state), log_config_state)
            ctrl_node = Node(client, copy.deepcopy(controller_node_state))
            client.driver.controller.nodes[ctrl_node.node_id] = ctrl_node
            dev_node = Node(client, copy.deepcopy(node_state))
            client.driver.controller.nodes[dev_node.node_id] = dev_node
            client.version = VersionInfo.from_message(version_state)
            client.ws_server_url = "ws://127.0.0.1:3000"

            async def async_send_command(message: dict[str, Any], require_schema=None):
                cmd = message.get("command")
                if cmd == "node.has_device_config_changed":
                    return {"changed": False}
                if cmd == "controller.get_available_firmware_updates":
                    return {"updates": []}
                if cmd not in ("driver.get_log_config",):
                    sent_commands.append(plain(message))
                if cmd == "node.ping":
                    return {"responded": True}
                return {"result": {"success": True, "status": 255}}

            client.async_send_command = AsyncMock(side_effect=async_send_command)
            client.async_send_command_no_wait = AsyncMock(
                side_effect=lambda msg, require_schema=None: sent_commands.append(plain(msg))
            )

            entry = MockConfigEntry(
                domain=DOMAIN,
                unique_id=str(FAKE_HOME_ID),
                title="Z-Wave JS",
                data={CONF_URL: "ws://127.0.0.1:3000"},
            )
            entry.add_to_hass(hass)
            ok = await hass.config_entries.async_setup(entry.entry_id)
            assert ok, f"setup failed for {spec['name']}: state={entry.state} reason={entry.reason}"
            await hass.async_block_till_done()

            dev_reg = dr.async_get(hass)
            ent_reg = er.async_get(hass)

            dev_entries = dr.async_entries_for_config_entry(dev_reg, entry.entry_id)
            dev_by_id = {d.id: d for d in dev_entries}
            devices_out = []
            for d in dev_entries:
                via = None
                if d.via_device_id and d.via_device_id in dev_by_id:
                    via = sorted(list(x) for x in dev_by_id[d.via_device_id].identifiers)
                devices_out.append(
                    {
                        "identifiers": sorted(list(x) for x in d.identifiers),
                        "manufacturer": d.manufacturer,
                        "model": d.model,
                        "sw_version": d.sw_version,
                        "hw_version": d.hw_version,
                        "name": d.name,
                        "via_device": via,
                    }
                )
            devices_out.sort(key=lambda x: x["identifiers"])

            entities_out = []
            for e in er.async_entries_for_config_entry(ent_reg, entry.entry_id):
                entities_out.append(
                    {
                        "unique_id": e.unique_id,
                        "domain": e.domain,
                        "entity_id": e.entity_id,
                        "original_name": e.original_name,
                        "entity_category": str(e.entity_category) if e.entity_category else None,
                        "original_device_class": (
                            str(e.original_device_class) if e.original_device_class else None
                        ),
                        "disabled_by": str(e.disabled_by) if e.disabled_by else None,
                    }
                )
            entities_out.sort(key=lambda x: (x["domain"], x["unique_id"]))

            states_out = []
            for e in entities_out:
                if e["disabled_by"] is not None:
                    continue
                st = hass.states.get(e["entity_id"])
                if st is None:
                    continue
                attrs = plain(dict(st.attributes))
                # Keep deterministic attributes; drop volatile timestamps if any.
                states_out.append(
                    {
                        "unique_id": e["unique_id"],
                        "entity_id": e["entity_id"],
                        "domain": e["domain"],
                        "state": st.state,
                        "attributes": attrs,
                    }
                )
            states_out.sort(key=lambda x: (x["domain"], x["unique_id"]))

            # Run representative service calls and capture sent zwave-js-server commands.
            service_results = []
            for call in spec.get("service_calls", []):
                target_ent = None
                for e in entities_out:
                    if e["disabled_by"] is not None:
                        continue
                    if e["domain"] != call["entity_domain"]:
                        continue
                    suffix = call.get("unique_id_suffix")
                    if suffix and not e["unique_id"].endswith(suffix):
                        continue
                    target_ent = e
                    break
                assert target_ent is not None, f"no entity for service call {call} in {spec['name']}"
                sent_commands.clear()
                data = dict(call.get("data", {}))
                data["entity_id"] = target_ent["entity_id"]
                await hass.services.async_call(
                    call["domain"], call["service"], data, blocking=True
                )
                await hass.async_block_till_done()
                service_results.append(
                    {
                        "domain": call["domain"],
                        "service": call["service"],
                        "unique_id": target_ent["unique_id"],
                        "data": call.get("data", {}),
                        "commands": copy.deepcopy(sent_commands),
                    }
                )

            await hass.config_entries.async_unload(entry.entry_id)
            await hass.async_block_till_done()

        return {
            "name": spec["name"],
            "fixture": spec["fixture"],
            "controller_state": controller_state,
            "controller_node_state": controller_node_state,
            "node_state": node_state,
            "devices": devices_out,
            "entities": entities_out,
            "states": states_out,
            "service_calls": service_results,
        }
    finally:
        await hass.async_stop()


async def main() -> None:
    out_path = Path(sys.argv[1])
    logging.basicConfig(level=logging.ERROR)
    with (
        patch("homeassistant.helpers.aiohttp_client.async_get_clientsession", return_value=MagicMock()),
        patch("homeassistant.components.zwave_js.helpers.async_get_clientsession", return_value=MagicMock()),
        patch("homeassistant.components.zwave_js.async_get_clientsession", return_value=MagicMock()),
        tempfile.TemporaryDirectory() as tmp,
    ):
        flows = await record_flows(tmp)
        fixtures = []
        for spec in FIXTURE_CASES:
            fixtures.append(await record_fixture_case(tmp, spec))

    out_path.parent.mkdir(parents=True, exist_ok=True)
    payload = {
        "home_id": FAKE_HOME_ID,
        "flows": flows,
        "fixtures": fixtures,
    }
    out_path.write_text(json.dumps(payload, indent=2) + "\n")
    domains = sorted(
        {e["domain"] for f in fixtures for e in f["entities"]}
    )
    print(
        f"wrote {len(flows)} flow cases and {len(fixtures)} fixture cases "
        f"covering {len(domains)} domains ({', '.join(domains)}) to {out_path}"
    )


if __name__ == "__main__":
    asyncio.run(main())
