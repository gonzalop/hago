"""Record Python re.match results for text patterns.

python tools/golden/platform_text_regex.py <out.json>: a list of
{"pattern", "value", "match"} where match is true/false, or null when
re.compile rejects the pattern. hago translates these to RE2 (or rejects
them explicitly; the Go test lists those).
"""

import json
import re
import sys

VALUES = [
    "", "abc", "ABC", "abc\n", "abc\n\n", "a\nb", "123", "١٢٣", "12ab", "ab12",
    "x y", "x\ty", "x y", "x y", "x\x1cy", "x\u0085y", "x​y", "héllo", "_", "Ünï",
    "ⅫⅢ", "²", "a.b", "a-b", "a]b", "\x00", "\x08", "AAAA", "a" * 10,
    "aaa", "foo@bar.com", "+34 600 000 000", "#ff00ff", "日本",
]

PATTERNS = [
    "", "abc", "^abc$", "abc$", "^[a-z]+$", "[a-z]+", "\\d+", "^\\d+$", "\\D+$",
    "\\w+$", "^\\W", "^\\w+\\s\\w+$", "^x\\sy$", "^x\\Sy$", "[\\d]+$", "[^\\d]+$",
    "[\\D]+$", "[\\w.]+$", "[\\s]", "(?i)abc$", "(?i:abc)$", "(?s)a.b", "a.b", "(?m)^b$",
    "(?u)abc", "(?a)\\w+$", "(?x) a b c", "a{,2}$", "a{2,}", "a{1,3}$", "a{,}",
    "\\Aabc\\Z", "abc\\z", "^\\x41", "^\\u00e9", "\\u0068\\u00e9", "^\\U00000041",
    "^\\0", "[\\b]", "\\bab", "a\\Bb", "(?=a)", "(?!a)a", "(?<=a)b", "(a)\\1",
    "(?P<n>a)(?P=n)", "(?P<n>a)b", "(?<n>a)", "(?>a)", "a*+", "(?#c)a", "(a)?(?(1)b|c)",
    "[[:alpha:]]", "[]a]", "[^]a]", "a\\-b", "[a\\-b]+$", "\\.", "\\é", "\\pL", "\\N{DIGIT ONE}",
    "^[0-9a-fA-F]{6}$", "^#[0-9a-f]{6}$", "^\\+?[0-9 ]+$", "^[^@]+@[^@]+\\.[a-z]+$",
    "a|b$", "(abc$)", "a$b", "(", "[a-", "a{1001}", "\\q", "a**", "x{2,1}",
]

out = []
for p in PATTERNS:
    try:
        rx = re.compile(p)
    except re.error:
        out.append({"pattern": p, "value": None, "match": None})
        continue
    for v in VALUES:
        out.append({"pattern": p, "value": v, "match": rx.match(v) is not None})

with open(sys.argv[1], "w") as f:
    json.dump(out, f, indent=0, ensure_ascii=False)
    f.write("\n")
