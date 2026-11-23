"""Record ESPHome config flow, entity state, registry, and service goldens from pinned HA.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/esphome_cases.py <out.json>
"""

import asyncio
import dataclasses
import enum
import json
import logging
import os
import re
import sys
import tempfile
import types
from types import SimpleNamespace
from typing import Any
from unittest.mock import AsyncMock, MagicMock, patch

sys.path.insert(0, ".")
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

# Stub optional external runtime packages not needed for offline API/state parity.
_m_dash = types.ModuleType("esphome_dashboard_api")
_m_dash.ConfiguredDevice = dict
_m_dash.ESPHomeDashboardAPI = object
sys.modules.setdefault("esphome_dashboard_api", _m_dash)

_m_bleak = types.ModuleType("bleak_esphome")
_m_bleak.__path__ = []
_m_bleak.connect_scanner = lambda *a, **kw: None
_m_bleak_b = types.ModuleType("bleak_esphome.backend")
_m_bleak_b.__path__ = []
_m_bleak_bd = types.ModuleType("bleak_esphome.backend.device")
_m_bleak_bd.ESPHomeBluetoothDevice = object
sys.modules.setdefault("bleak_esphome", _m_bleak)
sys.modules.setdefault("bleak_esphome.backend", _m_bleak_b)
sys.modules.setdefault("bleak_esphome.backend.device", _m_bleak_bd)

import pytest_homeassistant.patch_time  # noqa: E402, F401
from pytest_homeassistant.common import MockConfigEntry, MockModule, mock_integration  # noqa: E402

from aioesphomeapi import (  # noqa: E402
    APIConnectionError,
    APIVersion,
    InvalidAuthAPIError,
    InvalidEncryptionKeyAPIError,
    ReconnectLogic,
    RequiresEncryptionAPIError,
    model,
)
from homeassistant import bootstrap, config_entries, data_entry_flow, loader  # noqa: E402
from homeassistant.components import camera, zeroconf  # noqa: E402
from homeassistant.components.config import config_entries as views  # noqa: E402
from homeassistant.components.esphome.const import (  # noqa: E402
    CONF_ALLOW_SERVICE_CALLS,
    CONF_DEVICE_NAME,
    CONF_NOISE_PSK,
    DOMAIN,
)
from homeassistant.const import CONF_HOST, CONF_PASSWORD, CONF_PORT  # noqa: E402
from homeassistant.core import HomeAssistant, callback  # noqa: E402
from homeassistant.helpers import (  # noqa: E402
    device_registry as dr,
    entity_registry as er,
    issue_registry as ir,
    translation,
)
from homeassistant.helpers.service_info.zeroconf import ZeroconfServiceInfo  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402
from onboarding_transcript import english_translations  # noqa: E402

ID = re.compile(r"[0-9A-HJKMNP-TV-Z]{26}|[0-9a-f]{32}")
TS = re.compile(r"^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(\+\d{2}:\d{2}|Z)$")
DROP_FLOW_KEYS = {"created_at", "modified_at"}

PLATFORMS = (
    "alarm_control_panel",
    "binary_sensor",
    "button",
    "camera",
    "climate",
    "cover",
    "date",
    "datetime",
    "event",
    "fan",
    "light",
    "lock",
    "number",
    "select",
    "sensor",
    "switch",
    "text",
    "time",
    "update",
    "valve",
    "water_heater",
)

# 32-byte base64 Noise PSKs matching Go tests.
PSK_VALID_1 = "MDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDAwMDE="
PSK_VALID_2 = "MTIzNDU2Nzg5MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTI="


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
        return {normalize(k, ids): normalize(x, ids) for k, x in v.items() if k not in DROP_FLOW_KEYS}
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
    kind = "config" if parts[0] == "flow" else "options"
    if kind == "config":
        index, resource = views.ConfigManagerFlowIndexView(ce.flow), views.ConfigManagerFlowResourceView(ce.flow)
        flow_id = parts[1] if len(parts) > 1 else None
    else:
        index, resource = views.OptionManagerFlowIndexView(ce.options), views.OptionManagerFlowResourceView(ce.options)
        flow_id = parts[2] if len(parts) > 2 else None
    if flow_id is None:
        data = dict(body)
        result = await index._flow_mgr.async_init(data["handler"], context=index.get_context(data))
        return 200, view_json(index, result)
    try:
        result = await resource._flow_mgr.async_configure(flow_id, body if method == "POST" else None)
    except data_entry_flow.UnknownFlow:
        return 404, {"message": "Invalid flow specified"}
    except data_entry_flow.InvalidData as ex:
        return 400, {"errors": plain(ex.schema_errors)}
    return 200, view_json(resource, result)


class FakeNodeSpec:
    def __init__(
        self,
        *,
        device_info: model.DeviceInfo | None = None,
        uses_noise: bool = False,
        noise_psk: str = "",
        password: str = "",
        connect_error: Exception | None = None,
    ):
        self.device_info = device_info
        self.uses_noise = uses_noise
        self.noise_psk = noise_psk
        self.password = password
        self.connect_error = connect_error


def make_flow_client_factory(nodes: dict[str, FakeNodeSpec]):
    def factory(address, port, password, *, noise_psk=None, expected_name=None, **_kwargs):
        spec = nodes.get(address)
        cli = MagicMock()
        cli.address = address
        cli.port = port
        cli.api_version = APIVersion(1, 13)
        cli.disconnect = AsyncMock()

        async def _connect(login=False):
            if spec is None:
                raise APIConnectionError(f"cannot reach {address}")
            if spec.connect_error is not None:
                raise spec.connect_error
            if spec.uses_noise:
                if not noise_psk:
                    raise RequiresEncryptionAPIError("Encryption key required")
                if noise_psk != spec.noise_psk:
                    raise InvalidEncryptionKeyAPIError(
                        "Invalid encryption key", received_name=spec.device_info.name
                    )
            if login and spec.password and password != spec.password:
                raise InvalidAuthAPIError("Invalid password")

        async def _device_info():
            if spec is None:
                raise APIConnectionError("not connected")
            return spec.device_info

        cli.connect = AsyncMock(side_effect=_connect)
        cli.device_info = AsyncMock(side_effect=_device_info)
        cli.list_entities_services = AsyncMock(return_value=([], []))
        return cli

    return factory


async def run_flows(hass: HomeAssistant) -> dict[str, Any]:
    nodes = {
        "plain.local": FakeNodeSpec(
            device_info=model.DeviceInfo(
                uses_password=False,
                name="plain_node",
                friendly_name="Plain Node",
                mac_address="AA:BB:CC:00:00:01",
                esphome_version="2026.2.0",
            )
        ),
        "noise.local": FakeNodeSpec(
            device_info=model.DeviceInfo(
                uses_password=False,
                name="noise_node",
                friendly_name="Noise Node",
                mac_address="AA:BB:CC:00:00:02",
                esphome_version="2026.2.0",
            ),
            uses_noise=True,
            noise_psk=PSK_VALID_1,
        ),
        "pwd.local": FakeNodeSpec(
            device_info=model.DeviceInfo(
                uses_password=True,
                name="pwd_node",
                friendly_name="Pwd Node",
                mac_address="AA:BB:CC:00:00:03",
                esphome_version="2026.2.0",
            ),
            password="secret",
        ),
        "zcplain.local": FakeNodeSpec(
            device_info=model.DeviceInfo(
                uses_password=False,
                name="zc_plain",
                friendly_name="ZC Plain",
                mac_address="AA:BB:CC:00:00:04",
                esphome_version="2026.2.0",
            )
        ),
        "zcplain-new.local": FakeNodeSpec(
            device_info=model.DeviceInfo(
                uses_password=False,
                name="zc_plain",
                friendly_name="ZC Plain",
                mac_address="AA:BB:CC:00:00:04",
                esphome_version="2026.2.0",
            )
        ),
        "zcnoise.local": FakeNodeSpec(
            device_info=model.DeviceInfo(
                uses_password=False,
                name="zc_noise",
                friendly_name="ZC Noise",
                mac_address="AA:BB:CC:00:00:05",
                esphome_version="2026.2.0",
            ),
            uses_noise=True,
            noise_psk=PSK_VALID_1,
        ),
        "conflict.local": FakeNodeSpec(
            device_info=model.DeviceInfo(
                uses_password=False,
                name="plain_node",
                friendly_name="Plain Node Replaced",
                mac_address="AA:BB:CC:00:00:99",
                esphome_version="2026.2.0",
            )
        ),
    }

    factory = make_flow_client_factory(nodes)
    results: dict[str, Any] = {}
    ids: dict[str, str] = {}

    class NoConnectReconnect(ReconnectLogic):
        def stop_callback(self) -> None:
            self._is_stopped = True

        async def stop(self) -> None:
            self.stop_callback()

        async def _try_connect(self) -> bool:
            return True

    with (
        patch("homeassistant.components.esphome.config_flow.APIClient", side_effect=factory),
        patch("homeassistant.components.esphome.manager.APIClient", side_effect=factory),
        patch("homeassistant.components.esphome.manager.ReconnectLogic", NoConnectReconnect),
        patch("homeassistant.components.zeroconf.async_get_instance", return_value=MagicMock()),
        patch(
            "homeassistant.components.esphome.config_flow.zeroconf.async_get_instance",
            return_value=MagicMock(),
        ),
    ):
        async def do_http(steps):
            out = []
            last_id = None
            for op, path, body in steps:
                p = path.replace("@last", last_id or "")
                st, rep = await rest(hass, op, p, body)
                await hass.async_block_till_done(wait_background_tasks=True)
                if isinstance(rep, dict) and "flow_id" in rep:
                    last_id = rep["flow_id"]
                out.append(normalize({"status": st, "body": rep}, ids))
            return out

        results["user_plain"] = await do_http(
            [
                ("POST", "flow", {"handler": "esphome"}),
                ("POST", "flow/@last", {"host": "bad.local", "port": 6053}),
                ("POST", "flow/@last", {"host": "plain.local", "port": 6053}),
            ]
        )

        results["user_noise"] = await do_http(
            [
                ("POST", "flow", {"handler": "esphome"}),
                ("POST", "flow/@last", {"host": "noise.local", "port": 6053}),
                ("POST", "flow/@last", {"noise_psk": "invalid"}),
                ("POST", "flow/@last", {"noise_psk": PSK_VALID_1}),
            ]
        )

        results["user_password"] = await do_http(
            [
                ("POST", "flow", {"handler": "esphome"}),
                ("POST", "flow/@last", {"host": "pwd.local", "port": 6053}),
                ("POST", "flow/@last", {"password": "wrong"}),
                ("POST", "flow/@last", {"password": "secret"}),
            ]
        )

        nodes["10.0.0.4"] = nodes["zcplain.local"]
        nodes["10.0.0.44"] = nodes["zcplain-new.local"]
        nodes["10.0.0.5"] = nodes["zcnoise.local"]

        from ipaddress import ip_address  # noqa: PLC0415

        cfg_view = views.ConfigManagerFlowIndexView(hass.config_entries.flow)

        zc1 = await hass.config_entries.flow.async_init(
            DOMAIN,
            context={"source": config_entries.SOURCE_ZEROCONF},
            data=ZeroconfServiceInfo(
                ip_address=ip_address("10.0.0.4"),
                ip_addresses=[ip_address("10.0.0.4")],
                port=6053,
                hostname="zcplain.local.",
                type="_esphomelib._tcp.local.",
                name="zc_plain._esphomelib._tcp.local.",
                properties={"mac": "aabbcc000004", "friendly_name": "ZC Plain"},
            ),
        )
        _, zc1_confirm = await rest(hass, "POST", f"flow/{zc1['flow_id']}", {})
        zc2_ip_update = await hass.config_entries.flow.async_init(
            DOMAIN,
            context={"source": config_entries.SOURCE_ZEROCONF},
            data=ZeroconfServiceInfo(
                ip_address=ip_address("10.0.0.44"),
                ip_addresses=[ip_address("10.0.0.44")],
                port=6053,
                hostname="zcplain-new.local.",
                type="_esphomelib._tcp.local.",
                name="zc_plain._esphomelib._tcp.local.",
                properties={"mac": "aabbcc000004", "friendly_name": "ZC Plain"},
            ),
        )
        results["zeroconf_plain"] = normalize([view_json(cfg_view, zc1), zc1_confirm, view_json(cfg_view, zc2_ip_update)], ids)

        zc_noise = await hass.config_entries.flow.async_init(
            DOMAIN,
            context={"source": config_entries.SOURCE_ZEROCONF},
            data=ZeroconfServiceInfo(
                ip_address=ip_address("10.0.0.5"),
                ip_addresses=[ip_address("10.0.0.5")],
                port=6053,
                hostname="zcnoise.local.",
                type="_esphomelib._tcp.local.",
                name="zc_noise._esphomelib._tcp.local.",
                properties={"mac": "aabbcc000005", "friendly_name": "ZC Noise", "api_encryption": "Noise_NNpsk0_25519_ChaChaPoly_SHA256"},
            ),
        )
        _, zc_noise_confirm = await rest(hass, "POST", f"flow/{zc_noise['flow_id']}", {})
        _, zc_noise_key = await rest(hass, "POST", f"flow/{zc_noise['flow_id']}", {"noise_psk": PSK_VALID_1})
        results["zeroconf_noise"] = normalize([view_json(cfg_view, zc_noise), zc_noise_confirm, zc_noise_key], ids)

        # Reauth + Reconfigure + Options
        noise_entry = next(e for e in hass.config_entries.async_entries(DOMAIN) if e.unique_id == "aa:bb:cc:00:00:02")
        nodes["noise.local"].noise_psk = PSK_VALID_2
        reauth_start = await hass.config_entries.flow.async_init(
            DOMAIN,
            context={"source": config_entries.SOURCE_REAUTH, "entry_id": noise_entry.entry_id},
            data=noise_entry.data,
        )
        _, reauth_bad = await rest(hass, "POST", f"flow/{reauth_start['flow_id']}", {"noise_psk": PSK_VALID_1})
        _, reauth_ok = await rest(hass, "POST", f"flow/{reauth_start['flow_id']}", {"noise_psk": PSK_VALID_2})
        results["reauth"] = normalize([view_json(cfg_view, reauth_start), reauth_bad, reauth_ok], ids)

        plain_entry = next(e for e in hass.config_entries.async_entries(DOMAIN) if e.unique_id == "aa:bb:cc:00:00:01")
        nodes["plain2.local"] = FakeNodeSpec(
            device_info=model.DeviceInfo(
                uses_password=False,
                name="plain_node",
                friendly_name="Plain Node",
                mac_address="AA:BB:CC:00:00:01",
                esphome_version="2026.2.0",
            )
        )
        reconf_start = await hass.config_entries.flow.async_init(
            DOMAIN,
            context={"source": config_entries.SOURCE_RECONFIGURE, "entry_id": plain_entry.entry_id},
        )
        _, reconf_ok = await rest(hass, "POST", f"flow/{reconf_start['flow_id']}", {"host": "plain2.local", "port": 6053})
        results["reconfigure"] = normalize([view_json(cfg_view, reconf_start), reconf_ok], ids)

        # Name conflict overwrite
        results["name_conflict"] = await do_http(
            [
                ("POST", "flow", {"handler": "esphome"}),
                ("POST", "flow/@last", {"host": "conflict.local", "port": 6053}),
                ("POST", "flow/@last", {"next_step_id": "name_conflict_overwrite"}),
            ]
        )

        # Options flow on noise_entry (plain_entry was overwritten above).
        _, opt_init = await rest(hass, "POST", "options/flow", {"handler": noise_entry.entry_id})
        _, opt_save = await rest(
            hass,
            "POST",
            f"options/flow/{opt_init['flow_id']}",
            {CONF_ALLOW_SERVICE_CALLS: True, "subscribe_logs": True},
        )
        results["options"] = normalize([opt_init, opt_save], ids)

        results["entries"] = normalize(
            sorted(
                [
                    {
                        "title": e.title,
                        "unique_id": e.unique_id,
                        "data": dict(e.data),
                        "options": dict(e.options),
                        "source": e.source,
                    }
                    for e in hass.config_entries.async_entries(DOMAIN)
                ],
                key=lambda x: x["unique_id"] or "",
            ),
            ids,
        )

        for e in list(hass.config_entries.async_entries(DOMAIN)):
            await hass.config_entries.async_remove(e.entry_id)
        await hass.async_block_till_done(wait_background_tasks=True)

    return results


def build_device_fixture() -> dict[str, Any]:
    device_info = model.DeviceInfo(
        uses_password=False,
        name="golden_node",
        friendly_name="Golden Node",
        mac_address="AA:BB:CC:DD:EE:01",
        manufacturer="Espressif",
        model="ESP32-S3",
        esphome_version="2026.2.0",
        compilation_time="2026-02-01 12:00:00",
        project_name="hago.golden",
        project_version="1.0",
        webserver_port=80,
        suggested_area="Office",
        has_deep_sleep=True,
        devices=[
            model.SubDeviceInfo(device_id=1001, name="Relay Board", area_id=0),
            model.SubDeviceInfo(device_id=1002, name="Child Module", area_id=0),
        ],
    )

    services = [
        model.UserService(
            name="ping_device",
            key=9001,
            args=[
                model.UserServiceArg(name="msg", type=model.UserServiceArgType.STRING),
                model.UserServiceArg(name="count", type=model.UserServiceArgType.INT),
            ],
        )
    ]

    infos = [
        model.BinarySensorInfo(object_id="door", key=1, name="Door", device_class="door"),
        model.BinarySensorInfo(object_id="status", key=2, name="Status", is_status_binary_sensor=True, entity_category=model.EntityCategory.DIAGNOSTIC),
        model.SensorInfo(
            object_id="temp",
            key=4,
            name="Temperature",
            unit_of_measurement="°C",
            accuracy_decimals=2,
            device_class="temperature",
            state_class=model.SensorStateClass.MEASUREMENT,
        ),
        model.TextSensorInfo(object_id="firmware", key=5, name="Firmware Info", entity_category=model.EntityCategory.DIAGNOSTIC),
        model.SwitchInfo(object_id="relay", key=6, name="Relay", device_id=1001),
        model.ButtonInfo(object_id="reboot", key=7, name="Reboot", device_class="restart"),
        model.NumberInfo(object_id="target_pct", key=8, name="Target Pct", min_value=0.0, max_value=100.0, step=5.0, mode=model.NumberMode.SLIDER, unit_of_measurement="%"),
        model.SelectInfo(object_id="mode", key=9, name="Mode", options=["auto", "eco", "boost"]),
        model.TextInfo(object_id="label", key=10, name="Label", mode=model.TextMode.TEXT, min_length=1, max_length=32),
        model.LightInfo(
            object_id="lamp",
            key=11,
            name="Lamp",
            supported_color_modes=[model.ColorMode.RGB, model.ColorMode.COLOR_TEMPERATURE],
            min_mireds=153.0,
            max_mireds=500.0,
            effects=["None", "Pulse"],
        ),
        model.CoverInfo(object_id="blind", key=12, name="Blind", supports_position=True, supports_tilt=True, supports_stop=True, device_class="blind"),
        model.FanInfo(object_id="fan", key=13, name="Fan", supports_oscillation=True, supports_speed=True, supports_direction=True, supported_speed_count=100, supported_preset_modes=["Sleep", "Turbo"]),
        model.ClimateInfo(
            object_id="thermostat",
            key=14,
            name="Thermostat",
            feature_flags=int(
                model.ClimateFeature.SUPPORTS_CURRENT_TEMPERATURE
                | model.ClimateFeature.SUPPORTS_TWO_POINT_TARGET_TEMPERATURE
                | model.ClimateFeature.SUPPORTS_ACTION
            ),
            supports_current_temperature=True,
            supports_two_point_target_temperature=True,
            supports_action=True,
            supported_modes=[model.ClimateMode.OFF, model.ClimateMode.HEAT, model.ClimateMode.COOL, model.ClimateMode.HEAT_COOL],
            supported_fan_modes=[model.ClimateFanMode.AUTO, model.ClimateFanMode.LOW, model.ClimateFanMode.HIGH],
            supported_swing_modes=[model.ClimateSwingMode.OFF, model.ClimateSwingMode.BOTH],
            supported_presets=[model.ClimatePreset.NONE, model.ClimatePreset.HOME, model.ClimatePreset.AWAY],
            supported_custom_presets=["EcoPlus"],
            visual_min_temperature=10.0,
            visual_max_temperature=32.0,
            visual_target_temperature_step=0.5,
            visual_current_temperature_step=0.5,
        ),
        model.ValveInfo(object_id="water_valve", key=15, name="Water Valve", supports_position=True, supports_stop=True, device_class="water"),
        model.LockInfo(object_id="front_lock", key=16, name="Front Lock", supports_open=True, requires_code=True, code_format="^\\d{4}$"),
        model.WaterHeaterInfo(
            object_id="boiler",
            key=17,
            name="Boiler",
            min_temperature=35.0,
            max_temperature=75.0,
            target_temperature_step=1.0,
            supported_modes=[model.WaterHeaterMode.OFF, model.WaterHeaterMode.ECO, model.WaterHeaterMode.ELECTRIC],
            supported_features=int(model.WaterHeaterFeature.SUPPORTS_ON_OFF | model.WaterHeaterFeature.SUPPORTS_AWAY_MODE),
        ),
        model.DateInfo(object_id="sched_date", key=18, name="Schedule Date"),
        model.TimeInfo(object_id="sched_time", key=19, name="Schedule Time"),
        model.DateTimeInfo(object_id="sched_dt", key=20, name="Schedule DateTime"),
        model.EventInfo(object_id="doorbell", key=21, name="Doorbell", device_class="doorbell", event_types=["ring", "long_press"]),
        model.UpdateInfo(object_id="ota", key=22, name="Firmware Update", device_class="firmware"),
        model.AlarmControlPanelInfo(
            object_id="alarm",
            key=23,
            name="House Alarm",
            supported_features=int(
                model.AlarmControlPanelEntityFeature.ARM_HOME
                | model.AlarmControlPanelEntityFeature.ARM_AWAY
                | model.AlarmControlPanelEntityFeature.ARM_NIGHT
                | model.AlarmControlPanelEntityFeature.TRIGGER
            ),
            requires_code=True,
            requires_code_to_arm=True,
        ),
        model.CameraInfo(object_id="cam", key=24, name="Front Cam"),
    ]

    initial_states = [
        model.BinarySensorState(key=1, state=False),
        model.BinarySensorState(key=2, state=True),
        model.SensorState(key=4, state=21.5),
        model.TextSensorState(key=5, state="v1.0.0"),
        model.SwitchState(key=6, state=False, device_id=1001),
        model.NumberState(key=8, state=50.0),
        model.SelectState(key=9, state="auto"),
        model.TextState(key=10, state="hello"),
        model.LightState(key=11, state=True, brightness=0.5, color_mode=model.ColorMode.RGB, red=1.0, green=0.5, blue=0.25, effect="None"),
        model.CoverState(key=12, position=0.75, tilt=0.5, current_operation=model.CoverOperation.IDLE),
        model.FanState(key=13, state=True, speed_level=50, oscillating=False, direction=model.FanDirection.FORWARD, preset_mode="Sleep"),
        model.ClimateState(
            key=14,
            mode=model.ClimateMode.HEAT_COOL,
            action=model.ClimateAction.IDLE,
            current_temperature=21.0,
            target_temperature_low=19.0,
            target_temperature_high=24.0,
            fan_mode=model.ClimateFanMode.AUTO,
            swing_mode=model.ClimateSwingMode.OFF,
            preset=model.ClimatePreset.HOME,
        ),
        model.ValveState(key=15, position=1.0, current_operation=model.ValveOperation.IDLE),
        model.LockEntityState(key=16, state=model.LockState.LOCKED),
        model.WaterHeaterState(key=17, current_temperature=48.0, target_temperature=55.0, mode=model.WaterHeaterMode.ECO, state=int(model.WaterHeaterStateFlag.ON)),
        model.DateState(key=18, year=2026, month=11, day=23),
        model.TimeState(key=19, hour=8, minute=30, second=0),
        model.DateTimeState(key=20, epoch_seconds=1795422600),
        model.UpdateState(key=22, current_version="2026.2.0", latest_version="2026.3.0", title="ESPHome FW", release_summary="Bug fixes"),
        model.AlarmControlPanelEntityState(key=23, state=model.AlarmControlPanelState.DISARMED),
    ]

    return {
        "device_info": device_info,
        "services": services,
        "infos": infos,
        "initial_states": initial_states,
    }


def record_device_snapshot(hass: HomeAssistant, entry_id: str, ids: dict[str, str]) -> dict[str, Any]:
    states = []
    for s in sorted(hass.states.async_all(PLATFORMS), key=lambda s: s.entity_id):
        st = s.state
        if s.domain in ("button", "event") and st not in ("unknown", "unavailable"):
            st = f"{{{s.domain}_ts}}"
        attrs = plain(dict(s.attributes))
        if s.domain == "camera":
            if "access_token" in attrs:
                attrs["access_token"] = "{token}"
            if "entity_picture" in attrs:
                attrs["entity_picture"] = re.sub(r"token=\w+", "token={token}", attrs["entity_picture"])
        states.append([s.entity_id, st, attrs])

    ents = []
    for e in sorted(er.async_get(hass).entities.values(), key=lambda e: e.entity_id):
        if e.platform != DOMAIN or e.config_entry_id != entry_id:
            continue
        ents.append(
            {
                "entity_id": e.entity_id,
                "unique_id": e.unique_id,
                "device_id": e.device_id,
                "disabled_by": e.disabled_by and str(e.disabled_by),
                "entity_category": e.entity_category and str(e.entity_category),
                "original_name": e.original_name,
                "has_entity_name": e.has_entity_name,
                "original_icon": e.original_icon,
                "original_device_class": e.original_device_class,
            }
        )

    devs = []
    for d in sorted(dr.async_entries_for_config_entry(dr.async_get(hass), entry_id), key=lambda d: sorted(d.identifiers)):
        devs.append(
            {
                "id": d.id,
                "identifiers": sorted(list(i) for i in d.identifiers),
                "connections": sorted(list(c) for c in d.connections),
                "name": d.name,
                "manufacturer": d.manufacturer,
                "model": d.model,
                "sw_version": d.sw_version,
                "hw_version": d.hw_version,
                "configuration_url": d.configuration_url,
                "via_device_id": d.via_device_id,
            }
        )

    esphome_services = sorted(hass.services.async_services_for_domain(DOMAIN).keys())
    return normalize(
        {
            "states": states,
            "entities": ents,
            "devices": devs,
            "esphome_services": esphome_services,
        },
        ids,
    )


async def run_device_parity(hass: HomeAssistant) -> dict[str, Any]:
    fix = build_device_fixture()
    commands: list[dict[str, Any]] = []
    ha_states_sent: list[list[Any]] = []
    custom_events: list[dict[str, Any]] = []
    callbacks: dict[str, Any] = {}

    hass.states.async_set("sensor.ha_outside_temp", "17.2", {"unit_of_measurement": "°C"})
    hass.bus.async_listen(
        "esphome.golden_event",
        callback(lambda e: custom_events.append({"event_type": e.event_type, "data": plain(e.data)})),
    )

    cli = MagicMock()
    cli.address = "10.0.0.100"
    cli.port = 6053
    cli.api_version = APIVersion(1, 13)
    cli.connect = AsyncMock()
    cli.disconnect = AsyncMock()
    cli.device_info = AsyncMock(return_value=fix["device_info"])
    cli.device_info_and_list_entities = AsyncMock(return_value=(fix["device_info"], fix["infos"], fix["services"]))
    cli.list_entities_services = AsyncMock(return_value=(fix["infos"], fix["services"]))
    cli.device_capabilities_compat = AsyncMock(return_value=model.DeviceCapabilities())
    cli.subscribe_logs = lambda *_a, **_kw: (lambda: None)

    def _sub(*, on_state, on_service_call, on_state_sub, on_state_request):
        callbacks["on_state"] = on_state
        callbacks["on_service_call"] = on_service_call
        callbacks["on_state_sub"] = on_state_sub
        callbacks["on_state_request"] = on_state_request
        for st in fix["initial_states"]:
            on_state(st)

    cli.subscribe_home_assistant_states_and_services = _sub

    def rec_cmd(op):
        def _fn(*args, **kwargs):
            commands.append({"op": op, "args": plain(list(args)), "kwargs": plain(kwargs)})
        return _fn

    for name in (
        "switch_command",
        "button_command",
        "number_command",
        "select_command",
        "text_command",
        "light_command",
        "cover_command",
        "fan_command",
        "climate_command",
        "valve_command",
        "lock_command",
        "water_heater_command",
        "date_command",
        "time_command",
        "datetime_command",
        "update_command",
        "alarm_control_panel_command",
        "execute_service",
    ):
        setattr(cli, name, AsyncMock(side_effect=rec_cmd(name)) if name == "execute_service" else rec_cmd(name))

    def _req_single_img():
        commands.append({"op": "request_single_image", "args": [], "kwargs": {}})
        callbacks["on_state"](model.CameraState(key=24, data=b"JPEGDATA123"))

    cli.request_single_image = _req_single_img
    cli.send_home_assistant_state = lambda entity_id, attribute, state: ha_states_sent.append(
        [entity_id, attribute, state]
    )

    try_connect_done = asyncio.Event()

    class ScriptedReconnectLogic(ReconnectLogic):
        def __init__(self, *args: Any, **kwargs: Any) -> None:
            super().__init__(*args, **kwargs)
            callbacks["on_disconnect"] = kwargs["on_disconnect"]
            callbacks["on_connect"] = kwargs["on_connect"]

        def stop_callback(self) -> None:
            self._is_stopped = True

        async def stop(self) -> None:
            self.stop_callback()

        async def _try_connect(self) -> bool:
            try:
                await callbacks["on_connect"]()
            finally:
                try_connect_done.set()
            return True

    # Seed entry without starting setup until APIClient / ReconnectLogic patches are active.
    entry = MockConfigEntry(
        version=1,
        minor_version=1,
        domain=DOMAIN,
        title="Golden Node",
        data={CONF_HOST: "10.0.0.100", CONF_PORT: 6053, CONF_PASSWORD: "", CONF_DEVICE_NAME: "golden_node"},
        options={CONF_ALLOW_SERVICE_CALLS: True},
        source=config_entries.SOURCE_USER,
        unique_id="aa:bb:cc:dd:ee:01",
    )
    entry.add_to_hass(hass)

    ids: dict[str, str] = {}
    steps_out = []

    with (
        patch("homeassistant.components.esphome.manager.APIClient", return_value=cli),
        patch("homeassistant.components.esphome.manager.ReconnectLogic", ScriptedReconnectLogic),
        patch("homeassistant.components.zeroconf.async_get_instance", new=AsyncMock(return_value=MagicMock())),
    ):
        assert await hass.config_entries.async_setup(entry.entry_id)
        async with asyncio.timeout(5):
            await try_connect_done.wait()
        await hass.async_block_till_done(wait_background_tasks=True)
        steps_out.append({"step": "connect_initial", **record_device_snapshot(hass, entry.entry_id, ids)})

        # Step 2: push states + event + HA state subscription + device->HA event
        callbacks["on_state"](model.SensorState(key=4, state=22.75))
        callbacks["on_state"](model.Event(key=21, event_type="ring"))
        callbacks["on_service_call"](
            model.HomeassistantServiceCall(
                service="esphome.golden_event",
                is_event=True,
                data={"button": "A", "clicks": "2"},
            )
        )
        callbacks["on_state_sub"]("sensor.ha_outside_temp", None)
        callbacks["on_state_request"]("sensor.ha_outside_temp", None)
        hass.states.async_set("sensor.ha_outside_temp", "18.9", {"unit_of_measurement": "°C"})
        await hass.async_block_till_done(wait_background_tasks=True)
        steps_out.append(
            {
                "step": "push_and_ha_bridge",
                "events": normalize(list(custom_events), ids),
                "ha_states_sent": list(ha_states_sent),
                **record_device_snapshot(hass, entry.entry_id, ids),
            }
        )

        # Step 3: call HA entity services + user service + camera image
        service_calls = [
            ("switch", "turn_on", {"entity_id": "switch.relay_board_relay"}),
            ("button", "press", {"entity_id": "button.office_golden_node_reboot"}),
            ("number", "set_value", {"entity_id": "number.office_golden_node_target_pct", "value": 75}),
            ("select", "select_option", {"entity_id": "select.office_golden_node_mode", "option": "boost"}),
            ("text", "set_value", {"entity_id": "text.office_golden_node_label", "value": "world"}),
            ("light", "turn_on", {"entity_id": "light.office_golden_node_lamp", "brightness": 128, "rgb_color": [10, 20, 30]}),
            ("cover", "set_cover_position", {"entity_id": "cover.office_golden_node_blind", "position": 40}),
            ("fan", "set_percentage", {"entity_id": "fan.office_golden_node_fan", "percentage": 80}),
            ("climate", "set_temperature", {"entity_id": "climate.office_golden_node_thermostat", "target_temp_low": 20.0, "target_temp_high": 25.0}),
            ("valve", "set_valve_position", {"entity_id": "valve.office_golden_node_water_valve", "position": 50}),
            ("lock", "lock", {"entity_id": "lock.office_golden_node_front_lock", "code": "1234"}),
            ("water_heater", "set_operation_mode", {"entity_id": "water_heater.office_golden_node_boiler", "operation_mode": "electric"}),
            ("date", "set_value", {"entity_id": "date.office_golden_node_schedule_date", "date": "2026-12-01"}),
            ("time", "set_value", {"entity_id": "time.office_golden_node_schedule_time", "time": "09:15:30"}),
            ("datetime", "set_value", {"entity_id": "datetime.office_golden_node_schedule_datetime", "datetime": "2026-12-01T09:15:30+00:00"}),
            ("update", "install", {"entity_id": "update.office_golden_node_firmware_update"}),
            ("alarm_control_panel", "alarm_arm_away", {"entity_id": "alarm_control_panel.office_golden_node_house_alarm", "code": "1234"}),
            (DOMAIN, "golden_node_ping_device", {"msg": "hi", "count": 3}),
        ]
        commands.clear()
        for dom, srv, data in service_calls:
            await hass.services.async_call(dom, srv, data, blocking=True)
        img = await camera.async_get_image(hass, "camera.office_golden_node_front_cam")
        await hass.async_block_till_done(wait_background_tasks=True)
        steps_out.append(
            {
                "step": "call_services",
                "commands": list(commands),
                "camera_image": img.content.decode("ascii"),
            }
        )

        # Step 4: unexpected disconnect -> unavailable
        await callbacks["on_disconnect"](False)
        await hass.async_block_till_done(wait_background_tasks=True)
        steps_out.append({"step": "disconnect_unexpected", **record_device_snapshot(hass, entry.entry_id, ids)})

        # Step 5: reconnect + deep sleep expected disconnect
        await callbacks["on_connect"]()
        callbacks["on_state"](model.SensorState(key=4, state=23.25))
        await hass.async_block_till_done(wait_background_tasks=True)
        await callbacks["on_disconnect"](True)
        await hass.async_block_till_done(wait_background_tasks=True)
        steps_out.append({"step": "disconnect_expected_deepsleep", **record_device_snapshot(hass, entry.entry_id, ids)})

    return {
        "fixture": {
            "device_info": plain(fix["device_info"]),
            "services": plain(fix["services"]),
        },
        "steps": steps_out,
    }


async def run_all() -> dict[str, Any]:
    with tempfile.TemporaryDirectory() as tmp:
        os.makedirs(os.path.join(tmp, ".storage"))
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
        await translation.async_load_integrations(hass, {"homeassistant", "esphome"})

        # Mock ESPHome component dependencies so async_setup_component succeeds offline.
        for dep in ("assist_pipeline", "bluetooth", "intent", "ffmpeg", "zeroconf"):
            mock_integration(hass, MockModule(dep, async_setup=AsyncMock(return_value=True)))
            hass.config.components.add(dep)

        fake_out_srv = MagicMock()
        fake_out_srv.register.return_value = lambda: None
        with (
            patch(
                "homeassistant.components.esphome.outgoing_connection.OutgoingConnectionServer",
                return_value=fake_out_srv,
            ),
            patch("homeassistant.components.esphome.assist_satellite.async_setup", AsyncMock()),
            patch("homeassistant.components.esphome.ffmpeg_proxy.async_setup"),
            patch("homeassistant.components.esphome.dashboard.async_setup", AsyncMock()),
            patch("homeassistant.components.bluetooth.async_remove_scanner"),
            patch("homeassistant.components.esphome.async_remove_scanner"),
        ):
            assert await async_setup_component(hass, "network", {})
            assert await async_setup_component(hass, DOMAIN, {})
            assert await async_setup_component(hass, "camera", {})
            await hass.async_start()
            await hass.async_block_till_done(wait_background_tasks=True)

            flows = await run_flows(hass)
            device = await run_device_parity(hass)
            await hass.async_stop(force=True)
            return {"flows": flows, "device": device}


def main():
    out_path = sys.argv[1]
    res = asyncio.run(run_all())
    os.makedirs(os.path.dirname(os.path.abspath(out_path)), exist_ok=True)
    with open(out_path, "w", encoding="utf-8") as f:
        json.dump(res, f, indent=1, ensure_ascii=False, sort_keys=True)
        f.write("\n")


if __name__ == "__main__":
    main()
