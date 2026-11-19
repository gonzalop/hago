"""Record Python re results for internal/pyre.

python tools/golden/pyre_cases.py <out.json> writes:

  {"compile": [...], "sub": [...]}

compile: one entry per (pattern, flags): {"pattern", "flags", "error"}
("Class: message") when re.compile rejects it, else {"pattern", "flags", "cases": [...]} with, per
value, the match and search results (null or [start, end, [groups...]]),
findall and sub(r"<\\g<0>>"). Positions are code point offsets.

sub: {"pattern", "repl", "value", "count", "result"} or {..., "error"}.
"""

import json
import re
import sys

VALUES = [
    "", "abc", "ABC", "abc\n", "abc\n\n", "a\nb", "123", "١٢٣", "12ab", "ab12",
    "x y", "x\ty", "x y", "x y", "x\x1cy", "x\u0085y", "x​y",
    "héllo", "héllo", "_", "Ünï", "ⅫⅢ", "²", "a.b", "a-b", "a]b", "\x00",
    "\x08", "AAAA", "a" * 10, "aaa", "foo@bar.com", "+34 600 000 000",
    "#ff00ff", "日本", "abab", "ab ab", "baac", "xx-yy", "ſK", "ß", "😀a",
    "a‿b", "K", "Kk", "aBc", "x#y", "a\nb\nc", "ab\n", "aa\nbb",
    "Straße", "ΣΑΣ", "σας", "foo.bar", "2024-01-31", "a1b2c3", "é",
]

PATTERNS = [
    # text-pattern corpus
    "", "abc", "^abc$", "abc$", "^[a-z]+$", "[a-z]+", "\\d+", "^\\d+$", "\\D+$",
    "\\w+$", "^\\W", "^\\w+\\s\\w+$", "^x\\sy$", "^x\\Sy$", "[\\d]+$", "[^\\d]+$",
    "[\\D]+$", "[\\w.]+$", "[\\s]", "(?i)abc$", "(?i:abc)$", "(?s)a.b", "a.b",
    "(?m)^b$", "(?u)abc", "(?a)\\w+$", "(?x) a b c", "a{,2}$", "a{2,}",
    "a{1,3}$", "a{,}", "\\Aabc\\Z", "abc\\z", "^\\x41", "^\\u00e9",
    "\\u0068\\u00e9", "^\\U00000041", "^\\0", "[\\b]", "\\bab", "a\\Bb",
    "(?=a)", "(?!a)a", "(?<=a)b", "(a)\\1", "(?P<n>a)(?P=n)", "(?P<n>a)b",
    "(?<n>a)", "(?>a)", "a*+", "(?#c)a", "(a)?(?(1)b|c)", "[[:alpha:]]", "[]a]",
    "[^]a]", "a\\-b", "[a\\-b]+$", "\\.", "\\é", "\\pL", "\\N{DIGIT ONE}",
    "^[0-9a-fA-F]{6}$", "^#[0-9a-f]{6}$", "^\\+?[0-9 ]+$",
    "^[^@]+@[^@]+\\.[a-z]+$", "a|b$", "(abc$)", "a$b", "(", "[a-", "a{1001}",
    "\\q", "a**", "x{2,1}",
    # backtracking features
    "(\\w)\\1", "(?P<x>\\w)(?P=x)", "\\b\\w+\\b", "\\B\\w\\B", "\\w+(?=\\s)",
    "(?<!a)b", "(?<=\\d)\\w", "(?<=a|b)c", "(?<=ab|c)d", "(?<=a+)b",
    "(a)|b(?(1)x|y)", "(?P<q>a)?(?(q)b|c)$", "(?>a+)a", "a++b", "a?+a",
    "(?:ab)*+", "(?x) a # comment\n b", "(?x)[ ]a", "(?x)a\\ b", "(?x)a#[\nb",
    "(?i:a)A", "(?-i:a)A", "(?i)(?-i:a)A", "(?s:.)b", "(?m:^b)", "a(?m)b",
    "(?i)ß", "(?i)s", "(?i)k", "(?ai)k", "(?a)\\d", "(?a)\\s", "(?a)\\b\\w",
    # syntax corners
    "x*", "a*", "a*?", "|", "(a|)", "(a)|(b)", "(a)(b)?", "((a)|b)+",
    "\\101", "\\0101", "(a)\\10", "\\8", "[\\1]", "[\\8]", "\\x", "\\x4",
    "[\\W]", "[\\S]", "[a\\]]", "[[]", "[a-]", "[-a]", "[a-[b]]", "[\\w-z]",
    "{", "a{", "a{1", "a{1,", "a{1,2}?", "a{2}{3}", "a{,}?", "\\Z", "$", "^",
    "(?m)$", "(?m)a$", "a\\Z", ".+", "(?s).+", "\\$", "\\#", "\\ ", "\\_",
    "[\\_]", "\\:", "\\'", "\\\"", "\\/", "\\%", "\\~", "\\!", "\\,",
    "(?P<1>a)", "(?P<a-b>a)", "(?P<n>a)(?P<n>b)", "(?P=m)", "(?P<n>a)\\g<n>",
    "(a))", ")", "(?", "(?z)", "(?i", "a)", "*a", "+", "?", "a|*",
    "\\k<n>", "(?<n>a)\\k<n>", "\\G", "\\R", "\\X", "\\Q.\\E", "\\h", "\\e",
    "\\cA", "\\p{L}", "a\\Z\\n", "(?L)a", "(?au)a", "(?ia)a", "(?^)a",
    "(?i)[a-z]+", "(?i)[^a-z]+", "(?i)Σ", "[\\d-\\w]", "[\\s-z]",
    "\\w+@\\w+", "(\\w+@\\w+\\.\\w+)|(\\d{3}-\\d{3}-\\d{4})",
    "[\\u00e9]", "[\\x41-\\x43]+", "[\\U0001F600]", "\\U0001F600",
    "\\u0000", "\\uD83D", "[\\uD83D]",
    # more corners
    "(?ai)[a-z]+", "(?ai)K", "(?a)[^\\W]", "(?a:\\w)+", "(?ia)\\w+", "(?ai)\\bk",
    "(?ai)(k)\\1", "(?i)(k)\\1", "(?i)[k-m]", "(?i)[^k]", "(?i)σ+", "(?i)straße",
    "(a)(?<=\\1)", "(?P<n>a)(?(n)b|c)", "(?(1)a|b)(c)", "(?(2)a|b)(c)",
    "(?x:a b)c", "(?x)[#]a", "(?x)a#c\nb", "(?x)a{1, 2}", "(?x)a{1,2}",
    "(?-s:.)", "(?s)(?-s:.)", "(?m)(?-m:$)", "(?i)a(?-i:b)", "(?x)(?-x: )a",
    "\\N{LATIN SMALL LETTER E WITH ACUTE}", "\\N{latin small letter a}", "\\N{NOPE}",
    "\\N", "\\N{", "(?P<n", "(?P<>a)", "(?P", "(?<", "(?<=", "(?#", "(?(", "(?()a)",
    "(?(0)a)", "(?(a-b)x)", "(?(1)a|b|c)", "a\n(", "x\n[", "a\n\n)", "(?i-i:a)",
    "(?-:a)", "(?i-:a)", "(?a-a:x)", "(?ix-u:a)", "(?-a:x)", "(?x", "(?i)(?x)a b",
    "a(?i)", "(?i)(?m)^B$", "(?:(?i)a)", "a|(?i)b", "\\400", "\\377", "[\\400]",
    "[\\777]", "\\U00110000", "a{3000000000}", "a{,4294967295}", "a{4294967296}",
    "(?<!)", "(?!)", "(?=)", "a(?!)|b", "(?<=a(?=b))b", "(?<=(a))b", "(a)(?<=\\1)b",
    "(?<=\\b)a", "\\b", "\\B", "(?:)", "()", "(|a)+", "(a*)*", "(a*)+b",
    "(?:a|ab)(?:c|bcd)(d*)", "(\\d+)-(\\d+)-(\\d+)", "(?P<y>\\d{4})-(?P<m>\\d\\d)",
    "^(?:(a)|b)*$", "(a)?b", "(a)?(a)?", "((a)|(b))*", "\\s*", "\\S+", "[\\s\\S]",
    "[\\w\\W]", "[^\\w\\W]", "[^\\Wa]", "[a\\Wb]+", "[\\W\\S]", "[^\\W\\S]", "[\\D]",
    "[^\\D]",
]

FLAG_RUNS = [0, re.IGNORECASE, re.MULTILINE | re.DOTALL, re.VERBOSE]
FLAG_PATTERNS = {"abc", "[a-z]+", "\\w+$", "(a)\\1", "ß", "s", "k", "Σ", "[^a-z]+", "\\b\\w+\\b",
                 "(?a)\\w+$", "(?-i:a)A", "(?a:\\w)+", "[\\W]", "(?x) a b c"}

SUBS = [
    ("(\\w+) (\\w+)", "\\2, \\1", "John Doe"),
    ("(\\w+) (\\w+)", "\\g<2>\\g<1>", "John Doe"),
    ("(?P<a>\\w+) (?P<b>\\w+)", "\\g<b>-\\g<a>", "John Doe"),
    ("(a)|b", "[\\1]", "ab"),
    ("a", "\\n\\t\\\\", "xay"),
    ("a", "\\q", "xay"),
    ("a", "\\9", "xay"),
    ("(a)", "\\10", "xay"),
    ("a", "\\g<1>", "xay"),
    ("a", "\\g<x>", "xay"),
    ("a", "\\g<0>\\g<0>", "xay"),
    ("a", "\\g<", "xay"),
    ("a", "\\", "xay"),
    ("x*", "-", "abxd"),
    ("a*", "-", "baac"),
    ("", "-", "abc"),
    ("a", "$1", "xay"),
    ("a", "${0}", "xay"),
    ("a", "\\0", "xay"),
    ("a", "\\01", "xay"),
    ("a", "\\141", "xay"),
    ("(a)", "\\1\\0", "xay"),
    ("a", "\\x41", "xay"),
    ("a", "\\u0041", "xay"),
    ("a", "\\N{DIGIT ONE}", "xay"),
    ("a", "b", "aaaa"),
    ("\\s+", " ", "a  b\t\tc"),
]


def match_result(m):
    if m is None:
        return None
    return [m.start(), m.end(), list(m.groups())]


def run_compile(p, flags):
    try:
        rx = re.compile(p, flags)
    except (re.error, OverflowError) as e:
        return {"pattern": p, "flags": flags, "error": f"{type(e).__name__}: {e}"}
    cases = []
    for v in VALUES:
        try:
            findall = rx.findall(v)
        except re.error:
            findall = None
        cases.append({
            "value": v,
            "match": match_result(rx.match(v)),
            "search": match_result(rx.search(v)),
            "findall": [list(x) if isinstance(x, tuple) else x for x in findall],
            "sub": rx.sub(r"<\g<0>>", v),
        })
    return {"pattern": p, "flags": flags, "cases": cases}


out = {"compile": [], "sub": []}
for p in PATTERNS:
    for flags in FLAG_RUNS:
        if flags and p not in FLAG_PATTERNS:
            continue
        out["compile"].append(run_compile(p, flags))
for p, repl, value in SUBS:
    for count in (0, 1):
        entry = {"pattern": p, "repl": repl, "value": value, "count": count}
        try:
            entry["result"] = re.sub(p, repl, value, count=count)
        except (re.error, IndexError) as e:
            entry["error"] = f"{type(e).__name__}: {e}"
        out["sub"].append(entry)

with open(sys.argv[1], "w") as f:
    json.dump(out, f, indent=0, ensure_ascii=False)
    f.write("\n")
