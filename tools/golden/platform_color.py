"""Record homeassistant.util.color goldens: python tools/golden/platform_color.py <out.json>.

Each case is {"fn", "args", "result"} or {"fn", "args", "error"}. Floats are
written as {"f": repr(x)} so that int/float and every bit survive the trip;
GamutType arguments are lists of three [x, y] points.
"""

import itertools
import json
import sys

sys.path.insert(0, ".")

from homeassistant.util import color as c  # noqa: E402
from homeassistant.util import scaling  # noqa: E402

HUE_GAMUT = c.GamutType(c.XYPoint(0.704, 0.296), c.XYPoint(0.2151, 0.7106), c.XYPoint(0.138, 0.08))
WIDE_GAMUT = c.GamutType(c.XYPoint(0.675, 0.322), c.XYPoint(0.409, 0.518), c.XYPoint(0.167, 0.04))
BAD_GAMUT = c.GamutType(c.XYPoint(0.1, 0.1), c.XYPoint(0.2, 0.2), c.XYPoint(0.3, 0.3))
OUT_GAMUT = c.GamutType(c.XYPoint(1.2, 0.1), c.XYPoint(0.2, 0.7), c.XYPoint(0.1, -0.1))
GAMUTS = [HUE_GAMUT, WIDE_GAMUT]


def enc(v):
    if isinstance(v, bool) or v is None or isinstance(v, (int, str)):
        return v
    if isinstance(v, float):
        return {"f": repr(v)}
    if isinstance(v, c.GamutType):
        return {"gamut": [[enc(p.x), enc(p.y)] for p in (v.red, v.green, v.blue)]}
    if isinstance(v, c.XYPoint):
        return {"point": [enc(v.x), enc(v.y)]}
    if isinstance(v, (list, tuple)):
        return [enc(x) for x in v]
    raise TypeError(type(v))


CASES = []


def case(fn, *args):
    f = getattr(c, fn, None) or getattr(scaling, fn)
    try:
        rec = {"fn": fn, "args": enc(list(args)), "result": enc(f(*args))}
    except Exception as err:  # noqa: BLE001
        rec = {"fn": fn, "args": enc(list(args)), "error": f"{type(err).__name__}: {err}"}
    CASES.append(rec)


def frange(lo, hi, step):
    out = []
    x = lo
    while x <= hi + 1e-9:
        out.append(round(x, 6))
        x += step
    return out


BYTES = [0, 1, 2, 3, 10, 17, 50, 64, 100, 127, 128, 150, 200, 254, 255]
BYTES_SMALL = [0, 1, 64, 128, 200, 255]
XY = frange(0.0, 1.0, 0.05) + [0.0001, 0.1858, 0.3127, 0.329, 0.332, 0.5119, 0.4147, 0.9999]
KELVIN = [0, 1, 500, 999, 1000, 1001, 1500, 1900, 2000, 2202, 2500, 2700, 3000, 3500, 4000,
          4500, 5000, 5500, 6000, 6500, 6535, 6600, 6601, 7000, 8000, 10000, 15000,
          25000, 39999, 40000, 40001, 100000]
KELVIN_F = [1234.5, 6599.99, 6600.01, 1900.5, 2000.25]
HUES = [0, 0.5, 1, 30, 59.999, 60, 90, 119.5, 120, 180, 240, 300, 330, 359.9, 360, 400, -30, 720.5]
SATS = [0, 0.1, 1, 25, 50, 75, 99.9, 100]
RANGES = [(2000, 6535), (2700, 6500), (1000, 40000), (2000, 2000), (153, 500), (6535, 2000)]

# Colour names.
for name in list(c.COLORS) + ["Dark Sea Green", "DARKSEAGREEN", "dark seagreen", "nope", "", " red ", "ReD"]:
    case("color_name_to_rgb", name)

# RGB -> xy / brightness, with and without gamut.
for r, g, b in itertools.product(BYTES, BYTES_SMALL, BYTES_SMALL):
    case("color_RGB_to_xy", r, g, b)
    case("color_RGB_to_xy_brightness", r, g, b)
for r, g, b in itertools.product(BYTES_SMALL, repeat=3):
    for gamut in GAMUTS:
        case("color_RGB_to_xy", r, g, b, gamut)
        case("color_RGB_to_xy_brightness", r, g, b, gamut)

# xy -> RGB.
for x, y in itertools.product(XY, XY):
    case("color_xy_to_RGB", x, y)
    case("color_xy_to_hs", x, y)
for x, y in itertools.product(frange(0.0, 1.0, 0.1), frange(0.0, 1.0, 0.1)):
    for gamut in GAMUTS:
        case("color_xy_to_RGB", x, y, gamut)
        case("color_xy_to_hs", x, y, gamut)
    for bri in (0, 1, 50, 128, 255, 300):
        case("color_xy_brightness_to_RGB", x, y, bri)
for x, y in [(-0.1, 0.3), (0.3, -0.1), (1.5, 0.5), (0.3, 1e-12), (0.0, 0.0), (1.0, 0.0), (0.7, 1e-300)]:
    case("color_xy_to_RGB", x, y)
    case("color_xy_to_hs", x, y)
    case("color_xy_brightness_to_RGB", x, y, 128)
    for gamut in GAMUTS:
        case("color_xy_to_RGB", x, y, gamut)

# hsb / hsv / hs.
for h, s in itertools.product(HUES, SATS):
    case("color_hs_to_RGB", h, s)
    case("color_hs_to_xy", h, s)
    case("color_hs_to_xy", h, s, HUE_GAMUT)
    for v in (0, 0.5, 1):
        case("color_hsb_to_RGB", h, s / 100, v)
    for v in (0, 33.3, 100):
        case("color_hsv_to_RGB", h, s, v)
for r, g, b in itertools.product(BYTES, BYTES_SMALL, BYTES_SMALL):
    case("color_RGB_to_hsv", r, g, b)
    case("color_RGB_to_hs", r, g, b)
for args in [(0.5, 254.5, 3.25), (255.0, 0.0, 127.5), (300, 0, 0), (-5, 10, 20), (1e-9, 0, 0)]:
    case("color_RGB_to_hsv", *args)
    case("color_RGB_to_hs", *args)

# RGBW / RGBWW.
for r, g, b in itertools.product(BYTES, BYTES_SMALL, BYTES_SMALL):
    case("color_rgb_to_rgbw", r, g, b)
    for lo, hi in RANGES[:3]:
        case("color_rgb_to_rgbww", r, g, b, lo, hi)
for r, g, b, w in itertools.product(BYTES_SMALL, repeat=4):
    case("color_rgbw_to_rgb", r, g, b, w)
for r, g, b, cw, ww in itertools.product([0, 64, 255], [0, 128], [0, 255], [0, 1, 128, 255], [0, 1, 128, 255]):
    for lo, hi in RANGES:
        case("color_rgbww_to_rgb", r, g, b, cw, ww, lo, hi)
for lo, hi in RANGES:
    case("color_rgb_to_rgbww", 255, 255, 255, lo, hi)
    case("color_rgb_to_rgbww", 10, 200, 30, lo, hi)
case("match_max_scale", (255, 0, 0), (0.0, 0.0, 0.0))
case("match_max_scale", (10, 20, 30), (1.5, 2.5, 0.5))
case("match_max_scale", (0, 0, 0), (1.5, 2.5, 0.5))
case("match_max_scale", (255, 128), (100.25, 50.5, 3.0, 0.0))

# Hex.
for rgb in [(0, 0, 0), (255, 255, 255), (1, 2, 3), (171, 205, 239)]:
    case("color_rgb_to_hex", *rgb)
for s in ["000000", "ffffff", "abcdef", "ABCDEF", "fff", "123456789", "a1b2c3"]:
    case("rgb_hex_to_rgb_list", s)

# Colour temperature.
for k in KELVIN + KELVIN_F:
    case("color_temperature_to_rgb", k)
    case("color_temperature_to_hs", k)
    if k:
        case("color_temperature_kelvin_to_mired", k)
        case("color_temperature_mired_to_kelvin", k)
case("color_temperature_mired_to_kelvin", 0)
case("color_temperature_kelvin_to_mired", 0)
case("color_temperature_mired_to_kelvin", 153.5)
case("color_temperature_kelvin_to_mired", 2702.7)
for k in KELVIN[1:]:
    for bri in (0, 1, 128, 255):
        for lo, hi in RANGES:
            case("color_temperature_to_rgbww", k, bri, lo, hi)
for cw, ww in itertools.product([0, 1, 64, 128, 200, 255], repeat=2):
    for lo, hi in RANGES:
        case("rgbww_to_color_temperature", (0, 0, 0, cw, ww), lo, hi)
        case("_white_levels_to_color_temperature", cw, ww, lo, hi)
for x, y in itertools.product(XY, XY):
    case("color_xy_to_temperature", x, y)

# Gamut helpers.
POINTS = [c.XYPoint(x, y) for x, y in [(0, 0), (0.3, 0.3), (0.7, 0.3), (0.1, 0.9), (0.5, 0.5), (-0.2, 0.4)]]
for p1, p2 in itertools.product(POINTS, repeat=2):
    case("cross_product", p1, p2)
    case("get_distance_between_two_points", p1, p2)
for a, b, p in itertools.product(POINTS[:4], POINTS[:4], POINTS):
    case("get_closest_point_to_line", a, b, p)
for x, y in itertools.product(frange(-0.2, 1.2, 0.1), frange(-0.2, 1.2, 0.1)):
    for gamut in GAMUTS:
        case("check_point_in_lamps_reach", (x, y), gamut)
        case("get_closest_point_to_point", (x, y), gamut)
for gamut in GAMUTS + [BAD_GAMUT, OUT_GAMUT]:
    case("check_valid_gamut", gamut)

# Brightness / scaling.
for rng in [(1, 100), (1, 255), (0, 100), (3, 50), (1, 3), (0.5, 99.5)]:
    for v in [0, 1, 2, 3, 10, 50, 100, 127, 128, 254, 255, 256, 300, 49.8039, -5]:
        case("brightness_to_value", rng, v)
        case("value_to_brightness", rng, v)
        case("scale_to_ranged_value", (1, 255), rng, v)
        case("scale_ranged_value_to_int_range", (1, 255), rng, v)
        case("scale_ranged_value_to_int_range", rng, (1, 255), v)
    case("states_in_range", rng)
    case("int_states_in_range", rng)

if __name__ == "__main__":
    with open(sys.argv[1], "w") as f:
        f.write("[\n")
        f.write(",\n".join(json.dumps(rec, allow_nan=False) for rec in CASES))
        f.write("\n]\n")
