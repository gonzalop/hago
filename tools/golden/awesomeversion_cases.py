"""Record AwesomeVersion results for internal/awesomeversion.

python tools/golden/awesomeversion_cases.py <out.json> writes:

  {"version": "<awesomeversion version>", "versions": [...], "compare": [...]}

versions: one entry per input: str, repr, string, strategy, prefix, modifier,
modifier_type, sections, section (0-3), major/minor/patch (str or null),
alpha, beta, dev, release_candidate, valid, simple.

compare: {"a", "b", "eq", "lt", "gt", "le", "ge"}; each result is a bool
or "Class: message" when the comparison raises.
"""

import json
import sys

import awesomeversion
from awesomeversion import AwesomeVersion

VERSIONS = [
    "", " ", "1", "10", "0", "007", "1.0", "1.0.0", "1.0.0.", "1.2", "1.2.3",
    "1.2.3.4", "1.2.3.4.5", "v1.2.3", "V1.2.3", "v.1.2", "V.1.2", "v1", "v",
    "1.2.3-alpha", "1.2.3-alpha.1", "1.2.3-alpha1", "1.2.3-beta", "1.2.3-beta.2",
    "1.2.3-beta10", "1.2.3-rc", "1.2.3-rc.1", "1.2.3-rc1", "1.2.3-rc10",
    "1.2.3-dev", "1.2.3-dev0", "1.2.3-dev.1", "1.2.3-0", "1.2.3-1", "1.2.3+build",
    "1.2.3-alpha+build.5", "1.2.3-beta-1", "1.2.3-beta-2", "1.2.3-beta1-rc2",
    "1.2.3-x.7.z.92", "1.2.3-foo", "1.2.3-bar", "1.2.3-alpha.beta",
    "1.0.0-0.3.7", "01.2.3", "1.02.3",
    "2021.1.0", "2021.1", "2021.12.1", "2099.9.9", "2099.9.10", "2021.1.0b1",
    "2021.1.0b2", "2021.1.0rc1", "2021.1.0rc0", "2021.1.0dev1", "2021.1.0.dev20210101",
    "2021.1.0a1", "2021.1.0.beta3", "21.1", "21.1.1", "2021.13.1", "2023.12.0b0",
    "1.0a1", "1.0b2", "1.0rc1", "1.0.dev1", "1.0.post1", "1.0.0.post1",
    "1!1.0", "1.0+local", "1.0a1.dev1", "0.1.0.dev0", "1.0.0a1",
    "latest", "dev", "stable", "beta", "Latest",
    "0x1A", "0xff", "0x", "0xg1", "0X1A",
    "abc", "1.2.a", "1..2", "1.2.3.beta", "1.2.3.b1", "1.2.3b1", "1.2.3a", "1.2.3.rc1",
    "1.2.3.4b1", "1.2.3.1a", "1.0.0-beta.11", "1.0.0-rc.1+build.1", "None",
    "1.5", "3.14", "2.0.0", "2", "1.0.0-alpha.1.2", "12.04.5", "٣", "１.２",
    "1.2-3", "1_0", "1.0-", "1.0.0-", "1.0.0-a.b.c.d", "1.0.0-a-b-c",
]

COMPARE = [
    "1", "2", "10", "1.0", "1.0.0", "1.1", "1.2.3", "1.2.4", "1.10.0", "v1.2.3",
    "1.2.3-alpha", "1.2.3-alpha.1", "1.2.3-alpha.2", "1.2.3-beta", "1.2.3-beta.2",
    "1.2.3-beta10", "1.2.3-rc1", "1.2.3-rc10", "1.2.3-dev", "1.2.3-foo",
    "1.2.3-bar", "1.2.3-beta-1", "1.2.3-beta-2", "1.2.3-beta1-rc2",
    "2021.1.0", "2021.1.0b1", "2021.1.0b2", "2021.1.0rc1", "2021.1.0dev1",
    "2021.12.1", "2099.9.9", "2099.9.10", "1.0a1", "1.0b2", "1.0rc1", "1.0.dev1",
    "1.0.post1", "latest", "dev", "stable", "beta", "0x1A", "0xff", "abc", "",
    "None", "1.2.3.b1", "1.2.3b1", "1.2.3.4", "1.2.3-0", "1.2.3-1",
]


def err(e: Exception) -> str:
    return f"{type(e).__name__}: {e}"


def attr(v: AwesomeVersion, name: str):
    try:
        x = getattr(v, name)
    except Exception as e:  # noqa: BLE001
        return {"error": err(e)}
    if isinstance(x, AwesomeVersion):
        return str(x)
    if hasattr(x, "value"):  # strategy enum
        return x.value
    return x


def version(s: str) -> dict:
    v = AwesomeVersion(s)
    out = {"in": s, "str": str(v), "raw": str.__str__(v), "repr": repr(v)}
    for name in (
        "string", "strategy", "prefix", "modifier", "modifier_type", "sections",
        "major", "minor", "patch", "alpha", "beta", "dev", "release_candidate",
        "valid", "simple",
    ):
        out[name] = attr(v, name)
    out["section"] = [v.section(i) for i in range(4)]
    return out


def op(fn):
    try:
        return fn()
    except Exception as e:  # noqa: BLE001
        return err(e)


def main() -> None:
    compare = []
    for a in COMPARE:
        for b in COMPARE:
            va = AwesomeVersion(a)
            compare.append({
                "a": a, "b": b,
                "eq": op(lambda: va == b),
                "lt": op(lambda: va < b),
                "gt": op(lambda: va > b),
                "le": op(lambda: va <= b),
                "ge": op(lambda: va >= b),
            })
    data = {
        "version": awesomeversion.__dict__.get("__version__") or "25.8.0",
        "versions": [version(s) for s in VERSIONS],
        "compare": compare,
    }
    with open(sys.argv[1], "w", encoding="utf-8") as f:
        json.dump(data, f, ensure_ascii=False, indent=0)
        f.write("\n")


if __name__ == "__main__":
    main()
