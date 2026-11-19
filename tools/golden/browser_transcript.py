"""Record the frontend's websocket traffic against a real Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/browser_transcript.py <out.json> <work dir> [--hago=<binary>]

A throwaway instance starts on an empty config dir, trimmed to hago's
component set: HA's default integrations outside COMPONENTS are not set
up, nor are the integrations onboarding creates. COMPONENTS grows with
hago, and the transcript is recorded again. Onboarding is done over HTTP as the onboarding pages do it, the tokens
go into the browser's localStorage, and headless Chrome (google-chrome, or
$CHROME) then loads each of PAGES. Every websocket message the page sends or
receives is kept (coalesced frames split), normalized as ws_transcript does; hago's
internal/bootstrap browser test replays the sent frames on a fresh hago
and compares the replies.

With --hago, the pages load from `<binary> run <work dir>` instead (no HA
involved): the frontend may ask hago things it did not ask HA, so the
commands hago answered with an error are listed (run.sh browser-hago).
"""

import asyncio
import itertools
import json
import os
from pathlib import Path
import shutil
import socket
import subprocess
import sys
import tempfile
import time
from typing import Any

from onboarding_transcript import english_translations
from ws_transcript import Normalizer

PASSWORD = "golden-owner-password"
USER = {"name": "Golden Owner", "username": "owner", "password": PASSWORD, "language": "en"}

# hago's components (internal/bootstrap).
COMPONENTS = [
    "analytics", "api", "auth", "blueprint", "brands", "config", "counter", "frontend", "group", "http", "input_boolean", "input_button",
    "input_datetime", "input_number", "input_select", "input_text", "labs", "logger",
    "lovelace", "map_tiles", "network", "onboarding", "person", "persistent_notification", "repairs", "schedule",
    "system_health", "system_log", "tag", "timer", "webhook", "websocket_api", "zone",
]

CONFIGURATION_YAML = """\
homeassistant:
  auth_mfa_modules: []
"""

# The http store hago's test writes (internal/bootstrap httpInstance).
HTTP_STORE = {"version": 3, "minor_version": 1, "key": "http", "data": {"stable": {
    "server_port": 0, "server_host": ["127.0.0.1"], "cors_allowed_origins": ["https://cast.home-assistant.io"],
    "login_attempts_threshold": -1, "ip_ban_enabled": True, "ssl_profile": "intermediate_v6",
    "use_x_frame_options": True, "created_at": None, "error": None, "error_message": None},
    "pending": None, "yaml_migration_done": True}}

PAGES = [
    "/onboarding.html",
    "/",
    "/map",
    "/profile/general",
    "/config/dashboard",
    "/config/areas/dashboard",
    "/config/devices/dashboard",
    "/config/entities",
    "/config/person",
    "/config/helpers",
    "/config/users",
    "/config/zone",
    "/config/general",
    "/config/network",
    "/config/system",
    "/config/repairs",
    "/config/logs",
    "/config/info",
    "/config/lovelace/dashboards",
]

# A page is done when no frame arrived for QUIET seconds (at most MAX).
QUIET, MAX = 2.5, 20.0


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def split(frame: str) -> list[tuple[dict[str, Any], str]]:
    """Split a frame into its messages (coalesced frames are lists), each
    with its text as sent."""
    if not frame.startswith("["):
        return [(json.loads(frame), frame)]
    dec, out, i = json.JSONDecoder(), [], 1
    while frame[i] != "]":
        m, end = dec.raw_decode(frame, i)
        out.append((m, frame[i:end]))
        i = end + 1 if frame[end] == "," else end
    return out


async def onboard(session: Any, base: str) -> dict[str, Any]:
    """Create the owner and finish onboarding; return the hassTokens."""
    client_id = base + "/"
    async with session.post(base + "/api/onboarding/users", json={**USER, "client_id": client_id}) as r:
        code = (await r.json())["auth_code"]
    form = {"grant_type": "authorization_code", "client_id": client_id, "code": code}
    async with session.post(base + "/auth/token", data=form) as r:
        tok = await r.json()
    h = {"Authorization": "Bearer " + tok["access_token"]}
    for path in ("core_config", "analytics"):
        async with session.post(base + "/api/onboarding/" + path, headers=h) as r:
            assert r.status == 200, (path, r.status)
    body = {"client_id": client_id, "redirect_uri": client_id + "?auth_callback=1"}
    async with session.post(base + "/api/onboarding/integration", headers=h, json=body) as r:
        assert r.status == 200, r.status
    return {**tok, "hassUrl": base, "clientId": client_id, "expires": int(time.time() * 1000) + tok["expires_in"] * 1000}


class Browser:
    """Headless Chrome over the DevTools protocol, recording websocket frames."""

    def __init__(self, ws: Any) -> None:
        self.ws = ws
        self.ids = itertools.count(1)
        self.pending: dict[int, asyncio.Future] = {}
        self.sockets: dict[str, list[list[str]]] = {}
        self.last = time.monotonic()
        self.reader = asyncio.create_task(self._read())

    async def _read(self) -> None:
        async for msg in self.ws:
            m = json.loads(msg.data)
            if "id" in m:
                self.pending.pop(m["id"]).set_result(m.get("result"))
                continue
            p = m.get("params", {})
            match m.get("method"):
                case "Network.webSocketCreated":
                    self.sockets[p["requestId"]] = []
                case "Network.webSocketFrameSent" | "Network.webSocketFrameReceived" as ev:
                    d = "s" if ev.endswith("Sent") else "r"
                    self.sockets.setdefault(p["requestId"], []).append([d, p["response"]["payloadData"]])
                    self.last = time.monotonic()
                case "Runtime.exceptionThrown":
                    desc = p["exceptionDetails"].get("exception", {}).get("description", "")
                    print("page exception:", desc[:300], file=sys.stderr)

    async def call(self, method: str, **params: Any) -> Any:
        i = next(self.ids)
        fut = asyncio.get_running_loop().create_future()
        self.pending[i] = fut
        await self.ws.send_json({"id": i, "method": method, "params": params})
        return await fut

    async def load(self, url: str) -> list[list[list[str]]]:
        """Navigate to url and return the frames of the sockets it opened."""
        self.sockets = {}
        await self.call("Page.navigate", url=url)
        start = self.last = time.monotonic()
        while time.monotonic() - self.last < QUIET and time.monotonic() - start < MAX:
            await asyncio.sleep(0.2)
        return list(self.sockets.values())


async def run_pages(port: int, norm: Normalizer) -> list[dict[str, Any]]:
    import aiohttp  # noqa: PLC0415

    base = f"http://127.0.0.1:{port}"
    cdp_port = _free_port()
    profile = tempfile.mkdtemp(prefix="hago-golden-chrome-")
    chrome = subprocess.Popen(
        [os.environ.get("CHROME", "google-chrome"), "--headless=new", "--no-sandbox", "--no-first-run",
         f"--remote-debugging-port={cdp_port}", f"--user-data-dir={profile}", "--lang=en-US",
         "--window-size=1280,900", "about:blank"],
        stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    out = []
    try:
        async with aiohttp.ClientSession() as session:
            for _ in range(100):
                try:
                    async with session.get(f"http://127.0.0.1:{cdp_port}/json") as r:
                        targets = await r.json()
                    break
                except aiohttp.ClientError:
                    await asyncio.sleep(0.1)
            page = next(t for t in targets if t["type"] == "page")
            async with session.ws_connect(page["webSocketDebuggerUrl"], max_msg_size=0) as ws:
                b = Browser(ws)
                for m in ("Runtime.enable", "Network.enable", "Page.enable"):
                    await b.call(m)
                env: dict[str, str] = {}
                for path in PAGES:
                    if path != PAGES[0] and not env:
                        tokens = await onboard(session, base)
                        env = {"token": tokens["access_token"], "refresh": tokens["refresh_token"]}
                        await b.call("Runtime.evaluate", expression="localStorage.setItem('hassTokens', %s)"
                                     % json.dumps(json.dumps(tokens)))
                    sockets = await b.load(base + path)
                    out.append({"path": path, "sockets": [
                        [{"d": d, "id": m.get("id"), "type": m.get("type"),
                          "text": norm(text, env).replace(base, "{base}").replace(f":{port}", ":{port}")}
                         for d, f in frames for m, text in split(f)]
                        for frames in sockets]})
                    print(path, [len(f) for f in sockets], file=sys.stderr)
                b.reader.cancel()
    finally:
        chrome.terminate()
        chrome.wait()
        shutil.rmtree(profile, ignore_errors=True)
    return out


def store_default_exposure(hass: Any) -> None:
    """Do what conversation's async_setup_default_agent does for exposure.

    conversation is a default integration (a base platform) that hago does
    not set up; hago stores the default exposure of new entities as it
    does, so the recording does too.
    """
    from homeassistant.components.homeassistant.exposed_entities import async_should_expose  # noqa: PLC0415
    from homeassistant.const import MATCH_ALL  # noqa: PLC0415
    from homeassistant.core import callback  # noqa: PLC0415
    from homeassistant.helpers.event import async_track_state_added_domain  # noqa: PLC0415
    from homeassistant.helpers.start import async_at_started  # noqa: PLC0415

    @callback
    def added(event: Any) -> None:
        async_should_expose(hass, "conversation", event.data["entity_id"])

    @callback
    def started(hass: Any) -> None:
        for state in hass.states.async_all():
            async_should_expose(hass, "conversation", state.entity_id)
        async_track_state_added_domain(hass, MATCH_ALL, added)

    async_at_started(hass, started)


async def _main(config_dir: Path, port: int, norm: Normalizer) -> list[dict[str, Any]]:
    from homeassistant import bootstrap, config_entries  # noqa: PLC0415
    from homeassistant.runner import RuntimeConfig  # noqa: PLC0415

    bootstrap.DEFAULT_INTEGRATIONS = set(COMPONENTS)
    flow_init = config_entries.ConfigEntriesFlowManager.async_init

    async def no_onboarding_flows(self: Any, handler: str, *, context: Any = None, **kw: Any) -> Any:
        if context and context.get("source") == "onboarding":
            return None
        return await flow_init(self, handler, context=context, **kw)

    config_entries.ConfigEntriesFlowManager.async_init = no_onboarding_flows

    hass = await bootstrap.async_setup_hass(RuntimeConfig(config_dir=str(config_dir), skip_pip=True))
    assert hass is not None, "Home Assistant failed to set up"
    store_default_exposure(hass)
    await hass.async_start()
    try:
        return await run_pages(port, norm)
    finally:
        await hass.async_stop()


async def run_hago(binary: str, work: Path, port: int, norm: Normalizer) -> list[dict[str, Any]]:
    proc = subprocess.Popen([binary, "run", str(work)], stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        for _ in range(100):
            try:
                with socket.create_connection(("127.0.0.1", port), timeout=0.1):
                    break
            except OSError:
                await asyncio.sleep(0.1)
        return await run_pages(port, norm)
    finally:
        proc.terminate()
        proc.wait()


def errors(pages: list[dict[str, Any]]) -> list[str]:
    """The commands answered with an error, one line each."""
    out = []
    for page in pages:
        for sock in page["sockets"]:
            sent = {m["id"]: m["text"] for m in sock if m["d"] == "s"}
            for m in sock:
                if m["d"] == "r" and m["type"] == "result" and '"success":false' in m["text"]:
                    out.append(f"{page['path']}: {sent.get(m['id'])} -> {m['text']}")
    return out


def main() -> int:
    out_path, work = sys.argv[1], Path(sys.argv[2])
    hago = next((a.removeprefix("--hago=") for a in sys.argv[3:] if a.startswith("--hago=")), None)
    port = _free_port()
    if work.exists():
        raise SystemExit(f"{work} exists; remove it first")
    (work / ".storage").mkdir(parents=True)
    (work / "configuration.yaml").write_text(CONFIGURATION_YAML)
    HTTP_STORE["data"]["stable"]["server_port"] = port
    (work / ".storage" / "http").write_text(json.dumps(HTTP_STORE))
    norm = Normalizer(set(), str(work.resolve()))
    if hago:
        pages = asyncio.run(run_hago(hago, work, port, norm))
        Path(out_path).write_text(json.dumps({"user": USER, "pages": pages}, indent=1, ensure_ascii=False) + "\n")
        print("\n".join(errors(pages)) or "no errors")
        return 0

    from homeassistant import runner  # noqa: PLC0415

    with english_translations([*COMPONENTS, "homeassistant"]):
        loop = runner.create_event_loop()
        asyncio.set_event_loop(loop)
        pages = loop.run_until_complete(_main(work, port, norm))
        loop.close()
        asyncio.set_event_loop(None)
    fd = os.open(out_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    os.write(fd, (json.dumps({"user": USER, "pages": pages}, indent=1, ensure_ascii=False) + "\n").encode())
    os.close(fd)
    return 0


if __name__ == "__main__":
    sys.exit(main())
