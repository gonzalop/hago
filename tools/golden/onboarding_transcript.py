"""Record an onboarding transcript from a real Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/onboarding_transcript.py <out.json> <work dir>

A throwaway instance starts on an empty config dir, so onboarding is not
done. The STEPS below walk /api/onboarding/* over HTTP from 127.0.0.1 (with
their error cases), then check what onboarding created over the websocket
API. Responses keep status, the headers that matter and the body,
normalized as ws_transcript does; hago's internal/bootstrap onboarding test
replays the same steps on an empty config dir.
"""

import asyncio
import contextlib
from collections.abc import Iterator
import json
import os
from pathlib import Path
import socket
import sys
from typing import Any

from ws_transcript import Normalizer

C = "http://127.0.0.1:8123/"
R = "http://127.0.0.1:8123/?auth_callback=1"
PASSWORD = "hago-golden-password"

CONFIGURATION_YAML = """\
homeassistant:
  auth_mfa_modules: []
http:
  server_host: 127.0.0.1
  server_port: {port}
analytics:
auth:
config:
frontend:
lovelace:
onboarding:
person:
websocket_api:
"""


def post(name, path, body, **kw):
    return {"name": name, "method": "POST", "path": path, "json": body if isinstance(body, str) else json.dumps(body), **kw}


USER = {"name": "Golden Owner", "username": "owner", "password": PASSWORD, "client_id": C, "language": "en"}

STEPS: list[dict[str, Any]] = [
    {"name": "status", "method": "GET", "path": "/api/onboarding"},
    {"name": "installation_type", "method": "GET", "path": "/api/onboarding/installation_type"},
    {"name": "index_redirect", "method": "GET", "path": "/", "nobody": True},
    post("users_bad_json", "/api/onboarding/users", "{nope"),
    post("users_missing", "/api/onboarding/users", {"name": "x"}),
    post("users_extra", "/api/onboarding/users", {**USER, "x": 1}),
    post("users_not_normalized", "/api/onboarding/users", {**USER, "username": " Owner "}),
    post("core_config_no_auth", "/api/onboarding/core_config", {}),
    post("users_ok", "/api/onboarding/users", USER, capture={"auth_code": "code"}),
    {"name": "status_user_done", "method": "GET", "path": "/api/onboarding"},
    post("users_again", "/api/onboarding/users", USER),
    {"name": "installation_type_after", "method": "GET", "path": "/api/onboarding/installation_type"},
    {"name": "token", "method": "POST", "path": "/auth/token",
     "form": f"grant_type=authorization_code&client_id={C}&code={{code}}",
     "capture": {"access_token": "a1"}, "nobody": True},
    post("core_config", "/api/onboarding/core_config", "", bearer="a1"),
    post("core_config_again", "/api/onboarding/core_config", "", bearer="a1"),
    post("wait_person", "/api/onboarding/integration/wait", {"domain": "person"}),
    post("wait_nope", "/api/onboarding/integration/wait", {"domain": "nope"}),
    post("wait_missing", "/api/onboarding/integration/wait", {}),
    post("integration_missing", "/api/onboarding/integration", {"client_id": C}, bearer="a1"),
    post("analytics", "/api/onboarding/analytics", "", bearer="a1"),
    {"name": "index_before_done", "method": "GET", "path": "/", "nobody": True},
    post("integration_ok", "/api/onboarding/integration", {"client_id": C, "redirect_uri": R}, bearer="a1",
         capture={"auth_code": "code2"}),
    post("integration_again", "/api/onboarding/integration", {"client_id": C, "redirect_uri": R}, bearer="a1"),
    {"name": "status_done", "method": "GET", "path": "/api/onboarding"},
    {"name": "index_done", "method": "GET", "path": "/", "nobody": True},
    {"name": "ws", "bearer": "a1", "ws": [
        {"type": "analytics"},
        {"type": "analytics/preferences", "preferences": {"base": True, "usage": "x"}},
        {"type": "analytics/preferences", "preferences": {"base": True, "usage": False}},
        {"type": "analytics"},
        {"type": "person/list"},
        {"type": "config/area_registry/list"},
        {"type": "lovelace/dashboards/list"},
        {"type": "lovelace/config", "url_path": "map"},
    ]},
]

HEADERS = ["Content-Type", "Location"]


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def subst(s: str, env: dict[str, str]) -> str:
    for k, v in env.items():
        s = s.replace("{%s}" % k, v)
    return s


async def run_steps(hass: Any, port: int, norm: Normalizer) -> list[dict[str, Any]]:
    import aiohttp  # noqa: PLC0415

    base = f"http://127.0.0.1:{port}"
    env: dict[str, str] = {}
    out = []
    async with aiohttp.ClientSession() as session:
        for st in STEPS:
            if os.environ.get("HAGO_DEBUG") and out:
                print("STEP", out[-1], file=sys.stderr)
            headers = {}
            if "bearer" in st:
                headers["Authorization"] = "Bearer " + env[st["bearer"]]
            if "ws" in st:
                # Onboarding's listeners (the map dashboard) run as tasks.
                await hass.async_block_till_done()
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
            kwargs: dict[str, Any] = {"allow_redirects": False}
            if "json" in st:
                kwargs["data"] = subst(st["json"], env).encode()
                headers["Content-Type"] = "application/json"
            elif "form" in st:
                kwargs["data"] = subst(st["form"], env).encode()
                headers["Content-Type"] = "application/x-www-form-urlencoded"
            async with session.request(st["method"], base + st["path"], headers=headers, **kwargs) as resp:
                body = await resp.text()
                rec: dict[str, Any] = {"status": resp.status}
                for h in HEADERS:
                    if h in resp.headers:
                        rec[h] = resp.headers[h]
            if st.get("capture") and resp.status == 200:
                data = json.loads(body)
                for key, var in st["capture"].items():
                    env[var] = data[key]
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



@contextlib.contextmanager
def english_translations(domains: list[str]) -> Iterator[None]:
    """Install the English translations of domains for the run.

    The checkout has no compiled translations; they are built as
    script.translations develop does (references resolved) and installed
    as a release ships them. Only what this adds is removed afterwards.
    """
    from script.hassfest.translation_data import generate_upload_data  # noqa: PLC0415
    from script.translations.util import flatten_translations, substitute_references  # noqa: PLC0415

    import homeassistant.components as comps  # noqa: PLC0415

    translations = generate_upload_data(Path.cwd())
    flat = flatten_translations(translations)
    made_dirs, made_files = [], []
    for domain in domains:
        strings = translations["component"].get(domain)
        tr = Path(comps.__file__).parent / domain / "translations"
        if strings is None or (tr / "en.json").exists():
            continue
        if not tr.exists():
            tr.mkdir()
            made_dirs.append(tr)
        (tr / "en.json").write_text(json.dumps(substitute_references(strings, flat, fail_on_missing=True)))
        made_files.append(tr / "en.json")
    try:
        yield
    finally:
        for f in made_files:
            f.unlink()
        for d in made_dirs:
            d.rmdir()


def main() -> int:
    from homeassistant import runner  # noqa: PLC0415

    out_path, work = sys.argv[1], Path(sys.argv[2])
    port = _free_port()
    if work.exists():
        raise SystemExit(f"{work} exists; remove it first")
    work.mkdir(parents=True)
    (work / "configuration.yaml").write_text(CONFIGURATION_YAML.format(port=port))
    norm = Normalizer(set(), str(work.resolve()))
    # Onboarding reads its area and dashboard names from its translations.
    with english_translations(["onboarding"]):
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
