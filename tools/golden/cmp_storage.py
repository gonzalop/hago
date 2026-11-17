"""Check that Home Assistant kept hago's .storage records.

    python cmp_storage.py <before .storage> <after .storage> <key>...

For each key the envelope (version, minor_version, key) must be unchanged
and no record may disappear. Records hago wrote (registry entries of
the hago_demo platform and the restored states of its entities, plus every
area, floor, label and category) must be unchanged, except for what HA's
exposed-entities setup adds on first start (options.conversation and
modified_at). Exits 1 on any violation.
"""

import json
import sys

PLATFORM = "hago_demo"
EXPOSE_ONLY = {"options", "modified_at"}


def load(d, k):
    with open(f"{d}/{k}") as f:
        return json.load(f)


def records(key, data):
    """id -> record for a store's data."""
    if key == "core.restore_state":
        return {r["state"]["entity_id"]: r for r in data}
    out = {}
    for coll, recs in data.items():
        if isinstance(recs, list):
            for r in recs:
                rid = next((r[f] for f in ("id", "floor_id", "label_id", "issue_id") if f in r), None)
                out[f"{coll}/{rid or json.dumps(r, sort_keys=True)}"] = r
        elif isinstance(recs, dict) and all(isinstance(v, list) for v in recs.values()):
            for scope, lst in recs.items():
                for r in lst:
                    out[f"{coll}/{scope}/{r['category_id']}"] = r
        else:
            out[coll] = recs
    return out


def ours(key, rec, hago_ids):
    if key in ("core.area_registry", "core.floor_registry", "core.label_registry", "core.category_registry"):
        return True
    if key == "core.entity_registry":
        return isinstance(rec, dict) and rec.get("platform") == PLATFORM
    if key == "core.restore_state":
        return rec["state"]["entity_id"] in hago_ids
    if key == "repairs.issue_registry":
        return isinstance(rec, dict) and rec.get("domain") == PLATFORM
    return False


def expose_only(x, y):
    diff = {f for f in set(x) | set(y) if x.get(f) != y.get(f)}
    if not diff <= EXPOSE_ONLY:
        return False
    xo, yo = x.get("options", {}), y.get("options", {})
    return {k: v for k, v in yo.items() if k != "conversation"} == xo


def main():
    before, after, keys = sys.argv[1], sys.argv[2], sys.argv[3:]
    hago_ids = set()
    try:
        er = load(before, "core.entity_registry")["data"]["entities"]
        hago_ids = {e["entity_id"] for e in er if e["platform"] == PLATFORM}
    except FileNotFoundError:
        pass
    ok = True
    for key in keys:
        b, a = load(before, key), load(after, key)
        env = {k: (b.get(k), a.get(k)) for k in ("version", "minor_version", "key")}
        if any(x != y for x, y in env.values()):
            print(f"FAIL {key}: envelope changed {env}")
            ok = False
            continue
        br, ar = records(key, b["data"]), records(key, a["data"])
        missing = [k for k in br if k not in ar]
        bad = [
            k
            for k in br
            if k in ar and br[k] != ar[k] and ours(key, br[k], hago_ids)
            and not (key == "core.entity_registry" and expose_only(br[k], ar[k]))
        ]
        status = "ok  " if not missing and not bad else "FAIL"
        ok &= status == "ok  "
        print(f"{status} {key}: {len(br)} records, {len(ar) - len(br) + len(missing)} added by HA, missing {missing}, hago records changed {bad}")
    sys.exit(0 if ok else 1)


if __name__ == "__main__":
    main()
