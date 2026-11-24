"""Record mobile_app HTTP, webhook (cleartext & encrypted), entity, push WS, and device action goldens from pinned HA.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/mobile_app_cases.py <out.json> <pinned config dir> <work dir>
"""

import asyncio
from binascii import unhexlify
import json
import os
from pathlib import Path
import shutil
import socket
import sys
from typing import Any

from nacl.encoding import Base64Encoder
from nacl.secret import SecretBox

from ws_transcript import OWNER, STORAGE_KEYS, Normalizer, known_hex, login

CONFIGURATION_YAML = """\
homeassistant:
  auth_mfa_modules: []
  name: Golden Mobile
  latitude: 37.7749
  longitude: -122.4194
  elevation: 16
  unit_system: metric
  time_zone: UTC
http:
  server_host: 127.0.0.1
  server_port: {port}
api:
auth:
websocket_api:
webhook:
person:
zone:
  - name: Work
    latitude: 37.79
    longitude: -122.40
    radius: 150
mobile_app:
notify:
persistent_notification:
tag:
device_automation:
input_boolean:
  test_switch:
    name: Test Switch
"""

EXTRA_STORAGE_KEYS = ["person"]


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def encrypt_nacl(secret_hex: str, payload: Any) -> str:
    key = unhexlify(secret_hex)
    raw = json.dumps(payload).encode("utf-8")
    return SecretBox(key).encrypt(raw, encoder=Base64Encoder).decode("utf-8")


def decrypt_nacl(secret_hex: str, encrypted_b64: str) -> Any:
    key = unhexlify(secret_hex)
    raw = SecretBox(key).decrypt(encrypted_b64, encoder=Base64Encoder).decode("utf-8")
    return json.loads(raw)


def state_snapshot(hass: Any, entity_id: str) -> dict[str, Any] | None:
    st = hass.states.get(entity_id)
    if st is None:
        return None
    return {
        "entity_id": st.entity_id,
        "state": st.state,
        "attributes": dict(st.attributes),
    }


async def add_kid(hass: Any) -> None:
    from homeassistant.auth.providers import homeassistant as hass_auth  # noqa: PLC0415

    prov = next(p for p in hass.auth.auth_providers if p.type == "homeassistant")
    assert isinstance(prov, hass_auth.HassAuthProvider)
    await prov.async_initialize()
    await prov.async_add_auth("kid", "kid-golden-password")
    user = await hass.auth.async_create_user("Kid", group_ids=["system-users"])
    cred = await prov.async_get_or_create_credentials({"username": "kid"})
    await hass.auth.async_link_user(user, cred)


async def run_cases(hass: Any, port: int, norm: Normalizer) -> dict[str, Any]:
    import aiohttp  # noqa: PLC0415
    from homeassistant.helpers import device_registry as dr, entity_registry as er  # noqa: PLC0415

    base = f"http://127.0.0.1:{port}"
    await hass.async_block_till_done()
    await add_kid(hass)
    await hass.async_block_till_done()

    captured_events: list[dict[str, Any]] = []
    for ev_type in ("golden_mobile_event", "tag_scanned", "mobile_app_notification_action"):
        def _mk_cb(name: str):
            def _cb(ev: Any) -> None:
                data = dict(ev.data)
                data.pop("device_id", None)
                captured_events.append({"event_type": name, "data": data})
            return _cb
        hass.bus.async_listen(ev_type, _mk_cb(ev_type))

    results: dict[str, Any] = {}
    env: dict[str, str] = {}

    async with aiohttp.ClientSession() as session:
        owner_tok = await login(session, base, *OWNER)
        kid_tok = await login(session, base, "kid", "kid-golden-password")
        owner_h = {"Authorization": "Bearer " + owner_tok}

        async def post_json(path: str, payload: Any, headers: dict[str, str] | None = None) -> tuple[int, Any]:
            async with session.post(base + path, json=payload, headers=headers or {}) as r:
                txt = await r.text()
                try:
                    return r.status, json.loads(txt) if txt else None
                except json.JSONDecodeError:
                    return r.status, txt

        # 1. Invalid & unauthenticated registration
        results["register_invalid"] = await post_json("/api/mobile_app/registrations", {"app_id": "x"}, owner_h)
        results["register_unauth"] = await post_json("/api/mobile_app/registrations", {"app_id": "x"}, None)

        # 2. Cleartext registration
        st, clear_reg = await post_json("/api/mobile_app/registrations", {
            "app_id": "io.hago.mobile_golden",
            "app_name": "Golden App",
            "app_version": "1.0.0",
            "device_name": "Clear Phone",
            "manufacturer": "Google",
            "model": "Pixel 7",
            "device_id": "clear-dev-1",
            "os_name": "Android",
            "os_version": "13",
            "supports_encryption": False,
            "app_data": {"foo": "bar"},
        }, owner_h)
        await hass.async_block_till_done()
        wh_clear = clear_reg["webhook_id"]
        results["register_clear"] = {
            "status": st,
            "keys": sorted(clear_reg.keys()),
            "cloudhook_url": clear_reg.get("cloudhook_url"),
            "remote_ui_url": clear_reg.get("remote_ui_url"),
            "secret": clear_reg.get("secret"),
            "tracker_state": state_snapshot(hass, "device_tracker.clear_phone"),
        }

        # 3. Encrypted registration + websocket push channel
        st, enc_reg = await post_json("/api/mobile_app/registrations", {
            "app_id": "io.hago.mobile_golden",
            "app_name": "Golden App",
            "app_version": "1.0.0",
            "device_name": "Pixel Phone",
            "manufacturer": "Google",
            "model": "Pixel 8",
            "device_id": "enc-dev-1",
            "os_name": "Android",
            "os_version": "14",
            "supports_encryption": True,
            "app_data": {"push_websocket_channel": True},
        }, owner_h)
        await hass.async_block_till_done()
        wh_enc = enc_reg["webhook_id"]
        secret_enc = enc_reg["secret"]
        dev_reg = dr.async_get(hass)
        ent_reg = er.async_get(hass)
        enc_entry = next(e for e in hass.config_entries.async_entries("mobile_app") if e.data.get("device_id") == "enc-dev-1")
        dev_enc = dev_reg.async_get_device_by_identifier(("mobile_app", "enc-dev-1"), enc_entry.entry_id)
        results["register_enc"] = {
            "status": st,
            "keys": sorted(enc_reg.keys()),
            "secret_len": len(secret_enc),
            "cloudhook_url": enc_reg.get("cloudhook_url"),
            "remote_ui_url": enc_reg.get("remote_ui_url"),
            "device": {
                "manufacturer": dev_enc.manufacturer,
                "model": dev_enc.model,
                "name": dev_enc.name,
                "sw_version": dev_enc.sw_version,
            } if dev_enc else None,
            "notify_service_registered": hass.services.has_service("notify", "mobile_app_pixel_phone"),
            "notify_entity": state_snapshot(hass, "notify.pixel_phone"),
            "tracker_state": state_snapshot(hass, "device_tracker.pixel_phone"),
        }

        async def call_enc(wh: str, sec: str, typ: str, data: Any = None) -> tuple[int, Any]:
            inner = {} if data is None else data
            body = {"type": typ, "encrypted": True, "encrypted_data": encrypt_nacl(sec, inner)}
            st_code, raw = await post_json(f"/api/webhook/{wh}", body)
            if isinstance(raw, dict) and raw.get("encrypted") is True:
                return st_code, decrypt_nacl(sec, raw["encrypted_data"])
            return st_code, raw

        # 4. Unencrypted call to encrypted webhook rejected
        results["wh_unencrypted_rejected"] = await post_json(f"/api/webhook/{wh_enc}", {"type": "get_config"})

        # 5. Encrypted get_config & get_zones
        st_cfg, cfg_body = await call_enc(wh_enc, secret_enc, "get_config")
        if isinstance(cfg_body, dict):
            cfg_body = {
                "elevation": cfg_body.get("elevation"),
                "latitude": cfg_body.get("latitude"),
                "longitude": cfg_body.get("longitude"),
                "location_name": cfg_body.get("location_name"),
                "time_zone": cfg_body.get("time_zone"),
                "unit_system": cfg_body.get("unit_system"),
                "theme_color": cfg_body.get("theme_color"),
                "has_core_components": all(c in cfg_body.get("components", []) for c in ("mobile_app", "webhook", "person", "zone")),
                "entities": cfg_body.get("entities"),
            }
        results["wh_get_config"] = [st_cfg, cfg_body]

        st_z, z_body = await call_enc(wh_enc, secret_enc, "get_zones")
        if isinstance(z_body, list):
            z_body = sorted(
                [{"entity_id": z["entity_id"], "state": z["state"], "attributes": z["attributes"]} for z in z_body],
                key=lambda x: x["entity_id"],
            )
        results["wh_get_zones"] = [st_z, z_body]

        # 6. update_registration & enable_encryption
        results["wh_update_registration"] = await call_enc(wh_enc, secret_enc, "update_registration", {
            "app_data": {"push_websocket_channel": True},
            "app_version": "2.0.0",
            "device_name": "Pixel Phone",
            "manufacturer": "Google",
            "model": "Pixel 8 Pro",
            "os_version": "15",
        })
        await hass.async_block_till_done()
        dev_enc = dev_reg.async_get_device_by_identifier(("mobile_app", "enc-dev-1"), enc_entry.entry_id)
        results["device_after_update"] = {
            "model": dev_enc.model,
            "sw_version": dev_enc.sw_version,
        }

        st_en1, en1_body = await post_json(f"/api/webhook/{wh_clear}", {"type": "enable_encryption"})
        results["wh_enable_encryption_first"] = {
            "status": st_en1,
            "has_secret": isinstance(en1_body, dict) and len(en1_body.get("secret", "")) > 0,
        }
        sec_clear = en1_body["secret"]
        results["wh_enable_encryption_second"] = await call_enc(wh_clear, sec_clear, "enable_encryption")

        # 7. Location updates (inside Work zone -> away -> home)
        results["wh_location_work"] = await call_enc(wh_enc, secret_enc, "update_location", {
            "gps": [37.79, -122.40],
            "gps_accuracy": 10,
            "battery": 87,
        })
        await hass.async_block_till_done()
        results["tracker_work"] = state_snapshot(hass, "device_tracker.pixel_phone")

        results["wh_location_away"] = await call_enc(wh_enc, secret_enc, "update_location", {
            "gps": [37.70, -122.30],
            "gps_accuracy": 15,
        })
        await hass.async_block_till_done()
        results["tracker_away"] = state_snapshot(hass, "device_tracker.pixel_phone")

        # 8. Sensor & binary_sensor registration & updates
        results["wh_register_sensor"] = await call_enc(wh_enc, secret_enc, "register_sensor", {
            "unique_id": "bat_level",
            "name": "Battery Level",
            "type": "sensor",
            "state": 85,
            "device_class": "battery",
            "unit_of_measurement": "%",
            "state_class": "measurement",
            "entity_category": "diagnostic",
            "icon": "mdi:battery-80",
            "attributes": {"charging": True},
        })
        results["wh_register_binary_sensor"] = await call_enc(wh_enc, secret_enc, "register_sensor", {
            "unique_id": "is_charging",
            "name": "Is Charging",
            "type": "binary_sensor",
            "state": True,
            "device_class": "battery_charging",
        })
        await hass.async_block_till_done()
        results["sensor_initial"] = state_snapshot(hass, "sensor.pixel_phone_battery_level")
        results["binary_sensor_initial"] = state_snapshot(hass, "binary_sensor.pixel_phone_is_charging")

        results["wh_update_sensors"] = await call_enc(wh_enc, secret_enc, "update_sensor_states", [
            {"unique_id": "bat_level", "type": "sensor", "state": 62, "icon": "mdi:battery-60", "attributes": {"charging": False}},
            {"unique_id": "is_charging", "type": "binary_sensor", "state": False},
            {"unique_id": "nope", "type": "sensor", "state": 1},
        ])
        await hass.async_block_till_done()
        results["sensor_updated"] = state_snapshot(hass, "sensor.pixel_phone_battery_level")
        results["binary_sensor_updated"] = state_snapshot(hass, "binary_sensor.pixel_phone_is_charging")

        # 9. fire_event, scan_tag, call_service, render_template
        captured_events.clear()
        results["wh_fire_event"] = await call_enc(wh_enc, secret_enc, "fire_event", {
            "event_type": "golden_mobile_event",
            "event_data": {"hello": "world"},
        })
        results["wh_scan_tag"] = await call_enc(wh_enc, secret_enc, "scan_tag", {"tag_id": "tag-42"})
        results["wh_call_service"] = await call_enc(wh_enc, secret_enc, "call_service", {
            "domain": "input_boolean",
            "service": "turn_on",
            "service_data": {"entity_id": "input_boolean.test_switch"},
        })
        await hass.async_block_till_done()
        results["events_captured"] = list(captured_events)
        results["test_switch_after_call"] = state_snapshot(hass, "input_boolean.test_switch")
        results["wh_render_template"] = await call_enc(wh_enc, secret_enc, "render_template", {
            "ok": {"template": "{{ states('input_boolean.test_switch') }}"},
            "var": {"template": "{{ x + 1 }}", "variables": {"x": 4}},
            "bad": {"template": "{{ now() 3 }}"},
        })

        # 10. WebSocket push channel + notify + confirm + device_automation/action/list
        async with session.ws_connect(base + "/api/websocket") as ws_owner, \
                session.ws_connect(base + "/api/websocket") as ws_kid:
            for ws, tok in ((ws_owner, owner_tok), (ws_kid, kid_tok)):
                await ws.receive_json()
                await ws.send_json({"type": "auth", "access_token": tok})
                auth_res = await ws.receive_json()
                assert auth_res["type"] == "auth_ok", auth_res

            # Kid unauthorized on owner's webhook
            await ws_kid.send_json({"id": 1, "type": "mobile_app/push_notification_channel", "webhook_id": wh_enc})
            results["ws_kid_push_unauth"] = await ws_kid.receive_json()

            # Missing webhook not_found
            await ws_owner.send_json({"id": 1, "type": "mobile_app/push_notification_channel", "webhook_id": "missing"})
            results["ws_missing_push"] = await ws_owner.receive_json()

            # device_automation/action/list
            await ws_owner.send_json({"id": 2, "type": "device_automation/action/list", "device_id": dev_enc.id})
            act_res = await ws_owner.receive_json()
            for a in act_res.get("result", []):
                if "device_id" in a:
                    a["device_id"] = "{device_id}"
            results["ws_device_actions"] = act_res

            # Subscribe push channel
            await ws_owner.send_json({
                "id": 3,
                "type": "mobile_app/push_notification_channel",
                "webhook_id": wh_enc,
                "support_confirm": True,
            })
            results["ws_push_sub"] = await ws_owner.receive_json()

            await hass.services.async_call(
                "notify", "mobile_app_pixel_phone",
                {"message": "Hello mobile", "title": "Alert", "data": {"tag": "t1"}},
                blocking=True,
            )
            push_ev = await ws_owner.receive_json()
            confirm_id = push_ev["event"].get("hass_confirm_id")
            if confirm_id:
                push_ev["event"]["hass_confirm_id"] = "{confirm_id}"
            results["ws_push_event_legacy"] = push_ev

            await ws_owner.send_json({
                "id": 4,
                "type": "mobile_app/push_notification_confirm",
                "webhook_id": wh_enc,
                "confirm_id": confirm_id,
            })
            results["ws_push_confirm_ok"] = await ws_owner.receive_json()

            await ws_owner.send_json({
                "id": 5,
                "type": "mobile_app/push_notification_confirm",
                "webhook_id": wh_enc,
                "confirm_id": "nonexistent",
            })
            results["ws_push_confirm_missing"] = await ws_owner.receive_json()

            await hass.services.async_call(
                "notify", "send_message",
                {"entity_id": "notify.pixel_phone", "message": "Hello entity", "title": "EntTitle"},
                blocking=True,
            )
            push_ev2 = await ws_owner.receive_json()
            confirm_id2 = push_ev2["event"].get("hass_confirm_id")
            if confirm_id2:
                push_ev2["event"]["hass_confirm_id"] = "{confirm_id}"
            results["ws_push_event_entity"] = push_ev2
            await ws_owner.send_json({
                "id": 6,
                "type": "mobile_app/push_notification_confirm",
                "webhook_id": wh_enc,
                "confirm_id": confirm_id2,
            })
            await ws_owner.receive_json()

            # 11. Re-registration preserves customized entity & device names
            await ws_owner.send_json({
                "id": 7,
                "type": "config/entity_registry/update",
                "entity_id": "sensor.pixel_phone_battery_level",
                "name": "My Battery",
            })
            await ws_owner.receive_json()
            await ws_owner.send_json({
                "id": 8,
                "type": "config/device_registry/update",
                "device_id": dev_enc.id,
                "name_by_user": "My Phone",
            })
            await ws_owner.receive_json()

        st_re, re_reg = await post_json("/api/mobile_app/registrations", {
            "app_id": "io.hago.mobile_golden",
            "app_name": "Golden App",
            "app_version": "2.1.0",
            "device_name": "Pixel Phone",
            "manufacturer": "Google",
            "model": "Pixel 8 Pro",
            "device_id": "enc-dev-1",
            "os_name": "Android",
            "os_version": "15",
            "supports_encryption": True,
            "app_data": {"push_websocket_channel": True},
        }, owner_h)
        await hass.async_block_till_done()
        dev_after = dev_reg.async_get_device_by_identifier(("mobile_app", "enc-dev-1"), enc_entry.entry_id)
        ent_after = ent_reg.async_get("sensor.pixel_phone_battery_level")
        results["reregister"] = {
            "status": st_re,
            "webhook_changed": re_reg["webhook_id"] != wh_enc,
            "device_name_by_user": dev_after.name_by_user if dev_after else None,
            "entity_name": ent_after.name if ent_after else None,
            "entry_count": len(hass.config_entries.async_entries("mobile_app")),
        }

    return results


async def _main(config_dir: Path, port: int, norm: Normalizer) -> dict[str, Any]:
    from unittest.mock import patch  # noqa: PLC0415
    from homeassistant import bootstrap  # noqa: PLC0415
    from homeassistant.helpers import aiohttp_client  # noqa: PLC0415
    from homeassistant.runner import RuntimeConfig  # noqa: PLC0415

    with patch.object(aiohttp_client, "_async_make_resolver", return_value=None):
        hass = await bootstrap.async_setup_hass(
            RuntimeConfig(config_dir=str(config_dir), skip_pip=True)
        )
        assert hass is not None, "Home Assistant failed to set up"
        await hass.async_start()
        try:
            return await run_cases(hass, port, norm)
        finally:
            await hass.async_stop()


def main() -> int:
    from homeassistant import runner  # noqa: PLC0415

    out_path, pinned, work = sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3])
    port = _free_port()
    if work.exists():
        shutil.rmtree(work)
    (work / ".storage").mkdir(parents=True)
    for key in [*STORAGE_KEYS, *EXTRA_STORAGE_KEYS]:
        shutil.copy(pinned / ".storage" / key, work / ".storage" / key)
    shutil.copy(pinned / ".HA_VERSION", work / ".HA_VERSION")
    (work / "configuration.yaml").write_text(CONFIGURATION_YAML.format(port=port))
    norm = Normalizer(known_hex(pinned / ".storage"), str(work.resolve()))
    loop = runner.create_event_loop()
    asyncio.set_event_loop(loop)
    data = loop.run_until_complete(_main(work, port, norm))
    loop.close()
    asyncio.set_event_loop(None)
    fd = os.open(out_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    os.write(fd, (json.dumps(data, indent=1, ensure_ascii=False, sort_keys=True) + "\n").encode())
    os.close(fd)
    return 0


if __name__ == "__main__":
    sys.exit(main())
