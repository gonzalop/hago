"""Record differential goldens for rest_command and command_line from real HA Core."""

from __future__ import annotations

import asyncio
import base64
import json
from pathlib import Path
import sys
import tempfile
from typing import Any

import aiohttp
from aiohttp import web

from homeassistant import auth, bootstrap, config_entries, loader, setup
from homeassistant.core import HomeAssistant
from homeassistant.helpers import aiohttp_client
import yaml

# Avoid zeroconf multicast socket setup inside the sandboxed network namespace.
aiohttp_client._async_make_resolver = lambda hass: aiohttp.ThreadedResolver()  # type: ignore[assignment]

OUT_PATH = Path(sys.argv[1])


def _snapshot_states(hass: HomeAssistant, entity_ids: list[str]) -> dict[str, Any]:
    out: dict[str, Any] = {}
    for eid in entity_ids:
        st = hass.states.get(eid)
        if st is None:
            out[eid] = None
            continue
        attrs = dict(st.attributes)
        out[eid] = {
            "state": st.state,
            "attributes": json.loads(json.dumps(attrs, default=str)),
        }
    return out


async def _new_hass(tmp_dir: str) -> HomeAssistant:
    hass = HomeAssistant(tmp_dir)
    hass.config.latitude = 40.0
    hass.config.longitude = -74.0
    hass.config.time_zone = "UTC"
    loader.async_setup(hass)
    hass.config_entries = config_entries.ConfigEntries(hass, {})
    await bootstrap.async_load_base_functionality(hass)
    hass.auth = await auth.auth_manager_from_config(hass, [], [])
    await setup.async_setup_component(hass, "homeassistant", {})
    await hass.async_start()
    return hass


async def _start_test_server() -> tuple[web.AppRunner, str]:
    async def handle_json(request: web.Request) -> web.Response:
        item = request.match_info.get("item", "")
        custom = request.headers.get("X-Custom", "")
        return web.json_response(
            {"ok": True, "item": item, "header": custom, "method": request.method}
        )

    async def handle_echo(request: web.Request) -> web.Response:
        body = await request.text()
        ct = request.headers.get("Content-Type", "")
        return web.json_response(
            {"method": request.method, "content_type": ct, "body": body}
        )

    async def handle_auth(request: web.Request) -> web.Response:
        auth = request.headers.get("Authorization", "")
        expected = "Basic " + base64.b64encode(b"alice:s3cr3t").decode("ascii")
        if auth != expected:
            return web.Response(status=401, text="unauthorized")
        return web.Response(
            status=200, text="authorized", content_type="text/plain"
        )

    async def handle_missing(request: web.Request) -> web.Response:
        return web.Response(
            status=404, text="not found", content_type="text/plain"
        )

    app = web.Application()
    app.router.add_get("/json/{item}", handle_json)
    app.router.add_post("/echo", handle_echo)
    app.router.add_get("/auth", handle_auth)
    app.router.add_get("/missing", handle_missing)

    runner = web.AppRunner(app)
    await runner.setup()
    site = web.TCPSite(runner, "127.0.0.1", 0)
    await site.start()
    port = site._server.sockets[0].getsockname()[1]  # type: ignore[union-attr]
    return runner, f"http://127.0.0.1:{port}"


def _build_cases() -> list[dict[str, Any]]:
    return [
        {
            "name": "rest_command_all",
            "yaml": """
rest_command:
  fetch_item:
    url: "{{BASE_URL}}/json/{{ item }}"
    method: get
    headers:
      X-Custom: "{{ hdr }}"
  post_echo:
    url: "{{BASE_URL}}/echo"
    method: post
    content_type: "application/json"
    payload: '{"msg":"{{ msg }}"}'
  authed_get:
    url: "{{BASE_URL}}/auth"
    username: alice
    password: s3cr3t
  missing_get:
    url: "{{BASE_URL}}/missing"
""",
            "steps": [
                {
                    "op": "call_service",
                    "domain": "rest_command",
                    "service": "fetch_item",
                    "data": {"item": "lamp", "hdr": "v1"},
                    "return_response": True,
                },
                {
                    "op": "call_service",
                    "domain": "rest_command",
                    "service": "post_echo",
                    "data": {"msg": "hello"},
                    "return_response": True,
                },
                {
                    "op": "call_service",
                    "domain": "rest_command",
                    "service": "authed_get",
                    "data": {},
                    "return_response": True,
                },
                {
                    "op": "call_service",
                    "domain": "rest_command",
                    "service": "missing_get",
                    "data": {},
                    "return_response": True,
                },
                {
                    "op": "call_service",
                    "domain": "rest_command",
                    "service": "post_echo",
                    "data": {"msg": "fire_and_forget"},
                    "return_response": False,
                },
            ],
            "entities": [],
        },
        {
            "name": "command_line_sensors",
            "yaml": r"""
command_line:
  - sensor:
      name: Power Reading
      command: "printf '42'"
      unit_of_measurement: "W"
      device_class: power
      state_class: measurement
  - sensor:
      name: JSON Sensor
      command: 'printf "{\"temp\":21.5,\"meta\":{\"unit\":\"C\",\"ok\":true}}"'
      value_template: "{{ value_json.temp }}"
      json_attributes:
        - unit
        - ok
      json_attributes_path: "$.meta"
  - sensor:
      name: Attrs Only
      command: 'printf "{\"a\":1,\"b\":\"two\"}"'
      json_attributes:
        - a
        - b
  - sensor:
      name: Dynamic Cmd
      command: "printf %s {{ states('input_text.arg') }}"
      availability: "{{ states('input_text.arg') != 'offline' }}"
""",
            "initial_states": {"input_text.arg": "ready"},
            "steps": [
                {"op": "snapshot"},
                {"op": "set_state", "entity_id": "input_text.arg", "state": "updated"},
                {
                    "op": "call_service",
                    "domain": "homeassistant",
                    "service": "update_entity",
                    "data": {"entity_id": "sensor.dynamic_cmd"},
                },
                {"op": "set_state", "entity_id": "input_text.arg", "state": "offline"},
                {
                    "op": "call_service",
                    "domain": "homeassistant",
                    "service": "update_entity",
                    "data": {"entity_id": "sensor.dynamic_cmd"},
                },
            ],
            "entities": [
                "sensor.power_reading",
                "sensor.json_sensor",
                "sensor.attrs_only",
                "sensor.dynamic_cmd",
            ],
        },
        {
            "name": "command_line_binary_sensor",
            "yaml": r"""
command_line:
  - binary_sensor:
      name: Link Up
      command: 'printf "{\"status\":\"YES\",\"latency\":12}"'
      value_template: "{{ value_json.status }}"
      payload_on: "YES"
      payload_off: "NO"
      device_class: connectivity
      json_attributes:
        - latency
  - binary_sensor:
      name: Link Down
      command: "printf 'NO'"
      payload_on: "YES"
      payload_off: "NO"
""",
            "steps": [
                {"op": "snapshot"},
            ],
            "entities": [
                "binary_sensor.link_up",
                "binary_sensor.link_down",
            ],
        },
        {
            "name": "command_line_switch_and_cover",
            "yaml": """
command_line:
  - switch:
      name: Optimistic Relay
      command_on: "true"
      command_off: "true"
  - switch:
      name: File Relay
      command_on: "touch {{TMP_DIR}}/relay.on"
      command_off: "rm -f {{TMP_DIR}}/relay.on"
      command_state: "test -f {{TMP_DIR}}/relay.on"
  - cover:
      name: File Blinds
      device_class: blind
      command_open: "printf '100' > {{TMP_DIR}}/cover.pos"
      command_close: "printf '0' > {{TMP_DIR}}/cover.pos"
      command_stop: "printf '50' > {{TMP_DIR}}/cover.pos"
      command_state: "cat {{TMP_DIR}}/cover.pos 2>/dev/null || printf '0'"
""",
            "steps": [
                {"op": "snapshot"},
                {
                    "op": "call_service",
                    "domain": "switch",
                    "service": "turn_on",
                    "data": {"entity_id": "switch.optimistic_relay"},
                },
                {
                    "op": "call_service",
                    "domain": "switch",
                    "service": "turn_off",
                    "data": {"entity_id": "switch.optimistic_relay"},
                },
                {
                    "op": "call_service",
                    "domain": "switch",
                    "service": "turn_on",
                    "data": {"entity_id": "switch.file_relay"},
                },
                {
                    "op": "call_service",
                    "domain": "switch",
                    "service": "turn_off",
                    "data": {"entity_id": "switch.file_relay"},
                },
                {
                    "op": "call_service",
                    "domain": "cover",
                    "service": "open_cover",
                    "data": {"entity_id": "cover.file_blinds"},
                },
                {
                    "op": "call_service",
                    "domain": "cover",
                    "service": "stop_cover",
                    "data": {"entity_id": "cover.file_blinds"},
                },
                {
                    "op": "call_service",
                    "domain": "cover",
                    "service": "close_cover",
                    "data": {"entity_id": "cover.file_blinds"},
                },
            ],
            "entities": [
                "switch.optimistic_relay",
                "switch.file_relay",
                "cover.file_blinds",
            ],
        },
        {
            "name": "command_line_notify",
            "yaml": """
command_line:
  - notify:
      name: cmd_alert
      command: "cat > {{TMP_DIR}}/notify.txt"
""",
            "steps": [
                {
                    "op": "call_service",
                    "domain": "notify",
                    "service": "cmd_alert",
                    "data": {"message": "hello from hago"},
                },
                {"op": "read_file", "path": "notify.txt"},
            ],
            "entities": [],
        },
    ]


async def _run_case(case: dict[str, Any], base_url: str) -> dict[str, Any]:
    with tempfile.TemporaryDirectory() as tmp_dir:
        hass = await _new_hass(tmp_dir)
        try:
            for eid, st in case.get("initial_states", {}).items():
                hass.states.async_set(eid, st)

            rendered_yaml = (
                case["yaml"]
                .replace("{{BASE_URL}}", base_url)
                .replace("{{TMP_DIR}}", tmp_dir)
            )
            cfg = yaml.safe_load(rendered_yaml) or {}
            for domain in cfg:
                assert await setup.async_setup_component(hass, domain, cfg), (
                    f"setup failed for {domain}"
                )
            await hass.async_block_till_done()

            recorded_steps: list[dict[str, Any]] = []
            for step in case["steps"]:
                op = step["op"]
                entry: dict[str, Any] = {"step": step}
                if op == "set_state":
                    hass.states.async_set(step["entity_id"], step["state"])
                    await hass.async_block_till_done()
                elif op == "call_service":
                    ret = await hass.services.async_call(
                        step["domain"],
                        step["service"],
                        step.get("data", {}),
                        blocking=True,
                        return_response=step.get("return_response", False),
                    )
                    await hass.async_block_till_done()
                    if step.get("return_response", False):
                        # Strip volatile transport headers (Date, Server, Content-Length)
                        # and keep status + content + Content-Type.
                        if isinstance(ret, dict):
                            norm_ret = {
                                "status": ret.get("status"),
                                "content": ret.get("content"),
                            }
                            hdrs = ret.get("headers") or {}
                            if "Content-Type" in hdrs:
                                norm_ret["content_type_header"] = hdrs["Content-Type"].split(";")[0]
                            entry["response"] = norm_ret
                        else:
                            entry["response"] = ret
                    else:
                        entry["response"] = ret
                elif op == "read_file":
                    p = Path(tmp_dir) / step["path"]
                    entry["file_content"] = p.read_text(encoding="utf-8") if p.exists() else None
                elif op == "snapshot":
                    pass

                if case["entities"]:
                    entry["states"] = _snapshot_states(hass, case["entities"])
                recorded_steps.append(entry)

            return {
                "name": case["name"],
                "yaml": case["yaml"],
                "initial_states": case.get("initial_states", {}),
                "entities": case["entities"],
                "steps": recorded_steps,
            }
        finally:
            await hass.async_stop()


async def main() -> None:
    runner, base_url = await _start_test_server()
    try:
        cases = []
        for case in _build_cases():
            cases.append(await _run_case(case, base_url))
    finally:
        await runner.cleanup()

    OUT_PATH.parent.mkdir(parents=True, exist_ok=True)
    OUT_PATH.write_text(
        json.dumps({"cases": cases}, indent=2, sort_keys=True) + "\n",
        encoding="utf-8",
    )
    print(f"wrote {len(cases)} scripting helper golden cases to {OUT_PATH}")


if __name__ == "__main__":
    asyncio.run(main())
