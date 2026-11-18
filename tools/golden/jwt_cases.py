"""Record JWT goldens from the pinned Home Assistant (PyJWT + jwt_wrapper).

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/jwt_cases.py <out.json>

decode: tokens decoded with jwt_wrapper.verify_and_decode at a frozen time,
with the outcome (claims or the exception message).
sign_path: homeassistant.components.http.auth.async_sign_path with a fixed
secret, refresh token id and time.
internal/jwt and internal/httpapi tests replay them.
"""

import asyncio
from datetime import UTC, datetime, timedelta
import json
import sys
from unittest.mock import patch

sys.path.insert(0, ".")

from freezegun import freeze_time  # noqa: E402
import jwt  # noqa: E402

from homeassistant.auth import jwt_wrapper  # noqa: E402
from homeassistant.helpers.json import json_bytes  # noqa: E402

KEY = "a" * 64
NOW = datetime(2026, 11, 17, 12, 0, 0, 500000, tzinfo=UTC)
T = int(NOW.timestamp())  # 12:00:00, half a second before NOW


def enc(payload, key=KEY, alg="HS256", headers=None):
    return jwt.encode(payload, key, algorithm=alg, headers=headers)


CASES = [
    ("valid", enc({"iss": "r1", "iat": T, "exp": T + 1800}), {}),
    ("valid_issuer", enc({"iss": "r1", "iat": T, "exp": T + 1800}), {"issuer": "r1"}),
    ("wrong_issuer", enc({"iss": "r2", "iat": T, "exp": T + 1800}), {"issuer": "r1"}),
    ("missing_issuer", enc({"iat": T, "exp": T + 1800}), {"issuer": "r1"}),
    ("expired_now", enc({"iat": T - 10, "exp": T}), {}),
    ("expires_next_second", enc({"iat": T - 10, "exp": T + 1}), {}),
    ("expired_leeway", enc({"iat": T - 100, "exp": T - 5}), {"leeway": 10}),
    ("iat_future", enc({"iat": T + 1, "exp": T + 100}), {}),
    ("iat_future_leeway", enc({"iat": T + 5, "exp": T + 100}), {"leeway": 10}),
    ("iat_float", enc({"iat": T + 0.9, "exp": T + 100}), {}),
    ("iat_string", enc({"iat": str(T), "exp": T + 100}), {}),
    ("iat_bad_string", enc({"iat": "soon", "exp": T + 100}), {}),
    ("iat_null", enc({"iat": None, "exp": T + 100}), {}),
    ("missing_exp", enc({"iat": T}), {}),
    ("missing_iat", enc({"exp": T + 100}), {}),
    ("nbf_future", enc({"iat": T, "exp": T + 100, "nbf": T + 2}), {}),
    ("bad_signature", enc({"iat": T, "exp": T + 100}, key="b" * 64), {}),
    ("hs512", enc({"iat": T, "exp": T + 100}, alg="HS512"), {}),
    ("garbage", "not.a.token", {}),
    ("two_segments", "abc.def", {}),
    ("payload_list", jwt.api_jws.encode(b"[1,2]", KEY, "HS256"), {}),
]


async def sign_paths():
    from homeassistant.components.http.auth import DATA_SIGN_SECRET, async_sign_path

    class Hass:
        data = {DATA_SIGN_SECRET: KEY}

    out = []
    with patch("time.time", return_value=T):
        for path in [
            "/api/camera_proxy/camera.front",
            "/api/camera_proxy/camera.front?width=100&token=abc&height=5",
            "/media/local/a%20b.mp4?x=1&x=2",
            "/api/x?q=%C3%A9",
        ]:
            out.append(
                {
                    "path": path,
                    "signed": async_sign_path(
                        Hass(), path, timedelta(seconds=30), refresh_token_id="r1"
                    ),
                }
            )
    return out


def main(out_path):
    decode = []
    with freeze_time(NOW):
        for name, token, opts in CASES:
            case = {"name": name, "token": token, "key": KEY, **opts}
            try:
                case["claims"] = jwt_wrapper.verify_and_decode(
                    token,
                    KEY,
                    algorithms=["HS256"],
                    issuer=opts.get("issuer"),
                    leeway=opts.get("leeway", 0),
                )
            except jwt.InvalidTokenError as err:
                case["error"] = str(err)
                case["error_type"] = type(err).__name__
            decode.append(case)
    signed = asyncio.run(sign_paths())
    with open(out_path, "w", encoding="utf-8") as f:
        json.dump(
            {"now": NOW.isoformat(), "decode": decode, "sign_path": signed},
            f,
            indent=1,
        )
        f.write("\n")
    # json_bytes is what HA signs: keep it importable for the record.
    assert json_bytes({"a": 1}) == b'{"a":1}'


if __name__ == "__main__":
    main(sys.argv[1])
