"""Record HTTP middleware goldens from the pinned Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/http_middleware_cases.py <out.json>

An aiohttp server on 127.0.0.1 runs HA's security filter and forwarded
middlewares (components/http/security_filter.py, forwarded.py) in front of a
handler that answers "<remote>|<scheme>|<host>". Raw HTTP/1.1 requests are
sent over a socket so the request target reaches the server unchanged; the
golden keeps status, body and the middleware's log message. hago's
internal/httpapi tests send the same bytes through http.ReadRequest.
"""

import asyncio
from ipaddress import ip_network
import json
import logging
import sys

sys.path.insert(0, ".")

from aiohttp import web  # noqa: E402

from homeassistant.components.http.forwarded import (  # noqa: E402
    async_setup_forwarded,
)
from homeassistant.components.http.security_filter import (  # noqa: E402
    setup_security_filter,
)

SECURITY = [
    "/",
    "/lovelace/dashboard",
    "/frontend_latest/chunk.4c9e2d8dc10f77b885b0.js",
    "/?test=123",
    "/proc/self/environ",
    "/?test=/test/../../api",
    "/?test=test/%2E%2E%2f%2E%2E%2fapi",
    "/?test=test/%252E%252E/api",
    "/?test=test/%2525252E%2525252E%2525252f%2525252E%2525252E%2525252fapi",
    "/test/.%252E/api",
    "/test/%252E%252E/api",
    "/test/%2E%2E%2f%2E%2E%2fapi",
    "/?sql=;UNION%20SELECT%20(a,%20b",
    "/?sql=UNION%20SELECT%20%28a%2C%20b",
    "/UNION%20SELECT%20%28a%2C%20b",
    "/?sql=concat(...",
    "/?xss=%3Cscript%20%3E",
    "/%3Cscript%20%3E?xss=",
    "/%3Cscript%3E",
    "/some%09thing",
    "/new%0Aline/cinema",
    "/?some=%09hing",
    "/?%0Aewline=cinema",
    "/?return=t%0Due",
    "/api/states?x=a+b",
    "/index.html?v=/.//test",
    "/a=/b/",
    "/api/../etc/passwd",
    "/x?q=%ZZ",
    "/union/all/the/things/select",
    "/?q=union+all+select",
    "/?q=%3Cb%3Escript",
    "/?q=<a>%0a<script>",
]

# (use_x_forwarded_for, trusted proxies, headers)
FORWARDED = [
    (False, [], []),
    (False, [], [("X-Forwarded-For", "1.2.3.4")]),
    (True, ["10.0.0.0/8"], [("X-Forwarded-For", "1.2.3.4")]),
    (True, ["127.0.0.0/24"], []),
    (True, ["127.0.0.0/24"], [("X-Forwarded-For", "1.2.3.4")]),
    (True, ["127.0.0.0/24"], [("X-Forwarded-For", "1.2.3.4, 127.0.0.2")]),
    (True, ["127.0.0.0/24"], [("X-Forwarded-For", "1.2.3.4, 5.6.7.8")]),
    (True, ["127.0.0.0/24"], [("X-Forwarded-For", "127.0.0.5, 127.0.0.6")]),
    (True, ["127.0.0.0/24"], [("X-Forwarded-For", "invalid")]),
    (True, ["127.0.0.0/24"], [("X-Forwarded-For", "1.2.3.4,")]),
    (True, ["127.0.0.0/24"], [("X-Forwarded-For", "2001:db8::1")]),
    (True, ["127.0.0.0/24"], [("X-Forwarded-For", "fe80::1%eth0")]),
    (True, ["127.0.0.0/24"], [("X-Forwarded-For", "[2001:db8::1]")]),
    (
        True,
        ["127.0.0.0/24"],
        [("X-Forwarded-For", "1.2.3.4"), ("X-Forwarded-For", "5.6.7.8, 127.0.0.9")],
    ),
    (
        True,
        ["127.0.0.0/24"],
        [("X-Forwarded-For", "1.2.3.4"), ("X-Forwarded-Proto", "https")],
    ),
    (
        True,
        ["127.0.0.0/24"],
        [("X-Forwarded-For", "1.2.3.4, 127.0.0.2"), ("X-Forwarded-Proto", "https, http")],
    ),
    (
        True,
        ["127.0.0.0/24"],
        [("X-Forwarded-For", "127.0.0.3, 127.0.0.2"), ("X-Forwarded-Proto", "https, http")],
    ),
    (
        True,
        ["127.0.0.0/24"],
        [("X-Forwarded-For", "1.2.3.4, 127.0.0.2"), ("X-Forwarded-Proto", "https, http, ws")],
    ),
    (
        True,
        ["127.0.0.0/24"],
        [("X-Forwarded-For", "1.2.3.4"), ("X-Forwarded-Proto", ", https")],
    ),
    (
        True,
        ["127.0.0.0/24"],
        [("X-Forwarded-For", "1.2.3.4"), ("X-Forwarded-Host", "example.com")],
    ),
    (
        True,
        ["127.0.0.0/24"],
        [("X-Forwarded-For", "1.2.3.4"), ("X-Forwarded-Host", "a.example, b.example")],
    ),
    (
        True,
        ["127.0.0.0/24"],
        [("X-Forwarded-For", "1.2.3.4"), ("X-Forwarded-Host", " ")],
    ),
    (True, ["127.0.0.0/24"], [("X-Forwarded-Proto", "https")]),
]


class Capture(logging.Handler):
    def __init__(self):
        super().__init__()
        self.records = []

    def emit(self, record):
        self.records.append(record.getMessage())


async def handler(request):
    return web.Response(text=f"{request.remote}|{request.scheme}|{request.host}")


async def serve(use, trusted):
    app = web.Application()
    app.router.add_route("*", "/{all:.*}", handler)
    setup_security_filter(app)
    async_setup_forwarded(app, use, [ip_network(t) for t in trusted])
    runner = web.AppRunner(app)
    await runner.setup()
    site = web.TCPSite(runner, "127.0.0.1", 0)
    await site.start()
    port = runner.addresses[0][1]
    return runner, port


async def send(port, target, headers):
    reader, writer = await asyncio.open_connection("127.0.0.1", port)
    lines = [f"GET {target} HTTP/1.1", "Host: hago.test", "Connection: close"]
    lines += [f"{k}: {v}" for k, v in headers]
    writer.write(("\r\n".join(lines) + "\r\n\r\n").encode())
    await writer.drain()
    raw = await reader.read()
    writer.close()
    head, _, body = raw.partition(b"\r\n\r\n")
    status = int(head.split(b" ", 2)[1])
    return status, body.decode()


async def main(out):
    cap = Capture()
    for name in ("homeassistant.components.http", "aiohttp"):
        logging.getLogger(name).addHandler(cap)
        logging.getLogger(name).setLevel(logging.DEBUG)
    cases = []
    runner, port = await serve(False, [])
    for target in SECURITY:
        cap.records.clear()
        status, body = await send(port, target, [])
        cases.append(
            {
                "group": "security",
                "target": target,
                "use_x_forwarded_for": False,
                "trusted_proxies": [],
                "headers": [],
                "status": status,
                "body": body,
                "log": [m for m in cap.records if "Filtered" in m],
            }
        )
    await runner.cleanup()
    for use, trusted, headers in FORWARDED:
        runner, port = await serve(use, trusted)
        cap.records.clear()
        status, body = await send(port, "/", headers)
        cases.append(
            {
                "group": "forwarded",
                "target": "/",
                "use_x_forwarded_for": use,
                "trusted_proxies": trusted,
                "headers": headers,
                "status": status,
                "body": body,
                "log": [m for m in cap.records if "Forward" in m or "proxy" in m],
            }
        )
        await runner.cleanup()
    with open(out, "w", encoding="utf-8") as f:
        json.dump({"cases": cases}, f, indent=1)
        f.write("\n")


if __name__ == "__main__":
    asyncio.run(main(sys.argv[1]))
