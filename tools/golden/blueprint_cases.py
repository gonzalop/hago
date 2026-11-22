"""Record blueprint component and integration goldens:
python tools/golden/blueprint_cases.py <out.json>.

Records:
- model_cases: Blueprint schema validation, visible field defaults/hiding,
  !input extraction and substitution, min_version validation, YAML dumping.
- ws_and_import_cases: blueprint/{list,import,save,delete,substitute} WS API
  against real HA with mocked HTTP responses for importer URLs.
- integration_cases: real automation, script, and template integrations using
  blueprints (execution, reload resetting cache, blueprint/save override reload,
  blueprint/delete in-use check, traces blueprint_inputs, config views/editors,
  and invalid/missing blueprint errors + issues + logs).
"""

from __future__ import annotations

import asyncio
from datetime import UTC, datetime, timedelta
import json
import logging
import os
import sys
import tempfile
import types
from typing import Any

sys.path.insert(0, ".")

import pytest_homeassistant.patch_time  # noqa: E402, F401

from freezegun import freeze_time  # noqa: E402
from pytest_homeassistant.common import async_test_home_assistant  # noqa: E402

from homeassistant.components import blueprint  # noqa: E402
from homeassistant.components.blueprint import importer, models, schemas  # noqa: E402
from homeassistant.components.config import automation as config_automation, script as config_script  # noqa: E402
from homeassistant.components.http import KEY_HASS  # noqa: E402
from homeassistant.components.websocket_api.connection import ActiveConnection  # noqa: E402
from homeassistant.core import Context, CoreState, callback  # noqa: E402
from homeassistant.exceptions import HomeAssistantError  # noqa: E402
from homeassistant.helpers import aiohttp_client, issue_registry as ir, translation  # noqa: E402
from homeassistant.setup import async_setup_component  # noqa: E402
from homeassistant.util import yaml as yaml_util  # noqa: E402
from homeassistant.util.json import json_loads  # noqa: E402
from homeassistant.util.yaml.input import Input, UndefinedSubstitution  # noqa: E402
from onboarding_transcript import english_translations  # noqa: E402

START = datetime(2026, 6, 15, 12, 0, 0, tzinfo=UTC)
CTX = "01J0000000000000000000000A"
EVENTS = ["test_event", "automation_reloaded", "event_template_reloaded"]

IMPORT_MOCKS = {
    "https://community.home-assistant.io/t/motion-light-test/123.json": {
        "status": 200,
        "body": json.dumps({
            "slug": "motion-light-test",
            "title": "Motion Light Test",
            "post_stream": {
                "posts": [{
                    "username": "frenck",
                    "updated_at": "2026-06-01T00:00:00.000Z",
                    "cooked": (
                        '<p>Try this:</p>'
                        '<pre><code class="lang-yaml">'
                        "blueprint:\n"
                        "  name: Forum Motion Light\n"
                        "  domain: automation\n"
                        "  input:\n"
                        "    sensor:\n"
                        "trigger:\n"
                        "  - trigger: state\n"
                        "    entity_id: !input sensor\n"
                        "action:\n"
                        "  - event: test_event\n"
                        "</code></pre>"
                    ),
                }]
            },
        }),
    },
    "https://raw.githubusercontent.com/balloob/repo/main/blueprints/motion.yaml": {
        "status": 200,
        "body": (
            "blueprint:\n"
            "  name: GitHub Motion\n"
            "  description: Turns on light\n"
            "  domain: automation\n"
            "  input:\n"
            "    target_entity:\n"
            "      selector:\n"
            "        entity: {}\n"
            "trigger:\n"
            "  - trigger: state\n"
            "    entity_id: !input target_entity\n"
            "action:\n"
            "  - event: test_event\n"
        ),
    },
    "https://api.github.com/gists/abc123def": {
        "status": 200,
        "body": json.dumps({
            "owner": {"login": "octocat"},
            "files": {
                "README.md": {"content": "Ignore me"},
                "gist_bp.yaml": {
                    "content": (
                        "blueprint:\n"
                        "  name: Gist Script\n"
                        "  domain: script\n"
                        "  input:\n"
                        "    msg:\n"
                        "      default: hello\n"
                        "sequence:\n"
                        "  - event: test_event\n"
                        "    event_data:\n"
                        "      msg: !input msg\n"
                    ),
                },
            },
        }),
    },
    "https://my.home-assistant.io/bp/site_sensor.yaml": {
        "status": 200,
        "body": (
            "blueprint:\n"
            "  name: Website Template\n"
            "  domain: template\n"
            "  homeassistant:\n"
            "    min_version: 2099.1.0\n"
            "  input:\n"
            "    src:\n"
            "sensor:\n"
            "  state: !input src\n"
        ),
    },
    "https://example.org/files/generic_bp.yaml": {
        "status": 200,
        "body": (
            "blueprint:\n"
            "  name: Generic Automation\n"
            "  domain: automation\n"
            "  input:\n"
            "    ev:\n"
            "trigger:\n"
            "  - trigger: event\n"
            "    event_type: !input ev\n"
            "action:\n"
            "  - event: test_event\n"
        ),
    },
    "https://example.org/files/bad_yaml.yaml": {
        "status": 200,
        "body": "foo: [unterminated",
    },
    "https://example.org/files/unsupported_domain.yaml": {
        "status": 200,
        "body": (
            "blueprint:\n"
            "  name: Unknown Domain\n"
            "  domain: nonexistent_domain\n"
            "action: []\n"
        ),
    },
}


def jsonable(v: Any) -> Any:
    if isinstance(v, Input):
        return {"__input__": v.name}
    if isinstance(v, dict):
        return {str(k): jsonable(x) for k, x in v.items()}
    if isinstance(v, (list, tuple, set)):
        return [jsonable(x) for x in v]
    if hasattr(v, "as_dict"):
        return jsonable(v.as_dict())
    if hasattr(v, "isoformat"):
        return v.isoformat()
    if isinstance(v, (str, int, float, bool)) or v is None:
        return v
    return str(v)


class Capture(logging.Handler):
    def __init__(self, cfg_dir: str) -> None:
        super().__init__(logging.WARNING)
        self.cfg_dir = cfg_dir
        self.lines: list[str] = []

    def emit(self, record: logging.LogRecord) -> None:
        msg = record.getMessage().replace(self.cfg_dir, "<config>")
        self.lines.append(f"{record.levelname} {record.name}: {msg}")


async def settle() -> None:
    for _ in range(80):
        await asyncio.sleep(0)


def states(hass) -> dict[str, Any]:
    out = {}
    for s in sorted(hass.states.async_all(), key=lambda x: x.entity_id):
        if s.domain in ("automation", "script", "sensor", "binary_sensor"):
            attrs = dict(s.attributes)
            attrs.pop("last_triggered", None)
            out[s.entity_id] = {"state": s.state, "attributes": jsonable(attrs)}
    return out


def issues(hass) -> dict[str, list[dict[str, Any]]]:
    reg = ir.async_get(hass)
    out = {}
    for dom in ("automation", "script"):
        items = []
        for (d, iid), issue in sorted(reg.issues.items()):
            if d == dom:
                items.append({
                    "id": iid,
                    "severity": str(issue.severity),
                    "translation_key": issue.translation_key,
                    "placeholders": jsonable(issue.translation_placeholders or {}),
                })
        if items:
            out[dom] = items
    return out


def record_model_cases() -> list[dict[str, Any]]:
    cases = []
    specs = [
        {
            "name": "valid_sections_visibility_defaults_and_yaml",
            "yaml": (
                "blueprint:\n"
                "  name: Visibility & Sections\n"
                "  domain: automation\n"
                "  author: Hago\n"
                "  homeassistant:\n"
                "    min_version: 2024.1.0\n"
                "  input:\n"
                "    mode_toggle:\n"
                "      name: Enable Extra\n"
                "      default: false\n"
                "      selector:\n"
                "        boolean: {}\n"
                "    section_a:\n"
                "      name: Extra Section\n"
                "      collapsed: true\n"
                "      visible:\n"
                "        field: mode_toggle\n"
                "        value: true\n"
                "      input:\n"
                "        nested_opt:\n"
                "          default: fallback_val\n"
                "        cascading_opt:\n"
                "          visible:\n"
                "            field: nested_opt\n"
                "            operator: exists\n"
                "trigger:\n"
                "  - trigger: event\n"
                "    event_type: test_event\n"
                "action:\n"
                "  - variables:\n"
                "      a: !input mode_toggle\n"
                "      b: !input nested_opt\n"
                "      c: !input cascading_opt\n"
            ),
            "expected_domain": "automation",
            "update_source_url": "https://example.org/bp.yaml",
            "substitute_inputs": [
                {"name": "default_hidden", "input": {"nested_opt": "user_val", "cascading_opt": "should_hide"}},
                {"name": "visible_true", "input": {"mode_toggle": True, "cascading_opt": "kept"}},
            ],
        },
        {
            "name": "missing_required_input",
            "yaml": (
                "blueprint:\n"
                "  name: Req BP\n"
                "  domain: automation\n"
                "  input:\n"
                "    req_one:\n"
                "    with_def:\n"
                "      default: ok\n"
                "trigger:\n"
                "  - trigger: event\n"
                "    event_type: !input req_one\n"
                "action: []\n"
            ),
            "expected_domain": "automation",
            "substitute_inputs": [
                {"name": "omit_req", "input": {}},
                {"name": "provide_req", "input": {"req_one": "ping"}},
            ],
        },
        {
            "name": "invalid_missing_input_def",
            "yaml": (
                "blueprint:\n"
                "  name: Undefined Input\n"
                "  domain: automation\n"
                "  input:\n"
                "    a:\n"
                "trigger:\n"
                "  - trigger: event\n"
                "    event_type: !input b\n"
                "action: []\n"
            ),
            "expected_domain": "automation",
        },
        {
            "name": "invalid_duplicate_input_in_section",
            "yaml": (
                "blueprint:\n"
                "  name: Dup Input\n"
                "  domain: automation\n"
                "  input:\n"
                "    dup_key:\n"
                "    sec:\n"
                "      input:\n"
                "        dup_key:\n"
                "action: []\n"
            ),
            "expected_domain": "automation",
        },
        {
            "name": "invalid_wrong_domain",
            "yaml": (
                "blueprint:\n"
                "  name: Wrong Domain\n"
                "  domain: script\n"
                "sequence: []\n"
            ),
            "expected_domain": "automation",
        },
        {
            "name": "invalid_min_version_format",
            "yaml": (
                "blueprint:\n"
                "  name: Bad Ver\n"
                "  domain: automation\n"
                "  homeassistant:\n"
                "    min_version: 2024.1\n"
                "action: []\n"
            ),
            "expected_domain": "automation",
        },
        {
            "name": "future_min_version_validate",
            "yaml": (
                "blueprint:\n"
                "  name: Future Ver\n"
                "  domain: automation\n"
                "  homeassistant:\n"
                "    min_version: 2099.1.0\n"
                "action: []\n"
            ),
            "expected_domain": "automation",
            "substitute_inputs": [],
        },
    ]

    for spec in specs:
        rec: dict[str, Any] = {
            "name": spec["name"],
            "yaml": spec["yaml"],
            "expected_domain": spec.get("expected_domain"),
        }
        try:
            data = yaml_util.parse_yaml(spec["yaml"])
            bp = models.Blueprint(
                data,
                path="test.yaml",
                expected_domain=spec.get("expected_domain"),
                schema=schemas.BLUEPRINT_SCHEMA,
            )
            if src := spec.get("update_source_url"):
                bp.update_metadata(source_url=src)
            rec["domain"] = bp.domain
            rec["bp_name"] = bp.name
            rec["inputs"] = jsonable(bp.inputs)
            rec["input_visibility"] = jsonable(bp.input_visibility)
            rec["validation_errors"] = bp.validate()
            rec["yaml_dump"] = bp.yaml()
            sub_results = []
            for sub_case in spec.get("substitute_inputs", []):
                sr: dict[str, Any] = {"name": sub_case["name"], "input": sub_case["input"]}
                bi = models.BlueprintInputs(bp, {"use_blueprint": {"path": "test.yaml", "input": sub_case["input"]}})
                try:
                    bi.validate()
                    sr["inputs_with_default"] = jsonable(bi.inputs_with_default)
                    sr["substituted"] = jsonable(bi.async_substitute())
                except (HomeAssistantError, UndefinedSubstitution) as err:
                    sr["error"] = str(err)
                sub_results.append(sr)
            rec["substitutions"] = sub_results
        except HomeAssistantError as err:
            rec["error"] = str(err)
        cases.append(rec)
    return cases


class FakeResponse:
    def __init__(self, status: int, body: str) -> None:
        self.status = status
        self._body = body

    def raise_for_status(self) -> None:
        if self.status >= 400:
            raise HomeAssistantError(f"HTTP {self.status}")

    async def text(self) -> str:
        return self._body

    async def json(self) -> Any:
        return json.loads(self._body)


class FakeSession:
    async def get(self, url: str, **_kwargs: Any) -> FakeResponse:
        mock = IMPORT_MOCKS.get(url)
        if mock is None:
            return FakeResponse(404, "Not found")
        return FakeResponse(mock["status"], mock["body"])


def install_mock_session(hass) -> None:
    hass.data["aiohttp_clientsession"] = FakeSession()
    aiohttp_client.async_get_clientsession = lambda _hass, verify_ssl=True: FakeSession()


INTEGRATION_CASES = [
    {
        "name": "automation_blueprint_lifecycle_ws_and_traces",
        "files": {
            "blueprints/automation/custom/notify.yaml": (
                "blueprint:\n"
                "  name: Custom Notify\n"
                "  domain: automation\n"
                "  input:\n"
                "    ev_name:\n"
                "    payload:\n"
                "      default: def_val\n"
                "trigger:\n"
                "  - trigger: event\n"
                "    event_type: !input ev_name\n"
                "action:\n"
                "  - event: test_event\n"
                "    event_data:\n"
                "      from_bp: !input payload\n"
                "      trig: \"{{ trigger.event.data.x | default('none') }}\"\n"
            ),
        },
        "yaml": (
            "automation:\n"
            "  - id: bp_auto_1\n"
            "    alias: Blueprint Auto\n"
            "    use_blueprint:\n"
            "      path: custom/notify.yaml\n"
            "      input:\n"
            "        ev_name: go_bp\n"
        ),
        "steps": [
            {"ws": {"type": "blueprint/list", "domain": "automation"}},
            {"ws": {"type": "automation/config", "entity_id": "automation.blueprint_auto"}},
            {"fire": ["go_bp", {"x": 42}]},
            {"ws": {"type": "trace/list", "domain": "automation"}},
            # Delete in-use blueprint fails
            {"ws": {"type": "blueprint/delete", "domain": "automation", "path": "custom/notify.yaml"}},
            # Substitute blueprint
            {"ws": {"type": "blueprint/substitute", "domain": "automation", "path": "custom/notify.yaml", "input": {"ev_name": "sub_ev"}}},
            {"ws": {"type": "blueprint/substitute", "domain": "automation", "path": "custom/notify.yaml", "input": {}}},
            # Save new blueprint + duplicate error + override existing triggering reload
            {
                "ws": {
                    "type": "blueprint/save",
                    "domain": "automation",
                    "path": "custom/notify",
                    "yaml": (
                        "blueprint:\n"
                        "  name: Custom Notify V2\n"
                        "  domain: automation\n"
                        "  input:\n"
                        "    ev_name:\n"
                        "    payload:\n"
                        "      default: v2_def\n"
                        "trigger:\n"
                        "  - trigger: event\n"
                        "    event_type: !input ev_name\n"
                        "action:\n"
                        "  - event: test_event\n"
                        "    event_data:\n"
                        "      from_bp: v2\n"
                    ),
                }
            },
            {
                "ws": {
                    "type": "blueprint/save",
                    "domain": "automation",
                    "path": "custom/notify.yaml",
                    "allow_override": True,
                    "source_url": "https://example.org/override.yaml",
                    "yaml": (
                        "blueprint:\n"
                        "  name: Custom Notify V2\n"
                        "  domain: automation\n"
                        "  input:\n"
                        "    ev_name:\n"
                        "    payload:\n"
                        "      default: v2_def\n"
                        "trigger:\n"
                        "  - trigger: event\n"
                        "    event_type: !input ev_name\n"
                        "action:\n"
                        "  - event: test_event\n"
                        "    event_data:\n"
                        "      from_bp: v2\n"
                    ),
                }
            },
            {"fire": ["go_bp", {}]},
            # Importer WS tests
            {"ws": {"type": "blueprint/import", "url": "https://community.home-assistant.io/t/motion-light-test/123/2"}},
            {"ws": {"type": "blueprint/import", "url": "https://github.com/balloob/repo/blob/main/blueprints/motion.yaml"}},
            {"ws": {"type": "blueprint/import", "url": "https://gist.github.com/octocat/abc123def"}},
            {"ws": {"type": "blueprint/import", "url": "https://my.home-assistant.io/bp/site_sensor.yaml"}},
            {"ws": {"type": "blueprint/import", "url": "https://example.org/files/generic_bp.yaml"}},
            {"ws": {"type": "blueprint/import", "url": "https://example.org/files/unsupported_domain.yaml"}},
            {"ws": {"type": "blueprint/import", "url": "https://example.org/files/bad_yaml.yaml"}},
            # Delete unused blueprint succeeds
            {
                "ws": {
                    "type": "blueprint/save",
                    "domain": "automation",
                    "path": "custom/unused.yaml",
                    "yaml": "blueprint:\n  name: Unused\n  domain: automation\naction: []\n",
                }
            },
            {"ws": {"type": "blueprint/delete", "domain": "automation", "path": "custom/unused.yaml"}},
            {"ws": {"type": "blueprint/list", "domain": "automation"}},
        ],
    },
    {
        "name": "script_and_template_blueprints_and_errors",
        "files": {
            "scripts.yaml": (
                "greet_world:\n"
                "  alias: Greet World\n"
                "  use_blueprint:\n"
                "    path: local/greet.yaml\n"
                "    input:\n"
                "      who: hago\n"
                "bad_script_bp:\n"
                "  alias: Bad Script\n"
                "  use_blueprint:\n"
                "    path: local/missing.yaml\n"
            ),
            "blueprints/script/local/greet.yaml": (
                "blueprint:\n"
                "  name: Greet Script\n"
                "  domain: script\n"
                "  input:\n"
                "    who:\n"
                "sequence:\n"
                "  - event: test_event\n"
                "    event_data:\n"
                "      hello: !input who\n"
            ),
            "blueprints/template/local/inverted.yaml": (
                "blueprint:\n"
                "  name: Local Inverted\n"
                "  domain: template\n"
                "  input:\n"
                "    ref_entity:\n"
                "    prefix:\n"
                "      default: inv\n"
                "variables:\n"
                "  ref: !input ref_entity\n"
                "  pfx: !input prefix\n"
                "binary_sensor:\n"
                "  state: \"{{ is_state(ref, 'off') }}\"\n"
                "  attributes:\n"
                "    tag: \"{{ pfx }}\"\n"
            ),
            "blueprints/template/local/bad_multi_platform.yaml": (
                "blueprint:\n"
                "  name: Multi Plat\n"
                "  domain: template\n"
                "sensor:\n"
                "  state: ok\n"
                "binary_sensor:\n"
                "  state: true\n"
            ),
            "blueprints/template/local/bad_multi_entity.yaml": (
                "blueprint:\n"
                "  name: Multi Ent\n"
                "  domain: template\n"
                "sensor:\n"
                "  - state: a\n"
                "  - state: b\n"
            ),
            "blueprints/automation/local/broken_schema.yaml": (
                "blueprint:\n"
                "  name: Broken Target\n"
                "  domain: automation\n"
                "  input:\n"
                "    bad_trig:\n"
                "trigger: !input bad_trig\n"
                "action: []\n"
            ),
        },
        "yaml": (
            "automation:\n"
            "  - id: bad_missing_file\n"
            "    alias: Missing File Auto\n"
            "    use_blueprint:\n"
            "      path: local/does_not_exist.yaml\n"
            "      input: {}\n"
            "  - id: bad_missing_input\n"
            "    alias: Missing Input Auto\n"
            "    use_blueprint:\n"
            "      path: ../outside.yaml\n"
            "      input: {}\n"
            "  - id: bad_generated\n"
            "    alias: Broken Generated Auto\n"
            "    use_blueprint:\n"
            "      path: local/broken_schema.yaml\n"
            "      input:\n"
            "        bad_trig: not_a_valid_trigger\n"
            "script: !include scripts.yaml\n"
            "template:\n"
            "  - use_blueprint:\n"
            "      path: local/inverted.yaml\n"
            "      input:\n"
            "        ref_entity: switch.door\n"
            "        prefix: custom\n"
            "    name: Door Closed\n"
            "    unique_id: door_closed_bp\n"
            "  - use_blueprint:\n"
            "      path: local/bad_multi_platform.yaml\n"
            "    name: Multi Plat\n"
            "  - use_blueprint:\n"
            "      path: local/bad_multi_entity.yaml\n"
            "    name: Multi Ent\n"
        ),
        "steps": [
            {"set": ["switch.door", "off", {}]},
            {"call": ["script", "greet_world", {}]},
            {"ws": {"type": "script/config", "entity_id": "script.greet_world"}},
            {"ws": {"type": "trace/list", "domain": "script"}},
            {"ws": {"type": "blueprint/delete", "domain": "script", "path": "local/greet.yaml"}},
            {"ws": {"type": "blueprint/delete", "domain": "template", "path": "local/inverted.yaml"}},
            # Editor validation with use_blueprint
            {
                "edit": [
                    "script",
                    "POST",
                    "edited_bp_script",
                    {"use_blueprint": {"path": "local/greet.yaml", "input": {"who": "editor"}}},
                ]
            },
            {"call": ["script", "edited_bp_script", {}]},
            {
                "edit": [
                    "automation",
                    "POST",
                    "edited_bp_auto",
                    {"alias": "Edited", "use_blueprint": {"path": "local/missing.yaml", "input": {}}},
                ]
            },
            # Rewrite blueprint on disk + template.reload resets cache
            {
                "write": [
                    "blueprints/template/local/inverted.yaml",
                    (
                        "blueprint:\n"
                        "  name: Local Inverted\n"
                        "  domain: template\n"
                        "  input:\n"
                        "    ref_entity:\n"
                        "    prefix:\n"
                        "      default: reloaded\n"
                        "variables:\n"
                        "  ref: !input ref_entity\n"
                        "binary_sensor:\n"
                        "  state: \"{{ is_state(ref, 'on') }}\"\n"
                    ),
                ]
            },
            {"call": ["template", "reload", {}]},
        ],
    },
]


async def run_integration_case(case: dict[str, Any]) -> dict[str, Any]:
    with tempfile.TemporaryDirectory() as cfg, freeze_time(START) as frozen:
        cap = Capture(cfg)
        root = logging.getLogger()
        root.addHandler(cap)
        try:
            for rel, content in case.get("files", {}).items():
                p = os.path.join(cfg, rel)
                os.makedirs(os.path.dirname(p), exist_ok=True)
                with open(p, "w") as f:
                    f.write(content)
            with open(os.path.join(cfg, "configuration.yaml"), "w") as f:
                f.write(case["yaml"])

            async with async_test_home_assistant(config_dir=cfg) as hass:
                hass.set_state(CoreState.not_running)
                install_mock_session(hass)
                hass.config.components.add("homeassistant")
                await translation.async_load_integrations(
                    hass, {"homeassistant", "blueprint", "automation", "script", "template", "trace"}
                )
                english_translations(hass)

                from homeassistant import config as conf_util

                config = await conf_util.async_hass_config_yaml(hass)
                for dom in ("blueprint", "trace", "automation", "script", "template"):
                    await async_setup_component(hass, dom, config)
                await hass.async_block_till_done()

                hass.http = types.SimpleNamespace(register_view=lambda v: views.append(v))
                views: list[Any] = []
                config_automation.async_setup(hass)
                config_script.async_setup(hass)
                editor_views = {"automation": views[0], "script": views[1]}

                sent: list[dict[str, Any]] = []
                conn = ActiveConnection(
                    logging.getLogger("golden.ws"),
                    hass,
                    lambda msg: sent.append(json_loads(msg) if isinstance(msg, (bytes, str)) else json_loads(json.dumps(msg, default=str))),
                    types.SimpleNamespace(is_admin=True, id="u1", name="Admin"),
                    None,
                    None,
                )
                msg_id = [0]

                async def ws(msg: dict[str, Any]) -> dict[str, Any]:
                    msg_id[0] += 1
                    conn.async_handle({"id": msg_id[0], **msg})
                    for _ in range(200):
                        await settle()
                        if any(m.get("id") == msg_id[0] for m in sent):
                            break
                        await hass.async_add_executor_job(lambda: None)
                    res = sent.pop(0)
                    sent.clear()
                    return res

                events: list[dict[str, Any]] = []

                @callback
                def on_event(ev):
                    if ev.event_type in EVENTS:
                        data = dict(ev.data)
                        data.pop("run_id", None)
                        events.append({"type": ev.event_type, "data": jsonable(data)})

                for et in EVENTS:
                    hass.bus.async_listen(et, on_event)

                await hass.async_start()
                await hass.async_block_till_done()

                out_steps: list[dict[str, Any]] = [{
                    "step": None,
                    "logs": cap.lines[:],
                    "events": events[:],
                    "states": states(hass),
                    "issues": issues(hass),
                }]

                for step in case["steps"]:
                    cap.lines.clear()
                    events.clear()
                    ctx = Context(id=CTX)
                    entry: dict[str, Any] = {"step": step}

                    if "ws" in step:
                        res = await ws(step["ws"])
                        res.pop("id", None)
                        # Also record trace/get if trace/list was run
                        if step["ws"]["type"] == "trace/list" and res.get("success") and res.get("result"):
                            traces = res["result"]
                            first = traces[0]
                            tr = await ws({
                                "type": "trace/get",
                                "domain": step["ws"]["domain"],
                                "item_id": first["item_id"],
                                "run_id": first["run_id"],
                            })
                            if tr.get("success") and tr.get("result"):
                                entry["blueprint_inputs"] = jsonable(tr["result"].get("blueprint_inputs"))
                            for t in traces:
                                t.pop("run_id", None)
                                t.get("context", {}).pop("id", None)
                        entry["ws_result"] = jsonable(res)
                    elif "fire" in step:
                        et, ed = step["fire"]
                        hass.bus.async_fire(et, ed, context=ctx)
                    elif "set" in step:
                        args = step["set"]
                        hass.states.async_set(args[0], args[1], args[2] if len(args) > 2 else {}, context=ctx)
                    elif "call" in step:
                        d, s, data = step["call"]
                        try:
                            await hass.services.async_call(d, s, data, blocking=True, context=ctx)
                        except Exception as ex:  # noqa: BLE001
                            entry["error"] = str(ex)
                    elif "write" in step:
                        rel, content = step["write"]
                        p = os.path.join(cfg, rel)
                        os.makedirs(os.path.dirname(p), exist_ok=True)
                        with open(p, "w") as f:
                            f.write(content)
                    elif "edit" in step:
                        dom, method, key, body = step["edit"]
                        view = editor_views[dom]
                        req = MockRequest(hass, body)
                        fn = getattr(view, method.lower())
                        resp = await fn(req, key)
                        entry["status"] = resp.status
                        entry["body"] = json_loads(resp.text)

                    await settle()
                    await hass.async_block_till_done()
                    entry["logs"] = cap.lines[:]
                    entry["events"] = events[:]
                    entry["states"] = states(hass)
                    entry["issues"] = issues(hass)
                    out_steps.append(entry)

                return {"name": case["name"], "yaml": case["yaml"], "files": case.get("files", {}), "steps": out_steps}
        finally:
            root.removeHandler(cap)


class MockRequest:
    def __init__(self, hass, body: Any) -> None:
        self.app = {KEY_HASS: hass}
        self._body = body

    def __getitem__(self, key: str) -> Any:
        assert key == "hass_user"
        return types.SimpleNamespace(is_admin=True)

    async def json(self) -> Any:
        return self._body


async def main_async() -> None:
    model_cases = record_model_cases()
    integration_cases = [await run_integration_case(c) for c in INTEGRATION_CASES]
    out = {
        "imports": IMPORT_MOCKS,
        "model_cases": model_cases,
        "integration_cases": integration_cases,
    }
    os.makedirs(os.path.dirname(sys.argv[1]), exist_ok=True)
    with open(sys.argv[1], "w") as f:
        f.write(json.dumps(out, indent=1, ensure_ascii=False) + "\n")


if __name__ == "__main__":
    asyncio.run(main_async())
