"""Generate ground-truth fixtures for internal/hayaml.

Uses the exact stack Home Assistant uses: PyYAML's (C)SafeLoader/SafeDumper
driven by annotatedyaml. Run from the repo root:

    scratch/venv-yaml/bin/python internal/hayaml/testdata/gen_expected.py

Writes scalars.json, tree.json and dump.json next to this file.
"""

import base64
import datetime
import json
import logging
import os
from pathlib import Path

import yaml
from annotatedyaml import Input
from annotatedyaml.dumper import dump
from annotatedyaml.loader import HAS_C_LOADER, Secrets, load_yaml, parse_yaml

HERE = Path(__file__).resolve().parent
CONFIG = HERE / "config"

logging.disable(logging.CRITICAL)


def enc(obj, with_ref=True):
    """Encode a loaded object as a typed JSON tree."""
    out = {}
    if with_ref and hasattr(obj, "__config_file__"):
        f = obj.__config_file__
        if not f.startswith("<"):
            f = os.path.relpath(f, CONFIG)
        out["file"] = f
        out["line"] = getattr(obj, "__line__", 0)
    if obj is None:
        out["t"] = "null"
    elif isinstance(obj, bool):
        out["t"], out["v"] = "bool", obj
    elif isinstance(obj, int):
        out["t"], out["v"] = "int", str(obj)
    elif isinstance(obj, float):
        out["t"], out["v"] = "float", repr(obj)
    elif isinstance(obj, str):
        out["t"], out["v"] = "str", str(obj)
    elif isinstance(obj, bytes):
        out["t"], out["v"] = "bytes", base64.b64encode(obj).decode()
    elif isinstance(obj, datetime.datetime):
        out["t"], out["v"] = "datetime", obj.isoformat()
    elif isinstance(obj, datetime.date):
        out["t"], out["v"] = "date", obj.isoformat()
    elif isinstance(obj, Input):
        out["t"], out["v"] = "input", obj.name
    elif isinstance(obj, list):
        out["t"] = "seq"
        out["items"] = [enc(v, with_ref) for v in obj]
    elif isinstance(obj, dict):
        out["t"] = "map"
        out["items"] = [[enc(k, with_ref), enc(v, with_ref)] for k, v in obj.items()]
    else:
        raise TypeError(type(obj))
    return out


SCALARS = """
yes Yes YES no No NO true True TRUE false False FALSE on On ON off Off OFF
y Y n N yEs oN tRUE t f
~ null Null NULL nULL None nil
0 00 010 0777 08 09 0o10 0O10 -010 +010 0_7 0_ 1_000 1__0 _1 1_ +1 -1 +0 -0 12345678901234567890123
0x1F 0X1F 0x1f -0x10 0x_1 0xg 0b101 0B101 -0b11 0b2 0b1_0
1:30 01:30 0:30 1:30:00 -1:30 +1:30 12:30:45 1:60 1:5 1:05 100:00 24:00 07:30:00 190:20:30
1:30.5 0:30.5 1:30. 01:30:00.0 -0:30.0 1:2:3.4
1.0 1. .5 -.5 +.5 1.5e3 1.5e+3 1.5E-3 1e3 1e+3 1E3 1.e+3 1.e3 .5e+2 .e+2 1_0.5 1._ 1.5_ 0.0 -0.0 00.5 1.2.3
.inf .Inf .INF +.inf -.inf -.INF .iNf .nan .NaN .NAN -.nan +.nan inf nan Infinity NaN
2001-12-14 2001-1-1 2001-12-14t21:59:43.10-05:00 2001-12-14T21:59:43Z 2001-12-14T21:59:43.1234567Z
2001-12-14T21:59:43 2001-12-14T21:59:43. 2001-12-14T21:59:43+5 2001-12-14T21:59:43-05:30 20011214 2001-12-1T1:02:03
2001-13-45 2001-12-14T25:00:00 2024-02-30
<< = ! & * - -- --- . .. ... + ++ : a:b
192.168.1.10 1.2.3.4 12:34:56:78:9a:bc 00:11:22:33:44:55 1,000 1.000,5 12e 0e0 0.1.2 1-2 +12:30 07 007 08:30 8:30 08:30:00
£ 100% #fff abc 0abc 1d 5m
""".split()

# Scalars that need more than one token.
SCALARS += [
    "",
    "2001-12-14 21:59:43",
    "2001-12-14 21:59:43.5 +02:00",
    "2001-12-14  21:59:43   Z",
    "2001-12-14 21:59:43 -8",
    "hello world",
    "'on'",
    '"010"',
    "'~'",
    '""',
    "!!str yes",
    "!!str 1.5",
    "!!int '0x10'",
    "!!int 1:30",
    "!!float 1",
    "!!float 1e3",
    "!!bool 'on'",
    "!!bool y",
    "!!null ''",
    "!!null foo",
    "!!timestamp '2001-12-14'",
    "!!binary aGFnbw==",
    "!unknown foo",
    "!!python/name:os.system x",
]


def one(text):
    """Load `v: <text>` through HA's loader and describe the value."""
    try:
        return enc(parse_yaml(f"v: {text}\n")["v"], with_ref=False)
    except Exception as exc:  # noqa: BLE001
        return {"t": "error", "v": f"{type(exc).__name__}: {exc}"}


def one_key(text):
    """Load `<text>: 1` through HA's loader and describe the key."""
    try:
        data = parse_yaml(f"{text}: 1\n")
        (key,) = data.keys()
        return enc(key, with_ref=False)
    except Exception as exc:  # noqa: BLE001
        return {"t": "error", "v": f"{type(exc).__name__}: {exc}"}


def gen_scalars():
    cases = []
    for text in SCALARS:
        case = {"in": text, "value": one(text)}
        if text and not text.startswith(("!", "'", '"')) or text in ("!",):
            case["key"] = one_key(text)
        cases.append(case)
    return cases


DOCS = {
    "dup_keys": "a: 1\nb: 2\na: 3\n",
    "dup_numeric_keys": "1: int\n1.0: float\ntrue: bool\n",
    "dup_bool_keys": "on: a\nyes: b\nTrue: c\n",
    "merge_override": "base: &b {x: 1, y: 2}\nm:\n  y: 20\n  <<: *b\n  z: 3\n",
    "merge_list_order": "a: &a {k: a, only_a: 1}\nb: &b {k: b, only_b: 1}\nm:\n  <<: [*a, *b]\n  own: 1\n",
    "merge_nested": "a: &a {k: a}\nb: &b {<<: *a, j: b}\nm: {<<: *b, i: m}\n",
    "merge_scalar_error": "m:\n  <<: 1\n",
    "merge_twice": "a: &a {k: a}\nb: &b {k: b}\nm:\n  <<: *a\n  <<: *b\n",
    "list_key_error": "? [a, b]\n: 1\n",
    "anchors": "a: &x [1, 2]\nb: *x\nc: &s on\nd: *s\n",
    "multi_doc": "a: 1\n---\nb: 2\n",
    "empty_doc": "",
    "comment_only": "# nothing\n",
    "top_scalar": "010\n",
    "top_list": "- 1:30\n- 1.e+3\n",
    "flow": "{a: on, b: [off, ~, 0x10], c: {d: 1:00}}\n",
    "block_scalars": "a: |\n  one\n  two\nb: >\n  one\n  two\nc: |-\n  010\n",
    "positions": "a:\n  - x\n  -   y\n  - {k: v}\nb:\n\n  c: \"q\"\n  d: &anc tagged\n  e: !!str 1\n",
    "tab_indent_error": "a:\n\tb: 1\n",
    "include_no_arg": "a: !include\n",
    "secret_unsupported": "a: !secret foo\n",
    "value_tag": "a: =\n",
    "null_forms": "a:\nb: ~\nc: null\nd: [~, null, '']\n",
    "long_int": "a: 123456789012345678901234567890\nb: -0x1_0000_0000_0000_0000\n",
    "env_default": "a: !env_var HAGO_SPIKE_UNSET some default  value\nb: !env_var HAGO_SPIKE_HOME ignored\n",
    "env_missing": "a: !env_var HAGO_SPIKE_UNSET\n",
    "input_tag": "a: !input foo\nb: [!input bar]\n",
}


def gen_docs():
    out = []
    for name, text in DOCS.items():
        case = {"name": name, "in": text}
        try:
            case["value"] = enc(parse_yaml(text))
        except Exception as exc:  # noqa: BLE001
            case["value"] = {"t": "error", "v": f"{type(exc).__name__}: {exc}"}
        out.append(case)
    return out


LONG = "This is a deliberately long description that goes past the eighty column default width of the emitter, to see where it folds"

DUMP = {
    "automations": [
        {
            "id": "1700000000000",
            "alias": "Morning lights",
            "description": "",
            "triggers": [
                {"trigger": "time", "at": "07:30:00"},
                {"trigger": "sun", "event": "sunrise", "offset": "-0:30:00"},
            ],
            "conditions": [],
            "actions": [
                {
                    "action": "light.turn_on",
                    "target": {"entity_id": "light.kitchen"},
                    "data": {"brightness_pct": 80, "transition": 2.5},
                }
            ],
            "mode": "single",
        }
    ],
    "scripts": {
        "hello": {
            "alias": "Hello: world",
            "sequence": [{"delay": {"hours": 0, "minutes": 1}}, {"stop": None}],
            "variables": {},
        }
    },
    "strings": {
        "on": "on",
        "yes": "Yes",
        "y": "y",
        "null": "null",
        "tilde": "~",
        "empty": "",
        "int": "123",
        "octal": "010",
        "octal8": "08",
        "hex": "0x10",
        "float": "1.5",
        "exp": "1e3",
        "exp2": "1.e+3",
        "sexa": "1:30",
        "time": "07:30:00",
        "date": "2024-01-02",
        "ts": "2024-01-02 03:04:05",
        "merge": "<<",
        "eq": "=",
        "colon": "a: b",
        "hash": "a #b",
        "lead_hash": "#b",
        "dash": "- a",
        "lead_space": " a",
        "trail_space": "a ",
        "quote": "it's",
        "dquote": 'say "hi"',
        "star": "*a",
        "amp": "&a",
        "bang": "!a",
        "pct": "%a",
        "at": "@a",
        "backtick": "`a",
        "brace": "{a}",
        "bracket": "[a]",
        "comma": "a, b",
        "question": "? a",
        "pipe": "|a",
        "gt": ">a",
        "template": "{{ states('sensor.x') }}",
        "template2": "{% if is_state('a.b', 'on') %}yes{% endif %}",
        "unicode": "caf\u00e9 \u2603 \U0001f600",
        "nbsp": "a\u00a0b",
        "tab": "a\tb",
        "cr": "a\rb",
        "bell": "a\x07b",
        "nl": "line one\nline two\n",
        "nl_no_trail": "line one\nline two",
        "nl_blank": "one\n\ntwo\n",
        "nl_indent": "one\n  two\n",
        "nl_lead": "\none",
        "nl_trail_space": "one \ntwo",
        "nl_template": "{% set x = 1 %}\n{{ x }}\n",
        "nl_special": "a: b\n# c\n",
        "long": LONG,
        "long_quoted": "note: " + LONG,
        "long_nl": LONG + "\n" + LONG + "\n",
        "long_word": "x" * 100,
        "long_url": "https://example.com/" + "a/" * 50,
    },
    "numbers": {
        "int": 1,
        "neg": -1,
        "big": 123456789012345678901234567890,
        "float": 1.5,
        "whole": 1.0,
        "exp": 1e20,
        "small": 1e-7,
        "exp_frac": 1.5e-10,
        "big_exp": 1.7976931348623157e308,
        "neg0": -0.0,
        "tenth": 0.1,
        "third": 1 / 3,
        "t": True,
        "f": False,
        "n": None,
    },
    "keys": {"on": 1, "123": 2, "a b": 3, "": 4, "a: b": 5, "null": 6, "x" * 130: 7, "nl\nkey": 8},
    "nesting": {
        "empty_list": [],
        "empty_map": {},
        "list_of_lists": [[1, 2], [], [[3]]],
        "list_of_maps": [{"a": 1, "b": [1, {"c": None}]}, {}],
        "null_in_list": [None, "x"],
        "null_value": None,
        "null_last": None,
    },
    "top_null_string": "null",
    "top_scalar": "hello",
    "top_empty_list": [],
    "top_empty_map": {},
    "null_replace_quirk": {"a": "x: null\ny", "b": ["k: null\n"]},
}


def gen_dump():
    return [{"name": k, "data": v, "yaml": dump(v)} for k, v in DUMP.items()]


def main():
    os.environ["HAGO_SPIKE_HOME"] = "/home/spike"
    os.environ.pop("HAGO_SPIKE_UNSET", None)
    meta = {"pyyaml": yaml.__version__, "c_loader": HAS_C_LOADER}

    def write(name, payload):
        payload = {"meta": meta, "cases": payload}
        (HERE / name).write_text(
            json.dumps(payload, indent=1, ensure_ascii=False) + "\n", encoding="utf-8"
        )

    write("scalars.json", gen_scalars())
    write("docs.json", gen_docs())
    write("dump.json", gen_dump())
    tree = load_yaml(str(CONFIG / "configuration.yaml"), Secrets(CONFIG))
    write("tree.json", enc(tree))


main()
