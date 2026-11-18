"""Record a REST API transcript from a real Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/rest_transcript.py <out.json> <pinned config dir> <work dir>

A throwaway instance starts on the websocket transcript's storage, with its
states removed and a non-admin user "kid" (system-users) added. The STEPS
run against /api/* over HTTP; responses keep status, the headers that
matter and the body (unless the step says nobody: what depends on the
loaded integrations), normalized as ws_transcript does. hago's
internal/bootstrap REST test replays them.
"""

import asyncio
import json
import os
from pathlib import Path
import shutil
import socket
import sys
from typing import Any

from ws_transcript import C, OWNER, STORAGE_KEYS, Normalizer, known_hex, login

KID = ("kid", "kid-golden-password")

CONFIGURATION_YAML = """\
homeassistant:
  auth_mfa_modules: []
http:
  server_host: 127.0.0.1
  server_port: {port}
api:
auth:
persistent_notification:
webhook:
"""


def req(name, method, path, body=None, bearer="token", **kw):
    st = {"name": name, "method": method, "path": path, "bearer": bearer, **kw}
    if body is not None:
        st["body"] = body if isinstance(body, str) else json.dumps(body)
    return st


STEPS: list[dict[str, Any]] = [
    req("status", "GET", "/api/"),
    req("status_no_auth", "GET", "/api/", bearer=None),
    req("core_state", "GET", "/api/core/state"),
    req("config", "GET", "/api/config"),
    req("components", "GET", "/api/components", nobody=True),
    req("services", "GET", "/api/services", nobody=True),
    req("events", "GET", "/api/events", nobody=True),
    req("states_empty", "GET", "/api/states"),
    req("set_bad_json", "POST", "/api/states/light.x", "{nope"),
    req("set_list", "POST", "/api/states/light.x", []),
    req("set_empty_body", "POST", "/api/states/light.x", ""),
    req("set_no_state", "POST", "/api/states/light.x", {"attributes": {}}),
    req("set_null_state", "POST", "/api/states/light.x", {"state": None}),
    req("set_long", "POST", "/api/states/light.x", {"state": "x" * 256}),
    req("set_bad_id", "POST", "/api/states/light..x", {"state": "on"}),
    req("set_new", "POST", "/api/states/light.x", {"state": "on", "attributes": {"brightness": 5}}),
    req("set_same", "POST", "/api/states/light.x", {"state": "on", "attributes": {"brightness": 5}}),
    req("set_upper", "POST", "/api/states/Light.Y", {"state": "off"}),
    req("set_force", "POST", "/api/states/light.x", {"state": "on", "attributes": {"brightness": 5}, "force_update": True}),
    req("get", "GET", "/api/states/light.x"),
    req("get_missing", "GET", "/api/states/light.nope"),
    req("states", "GET", "/api/states"),
    req("kid_states", "GET", "/api/states", bearer="kid"),
    req("kid_get", "GET", "/api/states/light.x", bearer="kid"),
    req("kid_set", "POST", "/api/states/light.x", {"state": "off"}, bearer="kid"),
    req("kid_delete", "DELETE", "/api/states/light.x", bearer="kid"),
    req("kid_event", "POST", "/api/events/x", "", bearer="kid"),
    req("kid_stream", "GET", "/api/stream", bearer="kid"),
    req("delete", "DELETE", "/api/states/light.x"),
    req("delete_again", "DELETE", "/api/states/light.x"),
    req("event", "POST", "/api/events/golden_event", {"a": 1}),
    req("event_empty", "POST", "/api/events/golden_event", ""),
    req("event_bad_json", "POST", "/api/events/golden_event", "{nope"),
    req("event_list", "POST", "/api/events/golden_event", [1]),
    req("event_null", "POST", "/api/events/golden_event", "null"),
    req("service_unknown", "POST", "/api/services/nope/nope", {}),
    req("service_bad_json", "POST", "/api/services/persistent_notification/create", "{nope"),
    req("service_invalid", "POST", "/api/services/persistent_notification/create", {"foo": 1}),
    req("service_ok", "POST", "/api/services/persistent_notification/create", {"message": "hi", "notification_id": "golden"}),
    req("service_no_response", "POST", "/api/services/persistent_notification/dismiss?return_response",
        {"notification_id": "golden"}),
    req("service_dismiss", "POST", "/api/services/persistent_notification/dismiss", {"notification_id": "golden"}),
    req("wh_unknown", "POST", "/api/webhook/nope", "hello", bearer=None),
    req("wh_echo_post", "POST", "/api/webhook/golden_echo?x=1&y", "hi", bearer=None),
    req("wh_echo_get", "GET", "/api/webhook/golden_echo", bearer=None),
    req("wh_echo_put", "PUT", "/api/webhook/golden_echo", "p", bearer=None),
    req("wh_echo_delete", "DELETE", "/api/webhook/golden_echo", bearer=None),
    req("wh_local_get", "GET", "/api/webhook/golden_local", bearer=None),
    req("wh_local_head", "HEAD", "/api/webhook/golden_local", bearer=None),
    req("wh_local", "POST", "/api/webhook/golden_local", "", bearer=None),
    req("wh_fail", "POST", "/api/webhook/golden_fail", "", bearer=None),
    req("wh_none", "POST", "/api/webhook/golden_none", "", bearer=None),
    {"name": "wh_ws", "bearer": "token", "ws": [
        {"type": "webhook/list"},
        {"type": "webhook/handle", "webhook_id": "golden_echo", "method": "POST", "body": "b",
         "headers": {"X-Golden": "g"}, "query": "q=1"},
        {"type": "webhook/handle", "webhook_id": "golden_echo", "method": "GET"},
        {"type": "webhook/handle", "webhook_id": "golden_local", "method": "GET"},
        {"type": "webhook/handle", "webhook_id": "golden_local", "method": "POST"},
        {"type": "webhook/handle", "webhook_id": "nope", "method": "POST"},
        {"type": "webhook/handle", "webhook_id": "golden_fail", "method": "POST"},
        {"type": "webhook/handle", "webhook_id": "golden_none", "method": "PUT"},
        {"type": "webhook/handle", "webhook_id": "golden_echo", "method": "DELETE"},
        {"type": "webhook/handle", "webhook_id": "golden_echo", "method": "POST", "headers": {"a": 1}},
    ]},
    {"name": "wh_ws_kid", "bearer": "kid", "ws": [{"type": "webhook/list"}]},
]

HEADERS = ["Content-Type", "Location"]


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


async def add_kid(hass: Any) -> None:
    from homeassistant.auth.providers import homeassistant as hass_auth  # noqa: PLC0415

    prov = next(p for p in hass.auth.auth_providers if p.type == "homeassistant")
    assert isinstance(prov, hass_auth.HassAuthProvider)
    await prov.async_initialize()
    await prov.async_add_auth(*KID)
    user = await hass.auth.async_create_user("Kid", group_ids=["system-users"])
    cred = await prov.async_get_or_create_credentials({"username": KID[0]})
    await hass.auth.async_link_user(user, cred)


async def add_webhooks(hass: Any) -> None:
    """Webhooks the steps call; hago's replay registers the same."""
    from aiohttp import web  # noqa: PLC0415

    from homeassistant.components import webhook  # noqa: PLC0415

    async def echo(hass, webhook_id, request):
        text = await request.text()
        return web.Response(text=f"{request.method}|{request.query_string}|{text}|{request.headers.get('X-Golden', '')}")

    async def local(hass, webhook_id, request):
        return web.Response(text="local")

    async def fail(hass, webhook_id, request):
        raise RuntimeError("golden")

    async def none(hass, webhook_id, request):
        return None

    webhook.async_register(hass, "golden", "Golden echo", "golden_echo", echo, allowed_methods=["PUT", "GET", "POST"])
    webhook.async_register(hass, "golden", "Golden local", "golden_local", local, local_only=True)
    webhook.async_register(hass, "golden", "Golden fail", "golden_fail", fail)
    webhook.async_register(hass, "golden", "Golden none", "golden_none", none)


async def run_steps(hass: Any, port: int, norm: Normalizer) -> list[dict[str, Any]]:
    import aiohttp  # noqa: PLC0415

    base = f"http://127.0.0.1:{port}"
    await hass.async_block_till_done()
    for state in hass.states.async_all():
        hass.states.async_remove(state.entity_id)
    await hass.async_block_till_done()
    await add_kid(hass)
    await add_webhooks(hass)
    env: dict[str, str] = {}
    out = []
    async with aiohttp.ClientSession() as session:
        env["token"] = await login(session, base, *OWNER)
        env["kid"] = await login(session, base, *KID)
        for st in STEPS:
            if "ws" in st:
                frames = []
                async with session.ws_connect(base + "/api/websocket") as ws:
                    await ws.receive(timeout=5)
                    await ws.send_str(json.dumps({"type": "auth", "access_token": env[st["bearer"]]}))
                    await ws.receive(timeout=5)
                    for i, cmd in enumerate(st["ws"], 1):
                        await ws.send_str(json.dumps({"id": i, **cmd}))
                        frames.append(norm((await ws.receive(timeout=5)).data, env))
                out.append({"step": st, "frames": frames})
                continue
            headers = {}
            if st["bearer"]:
                headers["Authorization"] = "Bearer " + env[st["bearer"]]
            data = None
            if "body" in st:
                data = st["body"].encode()
                headers["Content-Type"] = "application/json"
            async with session.request(st["method"], base + st["path"], headers=headers, data=data,
                                       allow_redirects=False) as resp:
                body = await resp.text()
                rec: dict[str, Any] = {"status": resp.status}
                for h in HEADERS:
                    if h in resp.headers:
                        rec[h] = resp.headers[h]
            if not st.get("nobody"):
                rec["body"] = norm(body, env).replace(base, "{base}")
            out.append({"step": st, "response": rec})
    return out


async def _main(config_dir: Path, port: int, norm: Normalizer) -> list[dict[str, Any]]:
    from homeassistant import bootstrap  # noqa: PLC0415
    from homeassistant.runner import RuntimeConfig  # noqa: PLC0415

    hass = await bootstrap.async_setup_hass(
        RuntimeConfig(config_dir=str(config_dir), skip_pip=True)
    )
    assert hass is not None, "Home Assistant failed to set up"
    await hass.async_start()
    try:
        return await run_steps(hass, port, norm)
    finally:
        await hass.async_stop()


def main() -> int:
    from homeassistant import runner  # noqa: PLC0415

    out_path, pinned, work = sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3])
    port = _free_port()
    if work.exists():
        raise SystemExit(f"{work} exists; remove it first")
    (work / ".storage").mkdir(parents=True)
    for key in STORAGE_KEYS:
        shutil.copy(pinned / ".storage" / key, work / ".storage" / key)
    shutil.copy(pinned / ".HA_VERSION", work / ".HA_VERSION")
    (work / "configuration.yaml").write_text(CONFIGURATION_YAML.format(port=port))
    norm = Normalizer(known_hex(pinned / ".storage"), str(work.resolve()))
    loop = runner.create_event_loop()
    asyncio.set_event_loop(loop)
    steps = loop.run_until_complete(_main(work, port, norm))
    loop.close()
    asyncio.set_event_loop(None)
    fd = os.open(out_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    os.write(fd, (json.dumps({"client_id": C, "steps": steps}, indent=1, ensure_ascii=False) + "\n").encode())
    os.close(fd)
    return 0


if __name__ == "__main__":
    sys.exit(main())
