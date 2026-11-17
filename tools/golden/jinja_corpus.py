"""Render testdata/jinja/corpus.jsonl with plain Jinja2, configured as Home
Assistant configures it (ImmutableSandboxedEnvironment, loopcontrols, do),
and write testdata/jinja/expected.jsonl for the Go replay test.

Each input line is {"t": template, "v": {vars}}. JSON numbers with a
fraction or exponent are floats, others ints (json module semantics).

Usage: python3 -I tools/golden/jinja_corpus.py [repo root]
"""

import json
import sys
from pathlib import Path

import jinja2
from jinja2.sandbox import ImmutableSandboxedEnvironment


def main() -> None:
    root = Path(sys.argv[1] if len(sys.argv) > 1 else ".")
    src = root / "testdata/jinja/corpus.jsonl"
    dst = root / "testdata/jinja/expected.jsonl"
    env = ImmutableSandboxedEnvironment(extensions=["jinja2.ext.loopcontrols", "jinja2.ext.do"])
    env.loader = jinja2.DictLoader(
        {
            "macros.jinja": "{% macro hi(n) %}hi {{ n }}{% endmacro %}{% set answer = 42 %}{% set _private = 1 %}",
            "part.jinja": "[{{ x | default('nox') }}]",
        }
    )
    out = []
    for lineno, line in enumerate(src.read_text().splitlines(), 1):
        if not line.strip() or line.startswith("//"):
            continue
        case = json.loads(line)
        rec = {"line": lineno, "t": case["t"]}
        try:
            rec["out"] = env.from_string(case["t"]).render(**case.get("v", {}))
        except Exception as err:  # noqa: BLE001
            rec["err"] = type(err).__name__
            rec["msg"] = str(err)
        out.append(json.dumps(rec, ensure_ascii=False, sort_keys=True))
    dst.write_text("\n".join(out) + "\n")
    print(f"jinja2 {jinja2.__version__}: {len(out)} cases -> {dst}")


if __name__ == "__main__":
    main()
