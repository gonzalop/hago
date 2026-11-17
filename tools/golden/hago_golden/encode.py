"""Encode Python values as JSON with type tags.

The scheme is documented in tools/golden/README.md ("Value encoding").
Nothing in this module may import homeassistant at import time: the pytest
plugin must be importable before Home Assistant is.
"""

import base64
from collections.abc import Mapping
import datetime as dt
import decimal
import enum
import fractions
import math
import re
from typing import Any
import uuid

TAG = "$t"
_ADDR = re.compile(r" at 0x[0-9a-fA-F]+")
_MAX_SAFE_INT = 2**53


class Encoder:
    """Stateful encoder; `opaque` is set when a value could not be represented."""

    def __init__(self) -> None:
        self.opaque = False

    def enc(self, v: Any, depth: int = 0) -> Any:  # noqa: C901
        """Return a JSON-serialisable form of v."""
        if depth > 40:
            self.opaque = True
            return {TAG: "object", "class": type(v).__qualname__, "repr": "<too deep>"}
        if v is None or v is True or v is False:
            return v
        t = type(v)
        if t is str:
            return v
        if t is int:
            if -_MAX_SAFE_INT <= v <= _MAX_SAFE_INT:
                return v
            return {TAG: "int", "v": str(v)}
        if t is float:
            return enc_float(v)
        if isinstance(v, enum.Enum):
            return {
                TAG: "enum",
                "kind": _enum_kind(v),
                "class": type(v).__qualname__,
                "name": v.name,
                "v": self.enc(v.value, depth + 1),
            }
        # State / TemplateState before the generic checks (TemplateState is a State).
        cls_names = {c.__name__ for c in t.__mro__}
        if "TemplateStateBase" in cls_names:
            inner = getattr(v, "_state", None)
            return {
                TAG: "template_state",
                "collect": bool(getattr(v, "_collect", True)),
                "state": enc_state(self, inner) if inner is not None else None,
            }
        if "State" in cls_names and hasattr(v, "entity_id"):
            return {TAG: "state", **enc_state(self, v)}
        if "Template" in cls_names and hasattr(v, "template"):
            return {TAG: "template", "template": v.template}
        if "Undefined" in cls_names:
            # jinja2.Undefined and subclasses
            return {
                TAG: "undefined",
                "class": t.__name__,
                "name": getattr(v, "_undefined_name", None),
            }
        if t.__name__.lower() == "sentinel":
            # e.g. homeassistant.helpers.typing.Undefined
            return {TAG: "sentinel", "name": scrub(_safe_repr(v))}
        if isinstance(v, bool):
            return bool(v)
        if isinstance(v, int):
            return self.enc(int(v), depth)
        if isinstance(v, float):
            return enc_float(float(v))
        if isinstance(v, str):
            # str subclasses (markupsafe.Markup, ...)
            return {TAG: "str", "class": t.__qualname__, "v": str(v)}
        if isinstance(v, (bytes, bytearray)):
            return {
                TAG: "bytes",
                "v": base64.b64encode(bytes(v)).decode("ascii"),
            }
        if isinstance(v, dt.datetime):
            return {TAG: "datetime", "v": v.isoformat(), "tz": tz_name(v.tzinfo, v)}
        if isinstance(v, dt.date):
            return {TAG: "date", "v": v.isoformat()}
        if isinstance(v, dt.time):
            return {TAG: "time", "v": v.isoformat(), "tz": tz_name(v.tzinfo, None)}
        if isinstance(v, dt.timedelta):
            return {
                TAG: "timedelta",
                "days": v.days,
                "seconds": v.seconds,
                "microseconds": v.microseconds,
            }
        if isinstance(v, dt.tzinfo):
            return {TAG: "tzinfo", "v": tz_name(v, None)}
        if isinstance(v, decimal.Decimal):
            return {TAG: "decimal", "v": str(v)}
        if isinstance(v, fractions.Fraction):
            return {TAG: "fraction", "v": str(v)}
        if isinstance(v, complex):
            return {TAG: "complex", "v": repr(v)}
        if isinstance(v, uuid.UUID):
            return {TAG: "uuid", "v": str(v)}
        if isinstance(v, Mapping):
            items = list(v.items())
            if all(type(k) is str for k, _ in items) and TAG not in v:
                return {k: self.enc(val, depth + 1) for k, val in items}
            return {
                TAG: "dict",
                "v": [
                    [self.enc(k, depth + 1), self.enc(val, depth + 1)]
                    for k, val in items
                ],
            }
        if isinstance(v, list):
            return [self.enc(i, depth + 1) for i in v]
        if isinstance(v, tuple):
            out = {TAG: "tuple", "v": [self.enc(i, depth + 1) for i in v]}
            if hasattr(v, "_fields"):
                out["class"] = t.__qualname__
                out["fields"] = list(v._fields)
            return out
        if isinstance(v, (set, frozenset)):
            return {
                TAG: "frozenset" if isinstance(v, frozenset) else "set",
                "v": sorted_encoded([self.enc(i, depth + 1) for i in v]),
            }
        if isinstance(v, range):
            return {TAG: "range", "start": v.start, "stop": v.stop, "step": v.step}
        self.opaque = True
        return {
            TAG: "object",
            "class": f"{t.__module__}.{t.__qualname__}",
            "repr": scrub(_safe_repr(v)),
        }


def enc_float(v: float) -> dict[str, Any]:
    """Encode a float; non-finite values become strings."""
    if math.isnan(v):
        return {TAG: "float", "v": "nan"}
    if math.isinf(v):
        return {TAG: "float", "v": "inf" if v > 0 else "-inf"}
    return {TAG: "float", "v": v}


def enc_state(e: Encoder, state: Any) -> dict[str, Any]:
    """Encode a homeassistant.core.State."""
    ctx = state.context
    return {
        "entity_id": state.entity_id,
        "state": state.state,
        "attributes": e.enc(dict(state.attributes)),
        "last_changed": state.last_changed.isoformat(),
        "last_reported": state.last_reported.isoformat(),
        "last_updated": state.last_updated.isoformat(),
        "context": {
            "id": ctx.id,
            "parent_id": ctx.parent_id,
            "user_id": ctx.user_id,
        },
    }


def tz_name(tz: dt.tzinfo | None, when: dt.datetime | None) -> str | None:
    """Name a tzinfo: None (naive), an IANA key, "UTC", or "+HH:MM"."""
    if tz is None:
        return None
    key = getattr(tz, "key", None)
    if key:
        return key
    if tz is dt.UTC:
        return "UTC"
    try:
        off = tz.utcoffset(when)
    except Exception:  # noqa: BLE001
        off = None
    if off is None:
        return scrub(repr(tz))
    if not off:
        return "UTC"
    total = int(off.total_seconds())
    sign = "+" if total >= 0 else "-"
    total = abs(total)
    out = f"{sign}{total // 3600:02d}:{total % 3600 // 60:02d}"
    if total % 60:
        out += f":{total % 60:02d}"
    return out


def sorted_encoded(items: list[Any]) -> list[Any]:
    """Sort already-encoded values deterministically."""
    import json  # noqa: PLC0415

    return sorted(items, key=lambda i: json.dumps(i, sort_keys=True))


def scrub(text: str) -> str:
    """Remove memory addresses and freezegun class names from a message."""
    text = _ADDR.sub("", text)
    if "Fake" in text:
        # The harness freezes time with freezegun, whose fake classes leak
        # into Python's own error messages ("'HAFakeDatetime' object is not
        # iterable"). Real Home Assistant says 'datetime.datetime'.
        text = text.replace("HAFakeDatetime", "datetime.datetime")
        text = text.replace("HAFakeDate", "datetime.date")
        text = text.replace("FakeDatetime", "datetime.datetime")
        text = text.replace("FakeDate", "datetime.date")
    return text


def _safe_repr(v: Any) -> str:
    try:
        return repr(v)
    except Exception as err:  # noqa: BLE001
        return f"<repr failed: {type(err).__name__}>"


def _enum_kind(v: enum.Enum) -> str:
    for kind in ("StrEnum", "IntFlag", "IntEnum", "Flag"):
        if isinstance(v, getattr(enum, kind)):
            return kind
    return "Enum"
