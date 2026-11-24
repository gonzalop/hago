"""Record backup WS/HTTP/entity goldens, sample real-HA archives, and interop helpers.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/backup_cases.py <out.json> <pinned config dir> <work dir>
    python tools/golden/backup_cases.py interop-restore <tar path> <password> <dest dir>
"""

import asyncio
from io import BytesIO
import json
import os
from pathlib import Path
import shutil
import socket
import tarfile
import tempfile
import sys
from typing import Any

from onboarding_transcript import english_translations
from ws_transcript import OWNER, STORAGE_KEYS, login

CONFIGURATION_YAML = """\
homeassistant:
  auth_mfa_modules: []
  name: Golden Backup
  latitude: 40.0
  longitude: -3.0
  elevation: 100
  unit_system: metric
  time_zone: UTC
http:
  server_host: 127.0.0.1
  server_port: {port}
api:
auth:
websocket_api:
onboarding:
backup:
input_boolean:
  marker_toggle:
    name: Marker Toggle
"""

EXTRA_STORAGE_KEYS = ["person"]
TEST_PASSWORD = "golden-backup-secret"


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def state_snapshot(hass: Any, entity_id: str) -> dict[str, Any] | None:
    st = hass.states.get(entity_id)
    if st is None:
        return None
    return {
        "entity_id": st.entity_id,
        "state": st.state,
        "attributes": dict(st.attributes),
    }


def norm_backup(b: dict[str, Any], id_map: dict[str, str]) -> dict[str, Any]:
    bid = b.get("backup_id", "")
    if bid and bid not in id_map:
        id_map[bid] = f"{{backup_{len(id_map) + 1}}}"
    out = json.loads(json.dumps(b))
    if bid:
        out["backup_id"] = id_map[bid]
    if out.get("date"):
        out["date"] = "{date}"
    if out.get("homeassistant_version") is not None:
        out["homeassistant_version"] = "{ha_version}"
    if isinstance(out.get("agents"), dict):
        for ag in out["agents"].values():
            if isinstance(ag, dict) and isinstance(ag.get("size"), int):
                ag["size"] = "{size}" if ag["size"] > 0 else 0
    return out


async def add_kid(hass: Any) -> None:
    from homeassistant.auth.providers import homeassistant as hass_auth  # noqa: PLC0415

    prov = next(p for p in hass.auth.auth_providers if p.type == "homeassistant")
    assert isinstance(prov, hass_auth.HassAuthProvider)
    await prov.async_initialize()
    await prov.async_add_auth("kid", "kid-golden-password")
    user = await hass.auth.async_create_user("Kid", group_ids=["system-users"])
    cred = await prov.async_get_or_create_credentials({"username": "kid"})
    await hass.auth.async_link_user(user, cred)


async def run_cases(hass: Any, port: int, work: Path, out_dir: Path) -> dict[str, Any]:
    import aiohttp  # noqa: PLC0415

    base = f"http://127.0.0.1:{port}"
    await hass.async_block_till_done(wait_background_tasks=True)
    await add_kid(hass)
    await hass.async_block_till_done(wait_background_tasks=True)

    results: dict[str, Any] = {}
    id_map: dict[str, str] = {}

    results["initial_entity_ids"] = sorted(hass.states.async_entity_ids())
    results["initial_entities"] = {
        eid: state_snapshot(hass, eid)
        for eid in (
            "sensor.backup_backup_manager_state",
            "sensor.backup_next_scheduled_automatic_backup",
            "sensor.backup_last_successful_automatic_backup",
            "sensor.backup_last_attempted_automatic_backup",
            "sensor.backup_last_successful_automatic_backup_size",
            "event.backup_automatic_backup",
        )
    }

    async with aiohttp.ClientSession() as session:
        owner_tok = await login(session, base, *OWNER)
        kid_tok = await login(session, base, "kid", "kid-golden-password")
        owner_h = {"Authorization": "Bearer " + owner_tok}
        kid_h = {"Authorization": "Bearer " + kid_tok}

        async with session.ws_connect(base + "/api/websocket") as ws_owner, \
                session.ws_connect(base + "/api/websocket") as ws_kid:
            for ws, tok in ((ws_owner, owner_tok), (ws_kid, kid_tok)):
                await ws.receive_json()
                await ws.send_json({"type": "auth", "access_token": tok})
                auth_res = await ws.receive_json()
                assert auth_res["type"] == "auth_ok", auth_res

            next_id = 0
            events: list[dict[str, Any]] = []

            async def call(ws: Any, msg: dict[str, Any]) -> dict[str, Any]:
                nonlocal next_id
                next_id += 1
                msg = {"id": next_id, **msg}
                await ws.send_json(msg)
                while True:
                    frame = await asyncio.wait_for(ws.receive_json(), timeout=15)
                    if frame.get("type") == "event":
                        events.append(frame["event"])
                        continue
                    if frame.get("id") == next_id:
                        return frame

            async def wait_idle(start_idx: int) -> list[dict[str, Any]]:
                deadline = asyncio.get_running_loop().time() + 15.0
                while True:
                    cur = events[start_idx:]
                    if any(e.get("manager_state") == "idle" for e in cur):
                        return cur
                    if asyncio.get_running_loop().time() >= deadline:
                        raise TimeoutError(f"timed out waiting for idle event; got {cur}")
                    try:
                        frame = await asyncio.wait_for(ws_owner.receive_json(), timeout=1.0)
                        if frame.get("type") == "event":
                            events.append(frame["event"])
                    except TimeoutError:
                        pass

            results["ws_kid_info"] = await call(ws_kid, {"type": "backup/info"})
            results["ws_agents_info"] = await call(ws_owner, {"type": "backup/agents/info"})
            results["ws_config_info_initial"] = await call(ws_owner, {"type": "backup/config/info"})
            results["ws_subscribe_events"] = await call(ws_owner, {"type": "backup/subscribe_events"})

            # 1. Generate unencrypted backup
            ev_idx = len(events)
            gen_plain = await call(ws_owner, {
                "type": "backup/generate",
                "agent_ids": ["backup.local"],
                "name": "Plain Golden",
                "include_database": False,
            })
            ev_plain = await wait_idle(ev_idx)
            plain_id = gen_plain["result"]["backup_job_id"]
            id_map[plain_id] = "{backup_1}"
            results["generate_plain"] = {
                "success": gen_plain["success"],
                "has_backup_job_id": bool(plain_id),
                "states_seen": [(e.get("manager_state"), e.get("state")) for e in ev_plain],
            }

            # 2. Generate encrypted backup
            ev_idx = len(events)
            gen_enc = await call(ws_owner, {
                "type": "backup/generate",
                "agent_ids": ["backup.local"],
                "name": "Encrypted Golden",
                "password": TEST_PASSWORD,
                "include_database": False,
            })
            ev_enc = await wait_idle(ev_idx)
            enc_id = gen_enc["result"]["backup_job_id"]
            id_map[enc_id] = "{backup_2}"
            results["generate_enc"] = {
                "success": gen_enc["success"],
                "has_backup_job_id": bool(enc_id),
                "states_seen": [(e.get("manager_state"), e.get("state")) for e in ev_enc],
            }

            # Copy HA-created backup archives into out_dir for offline replay/restore tests.
            from homeassistant.components.backup.const import DATA_MANAGER  # noqa: PLC0415
            local_agent = hass.data[DATA_MANAGER].local_backup_agents["backup.local"]
            shutil.copy(local_agent.get_backup_path(plain_id), out_dir / "ha_plain.tar")
            shutil.copy(local_agent.get_backup_path(enc_id), out_dir / "ha_encrypted.tar")

            # 3. backup/info & backup/details
            info_res = await call(ws_owner, {"type": "backup/info"})
            info_backups = sorted(
                [norm_backup(b, id_map) for b in info_res["result"]["backups"]],
                key=lambda b: b["name"],
            )
            results["backup_info"] = {
                "backups": info_backups,
                "state": info_res["result"]["state"],
                "agent_errors": info_res["result"]["agent_errors"],
            }
            det_enc = await call(ws_owner, {"type": "backup/details", "backup_id": enc_id})
            det_missing = await call(ws_owner, {"type": "backup/details", "backup_id": "missing-id"})
            results["backup_details_enc"] = norm_backup(det_enc["result"]["backup"], id_map)
            results["backup_details_missing"] = det_missing

            # 4. backup/can_decrypt_on_download & restore bad password error
            results["can_decrypt_ok"] = await call(ws_owner, {
                "type": "backup/can_decrypt_on_download",
                "backup_id": enc_id,
                "agent_id": "backup.local",
                "password": TEST_PASSWORD,
            })
            results["can_decrypt_bad_pw"] = await call(ws_owner, {
                "type": "backup/can_decrypt_on_download",
                "backup_id": enc_id,
                "agent_id": "backup.local",
                "password": "wrong-password",
            })
            results["can_decrypt_missing"] = await call(ws_owner, {
                "type": "backup/can_decrypt_on_download",
                "backup_id": "missing-id",
                "agent_id": "backup.local",
                "password": TEST_PASSWORD,
            })
            results["restore_bad_pw"] = await call(ws_owner, {
                "type": "backup/restore",
                "backup_id": enc_id,
                "agent_id": "backup.local",
                "password": "wrong-password",
            })

            # 5. HTTP download checks
            async with session.get(f"{base}/api/backup/download/{enc_id}?agent_id=backup.local", headers=kid_h) as r:
                results["http_download_kid"] = r.status
            async with session.get(f"{base}/api/backup/download/{enc_id}?agent_id=backup.local&password=wrong", headers=owner_h) as r:
                results["http_download_bad_pw"] = r.status
            async with session.get(f"{base}/api/backup/download/{enc_id}?agent_id=backup.local&password={TEST_PASSWORD}", headers=owner_h) as r:
                dec_bytes = await r.read()
                with tarfile.open(fileobj=BytesIO(dec_bytes), mode="r:") as tf:
                    meta = json.loads(tf.extractfile("./backup.json").read())
                results["http_download_decrypted"] = {
                    "status": r.status,
                    "content_type": r.headers.get("Content-Type"),
                    "meta_protected": meta.get("protected"),
                }

            async with session.get(f"{base}/api/backup/download/{plain_id}?agent_id=backup.local", headers=owner_h) as r:
                plain_bytes = await r.read()

            # 6. config/update + generate_with_automatic_settings retention
            results["config_update"] = await call(ws_owner, {
                "type": "backup/config/update",
                "automatic_backups_configured": True,
                "create_backup": {
                    "agent_ids": ["backup.local"],
                    "include_database": False,
                    "name": "Nightly Auto",
                },
                "retention": {"copies": 1, "days": None},
                "schedule": {"recurrence": "daily", "time": "03:30:00"},
            })
            cfg_after = await call(ws_owner, {"type": "backup/config/info"})
            cfg_obj = cfg_after["result"]["config"]
            results["config_after_update"] = {
                "automatic_backups_configured": cfg_obj["automatic_backups_configured"],
                "has_next_automatic_backup": cfg_obj["next_automatic_backup"] is not None,
                "retention": cfg_obj["retention"],
                "schedule": cfg_obj["schedule"],
                "create_backup": {
                    "agent_ids": cfg_obj["create_backup"]["agent_ids"],
                    "include_database": cfg_obj["create_backup"]["include_database"],
                    "name": cfg_obj["create_backup"]["name"],
                },
            }

            for _ in range(2):
                ev_idx = len(events)
                res = await call(ws_owner, {"type": "backup/generate_with_automatic_settings"})
                assert res["success"], res
                await wait_idle(ev_idx)

            info_retained = await call(ws_owner, {"type": "backup/info"})
            size_st = hass.states.get("sensor.backup_last_successful_automatic_backup_size")
            ev_st = hass.states.get("event.backup_automatic_backup")
            results["after_retention"] = {
                "count": len(info_retained["result"]["backups"]),
                "names": sorted(b["name"] for b in info_retained["result"]["backups"]),
                "has_last_completed": info_retained["result"]["last_completed_automatic_backup"] is not None,
                "has_last_attempted": info_retained["result"]["last_attempted_automatic_backup"] is not None,
                "size_sensor_populated": size_st is not None and size_st.state != "unknown",
                "event_entity_populated": ev_st is not None and ev_st.state != "unknown",
                "final_entity_ids": sorted(hass.states.async_entity_ids()),
            }

            # 7. delete + HTTP upload
            results["delete_plain"] = await call(ws_owner, {"type": "backup/delete", "backup_id": plain_id})
            form_kid = aiohttp.FormData()
            form_kid.add_field("file", plain_bytes, filename="reupload.tar")
            async with session.post(f"{base}/api/backup/upload?agent_id=backup.local", data=form_kid, headers=kid_h) as r:
                results["http_upload_kid"] = r.status

            form_ok = aiohttp.FormData()
            form_ok.add_field("file", plain_bytes, filename="reupload.tar")
            async with session.post(f"{base}/api/backup/upload?agent_id=backup.local", data=form_ok, headers=owner_h) as r:
                up_body = await r.json()
                results["http_upload_ok"] = {
                    "status": r.status,
                    "same_backup_id": up_body.get("backup_id") == plain_id,
                }

    # 8. Onboarding view check after onboarded -> 401
    async with aiohttp.ClientSession() as session:
        async with session.get(f"{base}/api/onboarding/backup/info") as r:
            results["onboarding_info_after_done"] = r.status

    return results


async def run_onboarding_fresh(port: int, backup_tar: Path) -> dict[str, Any]:
    """Start a fresh un-onboarded HA instance and verify /api/onboarding/backup/info."""
    import aiohttp  # noqa: PLC0415
    from homeassistant import bootstrap  # noqa: PLC0415
    from homeassistant.runner import RuntimeConfig  # noqa: PLC0415

    with tempfile.TemporaryDirectory() as tmp:
        d = Path(tmp)
        (d / ".storage").mkdir()
        (d / "backups").mkdir()
        shutil.copy(backup_tar, d / "backups" / backup_tar.name)
        (d / "configuration.yaml").write_text(f"""\
homeassistant:
  auth_mfa_modules: []
http:
  server_host: 127.0.0.1
  server_port: {port}
api:
auth:
websocket_api:
onboarding:
backup:
""")
        hass = await bootstrap.async_setup_hass(RuntimeConfig(config_dir=str(d), skip_pip=True))
        assert hass is not None
        await hass.async_start()
        try:
            async with aiohttp.ClientSession() as session:
                async with session.get(f"http://127.0.0.1:{port}/api/onboarding/backup/info") as r:
                    body = await r.json()
                    return {
                        "status": r.status,
                        "count": len(body.get("backups", [])),
                        "names": [b.get("name") for b in body.get("backups", [])],
                    }
        finally:
            await hass.async_stop()


async def _main(config_dir: Path, port: int, out_dir: Path) -> dict[str, Any]:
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
            return await run_cases(hass, port, config_dir, out_dir)
        finally:
            await hass.async_stop()


def cmd_interop_restore() -> int:
    """Validate and extract a backup tar using real HA's backup_restore + backup.util."""
    from homeassistant import backup_restore  # noqa: PLC0415
    from homeassistant.components.backup.util import read_backup, validate_password  # noqa: PLC0415

    tar_path = Path(sys.argv[2])
    password = sys.argv[3] or None
    dest_dir = Path(sys.argv[4])

    meta = read_backup(tar_path)
    valid_pw = True
    if password is not None:
        valid_pw = validate_password(tar_path, password)
        assert valid_pw, "validate_password returned False"

    restore_spec = {
        "path": str(tar_path),
        "password": password,
        "remove_after_restore": False,
        "restore_database": True,
        "restore_homeassistant": True,
    }
    (dest_dir / backup_restore.RESTORE_BACKUP_FILE).write_text(json.dumps(restore_spec))
    ok = backup_restore.restore_backup(str(dest_dir))
    res = json.loads((dest_dir / backup_restore.RESTORE_BACKUP_RESULT_FILE).read_text())
    out = {
        "read_backup": meta.as_dict(),
        "valid_password": valid_pw,
        "restore_ok": ok,
        "restore_result": res,
    }
    print(json.dumps(out))
    return 0


def cmd_interop_create() -> int:
    """Create a real HA backup tar from <src_dir> via CoreLocalBackupAgent/SecureTarArchive."""
    import datetime  # noqa: PLC0415
    from io import BytesIO  # noqa: PLC0415
    import time  # noqa: PLC0415
    import uuid  # noqa: PLC0415
    from securetar import SecureTarArchive, atomic_contents_add  # noqa: PLC0415
    from homeassistant.components.backup.const import BUF_SIZE, SECURETAR_CREATE_VERSION  # noqa: PLC0415
    from homeassistant.const import __version__ as HAVERSION  # noqa: PLC0415

    src_dir = Path(sys.argv[2])
    out_tar = Path(sys.argv[3])
    password = sys.argv[4] or None
    create_version = int(sys.argv[5]) if len(sys.argv) > 5 and sys.argv[5] else SECURETAR_CREATE_VERSION
    backup_id = uuid.uuid4().hex[:8]
    backup_data = {
        "slug": backup_id,
        "name": f"HA Interop v{create_version}",
        "date": datetime.datetime.now(datetime.timezone.utc).isoformat(),
        "type": "partial",
        "protected": password is not None,
        "compressed": True,
        "crypto": f"securetar_v{create_version}" if password else None,
        "homeassistant": {
            "version": HAVERSION,
            "exclude_database": False,
        },
        "extra": {
            "instance_id": "interop123",
            "with_automatic_settings": False,
        },
        "repositories": [],
        "addons": [],
        "folders": [],
        "version": 2,
    }
    raw_bytes = json.dumps(backup_data).encode("utf-8")
    with SecureTarArchive(
        out_tar,
        "w",
        bufsize=BUF_SIZE,
        create_version=create_version,
        password=password,
    ) as outer:
        ti = tarfile.TarInfo(name="./backup.json")
        ti.size = len(raw_bytes)
        ti.mtime = int(time.time())
        outer.tar.addfile(ti, fileobj=BytesIO(raw_bytes))
        with outer.create_tar("./homeassistant.tar.gz", gzip=True) as core_tar:
            atomic_contents_add(
                tar_file=core_tar,
                origin_path=src_dir,
                file_filter=lambda _p: False,
                arcname="data",
            )
    print(json.dumps({"backup_id": backup_id, "version": create_version, "protected": password is not None}))
    return 0


def cmd_onboarding_fresh() -> int:
    from unittest.mock import patch  # noqa: PLC0415
    from homeassistant import runner  # noqa: PLC0415
    from homeassistant.helpers import aiohttp_client  # noqa: PLC0415

    tar_path = Path(sys.argv[2])
    loop = runner.create_event_loop()
    asyncio.set_event_loop(loop)
    with patch.object(aiohttp_client, "_async_make_resolver", return_value=None):
        res = loop.run_until_complete(run_onboarding_fresh(_free_port(), tar_path))
    loop.close()
    asyncio.set_event_loop(None)
    print(json.dumps(res))
    return 0


def main() -> int:
    if len(sys.argv) >= 2 and sys.argv[1] == "interop-restore":
        return cmd_interop_restore()
    if len(sys.argv) >= 2 and sys.argv[1] == "interop-create":
        return cmd_interop_create()
    if len(sys.argv) >= 2 and sys.argv[1] == "onboarding-fresh":
        return cmd_onboarding_fresh()

    import subprocess  # noqa: PLC0415
    from homeassistant import runner  # noqa: PLC0415

    out_path, pinned, work = Path(sys.argv[1]), Path(sys.argv[2]), Path(sys.argv[3])
    out_dir = out_path.parent
    out_dir.mkdir(parents=True, exist_ok=True)
    port = _free_port()
    if work.exists():
        shutil.rmtree(work)
    (work / ".storage").mkdir(parents=True)
    for key in [*STORAGE_KEYS, *EXTRA_STORAGE_KEYS]:
        shutil.copy(pinned / ".storage" / key, work / ".storage" / key)
    shutil.copy(pinned / ".HA_VERSION", work / ".HA_VERSION")
    (work / "backups_marker.txt").write_text("hello from ha config\n", encoding="utf-8")
    (work / "custom_dir").mkdir()
    (work / "custom_dir" / "nested.json").write_text('{"ok": true}\n', encoding="utf-8")
    (work / "configuration.yaml").write_text(CONFIGURATION_YAML.format(port=port))

    with english_translations(["backup"]):
        loop = runner.create_event_loop()
        asyncio.set_event_loop(loop)
        data = loop.run_until_complete(_main(work, port, out_dir))
        loop.close()
        asyncio.set_event_loop(None)

    onb_raw = subprocess.check_output(
        [sys.executable, __file__, "onboarding-fresh", str(out_dir / "ha_plain.tar")],
        text=True,
    )
    data["onboarding_fresh"] = json.loads(onb_raw)

    fd = os.open(out_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    os.write(fd, (json.dumps(data, indent=1, ensure_ascii=False, sort_keys=True) + "\n").encode())
    os.close(fd)
    return 0


if __name__ == "__main__":
    sys.exit(main())
