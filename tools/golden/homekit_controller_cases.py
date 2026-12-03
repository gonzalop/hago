"""Generate differential golden for homekit_controller platforms from real HA Core.

Runs real Home Assistant Core's homekit_controller entity classes
(light, switch, lock, cover, fan) against synthetic HAP accessory JSON
snapshots, executes service calls, and records exact HA states,
attributes, and HAP put_characteristics payloads.
"""

from __future__ import annotations

import asyncio
import json
import sys
import tempfile
import types
from pathlib import Path
from typing import Any

# homekit_controller.connection imports homeassistant.components.thread (which
# pulls python_otbr_api for Thread CoAP). Stub it so the golden generator runs
# without Thread dependencies.
_thread_mod = types.ModuleType("homeassistant.components.thread")
_thread_mod.async_get_preferred_dataset = None  # type: ignore[attr-defined]
sys.modules.setdefault("homeassistant.components.thread", _thread_mod)

from aiohomekit.model import Accessories

from homeassistant.components import cover, fan, light, lock, switch
from homeassistant.components.homekit_controller.cover import (
    HomeKitGarageDoorCover,
    HomeKitWindow,
    HomeKitWindowCover,
)
from homeassistant.components.homekit_controller.fan import (
    HomeKitAirPurifer,
    HomeKitFanV1,
    HomeKitFanV2,
)
from homeassistant.components.homekit_controller.light import HomeKitLight
from homeassistant.components.homekit_controller.lock import HomeKitLock
from homeassistant.components.homekit_controller.switch import (
    HomeKitFaucet,
    HomeKitSwitch,
    HomeKitValve,
)
from homeassistant import bootstrap, config_entries, loader
from homeassistant.core import HomeAssistant
from homeassistant.helpers import entity_platform
from homeassistant.setup import async_setup_component

HKID = "aa:bb:cc:dd:ee:01"


class FakeEntityMap:
    def __init__(self, accs: Accessories) -> None:
        self._accs = accs

    def aid(self, aid: int):
        return self._accs.aid(aid)


class FakePairing:
    def __init__(self, accs: Accessories) -> None:
        self.accessories = accs
        self.is_connected = True
        self.is_available = True
        self.puts: list[list[tuple[int, int, Any]]] = []

    async def put_characteristics(
        self, characteristics: list[tuple[int, int, Any]]
    ) -> dict[tuple[int, int], Any]:
        self.puts.append(list(characteristics))
        for aid, iid, val in characteristics:
            char = self.accessories.aid(aid).characteristics.iid(iid)
            char.value = val
        return {}


class FakeHKDevice:
    """Minimal stand-in for homekit_controller.connection.HKDevice."""

    def __init__(self, hass: HomeAssistant, accs: Accessories) -> None:
        self.hass = hass
        self.unique_id = HKID
        self.entity_map = FakeEntityMap(accs)
        self.pairing = FakePairing(accs)
        self.available = True
        self.pollable_characteristics: list[tuple[int, int]] = []
        self.listeners: set[Any] = set()
        self.accessories = accs
        self.child_devices: dict[tuple[int, int], Any] = {}

    @property
    def signal_state_updated(self) -> str:
        return f"homekit_controller_{self.unique_id}_state_updated"

    def device_info_for_accessory(self, accessory: Any) -> None:
        return None

    def child_device_info(self, aid: int, iid: int) -> None:
        return None

    def add_pollable_characteristics(self, chars: list[tuple[int, int]]) -> None:
        self.pollable_characteristics.extend(chars)

    def remove_pollable_characteristics(self, aid: int) -> None:
        pass

    def add_watchable_characteristics(self, chars: list[tuple[int, int]]) -> None:
        pass

    @property
    def signal_config_changed(self) -> str:
        return f"homekit_controller_{self.unique_id}_config_changed"

    def async_subscribe(self, chars: Any, cb: Any) -> Any:
        return lambda: None

    def async_subscribe_config_changed(self, cb: Any) -> Any:
        return lambda: None

    def async_subscribe_availability(self, cb: Any) -> Any:
        return lambda: None

    def remove_watchable_characteristics(self, aid: int) -> None:
        pass

    async def put_characteristics(
        self, characteristics: list[tuple[int, int, Any]]
    ) -> None:
        await self.pairing.put_characteristics(characteristics)

    async def async_request_update(self) -> None:
        pass


def make_accessories() -> list[dict[str, Any]]:
    """HAP /accessories JSON covering light, switch, lock, cover, and fan."""
    pr = ["pr"]
    pr_pw_ev = ["pr", "pw", "ev"]
    pr_ev = ["pr", "ev"]
    pw = ["pw"]

    def acc_info(name: str, model: str) -> dict[str, Any]:
        return {
            "iid": 1,
            "type": "3E",
            "characteristics": [
                {"iid": 2, "type": "23", "value": name, "format": "string", "perms": pr},
                {"iid": 3, "type": "20", "value": "Acme", "format": "string", "perms": pr},
                {"iid": 4, "type": "21", "value": model, "format": "string", "perms": pr},
                {"iid": 5, "type": "30", "value": f"SN-{model}", "format": "string", "perms": pr},
            ],
        }

    return [
        # AID 1: HS + brightness lightbulb (also supports color_temp via HS)
        {
            "aid": 1,
            "services": [
                acc_info("Color Bulb", "BulbHS"),
                {
                    "iid": 10,
                    "type": "43",
                    "characteristics": [
                        {"iid": 11, "type": "25", "value": True, "format": "bool", "perms": pr_pw_ev},
                        {"iid": 12, "type": "8", "value": 50, "format": "int", "perms": pr_pw_ev, "minValue": 0, "maxValue": 100},
                        {"iid": 13, "type": "13", "value": 120.0, "format": "float", "perms": pr_pw_ev, "minValue": 0, "maxValue": 360, "minStep": 1},
                        {"iid": 14, "type": "2F", "value": 80.0, "format": "float", "perms": pr_pw_ev, "minValue": 0, "maxValue": 100, "minStep": 1},
                    ],
                },
            ],
        },
        # AID 2: CT + brightness lightbulb
        {
            "aid": 2,
            "services": [
                acc_info("Warm Bulb", "BulbCT"),
                {
                    "iid": 10,
                    "type": "43",
                    "characteristics": [
                        {"iid": 11, "type": "25", "value": True, "format": "bool", "perms": pr_pw_ev},
                        {"iid": 12, "type": "8", "value": 100, "format": "int", "perms": pr_pw_ev, "minValue": 0, "maxValue": 100},
                        {"iid": 13, "type": "CE", "value": 250, "format": "uint32", "perms": pr_pw_ev, "minValue": 140, "maxValue": 500},
                    ],
                },
            ],
        },
        # AID 3: On/Off lightbulb
        {
            "aid": 3,
            "services": [
                acc_info("Porch Light", "BulbOnOff"),
                {
                    "iid": 10,
                    "type": "43",
                    "characteristics": [
                        {"iid": 11, "type": "25", "value": False, "format": "bool", "perms": pr_pw_ev},
                    ],
                },
            ],
        },
        # AID 4: Outlet (switch + outlet_in_use)
        {
            "aid": 4,
            "services": [
                acc_info("Desk Plug", "Outlet1"),
                {
                    "iid": 10,
                    "type": "47",
                    "characteristics": [
                        {"iid": 11, "type": "25", "value": True, "format": "bool", "perms": pr_pw_ev},
                        {"iid": 12, "type": "26", "value": True, "format": "bool", "perms": pr_ev},
                    ],
                },
            ],
        },
        # AID 5: Valve (switch with Active + InUse + IsConfigured + RemainingDuration)
        {
            "aid": 5,
            "services": [
                acc_info("Garden Valve", "Valve1"),
                {
                    "iid": 10,
                    "type": "D0",
                    "characteristics": [
                        {"iid": 11, "type": "B0", "value": 1, "format": "uint8", "perms": pr_pw_ev},
                        {"iid": 12, "type": "D2", "value": 1, "format": "uint8", "perms": pr_ev},
                        {"iid": 13, "type": "D6", "value": 1, "format": "uint8", "perms": pr_ev},
                        {"iid": 14, "type": "D4", "value": 120, "format": "uint32", "perms": pr_ev},
                    ],
                },
            ],
        },
        # AID 6: Lock Mechanism
        {
            "aid": 6,
            "services": [
                acc_info("Front Lock", "Lock1"),
                {
                    "iid": 10,
                    "type": "45",
                    "characteristics": [
                        {"iid": 11, "type": "1D", "value": 1, "format": "uint8", "perms": pr_ev},
                        {"iid": 12, "type": "1E", "value": 1, "format": "uint8", "perms": pr_pw_ev},
                        {"iid": 13, "type": "68", "value": 85, "format": "uint8", "perms": pr_ev},
                    ],
                },
            ],
        },
        # AID 7: Garage Door Opener
        {
            "aid": 7,
            "services": [
                acc_info("Garage Door", "Garage1"),
                {
                    "iid": 10,
                    "type": "41",
                    "characteristics": [
                        {"iid": 11, "type": "E", "value": 1, "format": "uint8", "perms": pr_ev},
                        {"iid": 12, "type": "32", "value": 1, "format": "uint8", "perms": pr_pw_ev},
                        {"iid": 13, "type": "24", "value": False, "format": "bool", "perms": pr_ev},
                    ],
                },
            ],
        },
        # AID 8: Window Covering (position + hold + vertical tilt + obstruction)
        {
            "aid": 8,
            "services": [
                acc_info("Living Blinds", "Blinds1"),
                {
                    "iid": 10,
                    "type": "8C",
                    "characteristics": [
                        {"iid": 11, "type": "6D", "value": 40, "format": "uint8", "perms": pr_ev, "minValue": 0, "maxValue": 100},
                        {"iid": 12, "type": "7C", "value": 40, "format": "uint8", "perms": pr_pw_ev, "minValue": 0, "maxValue": 100},
                        {"iid": 13, "type": "72", "value": 2, "format": "uint8", "perms": pr_ev},
                        {"iid": 14, "type": "6F", "value": False, "format": "bool", "perms": pw},
                        {"iid": 15, "type": "6E", "value": 0, "format": "int", "perms": pr_ev, "minValue": -90, "maxValue": 90},
                        {"iid": 16, "type": "7D", "value": 0, "format": "int", "perms": pr_pw_ev, "minValue": -90, "maxValue": 90},
                        {"iid": 17, "type": "24", "value": False, "format": "bool", "perms": pr_ev},
                    ],
                },
            ],
        },
        # AID 9: Fan V2 (Active + speed 0..100 step 25 + direction + swing + preset)
        {
            "aid": 9,
            "services": [
                acc_info("Bedroom Fan", "FanV2"),
                {
                    "iid": 10,
                    "type": "B7",
                    "characteristics": [
                        {"iid": 11, "type": "B0", "value": 1, "format": "uint8", "perms": pr_pw_ev},
                        {"iid": 12, "type": "29", "value": 50.0, "format": "float", "perms": pr_pw_ev, "minValue": 0, "maxValue": 100, "minStep": 25},
                        {"iid": 13, "type": "28", "value": 0, "format": "int", "perms": pr_pw_ev},
                        {"iid": 14, "type": "B6", "value": 1, "format": "uint8", "perms": pr_pw_ev},
                        {"iid": 15, "type": "BF", "value": 0, "format": "uint8", "perms": pr_pw_ev},
                    ],
                },
            ],
        },
        # AID 10: Air Purifier (Active + speed + TargetAirPurifierState)
        {
            "aid": 10,
            "services": [
                acc_info("Air Purifier", "Purifier1"),
                {
                    "iid": 10,
                    "type": "BB",
                    "characteristics": [
                        {"iid": 11, "type": "B0", "value": 1, "format": "uint8", "perms": pr_pw_ev},
                        {"iid": 12, "type": "29", "value": 75.0, "format": "float", "perms": pr_pw_ev, "minValue": 0, "maxValue": 100, "minStep": 25},
                        {"iid": 13, "type": "A8", "value": 1, "format": "uint8", "perms": pr_pw_ev},
                    ],
                },
            ],
        },
    ]


def snap_state(hass: HomeAssistant, entity_id: str) -> dict[str, Any]:
    st = hass.states.get(entity_id)
    assert st is not None, f"missing state for {entity_id}"
    attrs = {}
    for k, v in sorted(st.attributes.items()):
        if isinstance(v, tuple):
            v = list(v)
        elif isinstance(v, (set, frozenset)):
            v = sorted(v)
        attrs[k] = v
    return {"entity_id": entity_id, "state": st.state, "attributes": attrs}


async def run() -> dict[str, Any]:
    with tempfile.TemporaryDirectory() as tmpdir:
        hass = HomeAssistant(tmpdir)
        loader.async_setup(hass)
        hass.config_entries = config_entries.ConfigEntries(hass, {})
        await bootstrap.async_load_base_functionality(hass)
        await async_setup_component(hass, "homeassistant", {})
        await hass.async_start()
        try:
            for dom in ("light", "switch", "lock", "cover", "fan"):
                assert await async_setup_component(hass, dom, {})

            raw_accs = make_accessories()
            accs = Accessories.from_list(raw_accs)
            dev = FakeHKDevice(hass, accs)

            # Register entities on real HA platforms.
            platform_map: dict[str, list[Any]] = {
                "light": [
                    HomeKitLight(dev, {"aid": 1, "iid": 10}),
                    HomeKitLight(dev, {"aid": 2, "iid": 10}),
                    HomeKitLight(dev, {"aid": 3, "iid": 10}),
                ],
                "switch": [
                    HomeKitSwitch(dev, {"aid": 4, "iid": 10}),
                    HomeKitValve(dev, {"aid": 5, "iid": 10}),
                ],
                "lock": [
                    HomeKitLock(dev, {"aid": 6, "iid": 10}),
                ],
                "cover": [
                    HomeKitGarageDoorCover(dev, {"aid": 7, "iid": 10}),
                    HomeKitWindowCover(dev, {"aid": 8, "iid": 10}),
                ],
                "fan": [
                    HomeKitFanV2(dev, {"aid": 9, "iid": 10}),
                    HomeKitAirPurifer(dev, {"aid": 10, "iid": 10}),
                ],
            }

            entities_by_uid: dict[str, str] = {}
            for dom, ents in platform_map.items():
                plat = entity_platform.EntityPlatform(
                    hass=hass,
                    logger=hass.data.get("logger") or __import__("logging").getLogger(__name__),
                    domain=dom,
                    platform_name="homekit_controller",
                    platform=None,
                    scan_interval=__import__("datetime").timedelta(seconds=60),
                    entity_namespace=None,
                )
                await plat.async_add_entities(ents)
                for e in ents:
                    entities_by_uid[e.unique_id] = e.entity_id

            await hass.async_block_till_done()

            initial = {
                uid: snap_state(hass, eid)
                for uid, eid in sorted(entities_by_uid.items())
            }

            # Exercise representative service calls and capture exact HAP writes.
            calls = [
                ("light", "turn_on", {"entity_id": entities_by_uid[f"{HKID}_1_10"], "brightness": 128, "hs_color": [240.0, 50.0]}),
                ("light", "turn_on", {"entity_id": entities_by_uid[f"{HKID}_1_10"], "color_temp_kelvin": 3000}),
                ("light", "turn_on", {"entity_id": entities_by_uid[f"{HKID}_2_10"], "color_temp_kelvin": 3000}),
                ("light", "turn_off", {"entity_id": entities_by_uid[f"{HKID}_1_10"]}),
                ("switch", "turn_off", {"entity_id": entities_by_uid[f"{HKID}_4_10"]}),
                ("switch", "turn_off", {"entity_id": entities_by_uid[f"{HKID}_5_10"]}),
                ("lock", "unlock", {"entity_id": entities_by_uid[f"{HKID}_6_10"]}),
                ("cover", "open_cover", {"entity_id": entities_by_uid[f"{HKID}_7_10"]}),
                ("cover", "set_cover_position", {"entity_id": entities_by_uid[f"{HKID}_8_10"], "position": 75}),
                ("cover", "stop_cover", {"entity_id": entities_by_uid[f"{HKID}_8_10"]}),
                ("cover", "set_cover_tilt_position", {"entity_id": entities_by_uid[f"{HKID}_8_10"], "tilt_position": 25}),
                ("fan", "set_percentage", {"entity_id": entities_by_uid[f"{HKID}_9_10"], "percentage": 75}),
                ("fan", "set_direction", {"entity_id": entities_by_uid[f"{HKID}_9_10"], "direction": "reverse"}),
                ("fan", "oscillate", {"entity_id": entities_by_uid[f"{HKID}_9_10"], "oscillating": False}),
                ("fan", "set_preset_mode", {"entity_id": entities_by_uid[f"{HKID}_9_10"], "preset_mode": "auto"}),
                ("fan", "turn_on", {"entity_id": entities_by_uid[f"{HKID}_9_10"], "preset_mode": "auto"}),
                ("fan", "turn_off", {"entity_id": entities_by_uid[f"{HKID}_10_10"]}),
                ("fan", "turn_on", {"entity_id": entities_by_uid[f"{HKID}_10_10"], "percentage": 50}),
            ]

            step_results = []
            for domain, service, data in calls:
                dev.pairing.puts.clear()
                await hass.services.async_call(domain, service, dict(data), blocking=True)
                await hass.async_block_till_done()
                # Also find the unique_id for this entity_id so Go can target by unique_id.
                eid = data["entity_id"]
                uid = next(u for u, e in entities_by_uid.items() if e == eid)
                svc_data = {k: v for k, v in data.items() if k != "entity_id"}
                writes = [
                    {"aid": aid, "iid": iid, "value": val}
                    for batch in dev.pairing.puts
                    for aid, iid, val in batch
                ]
                step_results.append({
                    "domain": domain,
                    "service": service,
                    "unique_id": uid,
                    "data": svc_data,
                    "writes": writes,
                })

            return {
                "hkid": HKID,
                "accessories": raw_accs,
                "initial": initial,
                "calls": step_results,
            }
        finally:
            await hass.async_stop()


def main() -> None:
    out_path = Path(sys.argv[1]) if len(sys.argv) > 1 else Path("testdata/golden/homekit_controller/platforms.json")
    out_path.parent.mkdir(parents=True, exist_ok=True)
    result = asyncio.run(run())
    out_path.write_text(json.dumps(result, indent=2, sort_keys=True) + "\n")
    print(f"Wrote {out_path} ({len(result['initial'])} entities, {len(result['calls'])} calls)")


if __name__ == "__main__":
    main()
