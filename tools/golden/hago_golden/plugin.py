"""Pytest plugin that records every template render made by HA's own tests.

Loaded with `-p hago_golden.plugin` BEFORE the Home Assistant pytest plugin,
so that the deterministic id generators below are in place before any
Home Assistant module binds the real ones.

Environment:
  HAGO_GOLDEN_OUT        output directory (required)
  HAGO_GOLDEN_ROOT       nodeid prefix that is stripped to build file names
                         (default tests/helpers/template/)
  HAGO_GOLDEN_NOFREEZE   file with nodeid prefixes that must not run under the
                         global time freeze (optional)
  HAGO_GOLDEN_SKIP       file with nodeid prefixes whose renders are not
                         recorded (optional)
"""

from collections import Counter
import json
import logging
import os
from pathlib import Path
import random
import re
import threading
import time
from typing import Any

import pytest

from .encode import Encoder, scrub

SCHEMA_VERSION = 1
FROZEN_NOW = "2026-06-15 12:34:56.789012+00:00"
OUT_DIR = os.environ.get("HAGO_GOLDEN_OUT")
ROOT = os.environ.get("HAGO_GOLDEN_ROOT", "tests/helpers/template/")
_NOFREEZE_FILE = os.environ.get("HAGO_GOLDEN_NOFREEZE")
_SKIP_FILE = os.environ.get("HAGO_GOLDEN_SKIP")

# --------------------------------------------------------------------------
# Deterministic ids. ulid_transform is a C extension whose functions are
# imported by name all over Home Assistant, so replace them at the source
# before Home Assistant is imported. uuids come from random.getrandbits and
# become deterministic through random.seed() in pytest_runtest_setup.
# --------------------------------------------------------------------------
_B32 = "0123456789ABCDEFGHJKMNPQRSTVWXYZ"
_id_counter = 0


def _next_id() -> int:
    global _id_counter  # noqa: PLW0603
    _id_counter += 1
    return _id_counter


def _b32(value: int, width: int) -> str:
    out = []
    for _ in range(width):
        out.append(_B32[value & 31])
        value >>= 5
    return "".join(reversed(out))


_UNFROZEN_TS = 1781526896.789


def _frozen() -> bool:
    import freezegun  # noqa: PLC0415

    return bool(freezegun.api.freeze_factories)


def _ulid_at_time(timestamp: float) -> str:
    # Wall-clock timestamps would make ids differ between runs.
    if not _frozen():
        timestamp = _UNFROZEN_TS
    return _b32(int(timestamp * 1000), 10) + _b32(_next_id(), 16)


def _now() -> float:
    """Frozen time, or a constant when a test runs unfrozen."""
    return time.time() if _frozen() else _UNFROZEN_TS


def _ulid_now() -> str:
    return _ulid_at_time(_now())


def _ulid_hex() -> str:
    return f"{int(_now() * 1000):012x}{_next_id():020x}"


def _patch_ulid() -> None:
    import ulid_transform  # noqa: PLC0415

    ulid_transform.ulid_now = _ulid_now
    ulid_transform.ulid_at_time = _ulid_at_time
    ulid_transform.ulid_hex = _ulid_hex


_patch_ulid()

# --------------------------------------------------------------------------
# Recording state
# --------------------------------------------------------------------------
_local = threading.local()
_current_test: str | None = None
_seq = 0
_cases: list[dict[str, Any]] = []
_failed_tests: set[str] = set()
_collected: list[str] = []
_freezer: Any = None
_nofreeze: list[str] = []
_skip: list[str] = []
_installed = False
_HINT_RANDOM = re.compile(r"\b(random|shuffle)\b")


class _LogCapture(logging.Handler):
    def __init__(self) -> None:
        super().__init__(logging.WARNING)
        self.records: list[dict[str, str]] = []

    def emit(self, record: logging.LogRecord) -> None:
        try:
            msg = record.getMessage()
        except Exception:  # noqa: BLE001
            msg = str(record.msg)
        self.records.append(
            {"level": record.levelname, "logger": record.name, "message": scrub(msg)}
        )


def _depth() -> int:
    return getattr(_local, "depth", 0)


def _enc_error(err: BaseException, depth: int = 0) -> dict[str, Any]:
    out: dict[str, Any] = {
        "class": type(err).__name__,
        "module": type(err).__module__,
        "message": scrub(str(err)),
    }
    if err.__cause__ is not None and depth < 4:
        out["cause"] = _enc_error(err.__cause__, depth + 1)
    return out


def _type_name(value: Any) -> str:
    for base in (bool, int, float, str, list, dict, tuple, set):
        if isinstance(value, base):
            return base.__name__
    return type(value).__name__


def _snapshot(hass: Any) -> dict[str, Any] | None:
    """Capture everything a template can observe through hass."""
    import freezegun  # noqa: PLC0415

    from homeassistant.helpers import (  # noqa: PLC0415
        area_registry as ar,
        category_registry as cr,
        device_registry as dr,
        entity_registry as er,
        floor_registry as fr,
        issue_registry as ir,
        label_registry as lr,
    )
    from homeassistant.helpers.json import json_bytes  # noqa: PLC0415
    from homeassistant.util import dt as dt_util  # noqa: PLC0415

    frozen = bool(freezegun.api.freeze_factories)
    snap: dict[str, Any] = {
        "now": dt_util.utcnow().isoformat() if frozen else None,
        "time_frozen": frozen,
        "default_time_zone": getattr(dt_util.get_default_time_zone(), "key", None),
    }
    if hass is None:
        snap["hass"] = False
        return snap
    snap["hass"] = True
    enc = Encoder()
    cfg = hass.config
    snap["config"] = {
        "time_zone": cfg.time_zone,
        "latitude": enc.enc(cfg.latitude),
        "longitude": enc.enc(cfg.longitude),
        "elevation": enc.enc(cfg.elevation),
        "radius": enc.enc(cfg.radius),
        "location_name": cfg.location_name,
        "language": cfg.language,
        "country": cfg.country,
        "currency": cfg.currency,
        "internal_url": cfg.internal_url,
        "external_url": cfg.external_url,
        "legacy_templates": bool(cfg.legacy_templates),
        "unit_system_name": getattr(cfg.units, "_name", None),
        "unit_system": dict(cfg.units.as_dict()),
        "components": sorted(cfg.components),
    }
    snap["states"] = [
        _enc_state(enc, s)
        # In hass.states order: templates iterate states in that order.
        for s in hass.states.async_all()
    ]
    if not frozen:
        # Wall-clock timestamps would make the file differ between runs.
        for state in snap["states"]:
            for key in ("last_changed", "last_reported", "last_updated"):
                state[key] = None
    registries: dict[str, Any] = {}
    for name, mod in (
        ("area", ar),
        ("category", cr),
        ("device", dr),
        ("entity", er),
        ("floor", fr),
        ("issue", ir),
        ("label", lr),
    ):
        reg = hass.data.get(mod.DATA_REGISTRY)
        if reg is None:
            continue
        try:
            data = json.loads(json_bytes(reg._data_to_save()))  # noqa: SLF001
        except Exception as err:  # noqa: BLE001
            data = {"$error": f"{type(err).__name__}: {err}"}
        if name == "issue" and isinstance(data, dict):
            # Runtime only: which issues are active (not saved).
            for item in data.get("issues", []):
                issue = reg.issues.get((item["domain"], item["issue_id"]))
                item["$active"] = bool(issue and issue.active)
        if _non_empty(data):
            registries[name] = data
    entries = []
    if getattr(hass, "config_entries", None) is not None:
        for entry in hass.config_entries.async_entries():
            try:
                item = json.loads(json_bytes(entry.as_dict()))
            except Exception:  # noqa: BLE001
                item = enc.enc(dict(entry.as_dict()))
            # Runtime only: the entry state (not in as_dict).
            item["$state"] = entry.state.value
            entries.append(item)
    if entries:
        registries["config_entries"] = entries
    from homeassistant.helpers.entity import entity_sources  # noqa: PLC0415

    sources = {k: v["domain"] for k, v in sorted(entity_sources(hass).items())}
    if sources:
        snap["entity_sources"] = sources
    # The custom_templates loader (template._get_hass_loader's singleton).
    loader = hass.data.get("template.hass_loader")
    if loader is not None and loader.sources:
        snap["custom_templates"] = dict(sorted(loader.sources.items()))
    snap["registries"] = registries
    return snap


def _non_empty(data: Any) -> bool:
    if isinstance(data, dict):
        return any(_non_empty(v) for v in data.values())
    return bool(data)


def _enc_state(enc: Encoder, state: Any) -> dict[str, Any]:
    from .encode import enc_state  # noqa: PLC0415

    return enc_state(enc, state)


def _begin(tpl: Any, op: str) -> dict[str, Any] | None:
    """Start recording a top-level call; None when nested or outside a test."""
    if _depth() or _current_test is None or not OUT_DIR:
        return None
    if any(_current_test.startswith(p) for p in _skip):
        return None
    try:
        fixture = _snapshot(tpl.hass)
    except Exception as err:  # noqa: BLE001
        fixture = {"$error": f"{type(err).__name__}: {err}"}
    case = {
        "test": _current_test,
        "op": op,
        "template": tpl.template,
        "is_static": bool(tpl.is_static),
        "_fixture": fixture,
    }
    mocked = _mocked()
    if mocked:
        case["hints"] = mocked
    return case


def _mocked() -> list[str]:
    """Name the collaborators a test has replaced with unittest.mock objects."""
    from unittest.mock import NonCallableMock  # noqa: PLC0415

    from homeassistant.helpers import template as tmod, translation  # noqa: PLC0415

    candidates = (
        ("mock:is_safe_callable", tmod.TemplateEnvironment.is_safe_callable),
        ("mock:translations", translation.async_get_cached_translations),
        ("mock:random.choice", random.choice),
        ("mock:json_loads", tmod.json_loads),
        ("mock:compile", tmod.TemplateEnvironment.compile),
    )
    return [name for name, obj in candidates if isinstance(obj, NonCallableMock)]


def _run(case: dict[str, Any] | None, call: Any, post: Any = None) -> Any:
    """Run the wrapped call, recording result, error and logs into case."""
    if case is None:
        return call()
    global _seq  # noqa: PLW0603
    handler = _LogCapture()
    logger = logging.getLogger("homeassistant.helpers.template")
    logger.addHandler(handler)
    _local.depth = 1
    _local.raw = None
    enc = Encoder()
    try:
        result = call()
    except BaseException as err:
        case["outcome"] = {"error": _enc_error(err)}
        raise
    else:
        if post is not None:
            post(case, enc, result)
        else:
            _set_result(case, enc, result)
        return result
    finally:
        _local.depth = 0
        logger.removeHandler(handler)
        logs = handler.records + case.pop("_logs", [])
        if logs:
            case["logs"] = logs
        hints = case.setdefault("hints", [])
        if _HINT_RANDOM.search(case["template"]):
            hints.append("random")
        if case.pop("_opaque", False) or enc.opaque:
            hints.append("opaque_values")
        fixture = case.get("_fixture") or {}
        if not fixture.get("time_frozen", True):
            hints.append("unfrozen_time")
        if not hints:
            del case["hints"]
        _seq += 1
        case["_seq"] = _seq
        _cases.append(case)


def _set_result(case: dict[str, Any], enc: Encoder, result: Any) -> None:
    outcome: dict[str, Any] = {
        "result": enc.enc(result),
        "result_type": _type_name(result),
    }
    raw = getattr(_local, "raw", None)
    if raw is not None:
        outcome["rendered"] = raw
    elif isinstance(result, str):
        outcome["rendered"] = result
    case["outcome"] = outcome


def _enc_vars(case: dict[str, Any], variables: Any) -> Any:
    if variables is None:
        return None
    enc = Encoder()
    try:
        out = enc.enc(dict(variables))
    except Exception as err:  # noqa: BLE001
        out = {"$t": "object", "class": type(variables).__name__, "repr": str(err)}
        enc.opaque = True
    if enc.opaque:
        case["_opaque"] = True
    return out


def _install() -> None:  # noqa: C901
    """Wrap the Template entry points. Idempotent."""
    global _installed  # noqa: PLW0603
    if _installed:
        return
    _installed = True

    from homeassistant.helpers import template as tmod  # noqa: PLC0415

    Template = tmod.Template  # noqa: N806
    sentinel = tmod._SENTINEL  # noqa: SLF001
    orig_render = Template.render
    orig_async_render = Template.async_render
    orig_to_info = Template.async_render_to_info
    orig_json_value = Template.async_render_with_possible_json_value
    orig_ensure_valid = Template.ensure_valid
    orig_parse = tmod._parse_result  # noqa: SLF001

    def parse_result(render_result: str) -> Any:
        if _depth():
            _local.raw = render_result
        return orig_parse(render_result)

    tmod._parse_result = parse_result  # noqa: SLF001

    def _wrap_log_fn(case: dict[str, Any] | None, log_fn: Any) -> Any:
        if case is None or log_fn is None:
            return log_fn
        logs = case.setdefault("_logs", [])

        def wrapped(level: int, msg: str) -> None:
            logs.append(
                {
                    "level": logging.getLevelName(level),
                    "logger": "log_fn",
                    "message": scrub(str(msg)),
                }
            )
            log_fn(level, msg)

        # Template._ensure_compiled asserts log_fn identity between renders.
        wrapped.__eq__ = log_fn.__eq__  # type: ignore[method-assign]
        return wrapped

    def render(self, variables=None, parse_result=True, limited=False, **kwargs):
        # Only static templates are answered here; everything else is forwarded
        # to async_render in the event loop thread, which records it.
        if not self.is_static:
            return orig_render(self, variables, parse_result, limited, **kwargs)
        case = _begin(self, "render")
        if case is not None:
            case["variables"] = _enc_vars(case, {**kwargs, **(variables or {})})
            case["args"] = {
                "parse_result": bool(parse_result),
                "limited": bool(limited),
                "strict": False,
                "log_fn": False,
            }
        return _run(
            case,
            lambda: orig_render(self, variables, parse_result, limited, **kwargs),
        )

    def async_render(
        self,
        variables=None,
        parse_result=True,
        limited=False,
        strict=False,
        log_fn=None,
        **kwargs,
    ):
        case = _begin(self, "render")
        if case is not None:
            case["variables"] = _enc_vars(case, {**kwargs, **(variables or {})})
            case["args"] = {
                "parse_result": bool(parse_result),
                "limited": bool(limited),
                "strict": bool(strict),
                "log_fn": log_fn is not None,
            }
        return _run(
            case,
            lambda: orig_async_render(
                self, variables, parse_result, limited, strict, log_fn, **kwargs
            ),
        )

    def async_render_to_info(self, variables=None, strict=False, log_fn=None, **kwargs):
        case = _begin(self, "render_to_info")
        if case is not None:
            case["variables"] = _enc_vars(case, {**kwargs, **(variables or {})})
            case["args"] = {
                "parse_result": True,
                "limited": False,
                "strict": bool(strict),
                "log_fn": log_fn is not None,
            }

        def post(case: dict[str, Any], enc: Encoder, info: Any) -> None:
            if info.exception is not None:
                case["outcome"] = {"error": _enc_error(info.exception)}
            else:
                _set_result(case, enc, info._result)  # noqa: SLF001
            case["render_info"] = {
                "all_states": bool(info.all_states),
                "all_states_lifecycle": bool(info.all_states_lifecycle),
                "domains": sorted(info.domains),
                "domains_lifecycle": sorted(info.domains_lifecycle),
                "entities": sorted(info.entities),
                "rate_limit": (
                    None
                    if info.rate_limit is None
                    else enc.enc(info.rate_limit.total_seconds())
                    if hasattr(info.rate_limit, "total_seconds")
                    else enc.enc(float(info.rate_limit))
                ),
                "has_time": bool(info.has_time),
                "is_static": bool(info.is_static),
            }

        return _run(
            case,
            lambda: orig_to_info(self, variables, strict, log_fn, **kwargs),
            post,
        )

    def async_render_with_possible_json_value(
        self,
        value,
        error_value=sentinel,
        variables=None,
        parse_result=False,
        *,
        value_json=sentinel,
    ):
        case = _begin(self, "render_with_possible_json_value")
        if case is not None:
            enc = Encoder()
            case["variables"] = _enc_vars(case, variables)
            case["args"] = {"parse_result": bool(parse_result)}
            case["value"] = enc.enc(value)
            if error_value is not sentinel:
                case["error_value"] = enc.enc(error_value)
            if value_json is not sentinel:
                case["value_json"] = enc.enc(value_json)
            if enc.opaque:
                case["_opaque"] = True
        return _run(
            case,
            lambda: orig_json_value(
                self,
                value,
                error_value,
                variables,
                parse_result,
                value_json=value_json,
            ),
        )

    def ensure_valid(self):
        case = _begin(self, "ensure_valid")
        if case is not None:
            case["variables"] = None
            case["args"] = {
                "limited": bool(self._limited),  # noqa: SLF001
                "strict": bool(self._strict),  # noqa: SLF001
            }

        def post(case: dict[str, Any], enc: Encoder, _result: Any) -> None:
            case["outcome"] = {"valid": True}

        return _run(case, lambda: orig_ensure_valid(self), post)

    for name, fn, orig in (
        ("render", render, orig_render),
        ("async_render", async_render, orig_async_render),
        ("async_render_to_info", async_render_to_info, orig_to_info),
        (
            "async_render_with_possible_json_value",
            async_render_with_possible_json_value,
            orig_json_value,
        ),
        ("ensure_valid", ensure_valid, orig_ensure_valid),
    ):
        fn.__name__ = name
        fn.__qualname__ = f"Template.{name}"
        fn.__doc__ = orig.__doc__
        fn.__dict__.update(getattr(orig, "__dict__", {}))
        setattr(Template, name, fn)


# --------------------------------------------------------------------------
# pytest hooks
# --------------------------------------------------------------------------
def pytest_configure(config: pytest.Config) -> None:
    """Read the no-freeze and skip lists."""
    for path, target in ((_NOFREEZE_FILE, _nofreeze), (_SKIP_FILE, _skip)):
        if path and Path(path).exists():
            for line in Path(path).read_text().splitlines():
                line = line.split("#", 1)[0].strip()
                if line:
                    target.append(line)


def pytest_collection_modifyitems(items: list[pytest.Item]) -> None:
    """Remember what was collected, in order."""
    _collected.extend(item.nodeid for item in items)


def pytest_runtest_setup(item: pytest.Item) -> None:
    """Make the test deterministic and start attributing renders to it.

    Runs after the Home Assistant plugin's hook (which patches freezegun) and
    before fixtures are set up.
    """
    global _current_test, _id_counter, _freezer  # noqa: PLW0603
    import freezegun  # noqa: PLC0415

    _install()
    _current_test = item.nodeid
    _id_counter = 0
    random.seed(0)
    if not any(item.nodeid.startswith(p) for p in _nofreeze):
        _freezer = freezegun.freeze_time(FROZEN_NOW)
        _freezer.start()


@pytest.hookimpl(wrapper=True)
def pytest_runtest_teardown(item: pytest.Item):
    """Stop the global freeze after all fixtures are torn down."""
    global _current_test, _freezer  # noqa: PLW0603
    try:
        return (yield)
    finally:
        _current_test = None
        if _freezer is not None:
            _freezer.stop()
            _freezer = None


@pytest.hookimpl(wrapper=True)
def pytest_runtest_makereport(item: pytest.Item, call: pytest.CallInfo):
    """Track tests that did not pass; their captures are dropped."""
    report = yield
    if report.failed or report.skipped:
        _failed_tests.add(item.nodeid)
    return report


def _module_key(nodeid: str) -> tuple[str, str]:
    path = nodeid.split("::", 1)[0]
    rel = path.removeprefix(ROOT)
    name = rel.removesuffix(".py").replace("/", "_").replace("test_", "")
    return path, name


def _short(nodeid: str) -> str:
    return nodeid.split("::", 1)[1] if "::" in nodeid else nodeid


def pytest_sessionfinish(session: pytest.Session) -> None:
    """Write one JSON file per test module plus _summary.json."""
    if not OUT_DIR:
        return
    from homeassistant.const import __version__ as ha_version  # noqa: PLC0415

    out = Path(OUT_DIR)
    out.mkdir(parents=True, exist_ok=True)
    order = {nodeid: i for i, nodeid in enumerate(_collected)}
    files: dict[str, dict[str, Any]] = {}
    per_test: Counter[str] = Counter()
    for case in sorted(
        _cases, key=lambda c: (order.get(c["test"], 1 << 30), c["_seq"])
    ):
        test = case["test"]
        if test in _failed_tests:
            continue
        path, name = _module_key(test)
        doc = files.setdefault(
            name,
            {
                "schema_version": SCHEMA_VERSION,
                "ha_version": ha_version,
                "source": path,
                "fixtures": {},
                "cases": [],
                "_fixture_ids": {},
            },
        )
        per_test[test] += 1
        fixture = case.pop("_fixture")
        key = json.dumps(fixture, sort_keys=True)
        fid = doc["_fixture_ids"].get(key)
        if fid is None:
            fid = doc["_fixture_ids"][key] = f"f{len(doc['_fixture_ids']) + 1}"
            doc["fixtures"][fid] = fixture
        case.pop("_seq")
        case.pop("test")
        ordered = {
            "id": f"{_short(test)}#{per_test[test]}",
            "test": _short(test),
            "op": case.pop("op"),
            "template": case.pop("template"),
            "is_static": case.pop("is_static"),
            "variables": case.pop("variables", None),
            "args": case.pop("args", {}),
            "fixture": fid,
        }
        outcome = case.pop("outcome", None)
        ordered.update(case)  # value, error_value, value_json, render_info, logs, hints
        ordered["outcome"] = outcome
        doc["cases"].append(ordered)

    summary: dict[str, Any] = {
        "schema_version": SCHEMA_VERSION,
        "ha_version": ha_version,
        "frozen_now": FROZEN_NOW,
        "files": {},
    }
    for name in sorted(files):
        doc = files[name]
        doc.pop("_fixture_ids")
        (out / f"{name}.json").write_text(
            json.dumps(doc, indent=1, ensure_ascii=False, allow_nan=False) + "\n",
            encoding="utf-8",
        )
        ops = Counter(c["op"] for c in doc["cases"])
        errors = sum(1 for c in doc["cases"] if "error" in (c["outcome"] or {}))
        summary["files"][f"{name}.json"] = {
            "source": doc["source"],
            "cases": len(doc["cases"]),
            "errors": errors,
            "fixtures": len(doc["fixtures"]),
            "ops": dict(sorted(ops.items())),
        }
    summary["total_cases"] = sum(f["cases"] for f in summary["files"].values())
    summary["tests_collected"] = len(_collected)
    summary["tests_not_passed"] = sorted(_failed_tests)
    summary["tests_skipped_by_harness"] = [
        t for t in _collected if any(t.startswith(p) for p in _skip)
    ]
    summary["tests_without_captures"] = [
        t
        for t in _collected
        if t not in per_test
        and t not in _failed_tests
        and t not in summary["tests_skipped_by_harness"]
    ]
    (out / "_summary.json").write_text(
        json.dumps(summary, indent=1) + "\n", encoding="utf-8"
    )
