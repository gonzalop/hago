"""Start a throwaway Home Assistant, seed it, stop it, leaving .storage behind.

Usage: storage_seed.py <empty config dir>

Home Assistant runs in-process from the pinned checkout (PYTHONPATH). The HTTP
server listens on 127.0.0.1 only; helpers are created through the same
WebSocket / REST calls the frontend uses, everything else through the
registries. Nothing here needs network access.

The onboarding HTTP views are deliberately not used: the user step needs the
generated translations (absent from a source checkout) and the core_config
step starts cloud integrations (met, google_translate, radio_browser).
The in-process steps below do what those views do, minus that.
"""

import asyncio
import json
from pathlib import Path
import socket
import sys
from typing import Any

USERNAME = "owner"
PASSWORD = "hago-golden-password"
OWNER_NAME = "Golden Owner"
CLIENT_ID = "http://127.0.0.1:8123/"

CONFIGURATION_YAML = """\
# Written by hago tools/golden/storage_seed.py. No default_config: only what
# the seed needs, nothing that talks to the network.
# Location, units, time zone etc. are set through the API (as the onboarding
# UI does) so that they land in .storage/core.config.
http:
  server_host: 127.0.0.1
  server_port: {port}

api:
websocket_api:
auth:
config:
onboarding:
person:
input_boolean:
input_number:

template:
  - sensor:
      - name: Golden YAML setpoint plus one
        unique_id: golden_yaml_setpoint_plus_one
        unit_of_measurement: "°C"
        state: "{{{{ states('input_number.target_temperature') | float(0) + 1 }}}}"
  - binary_sensor:
      - name: Golden YAML guest mode
        unique_id: golden_yaml_guest_mode
        state: "{{{{ is_state('input_boolean.guest_mode', 'on') }}}}"
"""


def _free_port() -> int:
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


async def _seed(hass: Any, port: int, manifest: dict[str, Any]) -> None:  # noqa: C901
    import aiohttp  # noqa: PLC0415

    from homeassistant.auth.const import GROUP_ID_ADMIN  # noqa: PLC0415
    from homeassistant.components import onboarding, person  # noqa: PLC0415
    from homeassistant.components.onboarding.const import STEPS  # noqa: PLC0415
    from homeassistant.helpers import (  # noqa: PLC0415
        area_registry as ar,
        entity_registry as er,
        floor_registry as fr,
        label_registry as lr,
    )

    # --- onboarding: owner user, credentials, person (UserOnboardingView) ---
    provider = next(p for p in hass.auth.auth_providers if p.type == "homeassistant")
    await provider.async_initialize()
    await provider.async_add_auth(USERNAME, PASSWORD)
    user = await hass.auth.async_create_user(OWNER_NAME, group_ids=[GROUP_ID_ADMIN])
    credentials = await provider.async_get_or_create_credentials(
        {"username": USERNAME}
    )
    await hass.auth.async_link_user(user, credentials)
    await person.async_create_person(hass, OWNER_NAME, user_id=user.id)
    assert user.is_owner, "first user should be the owner"

    # --- floors, labels, areas ---
    floors = fr.async_get(hass)
    ground = floors.async_create(
        "Ground floor", level=0, icon="mdi:home-floor-0", aliases={"Downstairs"}
    )
    first = floors.async_create("First floor", level=1, icon="mdi:home-floor-1")

    labels = lr.async_get(hass)
    critical = labels.async_create(
        "Critical", color="red", icon="mdi:alert", description="Must keep working"
    )
    energy = labels.async_create("Energy", color="green", icon="mdi:flash")

    areas = ar.async_get(hass)
    # The three areas onboarding creates (English names of DEFAULT_AREAS).
    living = areas.async_create("Living Room", icon="mdi:sofa")
    kitchen = areas.async_create("Kitchen", icon="mdi:stove")
    bedroom = areas.async_create("Bedroom", icon="mdi:bed")
    areas.async_update(living.id, floor_id=ground.floor_id, labels={energy.label_id})
    areas.async_update(
        kitchen.id, floor_id=ground.floor_id, aliases={"Cooking area", "Keuken"}
    )
    areas.async_update(bedroom.id, floor_id=first.floor_id)
    office = areas.async_create(
        "Office",
        floor_id=first.floor_id,
        icon="mdi:desk",
        labels={critical.label_id, energy.label_id},
    )

    # --- mark onboarding finished (what the four step views do) ---
    data = hass.data[onboarding.DOMAIN]
    data.steps["done"] = list(STEPS)
    store = onboarding.OnboardingStorage(
        hass, onboarding.STORAGE_VERSION, onboarding.STORAGE_KEY, private=True
    )
    await store.async_save(data.steps)
    data.onboarded = True
    for listener in data.listeners:
        listener()

    # --- helpers, through the frontend's own API calls ---
    refresh = await hass.auth.async_create_refresh_token(user, CLIENT_ID)
    token = hass.auth.async_create_access_token(refresh)
    base = f"http://127.0.0.1:{port}"
    headers = {"Authorization": f"Bearer {token}"}
    created: dict[str, Any] = {}

    async with aiohttp.ClientSession() as session:
        async with session.ws_connect(f"{base}/api/websocket") as ws:
            assert (await ws.receive_json())["type"] == "auth_required"
            await ws.send_json({"type": "auth", "access_token": token})
            assert (await ws.receive_json())["type"] == "auth_ok"
            msg_id = 0

            async def call(payload: dict[str, Any]) -> Any:
                nonlocal msg_id
                msg_id += 1
                await ws.send_json({"id": msg_id, **payload})
                while True:
                    reply = await ws.receive_json()
                    if reply.get("id") == msg_id and reply["type"] == "result":
                        assert reply["success"], f"{payload}: {reply}"
                        return reply["result"]

            # What the onboarding "core config" page sends; persists core.config.
            await call(
                {
                    "type": "config/core/update",
                    "location_name": "Hago Golden",
                    "latitude": 52.3731,
                    "longitude": 4.8922,
                    "elevation": 2,
                    "radius": 150,
                    "unit_system": "metric",
                    "time_zone": "Europe/Amsterdam",
                    "country": "NL",
                    "currency": "EUR",
                    "language": "en",
                }
            )

            for payload in (
                {
                    "type": "input_boolean/create",
                    "name": "Guest mode",
                    "icon": "mdi:account-multiple",
                },
                {"type": "input_boolean/create", "name": "Vacation"},
                {
                    "type": "input_number/create",
                    "name": "Target temperature",
                    "min": 5,
                    "max": 30,
                    "step": 0.5,
                    "initial": 20.5,
                    "mode": "slider",
                    "unit_of_measurement": "°C",
                    "icon": "mdi:thermometer",
                },
                {
                    "type": "input_number/create",
                    "name": "Brightness limit",
                    "min": 0,
                    "max": 255,
                    "step": 1,
                    "mode": "box",
                },
            ):
                result = await call(payload)
                created.setdefault(payload["type"], []).append(result)

        # Template helpers through the config flow (menu -> platform form).
        for platform, form in (
            (
                "sensor",
                {
                    "name": "Golden setpoint doubled",
                    "state": "{{ states('input_number.target_temperature') "
                    "| float(0) * 2 }}",
                    "unit_of_measurement": "°C",
                    "device_class": "temperature",
                    "state_class": "measurement",
                },
            ),
            (
                "binary_sensor",
                {
                    "name": "Golden anyone away",
                    "state": "{{ is_state('input_boolean.vacation', 'on') }}",
                },
            ),
        ):
            flow_url = f"{base}/api/config/config_entries/flow"
            async with session.post(
                flow_url, headers=headers, json={"handler": "template"}
            ) as resp:
                step = await resp.json()
                assert resp.status == 200, step
            async with session.post(
                f"{flow_url}/{step['flow_id']}",
                headers=headers,
                json={"next_step_id": platform},
            ) as resp:
                step = await resp.json()
                assert resp.status == 200, step
            async with session.post(
                f"{flow_url}/{step['flow_id']}", headers=headers, json=form
            ) as resp:
                step = await resp.json()
                assert resp.status == 200, step
                assert step["type"] == "create_entry", step
            created.setdefault("template_config_entries", []).append(
                {"platform": platform, "title": step["title"]}
            )

    await hass.async_block_till_done()

    # --- put entities in areas / label them, as a user would in the UI ---
    entities = er.async_get(hass)
    for entity_id, changes in (
        ("input_boolean.guest_mode", {"area_id": living.id}),
        (
            "input_number.target_temperature",
            {"area_id": office.id, "labels": {energy.label_id}},
        ),
        ("sensor.golden_setpoint_doubled", {"area_id": office.id}),
        ("binary_sensor.golden_yaml_guest_mode", {"area_id": kitchen.id}),
    ):
        if entities.async_get(entity_id) is None:
            manifest.setdefault("missing_entities", []).append(entity_id)
            continue
        entities.async_update_entity(entity_id, **changes)

    await hass.async_block_till_done()
    manifest.update(
        {
            "owner": {"name": OWNER_NAME, "username": USERNAME, "password": PASSWORD},
            "floors": [ground.floor_id, first.floor_id],
            "labels": [critical.label_id, energy.label_id],
            "areas": [living.id, kitchen.id, bedroom.id, office.id],
            "created": created,
            "states": sorted(
                (s.entity_id, s.state) for s in hass.states.async_all()
            ),
            "components": sorted(hass.config.components),
        }
    )


async def _main(config_dir: Path, port: int, manifest: dict[str, Any]) -> int:
    from homeassistant import bootstrap  # noqa: PLC0415
    from homeassistant.const import __version__  # noqa: PLC0415
    from homeassistant.runner import RuntimeConfig  # noqa: PLC0415

    hass = await bootstrap.async_setup_hass(
        RuntimeConfig(config_dir=str(config_dir), skip_pip=True)
    )
    if hass is None:
        print("Home Assistant failed to set up", file=sys.stderr)
        return 1
    manifest["ha_version"] = __version__
    exit_code = 0
    await hass.async_start()
    try:
        await _seed(hass, port, manifest)
    except Exception:
        import traceback  # noqa: PLC0415

        traceback.print_exc()
        exit_code = 1
    finally:
        # A clean stop runs the final-write stage, flushing every delayed
        # Store save to .storage.
        await hass.async_stop()
    return exit_code


def main() -> int:
    """Run the seeder on Home Assistant's own event loop."""
    from homeassistant import runner  # noqa: PLC0415

    config_dir = Path(sys.argv[1]).resolve()
    config_dir.mkdir(parents=True, exist_ok=True)
    port = _free_port()
    (config_dir / "configuration.yaml").write_text(
        CONFIGURATION_YAML.format(port=port), encoding="utf-8"
    )
    manifest: dict[str, Any] = {}
    loop = runner.create_event_loop()
    asyncio.set_event_loop(loop)
    try:
        exit_code = loop.run_until_complete(_main(config_dir, port, manifest))
    finally:
        loop.run_until_complete(loop.shutdown_asyncgens())
        loop.run_until_complete(loop.shutdown_default_executor())
        asyncio.set_event_loop(None)
        loop.close()
    # The port is random per run; keep the copied file stable.
    (config_dir / "configuration.yaml").write_text(
        CONFIGURATION_YAML.format(port=8123), encoding="utf-8"
    )
    (config_dir / "seed-manifest.json").write_text(
        json.dumps(manifest, indent=1, ensure_ascii=False) + "\n", encoding="utf-8"
    )
    return exit_code


if __name__ == "__main__":
    sys.exit(main())
