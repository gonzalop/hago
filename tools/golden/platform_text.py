"""Record text platform goldens: python tools/golden/platform_text.py <out.json>."""

from platform_common import run

from homeassistant.components.text import TextEntity, TextEntityDescription

SET = {"async_set_value": {}}


def call(entity_id, **data):
    return {"call": ["text", "set_value", {"entity_id": entity_id, **data}]}


SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Plain", "attrs": {"native_value": "hello"}},
            {"name": "Unknown", "attrs": {"native_value": None}},
            {"name": "Password", "attrs": {"native_value": "s3cret", "mode": "password", "native_min": 2, "native_max": 10}},
            {"name": "Clamped", "attrs": {"native_value": "", "native_min": -5, "native_max": 1000}},
            {"name": "Pattern", "attrs": {"native_value": "abc", "pattern": "^[a-z]+$"}},
            {"name": "Desc", "attrs": {"native_value": "x"}, "description": {"key": "d", "native_min": 1, "native_max": 5, "mode": "password", "pattern": "[a-z]", "icon": "mdi:text"}},
            {"name": "Attr wins", "attrs": {"native_value": "x", "mode": "text", "native_max": 3, "pattern": None}, "description": {"key": "d", "mode": "password", "native_max": 1, "pattern": "[0-9]"}},
            {"name": "Unicode", "attrs": {"native_value": "日本語", "native_max": 3}},
            # Not added: _attr_native_value is missing, or the value breaks
            # the limits or the pattern (the first state write raises).
            {"name": "Missing"},
            {"name": "Too short", "attrs": {"native_value": "a", "native_min": 2}},
            {"name": "Too long", "attrs": {"native_value": "abc", "native_max": 2}},
            {"name": "Mismatch", "attrs": {"native_value": "abc", "pattern": "\\d"}},
        ],
        "steps": [
            {"set": [0, {"native_value": "world"}]},
            {"set": [1, {"native_value": ""}]},
            {"set": [0, {"native_value": None}]},
            {"set": [4, {"pattern": "^\\d+$", "native_value": "١٢٣"}]},
            {"set": [2, {"available": False}]},
        ],
    },
    {
        "name": "set_value",
        "entities": [
            {"name": "T", "attrs": {"native_value": "abc", "native_min": 2, "native_max": 4}, "methods": SET},
            {"name": "P", "attrs": {"native_value": "ab", "pattern": "^[a-z]+$"}, "methods": SET},
            {"name": "Search", "attrs": {"native_value": "1", "pattern": "\\d"}, "methods": SET},
            {"name": "Free", "attrs": {"native_value": None}, "methods": SET},
            {"name": "Broken", "attrs": {"native_value": None}, "raise": {"async_set_value": "boom"}},
            {"name": "Neg", "attrs": {"native_value": None, "native_min": -3, "native_max": 300}, "methods": SET},
            {"name": "Dollar", "attrs": {"native_value": "abc", "pattern": "^abc$"}, "methods": SET},
        ],
        "steps": [
            call("text.t", value="abc"),
            call("text.t", value="a"),
            call("text.t", value="abcde"),
            call("text.t", value="ab"),
            call("text.t", value="abcd"),
            call("text.t", value="日本"),
            call("text.p", value="xyz"),
            call("text.p", value="xy1"),
            call("text.p", value=""),
            call("text.search", value="1abc"),
            call("text.search", value="a1"),
            call("text.free", value=""),
            call("text.free", value=12),
            call("text.free", value=1.5),
            call("text.free", value=True),
            call("text.free", value=["x"]),
            call("text.free", value=None),
            call("text.free"),
            call("text.free", value="x" * 255),
            call("text.free", value="x" * 256),
            call("text.neg", value=""),
            call("text.neg", value="y" * 256),
            call("text.dollar", value="abc\n"),
            call("text.dollar", value="abc\n\n"),
            call("text.broken", value="v"),
            call(["text.t", "text.free"], value="abc"),
            call("all", value="zz"),
        ],
    },
]

if __name__ == "__main__":
    run("text", TextEntity, SCENARIOS, TextEntityDescription)
