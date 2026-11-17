"""Record unit conversion goldens: python tools/golden/platform_units.py <out.json>.

For every converter of homeassistant/util/unit_conversion.py: its ratios
and, for every pair of its units (plus an unknown unit and None), the
results of converter_factory, converter_factory_allow_none and
get_unit_ratio. Floats are recorded as repr strings so they round-trip
exactly (and inf/nan survive). Also the unit systems' conversion tables.
"""

import inspect
import json
from math import ceil, floor, log10
import sys

from homeassistant.util import unit_conversion as uc, unit_system as usys

VALUES = [0, 1, -2.5, 0.1, 123.456, 1e-7, 3e15, 7]


def converters():
    for name, cls in inspect.getmembers(uc, inspect.isclass):
        if issubclass(cls, uc.BaseUnitConverter) and cls is not uc.BaseUnitConverter:
            yield name, cls


def result(fn):
    try:
        v = fn()
    except Exception as err:  # noqa: BLE001
        return {"error": f"{type(err).__name__}: {err}"}
    return repr(v)


def record_converter(name, cls):
    units = list(cls._UNIT_CONVERSION)
    for u in sorted(cls.VALID_UNITS, key=repr):
        if u not in units:
            units.append(u)
    probe = [*units, "bogus"]
    if None not in probe:
        probe.append(None)
    pairs = []
    for f in probe:
        for t in probe:
            rec = {"from": f, "to": t}
            try:
                fn = cls.converter_factory(f, t)
            except Exception as err:  # noqa: BLE001
                rec["error"] = f"{type(err).__name__}: {err}"
                pairs.append(rec)
                continue
            vals = [v for v in VALUES if not (f == "Beaufort" and v < 0)]
            rec["values"] = [repr(v) for v in vals]
            rec["results"] = [result(lambda v=v: fn(v)) for v in vals]
            an = cls.converter_factory_allow_none(f, t)
            rec["allow_none"] = [result(lambda: an(None)), result(lambda: an(0)), result(lambda: an(2.0))]
            rec["ratio"] = result(lambda: cls.get_unit_ratio(f, t))
            rec["floored_log_ratio"] = result(lambda: cls.get_unit_floored_log_ratio(f, t))

            def shift():
                lg = log10(cls.get_unit_ratio(f, t))
                return floor(lg) if lg > 0 else ceil(lg)

            rec["precision_shift"] = result(shift)
            pairs.append(rec)
    return {
        "name": name,
        "unit_class": cls.UNIT_CLASS,
        "valid_units": sorted(cls.VALID_UNITS, key=repr),
        "ratios": [[u, repr(r)] for u, r in cls._UNIT_CONVERSION.items()],
        "inverses": sorted(cls._UNIT_INVERSES),
        "pairs": pairs,
    }


def record_system(system):
    return {
        "name": system._name,
        "as_dict": system.as_dict(),
        "conversions": sorted([[k[0], k[1], v] for k, v in system._conversions.items()]),
    }


def main():
    out = {
        "converters": [record_converter(n, c) for n, c in converters()],
        "systems": [record_system(usys.METRIC_SYSTEM), record_system(usys.US_CUSTOMARY_SYSTEM)],
    }
    errors = []
    for kw in (
        {"temperature": "K"},
        {"length": "parsec", "mass": "stone"},
        {"wind_speed": "Beaufort", "pressure": "atm", "volume": "CCF"},
    ):
        args = {
            "accumulated_precipitation": "mm", "area": "m²", "conversions": {},
            "length": "km", "mass": "g", "pressure": "Pa", "temperature": "°C",
            "volume": "L", "wind_speed": "m/s",
        } | kw
        try:
            usys.UnitSystem("x", **args)
            errors.append([kw, None])
        except ValueError as err:
            errors.append([kw, str(err)])
    out["system_errors"] = errors
    with open(sys.argv[1], "w") as f:
        json.dump(out, f, ensure_ascii=False)
        f.write("\n")


if __name__ == "__main__":
    main()
