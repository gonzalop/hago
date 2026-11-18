"""Record an auth HTTP transcript from a real Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/auth_transcript.py <out.json> <pinned config dir> <work dir>

A throwaway instance starts on a copy of the pinned config dir (storage
seed), with two extra homeassistant-provider logins ("spare", "spare2") that
no user is linked to yet. The STEPS below run against /auth/* over HTTP from
127.0.0.1; every response keeps status, the headers that matter and the
body, with flow ids, codes and tokens replaced by {name} placeholders as
they are captured. hago's internal/components/auth test replays the same
steps (they are written into the golden) against hago on the same storage.
"""

import asyncio
import base64
import json
import os
from pathlib import Path
import shutil
import socket
import sys
from typing import Any

import bcrypt

C = "http://127.0.0.1:8123/"
R = "http://127.0.0.1:8123/?auth_callback=1"
OWNER = ("owner", "hago-golden-password")
SPARE_PASSWORD = "spare-password"
VERIFIER = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
CHALLENGE = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"

CONFIGURATION_YAML = """\
http:
  server_host: 127.0.0.1
  server_port: {port}
auth:
onboarding:
"""


def flow(name, extra=None):
    body = {"client_id": C, "handler": ["homeassistant", None], "redirect_uri": R}
    body.update(extra or {})
    return {"name": name, "method": "POST", "path": "/auth/login_flow", "json": json.dumps(body)}


def step(name, flow_var, body, capture=None):
    s = {"name": name, "method": "POST", "path": "/auth/login_flow/{%s}" % flow_var, "json": json.dumps(body)}
    if capture:
        s["capture"] = capture
    return s


def login(prefix, user, password, extra=None):
    """Steps that log in and capture the authorization code as prefix_code."""
    return [
        dict(flow(f"{prefix}_flow", extra), capture={"flow_id": f"{prefix}_flow"}),
        step(f"{prefix}_login", f"{prefix}_flow",
             {"client_id": C, "username": user, "password": password},
             capture={"result": f"{prefix}_code"}),
    ]


def token(name, fields, multipart=False, capture=None):
    s = {"name": name, "method": "POST", "path": "/auth/token"}
    if multipart:
        s["multipart"] = fields
    else:
        s["form"] = "&".join(f"{k}={v}" for k, v in fields)
    if capture:
        s["capture"] = capture
    return s


STEPS: list[dict[str, Any]] = [
    {"name": "providers", "method": "GET", "path": "/auth/providers"},
    {"name": "login_flow_get", "method": "GET", "path": "/auth/login_flow"},
    {"name": "flow_invalid_json", "method": "POST", "path": "/auth/login_flow", "json": "{nope"},
    {"name": "flow_empty", "method": "POST", "path": "/auth/login_flow", "json": "{}"},
    flow("flow_extra_key", {"bogus": 1}),
    flow("flow_handler_3", {"handler": ["homeassistant", None, None]}),
    flow("flow_handler_1", {"handler": ["homeassistant"]}),
    flow("flow_handler_int", {"handler": ["homeassistant", 1]}),
    flow("flow_client_id_int", {"client_id": 5}),
    flow("flow_long_client_id", {"client_id": "http://x/" + "a" * 2048}),
    flow("flow_bad_challenge", {"code_challenge": "short", "code_challenge_method": "S256"}),
    flow("flow_bad_client_id", {"client_id": "ftp://example.com/"}),
    flow("flow_response_type", {"response_type": "token"}),
    flow("flow_method_only", {"code_challenge_method": "S256"}),
    flow("flow_plain", {"code_challenge": CHALLENGE, "code_challenge_method": "plain"}),
    flow("flow_challenge_no_method", {"code_challenge": CHALLENGE}),
    flow("flow_unknown_handler", {"handler": ["insecure_example", None]}),
    flow("flow_unknown_id", {"handler": ["homeassistant", "x"]}),
    dict(flow("flow_ok"), capture={"flow_id": "f1"}),
    {"name": "flow_resource_get", "method": "GET", "path": "/auth/login_flow/{f1}"},
    step("step_no_client_id", "f1", {"username": "owner", "password": "x"}),
    step("step_bad_client_id", "f1", {"client_id": "ftp://x/", "username": "owner", "password": "x"}),
    step("step_missing_password", "f1", {"client_id": C, "username": "owner"}),
    step("step_password_int", "f1", {"client_id": C, "username": "owner", "password": 1}),
    step("step_extra_key", "f1", {"client_id": C, "username": "owner", "password": "x", "x": "y"}),
    step("step_wrong_password", "f1", {"client_id": C, "username": "owner", "password": "wrong"}),
    step("step_unknown_user", "f1", {"client_id": C, "username": "nobody", "password": "wrong"}),
    step("step_ok", "f1", {"client_id": C, "username": " OWNER ", "password": OWNER[1]},
         capture={"result": "c1"}),
    step("step_after_finish", "f1", {"client_id": C, "username": "owner", "password": "x"}),
    {"name": "step_unknown_flow", "method": "POST", "path": "/auth/login_flow/deadbeef", "json": json.dumps({"client_id": C})},
    {"name": "delete_unknown", "method": "DELETE", "path": "/auth/login_flow/deadbeef"},
    dict(flow("flow_to_delete"), capture={"flow_id": "f2"}),
    {"name": "delete_ok", "method": "DELETE", "path": "/auth/login_flow/{f2}"},
    step("step_deleted", "f2", {"client_id": C, "username": "owner", "password": "x"}),
    token("token_no_grant", [("client_id", C)]),
    token("token_bad_grant", [("grant_type", "password")]),
    token("token_duplicate", [("grant_type", "authorization_code"), ("grant_type", "authorization_code")]),
    token("token_bad_client", [("grant_type", "authorization_code"), ("client_id", "ftp://x/"), ("code", "{c1}")]),
    token("token_no_client", [("grant_type", "authorization_code"), ("code", "{c1}")]),
    token("token_no_code", [("grant_type", "authorization_code"), ("client_id", C)]),
    token("token_other_client", [("grant_type", "authorization_code"), ("client_id", "http://other.example/"), ("code", "{c1}")]),
    token("token_ok", [("grant_type", "authorization_code"), ("client_id", C), ("code", "{c1}")],
          multipart=True, capture={"access_token": "a1", "refresh_token": "r1"}),
    token("token_reuse", [("grant_type", "authorization_code"), ("client_id", C), ("code", "{c1}")]),
    *login("v", OWNER[0], OWNER[1]),
    token("token_unexpected_verifier", [("grant_type", "authorization_code"), ("client_id", C), ("code", "{v_code}"), ("code_verifier", VERIFIER)]),
    *login("p1", OWNER[0], OWNER[1], {"code_challenge": CHALLENGE, "code_challenge_method": "S256"}),
    token("pkce_missing_verifier", [("grant_type", "authorization_code"), ("client_id", C), ("code", "{p1_code}")]),
    *login("p2", OWNER[0], OWNER[1], {"code_challenge": CHALLENGE, "code_challenge_method": "S256"}),
    token("pkce_wrong_verifier", [("grant_type", "authorization_code"), ("client_id", C), ("code", "{p2_code}"), ("code_verifier", VERIFIER[:-1] + "x")]),
    *login("p3", OWNER[0], OWNER[1], {"code_challenge": CHALLENGE, "code_challenge_method": "S256"}),
    token("pkce_ok", [("grant_type", "authorization_code"), ("client_id", C), ("code", "{p3_code}"), ("code_verifier", VERIFIER)],
          capture={"access_token": "a3", "refresh_token": "r3"}),
    token("refresh_missing", [("grant_type", "refresh_token"), ("client_id", C)]),
    token("refresh_unknown", [("grant_type", "refresh_token"), ("client_id", C), ("refresh_token", "nope")]),
    token("refresh_other_client", [("grant_type", "refresh_token"), ("client_id", "http://other.example/"), ("refresh_token", "{r1}")]),
    token("refresh_no_client", [("grant_type", "refresh_token"), ("refresh_token", "{r1}")]),
    token("refresh_bad_client", [("grant_type", "refresh_token"), ("client_id", "ftp://x/"), ("refresh_token", "{r1}")]),
    token("refresh_ok", [("grant_type", "refresh_token"), ("client_id", C), ("refresh_token", "{r1}")],
          multipart=True, capture={"access_token": "a2"}),
    {"name": "link_no_auth", "method": "POST", "path": "/auth/link_user", "json": "{}"},
    {"name": "link_bad_json", "method": "POST", "path": "/auth/link_user", "json": "[", "bearer": "a1"},
    {"name": "link_extra", "method": "POST", "path": "/auth/link_user", "json": '{"x": 1}', "bearer": "a2"},
    {"name": "link_bad_code", "method": "POST", "path": "/auth/link_user", "json": json.dumps({"client_id": C, "code": "nope"}), "bearer": "a2"},
    *login("s", "spare", SPARE_PASSWORD),
    {"name": "link_ok", "method": "POST", "path": "/auth/link_user", "json": json.dumps({"client_id": C, "code": "{s_code}"}), "bearer": "a2"},
    *login("s2", "spare", SPARE_PASSWORD),
    token("token_linked", [("grant_type", "authorization_code"), ("client_id", C), ("code", "{s2_code}")],
          capture={"access_token": "a4", "refresh_token": "r4"}),
    *login("o", OWNER[0], OWNER[1]),
    {"name": "link_already", "method": "POST", "path": "/auth/link_user", "json": json.dumps({"client_id": C, "code": "{o_code}"}), "bearer": "a2"},
    *login("n", "spare2", SPARE_PASSWORD),
    token("token_new_user", [("grant_type", "authorization_code"), ("client_id", C), ("code", "{n_code}")],
          capture={"access_token": "a5", "refresh_token": "r5"}),
    {"name": "revoke_empty", "method": "POST", "path": "/auth/revoke", "form": ""},
    {"name": "revoke_unknown", "method": "POST", "path": "/auth/revoke", "form": "token=nope"},
    {"name": "revoke_ok", "method": "POST", "path": "/auth/revoke", "form": "token={r1}"},
    token("refresh_revoked", [("grant_type", "refresh_token"), ("client_id", C), ("refresh_token", "{r1}")]),
    token("token_action_revoke", [("action", "revoke"), ("token", "{r3}")]),
    token("refresh_revoked_by_action", [("grant_type", "refresh_token"), ("client_id", C), ("refresh_token", "{r3}")]),
    {"name": "well_known_oauth", "method": "GET", "path": "/.well-known/oauth-authorization-server"},
    {"name": "well_known_resource", "method": "GET", "path": "/.well-known/oauth-protected-resource"},
]

HEADERS = ["Content-Type", "Cache-Control", "Pragma", "Allow"]


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def subst(s: str, env: dict[str, str]) -> str:
    for k, v in env.items():
        s = s.replace("{%s}" % k, v)
    return s


def normalize(s: str, env: dict[str, str]) -> str:
    # Longest values first, so a token never leaves part of itself behind.
    for k, v in sorted(env.items(), key=lambda kv: -len(kv[1])):
        if v:
            s = s.replace(v, "{%s}" % k)
    return s


async def run_steps(port: int) -> list[dict[str, Any]]:
    import aiohttp  # noqa: PLC0415

    base = f"http://127.0.0.1:{port}"
    env: dict[str, str] = {}
    out = []
    async with aiohttp.ClientSession() as session:
        for st in STEPS:
            headers = {}
            kwargs: dict[str, Any] = {}
            if "bearer" in st:
                headers["Authorization"] = "Bearer " + env[st["bearer"]]
            if "json" in st:
                kwargs["data"] = subst(st["json"], env).encode()
                headers["Content-Type"] = "application/json"
            elif "form" in st:
                kwargs["data"] = subst(st["form"], env).encode()
                headers["Content-Type"] = "application/x-www-form-urlencoded"
            elif "multipart" in st:
                fd = aiohttp.FormData()
                for k, v in st["multipart"]:
                    fd.add_field(k, subst(v, env))
                kwargs["data"] = fd
            async with session.request(
                st["method"], base + subst(st["path"], env), headers=headers, **kwargs
            ) as resp:
                body = await resp.text()
                rec = {"status": resp.status}
                for h in HEADERS:
                    if h in resp.headers:
                        rec[h] = resp.headers[h]
            if st.get("capture") and resp.status == 200:
                data = json.loads(body)
                for key, var in st["capture"].items():
                    env[var] = data[key]
            rec["body"] = normalize(body, env).replace(base, "{base}")
            out.append({"step": st, "response": rec})
    return out


async def _main(config_dir: Path, port: int) -> list[dict[str, Any]]:
    from homeassistant import bootstrap  # noqa: PLC0415
    from homeassistant.runner import RuntimeConfig  # noqa: PLC0415

    hass = await bootstrap.async_setup_hass(
        RuntimeConfig(config_dir=str(config_dir), skip_pip=True)
    )
    assert hass is not None, "Home Assistant failed to set up"
    await hass.async_start()
    try:
        return await run_steps(port)
    finally:
        await hass.async_stop()


def main() -> int:
    from homeassistant import runner  # noqa: PLC0415

    out_path, pinned, work = sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3])
    port = _free_port()
    spare_hash = base64.b64encode(
        bcrypt.hashpw(SPARE_PASSWORD.encode(), bcrypt.gensalt(rounds=4))
    ).decode()
    # The work dir is left behind: Home Assistant's blocking-call guard
    # stays armed after its loop is closed and refuses rmtree.
    if work.exists():
        raise SystemExit(f"{work} exists; remove it first")
    if True:
        cfg = work
        shutil.copytree(pinned / ".storage", cfg / ".storage")
        shutil.copy(pinned / ".HA_VERSION", cfg / ".HA_VERSION")
        # The http config comes from the YAML below (migrated on first start).
        (cfg / ".storage" / "http").unlink()
        prov = cfg / ".storage" / "auth_provider.homeassistant"
        data = json.loads(prov.read_text())
        for name in ("spare", "spare2"):
            data["data"]["users"].append({"username": name, "password": spare_hash})
        prov.write_text(json.dumps(data, indent=2))
        (cfg / "configuration.yaml").write_text(CONFIGURATION_YAML.format(port=port))
        loop = runner.create_event_loop()
        asyncio.set_event_loop(loop)
        steps = loop.run_until_complete(_main(cfg, port))
        loop.close()
        asyncio.set_event_loop(None)
    golden = {
        "client_id": C,
        "seed_users": [{"username": n, "password": spare_hash} for n in ("spare", "spare2")],
        "steps": steps,
    }
    # os.write: Home Assistant's blocking-call guard still wraps open().
    fd = os.open(out_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    os.write(fd, (json.dumps(golden, indent=1, ensure_ascii=False) + "\n").encode())
    os.close(fd)
    return 0


if __name__ == "__main__":
    sys.exit(main())
