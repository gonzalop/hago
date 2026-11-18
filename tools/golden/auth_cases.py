"""Record auth goldens from the pinned Home Assistant (auth/, components/auth).

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/auth_cases.py <out.json>

Pure functions are called directly: urllib.parse as indieauth uses it,
verify_client_id, _without_loopback_port, the link tag and client ID
metadata document parsers, verify_redirect_uri (with fetch_redirect_uris
patched), policy merging and compiled entity policies, bcrypt checks and
username normalization. "store" loads hand-written .storage/auth files into
a real AuthStore and keeps what it would write back. hago's internal/auth
and internal/components/auth tests replay them.
"""

import asyncio
import json
import os
import sys
import tempfile
from unittest.mock import patch

sys.path.insert(0, ".")

import bcrypt  # noqa: E402
from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from homeassistant.auth import auth_store  # noqa: E402
from homeassistant.auth.permissions import (  # noqa: E402
    PolicyPermissions,
    merge_policies,
)
from homeassistant.auth.permissions.util import test_all  # noqa: E402
from homeassistant.auth.providers.homeassistant import Data  # noqa: E402
from homeassistant.components.auth import indieauth  # noqa: E402

URLS = [
    "http://example.com",
    "http://example.com/",
    "HTTP://Example.COM:8123/a/b;p=1?q=2#f",
    "https://user:pw@host:443/x",
    "https://user@host/x",
    "http://[::1]:8123/",
    "http://[::1/",
    "http://::1]/",
    "http://[1.2.3.4]/",
    "http://[v1.fe]/",
    "http://[vz]/",
    "http://host:abc/",
    "http://host:99999/",
    "http://host:/",
    "http://host:-1/",
    "http://h℀st/",
    "\x00 http://example.com/\ta\nb",
    "//example.com/path",
    "mailto:me@example.com",
    "1http://x/",
    "path/only;x",
    "http://example.com/a;b/c;d",
    "http://[fe80::1%25eTh0]:80/",
    "homeassistant://auth-callback",
    "",
]

CLIENT_IDS = [
    ("http://example.com", "http", "example.com"),
    ("http://example.com/", "http", "example.com"),
    ("https://example.com/path", "http", "x"),
    ("http://example.com:8123/", "http", "x"),
    ("ftp://example.com/", "http", "x"),
    ("example.com", "http", "x"),
    ("http://example.com/./x", "http", "x"),
    ("http://example.com/../x", "http", "x"),
    ("http://example.com/x/.", "http", "x"),
    ("http://example.com/#frag", "http", "x"),
    ("http://example.com/#", "http", "x"),
    ("http://user@example.com/", "http", "x"),
    ("http://user:pw@example.com/", "http", "x"),
    ("http://example.com:abc/", "http", "x"),
    ("http://:8123/", "http", "x"),
    ("http://127.0.0.1:8123/", "http", "x"),
    ("http://192.168.1.10/", "http", "x"),
    ("http://10.0.0.1/", "http", "x"),
    ("http://[::1]:8123/", "http", "x"),
    ("http://[fe80::1]/", "http", "x"),
    ("http://8.8.8.8/", "http", "8.8.8.8"),
    ("http://8.8.8.8/", "http", "8.8.8.8:80"),
    ("http://8.8.8.8:80/", "http", "8.8.8.8"),
    ("https://8.8.8.8/", "https", "8.8.8.8:443"),
    ("http://8.8.8.8:8123/", "http", "8.8.8.8:8123"),
    ("http://8.8.8.8:8123/", "https", "8.8.8.8:8123"),
    ("http://8.8.8.8:8123/", "http", "8.8.8.8:8124"),
    ("http://8.8.8.8/", "http", "1.1.1.1"),
    ("http://[2001:4860::8888]:8123/", "http", "[2001:4860:0::8888]:8123"),
    ("http://[2001:4860::8888]/", "http", "[2001:4860::8888]:80"),
    ("http://8.8.8.8/", "http", "user@8.8.8.8"),
    ("http://8.8.8.8/", "http", "bad host"),
    ("http://8.8.8.8/", "http", "8.8.8.8:bad"),
    ("http://EXAMPLE.com/", "http", "x"),
    ("http://example.com℀/", "http", "x"),
    ("http://example.com/" + "a" * 3000, "http", "x"),
]

LOOPBACK = [
    "http://127.0.0.1:8123/callback",
    "http://127.0.0.1/callback",
    "http://localhost:1234/cb?x=1",
    "http://LOCALHOST:1234/cb",
    "HTTP://127.0.0.1:1234/cb",
    "http://[::1]:5555/cb",
    "http://127.0.0.1:0/cb",
    "http://127.0.0.1:/cb",
    "http://127.0.0.1:x/cb",
    "http://user@127.0.0.1:1234/cb",
    "http://127.0.0.1:1234/cb#frag",
    "https://127.0.0.1:1234/cb",
    "http://example.com:1234/cb",
    "http://127.0.0.1:1234/cb?",
    "http://127.0.0.1:1234",
    "  http://127.0.0.1:1234/cb",
]

LINK_TAGS = [
    ("https://app.example/client", '<link rel="redirect_uri" href="/cb">'),
    ("https://app.example/client/", '<link rel="redirect_uri" href="cb">'),
    ("https://app.example/a/b", '<link rel="redirect_uri" href="../cb?x=1">'),
    ("https://app.example/a", '<LINK REL="redirect_uri" HREF="https://other/cb">'),
    ("https://app.example/a", '<link rel="redirect_uri" href="">'),
    ("https://app.example/a", '<link rel="redirect_uri">'),
    ("https://app.example/a", '<link rel="other" href="/x">'),
    ("https://app.example/a", '<link rel="redirect_uri" href="/1"><link rel="redirect_uri" href="/2">'),
    ("https://app.example/a", '<link rel="redirect_uri" href="/a&amp;b">'),
    ("https://app.example/a", "<link rel='redirect_uri' href=/unquoted>"),
    ("https://app.example/a", '<link rel="redirect_uri" href="/x" href="/y">'),
    ("https://app.example/a", '<script><link rel="redirect_uri" href="/s"></script><link rel="redirect_uri" href="/t">'),
    ("https://app.example/a", '<!-- <link rel="redirect_uri" href="/c"> -->'),
    ("https://app.example/a", '<link rel="redirect_uri" href="homeassistant://cb">'),
    ("https://app.example/a", '<link rel="redirect_uri" href="//cdn.example/cb">'),
    ("https://app.example/a?q=1", '<link rel="redirect_uri" href="?z=2">'),
    ("https://app.example/a", '<link rel="redirect_uri" href="#frag">'),
    ("https://app.example/a/b/c", '<link rel="redirect_uri" href="../../..">'),
    ("https://app.example/a/b/", '<link rel="redirect_uri" href=".">'),
    ("https://app.example", '<link rel="redirect_uri" href="x">'),
    ("https://app.example/a", '<link rel="redirect_uri" href="/café">'),
]

URLJOIN = [
    ("http://a/b/c/d;p?q", u)
    for u in [
        "g:h", "g", "./g", "g/", "/g", "//g", "?y", "g?y", "#s", "g#s", "g?y#s", ";x",
        "g;x", "g;x?y#s", "", ".", "./", "..", "../", "../g", "../..", "../../",
        "../../g", "../../../g", "../../../../g", "/./g", "/../g", "g.", ".g", "g..",
        "..g", "./../g", "./g/.", "g/./h", "g/../h", "g;x=1/./y", "g;x=1/../y",
        "http:g", "https://x/y", "a//b", "../a//b",
    ]
] + [("", "x"), ("http://a", "b"), ("http://a/", "../../b"), ("mailto:x", "y")]

METADATA = [
    ("https://app.example/client.json", {"client_id": "https://app.example/client.json", "redirect_uris": ["https://app.example/cb", "app:/cb"]}, 200, False),
    ("https://app.example/client.json", {"client_id": "https://app.example/other", "redirect_uris": ["https://app.example/cb"]}, 200, False),
    ("https://app.example/client.json", {"client_id": "https://app.example/client.json", "redirect_uris": ["https://app.example/cb#x"]}, 200, False),
    ("https://app.example/client.json", {"client_id": "https://app.example/client.json", "redirect_uris": ["relative/cb"]}, 200, False),
    ("https://app.example/client.json", {"client_id": "https://app.example/client.json", "redirect_uris": "https://app.example/cb"}, 200, False),
    ("https://app.example/client.json", {"client_id": "https://app.example/client.json", "redirect_uris": [1]}, 200, False),
    ("https://app.example/client.json", {"client_id": "https://app.example/client.json", "redirect_uris": []}, 200, False),
    ("https://app.example/client.json", {"client_id": "https://app.example/client.json", "redirect_uris": ["https://x/cb"]}, 404, False),
    ("https://app.example/client.json", {"client_id": "https://app.example/client.json", "redirect_uris": ["https://x/cb"]}, 200, True),
    ("http://app.example/client.json", {"client_id": "http://app.example/client.json", "redirect_uris": ["https://x/cb"]}, 200, False),
    ("https://app.example", {"client_id": "https://app.example", "redirect_uris": ["https://x/cb"]}, 200, False),
    ("https://app.example/c#", {"client_id": "https://app.example/c#", "redirect_uris": ["https://x/cb"]}, 200, False),
    ("https://app.example/c", "[1, 2]", 200, False),
    ("https://app.example/c", "not json", 200, False),
    ("https://app.example/c", '{"client_id": "https://app.example/c", "redirect_uris": [], "x": NaN}', 200, False),
    ("https://app.example/c", b'{"client_id": "https://app.example/c", "redirect_uris": ["https://x/\xff"]}', 200, False),
    ("https://app.example/c", "x" * 10240, 200, False),
]

REDIRECTS = [
    # client_id, redirect_uri, allow_loopback_port_change, scheme, netloc, fetched
    ("http://example.com/", "http://example.com/cb", False, "http", "x", None),
    ("http://example.com/", "https://example.com/cb", False, "http", "x", []),
    ("http://example.com/", "http://EXAMPLE.com/cb", False, "http", "x", None),
    ("http://example.com/", "http://example.com:80/cb", False, "http", "x", []),
    ("https://home-assistant.io/iOS", "homeassistant://auth-callback", False, "http", "x", None),
    ("https://home-assistant.io/android", "homeassistant://auth-callback", False, "http", "x", None),
    ("https://home-assistant.io/android", "https://wear.googleapis.com/3p_auth/io.homeassistant.companion.android", False, "http", "x", None),
    ("https://home-assistant.io/android", "https://wear.googleapis-cn.com/3p_auth/io.homeassistant.companion.android", False, "http", "x", None),
    ("https://app.example/c", "https://other/cb", False, "http", "x", ["https://other/cb"]),
    ("https://app.example/c", "https://other/cb2", False, "http", "x", ["https://other/cb"]),
    ("https://app.example/c", "http://127.0.0.1:5000/cb", True, "http", "x", ["http://127.0.0.1:1234/cb"]),
    ("https://app.example/c", "http://127.0.0.1:5000/cb", False, "http", "x", ["http://127.0.0.1:1234/cb"]),
    ("https://app.example/c", "http://127.0.0.1:5000/cb", True, "http", "x", ["http://127.0.0.1/cb"]),
    ("https://app.example/c", "http://localhost:5000/cb", True, "http", "x", ["http://127.0.0.1:1234/cb"]),
    ("https://app.example/c", "http://127.0.0.1/cb", True, "http", "x", ["http://127.0.0.1:1234/cb"]),
    ("ftp://bad/", "ftp://bad/cb", False, "http", "x", None),
    ("http://example.com/", "http://[::1/cb", False, "http", "x", None),
]

POLICIES = [
    [],
    [{"entities": True}],
    [{"entities": {"all": {"read": True}}}, {"entities": True}],
    [{"entities": {"all": {"read": True}}}, {"entities": {"all": {"control": True}}}],
    [{"entities": {"domains": {"light": True}}}, {"entities": {"entity_ids": {"switch.a": {"read": True}}}}],
    [{"entities": None}, {"entities": {"domains": {"light": {"read": True}}}}, {"entities": {"domains": {"light": {"control": True}}}}],
    [{"entities": {"domains": {"light": {"read": True}}}}, {"entities": {"domains": True}}],
    [{"entities": {"all": True}}, {"other": True}],
]

LOOKUP = {
    "entities": {"light.kitchen": "dev1", "light.bed": "dev2", "switch.orphan": None},
    "areas": {"dev1": "kitchen", "dev2": None},
}

ENTITY_POLICIES = [
    None,
    True,
    {},
    {"all": True},
    {"all": {"read": True}},
    {"all": {"read": True, "control": True}},
    {"domains": {"light": True}},
    {"domains": {"light": {"read": True}}, "all": {"control": True}},
    {"entity_ids": {"light.kitchen": {"edit": True}}, "domains": {"light": {"read": True}}},
    {"entity_ids": {"light.kitchen": True}},
    {"device_ids": {"dev1": {"read": True}}},
    {"area_ids": {"kitchen": True}},
    {"area_ids": {"kitchen": {"control": True}}, "domains": {"light": True}},
    {"domains": False},
    {"entity_ids": {"light.kitchen": False}},
    {"entity_ids": {"light.kitchen": None}, "all": {"read": True}},
    {"entity_ids": {"light.kitchen": {"read": False}}, "all": {"read": True}},
]

PASSWORDS = ["", "hago", "Pässwörd", "a" * 72, "a" * 72 + "b", "€" * 30, " spaces "]

USERNAMES = ["Owner", " owner ", "STRASSE", "Straße", "İstanbul", "\x1cuser\x1f", " nbsp ", "ǅ", "ﬃ"]


class FakeEntry:
    def __init__(self, device_id):
        self.device_id = device_id


class FakeEntReg:
    def async_get(self, entity_id):
        if entity_id not in LOOKUP["entities"]:
            return None
        return FakeEntry(LOOKUP["entities"][entity_id])


class FakeDevice:
    def __init__(self, area_id):
        self.area_id = area_id
        self.via_device_id = None


class FakeDevReg:
    hass = None

    def async_get(self, device_id):
        if device_id not in LOOKUP["areas"]:
            return None
        return FakeDevice(LOOKUP["areas"][device_id])


class FakeLookup:
    entity_registry = FakeEntReg()
    device_registry = FakeDevReg()


def err_name(e):
    return f"{type(e).__name__}: {e}"


def parsed(url):
    from urllib.parse import urlparse

    out = {"url": url}
    try:
        p = urlparse(url)
    except ValueError as e:
        out["error"] = str(e)
        return out
    out.update(
        scheme=p.scheme, netloc=p.netloc, path=p.path, params=p.params,
        query=p.query, fragment=p.fragment, hostname=p.hostname,
        username=p.username, password=p.password,
    )
    try:
        out["port"] = p.port
    except ValueError as e:
        out["port_error"] = str(e)
    return out


def entity_cases():
    out = []
    for pol in ENTITY_POLICIES:
        perms = PolicyPermissions({"entities": pol}, FakeLookup())
        with patch(
            "homeassistant.helpers.device_registry.async_get_effective_area_id",
            lambda hass, dev: dev.area_id,
        ):
            checks = {
                f"{eid}/{key}": perms.check_entity(eid, key)
                for eid in ["light.kitchen", "light.bed", "switch.orphan", "switch.unknown"]
                for key in ["read", "control", "edit"]
            }
        out.append(
            {
                "policy": pol,
                "access_all": {k: test_all(pol, k) for k in ["read", "control", "edit"]},
                "checks": checks,
            }
        )
    return out


async def redirect_cases():
    out = []
    for client_id, uri, loop, scheme, netloc, fetched in REDIRECTS:
        calls = []

        async def fake_fetch(hass, url, fetched=fetched, calls=calls):
            calls.append(url)
            return list(fetched or [])

        with patch.object(indieauth, "fetch_redirect_uris", fake_fetch):
            ok = await indieauth.verify_redirect_uri(
                None, client_id, uri, allow_loopback_port_change=loop,
                request_scheme=scheme, request_netloc=netloc,
            )
        out.append(
            {"client_id": client_id, "redirect_uri": uri, "allow_loopback": loop,
             "scheme": scheme, "netloc": netloc, "fetched": fetched,
             "result": ok, "fetch_calls": calls}
        )
    return out


STORE_CASES = {
    "empty": None,
    "pinned": "PINNED",
    "no_groups": {
        "users": [
            {"id": "u1", "is_owner": True, "is_active": True, "name": "Old", "system_generated": False},
            {"id": "u2", "is_owner": False, "is_active": True, "name": "Sys", "system_generated": True},
        ],
        "credentials": [],
        "refresh_tokens": [],
    },
    "group_without_policy": {
        "users": [
            {"id": "u1", "group_ids": ["g1"], "is_owner": True, "is_active": True, "name": "A", "system_generated": False, "local_only": True},
        ],
        "groups": [{"id": "g1", "name": "Old group"}],
        "credentials": [{"id": "c1", "user_id": "u1", "auth_provider_type": "homeassistant", "auth_provider_id": None, "data": {"username": "a"}}],
        "refresh_tokens": [
            {"id": "t0", "user_id": "u1", "client_id": None, "access_token_expiration": 1800, "token": "x", "created_at": "2020-01-01T00:00:00+00:00"},
            {"id": "t1", "user_id": "u1", "client_id": None, "access_token_expiration": 1800.5, "token": "x", "jwt_key": "k", "created_at": "2020-01-01T00:00:00+00:00"},
            {"id": "t2", "user_id": "u1", "client_id": "http://x/", "access_token_expiration": 1800, "token": "y", "jwt_key": "k", "created_at": "2020-01-01T00:00:00.000001+02:00", "last_used_at": "2020-01-02T00:00:00+00:00", "credential_id": "c1"},
            {"id": "t3", "user_id": "u1", "client_id": "http://x/", "access_token_expiration": 1800, "token": "z", "jwt_key": "k", "created_at": "not a date"},
            {"id": "t4", "user_id": "u1", "client_id": "http://x/", "client_name": "N", "token_type": "long_lived_access_token", "access_token_expiration": 315360000, "token": "w", "jwt_key": "k", "created_at": "2020-01-01 00:00:00", "last_used_at": "", "expire_at": 1700000000, "credential_id": "missing", "version": None},
        ],
    },
    "custom_groups": {
        "users": [
            {"id": "u1", "group_ids": ["system-users", "custom", "system-read-only"], "is_owner": False, "is_active": False, "name": None, "system_generated": False, "local_only": False},
        ],
        "groups": [
            {"id": "custom", "name": "Custom", "policy": {"entities": {"domains": {"light": True}}}},
            {"id": "system-read-only", "name": "renamed", "policy": {"ignored": True}},
            {"id": "system-users", "name": "Users"},
        ],
        "credentials": [],
        "refresh_tokens": [],
    },
}


async def store_cases(pinned_path):
    out = {}
    with tempfile.TemporaryDirectory() as cfg:
        for name, data in STORE_CASES.items():
            async with async_test_home_assistant(config_dir=cfg) as hass:
                path = os.path.join(cfg, ".storage", "auth")
                os.makedirs(os.path.dirname(path), exist_ok=True)
                if data == "PINNED":
                    with open(pinned_path, encoding="utf-8") as f:
                        raw = f.read()
                    with open(path, "w", encoding="utf-8") as f:
                        f.write(raw)
                    stored = json.loads(raw)["data"]
                elif data is None:
                    if os.path.exists(path):
                        os.remove(path)
                    stored = None
                else:
                    with open(path, "w", encoding="utf-8") as f:
                        json.dump({"version": 1, "minor_version": 1, "key": "auth", "data": data}, f)
                    stored = data
                store = auth_store.AuthStore(hass)
                await store.async_load()
                saved = store._data_to_save()
                users = await store.async_get_users()
                out[name] = {
                    "stored": stored,
                    "saved": saved,
                    "is_admin": {u.id: u.is_admin for u in users},
                }
                await hass.async_stop(force=True)
    return out


async def main(out_path, pinned_path):
    from urllib.parse import urljoin

    data = Data.__new__(Data)
    cases = {
        "urlparse": [parsed(u) for u in URLS],
        "urljoin": [{"base": b, "url": u, "result": urljoin(b, u)} for b, u in URLJOIN],
        "client_id": [
            {"client_id": c, "scheme": s, "netloc": n,
             "result": indieauth.verify_client_id(c, request_scheme=s, request_netloc=n)}
            for c, s, n in CLIENT_IDS
        ],
        "loopback": [{"uri": u, "result": indieauth._without_loopback_port(u)} for u in LOOPBACK],
        "link_tags": [
            {"url": u, "body": b, "result": indieauth._parse_link_tag_redirect_uris(u, b.encode())}
            for u, b in LINK_TAGS
        ],
        "metadata": [],
        "redirect": await redirect_cases(),
        "merge": [{"policies": p, "result": merge_policies(p)} for p in POLICIES],
        "entity_lookup": LOOKUP,
        "entity": entity_cases(),
        "bcrypt": [],
        "usernames": [{"username": u, "normalized": data.normalize_username(u)} for u in USERNAMES],
        "store": await store_cases(pinned_path),
    }
    for url, body, status, redirected in METADATA:
        raw = body if isinstance(body, (str, bytes)) else json.dumps(body)
        if isinstance(raw, str):
            raw = raw.encode()
        cases["metadata"].append(
            {"url": url, "body": raw.decode("latin-1"), "status": status, "redirected": redirected,
             "result": indieauth._parse_metadata_document_redirect_uris(url, raw, status, redirected)}
        )
    for pw in PASSWORDS:
        h = bcrypt.hashpw(pw.encode()[:72], bcrypt.gensalt(rounds=4)).decode()
        for cand in [pw, pw + "x", pw[:-1]]:
            cases["bcrypt"].append(
                {"hash": h, "password": cand, "ok": bcrypt.checkpw(cand.encode()[:72], h.encode())}
            )
    with open(out_path, "w", encoding="utf-8") as f:
        json.dump(cases, f, indent=1, ensure_ascii=False, sort_keys=False)
        f.write("\n")


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1], sys.argv[2]))
