"""Record a websocket API transcript from a real Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/ws_transcript.py <out.json> <pinned config dir> <work dir>

A throwaway instance starts on a copy of the pinned config dir. Access
tokens come from the /auth login flow over HTTP; then each SCENARIO opens a
websocket on /api/websocket and runs its steps. After every step a ping
with a higher id acts as a barrier: everything the server sent before the
pong is the step's output. Frames are normalized (see normalize) so that
ids, tokens and times that differ between runs compare equal; hago's
internal/wsapi transcript test replays the same scenarios and applies the
same normalization.
"""

import asyncio
import json
import os
from pathlib import Path
import re
import shutil
import socket
import sys
from typing import Any

C = "http://127.0.0.1:8123/"
OWNER = ("owner", "hago-golden-password")

CONFIGURATION_YAML = """\
homeassistant:
  auth_mfa_modules: []
http:
  server_host: 127.0.0.1
  server_port: {port}
auth:
config:
websocket_api:
"""

STORAGE_KEYS = ["auth", "auth_provider.homeassistant", "core.config", "http.auth", "onboarding"]

_ids = iter(range(100, 100_000_000, 100))


def nid() -> int:
    return next(_ids)


def cmd(type_: str, **fields: Any) -> dict[str, Any]:
    """A step sending one command with the next id."""
    return {"send": json.dumps({"id": nid(), "type": type_, **fields})}


def raw(text: str) -> dict[str, Any]:
    """A step sending text as is (it may use {id} for the next id)."""
    return {"send": text.replace("{id}", str(nid()))}


def main_part1() -> list[dict[str, Any]]:
    s: list[dict[str, Any]] = [
        cmd("ping"),
        raw('{"id":{id},"type":"ping","x":1}'),
    ]
    last = nid()
    s += [
        {"send": json.dumps({"id": last, "type": "ping"})},
        {"send": json.dumps({"id": last, "type": "ping"})},  # id reuse
        raw('{"type":"ping"}'),
        raw('{"id":"x","type":"ping"}'),
        raw('{"id":0,"type":"ping"}'),
        raw('{"id":-5,"type":"ping","password":"secret"}'),
        raw("5"),
        raw('{"id":{id},"type":5}'),
        raw('{"id":1.5e3,"type":"ping"}'),
        raw('{"id":true,"type":"ping"}'),
        cmd("hago/does_not_exist"),
    ]
    a, b = nid(), nid()
    s += [
        {"send": json.dumps([{"id": a, "type": "ping"}, {"id": b, "type": "ping"}])},
        cmd("get_config"),
        cmd("get_states"),
    ]
    ents, events = nid(), nid()
    s += [
        {"send": json.dumps({"id": ents, "type": "subscribe_entities"})},
        {"send": json.dumps({"id": events, "type": "subscribe_events", "event_type": "state_changed"})},
        {"set_state": ["light.kitchen", "on", {"brightness": 100, "friendly_name": "Kitchen"}]},
        {"set_state": ["light.kitchen", "on", {"brightness": 50, "friendly_name": "Kitchen"}]},
        {"set_state": ["light.kitchen", "off", {"friendly_name": "Kitchen"}]},
        cmd("get_states"),
        cmd("subscribe_entities", entity_ids=["light.kitchen"]),
        cmd("subscribe_entities", entity_ids="light.kitchen, light.nope"),
        cmd("subscribe_entities", include={"domains": ["switch"]}),
        cmd("subscribe_entities", exclude={"entity_globs": ["light.*"]}),
        cmd("subscribe_entities", entity_ids=["bad id"]),
        cmd("subscribe_entities", include={"domains": "switch", "x": 1}),
        {"set_state": ["switch.fan", "on", {}]},
        {"remove_state": "switch.fan"},
        cmd("unsubscribe_events", subscription=events),
        cmd("unsubscribe_events", subscription=events),
        cmd("unsubscribe_events", subscription="x"),
        {"set_state": ["light.kitchen", "on", {"friendly_name": "Kitchen"}]},
    ]
    custom = nid()
    s += [
        {"send": json.dumps({"id": custom, "type": "subscribe_events", "event_type": "hago_test"})},
        cmd("fire_event", event_type="hago_test", event_data={"a": 1, "b": [1, 2]}),
        cmd("fire_event", event_type="hago_test"),
        cmd("fire_event"),
        cmd("fire_event", event_type="hago_test", event_data=[1]),
        cmd("fire_event", event_type="x" * 65),
        cmd("subscribe_events", event_type=5),
        cmd("subscribe_events", event_type="state_reported"),
        cmd("call_service", domain="nope", service="nope"),
        cmd("call_service", domain="Nope", service="nope"),
        cmd("call_service", domain="nope"),
        cmd("call_service", domain="nope", service="nope", target={"entity_id": "bad"}),
        cmd("call_service", domain="nope", service="nope", target={"device_id": 5}),
        cmd("call_service", domain="nope", service="nope", return_response="yes"),
        cmd("call_service", domain="nope", service="nope", service_data=[]),
        cmd("slugify", text="Hello Wörld! Ünïcode"),
        cmd("slugify", text=5),
        cmd("extract_from_target", target={"entity_id": ["light.kitchen"], "device_id": ["nodev"],
                                            "area_id": "noarea", "floor_id": ["nofloor"], "label_id": ["nolabel"]}),
        cmd("extract_from_target", target={"entity_id": "light.kitchen", "exclude": {"entity_id": "light.x"}}),
        cmd("extract_from_target", target={"entity_id": "Light.Kitchen"}),
        cmd("extract_from_target"),
        cmd("manifest/get", integration="homeassistant"),
        cmd("manifest/get", integration="hago_no_such_integration"),
        cmd("manifest/list", integrations=["homeassistant"]),
        cmd("manifest/list", integrations=["hago_no_such_integration"]),
        cmd("integration/wait", domain="http"),
        cmd("integration/wait", domain="hago_no_such_integration"),
        cmd("subscribe_bootstrap_integrations"),
        cmd("subscribe_system_state"),
        cmd("dismiss_system_state"),
        cmd("supported_features", features={"coalesce_messages": "x"}),
        cmd("supported_features"),
        cmd("auth/current_user"),
        cmd("auth/refresh_tokens"),
        cmd("auth/sign_path", path="/api/states?x=1"),
        cmd("auth/sign_path", path="/api/states", expires=60),
        cmd("auth/sign_path"),
        dict(cmd("auth/long_lived_access_token", lifespan=10, client_name="hago"), capture={"result": "llat"}),
        cmd("auth/long_lived_access_token", lifespan=10, client_name="hago"),
        cmd("auth/long_lived_access_token", lifespan="x", client_name="hago2"),
        cmd("auth/refresh_tokens"),
        cmd("auth/refresh_token_set_expiry", refresh_token_id="nope", enable_expiry=True),
        cmd("auth/delete_refresh_token", refresh_token_id="nope"),
        cmd("auth/delete_all_refresh_tokens", token_type="long_lived_access_token", delete_current_token=False),
        cmd("auth/refresh_tokens"),
        cmd("config/auth/list"),
        dict(cmd("config/auth/create", name="Kid", group_ids=["system-users"]), capture={"result.user.id": "kid"}),
        cmd("config/auth/create", name="Bad", group_ids=["nope"]),
        cmd("config/auth/create"),
        raw('{"id":{id},"type":"config/auth/update","user_id":"{kid}","name":"Kiddo","local_only":true}'),
        cmd("config/auth/update", user_id="nope", name="x"),
        cmd("config/auth/update", user_id="{owner_id}", is_active=False),
        raw('{"id":{id},"type":"config/auth_provider/homeassistant/create","user_id":"{kid}","username":"kid","password":"kidpw"}'),
        raw('{"id":{id},"type":"config/auth_provider/homeassistant/create","user_id":"{kid}","username":"kid2","password":"kidpw"}'),
        cmd("config/auth_provider/homeassistant/create", user_id="nope", username="x", password="y"),
        cmd("config/auth_provider/homeassistant/change_password", current_password="wrong", new_password="x"),
        cmd("config/auth_provider/homeassistant/admin_change_password", user_id="nope", password="x"),
        cmd("config/auth_provider/homeassistant/admin_change_username", user_id="nope", username="x"),
        cmd("config/auth_provider/homeassistant/delete", username="nobody"),
        cmd("config/auth_provider/homeassistant/delete", username="owner"),
        cmd("config/auth/delete", user_id="{owner_id}"),
        cmd("config/auth/delete", user_id="nope"),
        cmd("config/auth/list"),
        {"login": ["kid", "kidpw"], "capture": "kidtoken"},
    ]
    return s


def nonadmin() -> list[dict[str, Any]]:
    return [
        cmd("fire_event", event_type="x"),
        cmd("subscribe_events", event_type="call_service"),
        cmd("subscribe_events"),
        cmd("subscribe_events", event_type="state_changed"),
        cmd("config/auth/list"),
        cmd("config/auth_provider/homeassistant/change_password", current_password="kidpw", new_password="kidpw2"),
        cmd("config/auth_provider/homeassistant/admin_change_password", user_id="{kid}", password="x"),
        cmd("auth/current_user"),
        cmd("get_states"),
        cmd("subscribe_system_state"),
    ]


def main_part2() -> list[dict[str, Any]]:
    return [
        raw('{"id":{id},"type":"config/auth_provider/homeassistant/admin_change_username","user_id":"{kid}","username":"kiddo"}'),
        raw('{"id":{id},"type":"config/auth_provider/homeassistant/admin_change_password","user_id":"{kid}","password":"other"}'),
        cmd("config/auth/list"),
        cmd("config/auth_provider/homeassistant/delete", username="kiddo"),
        raw('{"id":{id},"type":"config/auth/delete","user_id":"{kid}"}'),
        cmd("config/auth/list"),
    ]


def revoke() -> list[dict[str, Any]]:
    return [
        dict(cmd("auth/refresh_tokens"), capture={"current_token_id": "cur"}),
        raw('{"id":{id},"type":"auth/delete_refresh_token","refresh_token_id":"{cur}"}'),
    ]


def revoke_all() -> list[dict[str, Any]]:
    return [cmd("auth/delete_all_refresh_tokens")]


AUTH_SCENARIOS = [
    ("auth_no_token", '{"type":"auth"}'),
    ("auth_wrong_type", '{"type":"login"}'),
    ("auth_both", '{"type":"auth","access_token":"x","api_password":"y"}'),
    ("auth_int_token", '{"type":"auth","access_token":5}'),
    ("auth_bad_json", "not json"),
    ("auth_list", "[]"),
    ("auth_extra", '{"type":"auth","access_token":"{token}","extra":1}'),
    ("auth_bad_token", '{"type":"auth","access_token":"nope"}'),
]


def scenarios() -> list[dict[str, Any]]:
    out: list[dict[str, Any]] = [
        {"name": name, "auth_raw": text, "steps": []} for name, text in AUTH_SCENARIOS
    ]
    out += [
        {"name": "main1", "auth": "token", "steps": main_part1()},
        {"name": "nonadmin", "auth": "kidtoken", "steps": nonadmin()},
        {"name": "main2", "auth": "token", "steps": main_part2()},
        {"name": "revoke", "auth": "token2", "steps": revoke()},
        {"name": "revoke_all", "auth": "token3", "steps": revoke_all()},
    ]
    # The barrier ping of a step must be above every id sent so far (ids
    # have to increase) and below the next step's ids, which go up by 100.
    for sc in out:
        last = 0
        for st in sc["steps"]:
            if "login" in st:
                continue
            ids = [int(x) for x in re.findall(r'"id":\s*(\d+)[,}]', st.get("send", ""))]
            last = max([last, *ids]) + 1
            st["barrier"] = last
    return out


# Normalization, mirrored by the Go replay.
ULID = re.compile(r'"[0-9A-HJKMNP-TV-Z]{26}"')
HEX32 = re.compile(r"\b[0-9a-f]{32}\b")
ISOTIME = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:[+-]\d\d:\d\d)?")
FLOATTIME = re.compile(r'"(lc|lu)":\d+(?:\.\d+)?')
AUTHSIG = re.compile(r"authSig=[A-Za-z0-9_.-]+")
COMPONENTS = re.compile(r'"components":\[[^\]]*\]')


class Normalizer:
    """Replace run-specific values by stable placeholders."""

    def __init__(self, known_hex: set[str], config_dir: str) -> None:
        self.known = known_hex
        self.config_dir = config_dir
        self.ulids: dict[str, str] = {}
        self.hexes: dict[str, str] = {}

    def __call__(self, s: str, env: dict[str, str]) -> str:
        for k, v in sorted(env.items(), key=lambda kv: -len(kv[1])):
            if v and len(v) > 8:
                s = s.replace(v, "{%s}" % k)
        s = s.replace(self.config_dir, "{config}")
        s = AUTHSIG.sub("authSig={sig}", s)
        s = COMPONENTS.sub('"components":[...]', s)
        s = ULID.sub(lambda m: '"{ulid%s}"' % self._num(self.ulids, m.group(0)), s)
        s = HEX32.sub(lambda m: m.group(0) if m.group(0) in self.known else "{hex%s}" % self._num(self.hexes, m.group(0)), s)
        s = ISOTIME.sub("{time}", s)
        return FLOATTIME.sub(r'"\1":{ts}', s)

    @staticmethod
    def _num(d: dict[str, str], k: str) -> str:
        if k not in d:
            d[k] = str(len(d) + 1)
        return d[k]


def subst(s: str, env: dict[str, str]) -> str:
    for k, v in env.items():
        s = s.replace("{%s}" % k, v)
    return s


def capture(frames: list[str], spec: dict[str, str], env: dict[str, str]) -> None:
    for frame in frames:
        msg = json.loads(frame)
        if msg.get("type") != "result" or not msg.get("success"):
            continue
        for path, var in spec.items():
            if path == "current_token_id":
                env[var] = next(t["id"] for t in msg["result"] if t["is_current"])
                continue
            v: Any = msg
            for part in path.split("."):
                v = v[part]
            env[var] = v


async def login(session: Any, base: str, user: str, password: str) -> str:
    async with session.post(base + "/auth/login_flow", json={
        "client_id": C, "handler": ["homeassistant", None], "redirect_uri": C}) as r:
        flow = (await r.json())["flow_id"]
    async with session.post(base + f"/auth/login_flow/{flow}", json={
        "client_id": C, "username": user, "password": password}) as r:
        body = await r.json()
        if "result" not in body:
            raise RuntimeError(f"login of {user} failed: {body}")
        code = body["result"]
    async with session.post(base + "/auth/token", data={
        "grant_type": "authorization_code", "client_id": C, "code": code}) as r:
        return (await r.json())["access_token"]


def answer_ids(text: str) -> set[int]:
    """Ids of the commands in a sent text that will get a result or pong."""
    try:
        msg = json.loads(text)
    except ValueError:
        return set()
    items = msg if isinstance(msg, list) else [msg]
    return {
        m["id"] for m in items
        if isinstance(m, dict) and type(m.get("id")) is int and m["id"] > 0 and isinstance(m.get("type"), str)
    }


async def recv_answers(ws: Any, ids: set[int], frames: list[str]) -> bool:
    """Read frames until every id got its result or pong; True if closed."""
    import aiohttp  # noqa: PLC0415

    while ids:
        try:
            msg = await ws.receive(timeout=10)
        except TimeoutError:
            return False
        if msg.type != aiohttp.WSMsgType.TEXT:
            return True
        frames.append(msg.data)
        m = json.loads(msg.data)
        if m.get("type") in ("result", "pong"):
            ids.discard(m.get("id"))
    return False


async def recv_until_pong(ws: Any, barrier: int, frames: list[str]) -> tuple[list[str], bool]:
    import aiohttp  # noqa: PLC0415

    while True:
        try:
            msg = await ws.receive(timeout=5)
        except TimeoutError:
            return frames, False
        if msg.type != aiohttp.WSMsgType.TEXT:
            return frames, True
        if msg.data == json.dumps({"id": barrier, "type": "pong"}, separators=(",", ":")):
            return frames, False
        frames.append(msg.data)


async def run(hass: Any, port: int, norm: Normalizer) -> list[dict[str, Any]]:
    import aiohttp  # noqa: PLC0415

    base = f"http://127.0.0.1:{port}"
    env: dict[str, str] = {}
    out = []
    # HA always sets up its default integrations (frontend, backup, zone,
    # ...); hago has none of their entities yet, so both start stateless.
    await hass.async_block_till_done()
    for state in hass.states.async_all():
        hass.states.async_remove(state.entity_id)
    await asyncio.sleep(1)
    await hass.async_block_till_done()
    if os.environ.get("HAGO_WS_DEBUG"):
        print("LEFT", [s.entity_id for s in hass.states.async_all()], file=sys.stderr)
    async with aiohttp.ClientSession() as session:
        for var in ("token", "token2", "token3"):
            env[var] = await login(session, base, *OWNER)
        owner = next(u for u in await hass.auth.async_get_users() if u.is_owner)
        env["owner_id"] = owner.id
        for sc in scenarios():
            rec: dict[str, Any] = {"name": sc["name"], "steps": []}
            async with session.ws_connect(base + "/api/websocket") as ws:
                first = await ws.receive(timeout=5)
                rec["hello"] = norm(first.data, env)
                if "auth_raw" in sc:
                    await ws.send_str(subst(sc["auth_raw"], env))
                    frames = []
                    while True:
                        msg = await ws.receive(timeout=5)
                        if msg.type != aiohttp.WSMsgType.TEXT:
                            break
                        frames.append(norm(msg.data, env))
                    rec["auth"] = {"send": sc["auth_raw"], "recv": frames, "closed": True}
                    out.append(rec)
                    continue
                await ws.send_str(json.dumps({"type": "auth", "access_token": env[sc["auth"]]}))
                rec["auth"] = {"recv": [norm((await ws.receive(timeout=5)).data, env)]}
                closed = False
                for st in sc["steps"]:
                    if closed:
                        break
                    if "login" in st:
                        env[st["capture"]] = await login(session, base, *st["login"])
                        rec["steps"].append({"login": st["login"], "capture": st["capture"]})
                        continue
                    frames: list[str] = []
                    if "set_state" in st:
                        hass.states.async_set(*st["set_state"])
                    elif "remove_state" in st:
                        hass.states.async_remove(st["remove_state"])
                    else:
                        await ws.send_str(subst(st["send"], env))
                        closed = await recv_answers(ws, answer_ids(st["send"]), frames)
                    if not closed:
                        barrier = st["barrier"]
                        await ws.send_str(json.dumps({"id": barrier, "type": "ping"}))
                        frames, closed = await recv_until_pong(ws, barrier, frames)
                    if st.get("capture"):
                        capture(frames, st["capture"], env)
                    rec["steps"].append({**st, "recv": [norm(f, env) for f in frames], "closed": closed})
                    if os.environ.get("HAGO_WS_DEBUG"):
                        print("STEP", st.get("send") or st, frames, file=sys.stderr)
            out.append(rec)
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
        return await run(hass, port, norm)
    finally:
        await hass.async_stop()


def known_hex(storage: Path) -> set[str]:
    found: set[str] = set()
    for f in storage.iterdir():
        found.update(HEX32.findall(f.read_text()))
    return found


def main() -> int:
    from homeassistant import runner  # noqa: PLC0415

    out_path, pinned, work = sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3])
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    if work.exists():
        raise SystemExit(f"{work} exists; remove it first")
    # Only the storage the websocket API reads: without config entries,
    # registries and helper collections, both sides set up the same few
    # integrations and start with the same states.
    (work / ".storage").mkdir(parents=True)
    for key in STORAGE_KEYS:
        shutil.copy(pinned / ".storage" / key, work / ".storage" / key)
    shutil.copy(pinned / ".HA_VERSION", work / ".HA_VERSION")
    (work / "configuration.yaml").write_text(CONFIGURATION_YAML.format(port=port))
    norm = Normalizer(known_hex(pinned / ".storage"), str(work.resolve()))
    loop = runner.create_event_loop()
    asyncio.set_event_loop(loop)
    recs = loop.run_until_complete(_main(work, port, norm))
    loop.close()
    asyncio.set_event_loop(None)
    fd = os.open(out_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    os.write(fd, (json.dumps({"client_id": C, "scenarios": recs}, indent=1, ensure_ascii=False) + "\n").encode())
    os.close(fd)
    return 0


if __name__ == "__main__":
    sys.exit(main())
