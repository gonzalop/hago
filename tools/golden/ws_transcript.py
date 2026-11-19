"""Record a websocket API transcript from a real Home Assistant.

Usage (from the core checkout, see run.sh common_env):
    python tools/golden/ws_transcript.py <out.json> <pinned config dir> <work dir>

A throwaway instance starts on a copy of the pinned config dir. Access
tokens come from the /auth login flow over HTTP; then each SCENARIO opens a
websocket on /api/websocket and runs its steps. After every step a ping
with a higher id acts as a barrier: everything the server sent before the
pong is the step's output. Frames are normalized (see normalize) so that
ids, tokens and times that differ between runs compare equal; hago's
internal/wsapi transcript test replays the same scenarios and applies the
same normalization.
"""

import asyncio
import json
import os
from pathlib import Path
import re
import shutil
import socket
import sys
from typing import Any

C = "http://127.0.0.1:8123/"
TRANSLATED = ["homeassistant", "input_select", "lovelace", "timer"]
OWNER = ("owner", "hago-golden-password")

CONFIGURATION_YAML = """\
homeassistant:
  auth_mfa_modules: []
  packages:
    pk:
      group:
        pkg_g:
          name: Package group
          entities: input_boolean.ga
http:
  server_host: 127.0.0.1
  server_port: {port}
auth:
config:
frontend:
  themes:
    golden:
      primary-color: '#123456'
lovelace:
  dashboards:
    yaml-dash:
      mode: yaml
      title: YAML dash
      icon: mdi:file
      filename: yaml-dash.yaml
      show_in_sidebar: false
websocket_api:
input_boolean:
input_button:
input_number:
input_text:
input_select:
input_datetime:
counter:
tag:
timer:
schedule:
group:
  yaml_g:
    name: YAML group
    entities: input_boolean.ga, cover.x
  Kitchen Stuff: input_boolean.gb
  plain:
template:
  - sensor:
      - name: WS template
        state: "{{{{ states('input_boolean.tpl') }}}}"
        icon: "{{{{ 'mdi:check' if is_state('input_boolean.tpl', 'on') else 'mdi:close' }}}}"
"""

STORAGE_KEYS = ["auth", "auth_provider.homeassistant", "core.config", "http.auth", "onboarding"]

_ids = iter(range(100, 100_000_000, 100))


def nid() -> int:
    return next(_ids)


def cmd(type_: str, **fields: Any) -> dict[str, Any]:
    """A step sending one command with the next id."""
    return {"send": json.dumps({"id": nid(), "type": type_, **fields})}


def raw(text: str) -> dict[str, Any]:
    """A step sending text as is (it may use {id} for the next id)."""
    return {"send": text.replace("{id}", str(nid()))}


def main_part1() -> list[dict[str, Any]]:
    s: list[dict[str, Any]] = [
        cmd("ping"),
        raw('{"id":{id},"type":"ping","x":1}'),
    ]
    last = nid()
    s += [
        {"send": json.dumps({"id": last, "type": "ping"})},
        {"send": json.dumps({"id": last, "type": "ping"})},  # id reuse
        raw('{"type":"ping"}'),
        raw('{"id":"x","type":"ping"}'),
        raw('{"id":0,"type":"ping"}'),
        raw('{"id":-5,"type":"ping","password":"secret"}'),
        raw("5"),
        raw('{"id":{id},"type":5}'),
        raw('{"id":1.5e3,"type":"ping"}'),
        raw('{"id":true,"type":"ping"}'),
        cmd("hago/does_not_exist"),
    ]
    a, b = nid(), nid()
    s += [
        {"send": json.dumps([{"id": a, "type": "ping"}, {"id": b, "type": "ping"}])},
        cmd("get_config"),
        cmd("get_states"),
    ]
    ents, events = nid(), nid()
    s += [
        {"send": json.dumps({"id": ents, "type": "subscribe_entities"})},
        {"send": json.dumps({"id": events, "type": "subscribe_events", "event_type": "state_changed"})},
        {"set_state": ["light.kitchen", "on", {"brightness": 100, "friendly_name": "Kitchen"}]},
        {"set_state": ["light.kitchen", "on", {"brightness": 50, "friendly_name": "Kitchen"}]},
        {"set_state": ["light.kitchen", "off", {"friendly_name": "Kitchen"}]},
        cmd("get_states"),
        cmd("subscribe_entities", entity_ids=["light.kitchen"]),
        cmd("subscribe_entities", entity_ids="light.kitchen, light.nope"),
        cmd("subscribe_entities", include={"domains": ["switch"]}),
        cmd("subscribe_entities", exclude={"entity_globs": ["light.*"]}),
        cmd("subscribe_entities", entity_ids=["bad id"]),
        cmd("subscribe_entities", include={"domains": "switch", "x": 1}),
        {"set_state": ["switch.fan", "on", {}]},
        {"remove_state": "switch.fan"},
        cmd("unsubscribe_events", subscription=events),
        cmd("unsubscribe_events", subscription=events),
        cmd("unsubscribe_events", subscription="x"),
        {"set_state": ["light.kitchen", "on", {"friendly_name": "Kitchen"}]},
    ]
    custom = nid()
    s += [
        {"send": json.dumps({"id": custom, "type": "subscribe_events", "event_type": "hago_test"})},
        cmd("fire_event", event_type="hago_test", event_data={"a": 1, "b": [1, 2]}),
        cmd("fire_event", event_type="hago_test"),
        cmd("fire_event"),
        cmd("fire_event", event_type="hago_test", event_data=[1]),
        cmd("fire_event", event_type="x" * 65),
        cmd("subscribe_events", event_type=5),
        cmd("subscribe_events", event_type="state_reported"),
        cmd("call_service", domain="nope", service="nope"),
        cmd("call_service", domain="Nope", service="nope"),
        cmd("call_service", domain="nope"),
        cmd("call_service", domain="nope", service="nope", target={"entity_id": "bad"}),
        cmd("call_service", domain="nope", service="nope", target={"device_id": 5}),
        cmd("call_service", domain="nope", service="nope", return_response="yes"),
        cmd("call_service", domain="nope", service="nope", service_data=[]),
        cmd("slugify", text="Hello Wörld! Ünïcode"),
        cmd("slugify", text=5),
        cmd("extract_from_target", target={"entity_id": ["light.kitchen"], "device_id": ["nodev"],
                                            "area_id": "noarea", "floor_id": ["nofloor"], "label_id": ["nolabel"]}),
        cmd("extract_from_target", target={"entity_id": "light.kitchen", "exclude": {"entity_id": "light.x"}}),
        cmd("extract_from_target", target={"entity_id": "Light.Kitchen"}),
        cmd("extract_from_target"),
        cmd("manifest/get", integration="homeassistant"),
        cmd("manifest/get", integration="hago_no_such_integration"),
        cmd("manifest/list", integrations=["homeassistant"]),
        cmd("manifest/list", integrations=["hago_no_such_integration"]),
        cmd("integration/wait", domain="http"),
        cmd("integration/wait", domain="hago_no_such_integration"),
        cmd("subscribe_bootstrap_integrations"),
        cmd("subscribe_system_state"),
        cmd("dismiss_system_state"),
        cmd("supported_features", features={"coalesce_messages": "x"}),
        cmd("supported_features"),
        cmd("auth/current_user"),
        cmd("auth/refresh_tokens"),
        cmd("auth/sign_path", path="/api/states?x=1"),
        cmd("auth/sign_path", path="/api/states", expires=60),
        cmd("auth/sign_path"),
        dict(cmd("auth/long_lived_access_token", lifespan=10, client_name="hago"), capture={"result": "llat"}),
        cmd("auth/long_lived_access_token", lifespan=10, client_name="hago"),
        cmd("auth/long_lived_access_token", lifespan="x", client_name="hago2"),
        cmd("auth/refresh_tokens"),
        cmd("auth/refresh_token_set_expiry", refresh_token_id="nope", enable_expiry=True),
        cmd("auth/delete_refresh_token", refresh_token_id="nope"),
        cmd("auth/delete_all_refresh_tokens", token_type="long_lived_access_token", delete_current_token=False),
        cmd("auth/refresh_tokens"),
        cmd("config/auth/list"),
        dict(cmd("config/auth/create", name="Kid", group_ids=["system-users"]), capture={"result.user.id": "kid"}),
        cmd("config/auth/create", name="Bad", group_ids=["nope"]),
        cmd("config/auth/create"),
        raw('{"id":{id},"type":"config/auth/update","user_id":"{kid}","name":"Kiddo","local_only":true}'),
        cmd("config/auth/update", user_id="nope", name="x"),
        cmd("config/auth/update", user_id="{owner_id}", is_active=False),
        raw('{"id":{id},"type":"config/auth_provider/homeassistant/create","user_id":"{kid}","username":"kid","password":"kidpw"}'),
        raw('{"id":{id},"type":"config/auth_provider/homeassistant/create","user_id":"{kid}","username":"kid2","password":"kidpw"}'),
        cmd("config/auth_provider/homeassistant/create", user_id="nope", username="x", password="y"),
        cmd("config/auth_provider/homeassistant/change_password", current_password="wrong", new_password="x"),
        cmd("config/auth_provider/homeassistant/admin_change_password", user_id="nope", password="x"),
        cmd("config/auth_provider/homeassistant/admin_change_username", user_id="nope", username="x"),
        cmd("config/auth_provider/homeassistant/delete", username="nobody"),
        cmd("config/auth_provider/homeassistant/delete", username="owner"),
        cmd("config/auth/delete", user_id="{owner_id}"),
        cmd("config/auth/delete", user_id="nope"),
        cmd("config/auth/list"),
        {"login": ["kid", "kidpw"], "capture": "kidtoken"},
    ]
    return s


def nonadmin() -> list[dict[str, Any]]:
    return [
        cmd("fire_event", event_type="x"),
        cmd("subscribe_events", event_type="call_service"),
        cmd("subscribe_events"),
        cmd("subscribe_events", event_type="state_changed"),
        cmd("config/auth/list"),
        cmd("config/auth_provider/homeassistant/change_password", current_password="kidpw", new_password="kidpw2"),
        cmd("config/auth_provider/homeassistant/admin_change_password", user_id="{kid}", password="x"),
        cmd("auth/current_user"),
        cmd("get_states"),
        cmd("subscribe_system_state"),
        cmd("call_service", domain="homeassistant", service="check_config"),
        cmd("call_service", domain="homeassistant", service="update_entity", service_data={"entity_id": "sensor.x"}),
    ]


def main_part2() -> list[dict[str, Any]]:
    return [
        raw('{"id":{id},"type":"config/auth_provider/homeassistant/admin_change_username","user_id":"{kid}","username":"kiddo"}'),
        raw('{"id":{id},"type":"config/auth_provider/homeassistant/admin_change_password","user_id":"{kid}","password":"other"}'),
        cmd("config/auth/list"),
        cmd("config/auth_provider/homeassistant/delete", username="kiddo"),
        raw('{"id":{id},"type":"config/auth/delete","user_id":"{kid}"}'),
        cmd("config/auth/list"),
    ]


def frontend_steps() -> list[dict[str, Any]]:
    upd = nid()
    return [
        cmd("frontend/get_version"),
        cmd("frontend/get_themes"),
        cmd("frontend/update_panel", url_path="nope"),
        cmd("frontend/update_panel", url_path="profile", icon="bad"),
        {"send": json.dumps({"id": upd, "type": "subscribe_events", "event_type": "panels_updated"})},
        cmd("frontend/update_panel", url_path="profile", title="Me", icon="mdi:account", require_admin="yes"),
        cmd("frontend/update_panel", url_path="profile", title=None, icon=None, require_admin=None),
        cmd("unsubscribe_events", subscription=upd),
        cmd("frontend/subscribe_extra_js"),
        cmd("frontend/set_user_data", key="k", value={"a": 1}),
        cmd("frontend/set_user_data", key="k"),
        cmd("frontend/get_user_data", key="k"),
        cmd("frontend/get_user_data", key="missing"),
        cmd("frontend/get_user_data"),
        cmd("frontend/subscribe_user_data", key="k"),
        cmd("frontend/subscribe_user_data"),
        cmd("frontend/set_user_data", key="k", value=[1, 2]),
        cmd("frontend/set_user_data", key="other", value=None),
        cmd("frontend/subscribe_system_data", key="hago"),
        cmd("frontend/set_system_data", key="hago", value={"x": True}),
        cmd("frontend/get_system_data", key="hago"),
        cmd("frontend/get_system_data"),
        cmd("frontend/get_icons", category="entity_component", integration=["light"]),
        cmd("frontend/get_icons", category="services", integration="light"),
        cmd("frontend/get_icons", category="bogus"),
        cmd("lovelace/info"),
        cmd("lovelace/config"),
        cmd("lovelace/config", url_path="nope"),
        cmd("subscribe_events", event_type="lovelace_updated"),
        cmd("lovelace/config/save", config={"views": [{"title": "Home"}, {"title": "Two"}]}),
        cmd("lovelace/config", force=True),
        cmd("lovelace/config/save", config=5),
        cmd("lovelace/dashboards/list"),
        cmd("lovelace/dashboards/create", url_path="mydash", title="Mine"),
        cmd("lovelace/dashboards/create", url_path="profile", title="Mine", allow_single_word=True),
        cmd("lovelace/dashboards/create", url_path="my-dash", title="Mine", icon="mdi:star"),
        cmd("lovelace/dashboards/create", url_path="my-dash", title="Again"),
        cmd("lovelace/dashboards/create", url_path="other-dash", title="Other", icon="bad"),
        cmd("lovelace/dashboards/list"),
        cmd("lovelace/dashboards/update", dashboard_id="my_dash", title="Mine2", icon=None, show_in_sidebar=False),
        cmd("lovelace/dashboards/update", dashboard_id="nope", title="x"),
        cmd("lovelace/dashboards/update", dashboard_id="my_dash", url_path="x"),
        cmd("lovelace/config", url_path="my-dash"),
        cmd("lovelace/config/save", url_path="my-dash", config={"views": []}),
        cmd("lovelace/config", url_path="my-dash"),
        cmd("lovelace/dashboards/subscribe"),
        cmd("lovelace/dashboards/delete", dashboard_id="my_dash"),
        cmd("lovelace/dashboards/delete", dashboard_id="my_dash"),
        cmd("lovelace/config/delete"),
        cmd("lovelace/config"),
        cmd("lovelace/resources"),
        dict(cmd("lovelace/resources/create", res_type="module", url="/local/card.js"), capture={"result.id": "res"}),
        cmd("lovelace/resources/create", res_type="bogus", url="/x.js"),
        cmd("lovelace/resources/list"),
        raw('{"id":{id},"type":"lovelace/resources/update","resource_id":"{res}","res_type":"css"}'),
        raw('{"id":{id},"type":"lovelace/resources/delete","resource_id":"{res}"}'),
        cmd("lovelace/resources/subscribe"),
    ]


def registries() -> list[dict[str, Any]]:
    return [
        cmd("config/area_registry/list"),
        cmd("config/area_registry/create", name="Kitchen", aliases=[" k ", "", "k"], icon="mdi:x", labels=["missing"]),
        cmd("config/area_registry/create", name="kitchen"),
        cmd("config/area_registry/create", name=5),
        cmd("config/area_registry/create", name="Hall", floor_id=None),
        cmd("config/area_registry/update", area_id="kitchen", name="Cook", picture="/x.png", humidity_entity_id=None),
        cmd("config/area_registry/update", area_id="kitchen", floor_id="nope"),
        cmd("config/area_registry/update", area_id="nope", name="x"),
        cmd("config/floor_registry/create", name="Ground", level=0, aliases=["g"], icon="mdi:home"),
        cmd("config/floor_registry/create", name="Up", level="x"),
        cmd("config/floor_registry/create", name="Up", level=1),
        cmd("config/floor_registry/create", name="Ground"),
        cmd("config/floor_registry/update", floor_id="ground", level=None, name="Ground floor"),
        cmd("config/floor_registry/update", floor_id="nope", name="x"),
        cmd("config/area_registry/update", area_id="kitchen", floor_id="ground"),
        cmd("config/floor_registry/list"),
        cmd("config/floor_registry/reorder", floor_ids=["ground"]),
        cmd("config/floor_registry/reorder", floor_ids=["nope"]),
        cmd("config/label_registry/create", name="Red", color="red", description="d"),
        cmd("config/label_registry/create", name="Hex", color="#FF0000", icon="mdi:tag"),
        cmd("config/label_registry/create", name="Bad", color="bad"),
        cmd("config/label_registry/create", name="Bad", icon="bad"),
        cmd("config/label_registry/create", name="red"),
        cmd("config/label_registry/update", label_id="red", color=None, name="Rouge"),
        cmd("config/label_registry/update", label_id="nope", name="x"),
        cmd("config/area_registry/update", area_id="kitchen", labels=["red", "nope", "red"], aliases=["a", " a "]),
        cmd("config/label_registry/list"),
        cmd("config/label_registry/delete", label_id="hex"),
        cmd("config/label_registry/delete", label_id="hex"),
        cmd("config/area_registry/list"),
        cmd("config/area_registry/reorder", area_ids=["hall", "kitchen"]),
        cmd("config/area_registry/reorder", area_ids=["kitchen"]),
        cmd("config/area_registry/list"),
        dict(cmd("config/category_registry/create", scope="automation", name="Cat", icon="mdi:cat"),
             capture={"result.category_id": "cat"}),
        cmd("config/category_registry/create", scope="automation", name="cat"),
        cmd("config/category_registry/list", scope="automation"),
        cmd("config/category_registry/list", scope="script"),
        raw('{"id":{id},"type":"config/category_registry/update","scope":"automation","category_id":"{cat}","name":"Dog","icon":null}'),
        cmd("config/category_registry/update", scope="automation", category_id="nope", name="x"),
        raw('{"id":{id},"type":"config/category_registry/delete","scope":"automation","category_id":"{cat}"}'),
        cmd("config/category_registry/delete", scope="automation", category_id="nope"),
        cmd("config/area_registry/delete", area_id="kitchen"),
        cmd("config/area_registry/delete", area_id="kitchen"),
        cmd("config/floor_registry/delete", floor_id="ground"),
        cmd("config/floor_registry/delete", floor_id="ground"),
        cmd("config/area_registry/list"),
        cmd("config/device_registry/list"),
        cmd("config/device_registry/list_composite_splits"),
        cmd("config/device_registry/list_linked_devices", device_id="nope"),
        cmd("config/device_registry/update", device_id="nope", name_by_user="x"),
        cmd("config/device_registry/update", device_id="nope", disabled_by="integration"),
        cmd("config/device_registry/remove", device_id="nope"),
        cmd("config/entity_registry/list"),
        cmd("config/entity_registry/list_for_display"),
        cmd("config/entity_registry/get", entity_id="light.nope"),
        cmd("config/entity_registry/get", entity_id="bad"),
        cmd("config/entity_registry/get_entries", entity_ids=["light.a", "switch.b"]),
        cmd("config/entity_registry/update", entity_id="light.nope", name="x"),
        cmd("config/entity_registry/update", entity_id="light.nope", disabled_by="integration"),
        cmd("config/entity_registry/update", entity_id="light.nope", options_domain="light"),
        cmd("config/entity_registry/update", entity_id="light.nope", categories={"Bad Key": "x"}),
        cmd("config/entity_registry/remove", entity_id="light.nope"),
        cmd("config/entity_registry/get_automatic_entity_ids", entity_ids=["light.nope"]),
        cmd("config/entity_registry/settings/get"),
        cmd("config/entity_registry/settings/update", entity_id_parts=["entity"]),
        cmd("config/entity_registry/settings/update", entity_id_parts=["entity", "device", "entity"]),
        cmd("config/entity_registry/settings/update", entity_id_parts=["entity", "bogus"]),
        cmd("config/entity_registry/settings/update", entity_id_parts=["area", "device", "entity"]),
        cmd("config/entity_registry/settings/update"),
        cmd("config/entity_registry/settings/update", entity_id_parts=["device", "entity"]),
    ]


def boot() -> list[dict[str, Any]]:
    return [
        cmd("persistent_notification/get"),
        cmd("persistent_notification/subscribe"),
        cmd("call_service", domain="persistent_notification", service="create",
            service_data={"message": "Hello", "title": "Hi", "notification_id": "n1"}),
        cmd("call_service", domain="persistent_notification", service="create",
            service_data={"message": "Again", "notification_id": "n1"}),
        cmd("call_service", domain="persistent_notification", service="create",
            service_data={"message": "Two", "notification_id": "n2"}),
        cmd("persistent_notification/get"),
        cmd("call_service", domain="persistent_notification", service="create", service_data={"title": "x"}),
        cmd("call_service", domain="persistent_notification", service="dismiss", service_data={"notification_id": "n1"}),
        cmd("call_service", domain="persistent_notification", service="dismiss", service_data={"notification_id": "nope"}),
        cmd("call_service", domain="persistent_notification", service="dismiss_all"),
        cmd("repairs/ignore_issue", domain="hago", issue_id="nope", ignore=True),
        cmd("repairs/get_issue_data", domain="hago", issue_id="nope"),
        cmd("labs/subscribe", domain="frontend", preview_feature="winter_mode"),
        cmd("labs/subscribe", domain="frontend", preview_feature="nope"),
        cmd("labs/update", domain="frontend", preview_feature="winter_mode", enabled=True),
        cmd("labs/update", domain="frontend", preview_feature="winter_mode", enabled=False),
        cmd("labs/update", domain="frontend", preview_feature="nope", enabled=True),
        dict(cmd("brands/access_token"), capture={"result.token": "brands_token"}),
        # HA's default integrations have issues and config entries hago
        # lacks; only queries independent of them are compared.
        cmd("config_entries/get", domain="hago", type_filter="device"),
        cmd("config_entries/get", type_filter=5),
        cmd("config_entries/flow/subscribe"),
    ]


def people() -> list[dict[str, Any]]:
    ents = nid()
    return [
        {"send": json.dumps({"id": ents, "type": "subscribe_entities", "include": {"domains": ["zone", "person"]}})},
        cmd("zone/list"),
        cmd("zone/create", name="Work", latitude=52.1, longitude="4.3", radius=200, icon="mdi:briefcase"),
        cmd("zone/create", name="Bad", latitude=100, longitude=4),
        cmd("zone/create", name="Bad", latitude=1, longitude=4, icon="bad"),
        cmd("zone/create", name="Work", latitude=1, longitude=2, passive=True),
        cmd("zone/update", zone_id="work", radius="300", name="Office"),
        cmd("zone/update", zone_id="nope", radius=1),
        cmd("zone/list"),
        cmd("person/list"),
        cmd("person/create", name=""),
        cmd("person/create", name="Ann", user_id="nope"),
        cmd("person/create", name="Ann", device_trackers="light.x"),
        cmd("person/create", name="Ann", user_id="{owner_id}", device_trackers="device_tracker.phone"),
        cmd("person/create", name="Bob", user_id="{owner_id}"),
        cmd("person/create", name="Ann", picture=None),
        {"set_state": ["device_tracker.phone", "home", {"source_type": "gps", "latitude": 52.1, "longitude": 4.3,
                                                         "gps_accuracy": 10, "in_zones": ["zone.work"]}]},
        cmd("person/update", person_id="ann", name="Annie", device_trackers=["device_tracker.phone"]),
        cmd("person/list"),
        cmd("person/update_own_profile", name="Golden Owner"),
        cmd("person/update_own_profile", picture="/x.png"),
        cmd("person/delete", person_id="ann"),
        cmd("person/delete", person_id="ann_2"),
        cmd("zone/delete", zone_id="work"),
        cmd("zone/delete", zone_id="work_2"),
        cmd("blueprint/list", domain="hago"),
        cmd("blueprint/list"),
    ]


def helpers() -> list[dict[str, Any]]:
    ents = nid()

    def svc(domain: str, service: str, entity_id: str, **data: Any) -> dict[str, Any]:
        return cmd("call_service", domain=domain, service=service, target={"entity_id": entity_id}, service_data=data)

    return [
        {"send": json.dumps({"id": ents, "type": "subscribe_entities",
                             "include": {"domains": ["input_boolean", "input_button", "input_number", "input_text",
                                                         "input_select", "input_datetime", "counter", "tag", "timer"]}})},
        cmd("input_boolean/create", name="Guest", icon="mdi:account"),
        cmd("input_boolean/create", name=""),
        cmd("input_boolean/create", name="Guest", initial=True),
        cmd("input_boolean/create", name="Bad", icon="bad"),
        cmd("input_boolean/list"),
        svc("input_boolean", "turn_on", "input_boolean.guest"),
        svc("input_boolean", "toggle", "input_boolean.guest_2"),
        svc("input_boolean", "toggle", "input_boolean.guest_2"),
        cmd("input_boolean/update", input_boolean_id="guest", name="Visitor"),
        cmd("input_boolean/update", input_boolean_id="guest", name="Visitor", nope=1),
        cmd("input_button/create", name="Doorbell"),
        svc("input_button", "press", "input_button.doorbell"),
        cmd("input_button/update", input_button_id="doorbell", name="Bell", icon="mdi:bell"),
        cmd("input_number/create", name="Volume", min=0, max=10, step=0.5, unit_of_measurement="%"),
        cmd("input_number/create", name="Bad", min=5, max=1),
        cmd("input_number/create", name="Bad", min=0, max=1, initial=5),
        cmd("input_number/create", name="Bad", min=0, max=1, mode="x"),
        cmd("input_number/create", name="Bad", min=0, max=1, step=0),
        cmd("input_number/create", name="Bad", min=0, max=30, device_class="temperature", unit_of_measurement="m"),
        cmd("input_number/create", name="Bad", min=0, max=30, device_class="temperature"),
        cmd("input_number/create", name="Temp", min="0", max=30, device_class="temperature",
            unit_of_measurement="°C", mode="box", initial=20),
        svc("input_number", "set_value", "input_number.volume", value=4),
        svc("input_number", "set_value", "input_number.volume", value=40),
        svc("input_number", "set_value", "input_number.volume", value="x"),
        svc("input_number", "increment", "input_number.volume"),
        svc("input_number", "decrement", "input_number.temp"),
        svc("input_number", "increment", "input_number.temp"),
        cmd("input_number/update", input_number_id="volume", name="Volume", min=5, max=8),
        cmd("input_number/update", input_number_id="volume", name="Volume", min=8, max=5),
        cmd("input_number/list"),
        cmd("call_service", domain="input_boolean", service="reload"),
        cmd("call_service", domain="input_number", service="reload", service_data={"x": 1}),
        cmd("input_text/create", name="Note", min=2, max=10, pattern="[a-z]+", initial="abc"),
        cmd("input_text/create", name="Bad", min=5, max=2),
        cmd("input_text/create", name="Bad", max=3, initial="toolong"),
        cmd("input_text/create", name="Bad", max=300),
        cmd("input_text/create", name="Bad", mode="x"),
        cmd("input_text/create", name="Pin", mode="password", unit_of_measurement="u", icon="mdi:key"),
        svc("input_text", "set_value", "input_text.note", value="hello"),
        svc("input_text", "set_value", "input_text.note", value="x"),
        svc("input_text", "set_value", "input_text.note", value="ABC"),
        svc("input_text", "set_value", "input_text.note", value=5),
        cmd("input_text/update", input_text_id="note", name="Note", max=3, initial="abc"),
        cmd("input_text/update", input_text_id="note", name="Note", min=4, max=3),
        cmd("input_text/list"),
        cmd("input_select/create", name="Mode", options=["a", "b", "c"]),
        cmd("input_select/create", name="Bad", options=[]),
        cmd("input_select/create", name="Bad", options=["a", "a"]),
        cmd("input_select/create", name="Bad", options=[1, True]),
        cmd("input_select/create", name="Bad", options=[["x"]]),
        cmd("input_select/create", name="Bad", options=["a"], initial="z"),
        cmd("input_select/create", name="One", options="solo", initial="solo"),
        svc("input_select", "select_next", "input_select.mode"),
        svc("input_select", "select_previous", "input_select.mode", cycle=False),
        svc("input_select", "select_previous", "input_select.mode", cycle=False),
        svc("input_select", "select_previous", "input_select.mode"),
        svc("input_select", "select_first", "input_select.mode"),
        svc("input_select", "select_option", "input_select.mode", option="z"),
        svc("input_select", "select_option", "input_select.mode", option="b"),
        svc("input_select", "set_options", "input_select.mode", options=["x", "y", "x"]),
        svc("input_select", "set_options", "input_select.mode", options=["c", "d"]),
        svc("input_select", "set_options", "input_select.one", options="z"),
        cmd("input_select/update", input_select_id="mode", name="Mode", options=["q", "r"]),
        cmd("input_select/list"),
        cmd("counter/create", name="Visits", step=2, maximum=6, minimum=0, initial=1),
        cmd("counter/create", name="Bad", step=-1),
        cmd("counter/create", name="Bad", maximum="x"),
        cmd("counter/create", name="Plain", maximum=None, restore=False),
        cmd("counter/create", name="Zero", step=0),
        svc("counter", "increment", "counter.visits"),
        svc("counter", "increment", "counter.visits"),
        svc("counter", "increment", "counter.visits"),
        svc("counter", "decrement", "counter.visits"),
        svc("counter", "reset", "counter.visits"),
        svc("counter", "set_value", "counter.visits", value=4),
        svc("counter", "set_value", "counter.visits", value=5),
        svc("counter", "set_value", "counter.visits", value=10),
        svc("counter", "set_value", "counter.visits", value=-2),
        svc("counter", "set_value", "counter.visits", value="x"),
        svc("counter", "set_value", "counter.zero", value=3),
        svc("counter", "decrement", "counter.plain"),
        cmd("counter/update", counter_id="visits", name="Visits", maximum=2, step=2),
        cmd("counter/list"),
        cmd("input_datetime/create", name="Alarm", has_time=True, initial="07:30"),
        cmd("input_datetime/create", name="Bad"),
        cmd("input_datetime/create", name="Bad", has_date=True, icon="bad"),
        cmd("input_datetime/create", name="Birthday", has_date="yes", initial="2020-02-29"),
        cmd("input_datetime/create", name="Meeting", has_date=True, has_time=True, initial="2021-03-04 05:06:07"),
        cmd("input_datetime/create", name="Clock", has_time=True),
        svc("input_datetime", "set_datetime", "input_datetime.alarm", time="08:15:30"),
        svc("input_datetime", "set_datetime", "input_datetime.alarm", date="2020-01-01"),
        svc("input_datetime", "set_datetime", "input_datetime.birthday", datetime="2022-05-06T07:08:09+02:00"),
        svc("input_datetime", "set_datetime", "input_datetime.meeting", timestamp=0),
        svc("input_datetime", "set_datetime", "input_datetime.meeting", date="2023-01-02", time="03:04:05"),
        svc("input_datetime", "set_datetime", "input_datetime.meeting", date="2023-01-02", timestamp=5),
        svc("input_datetime", "set_datetime", "input_datetime.meeting"),
        svc("input_datetime", "set_datetime", "input_datetime.meeting", date="x"),
        svc("input_datetime", "set_datetime", "input_datetime.meeting", date=5),
        svc("input_datetime", "set_datetime", "input_datetime.meeting", time="25:00"),
        svc("input_datetime", "set_datetime", "input_datetime.meeting", datetime="nope"),
        svc("input_datetime", "set_datetime", "input_datetime.meeting", datetime="2024-06-07 08:09:10.5"),
        svc("input_datetime", "set_datetime", "input_datetime.clock", timestamp="3725.25"),
        cmd("input_datetime/update", input_datetime_id="meeting", name="Meeting", has_time=True),
        cmd("input_datetime/update", input_datetime_id="meeting", name="Meeting"),
        cmd("input_datetime/list"),
        cmd("call_service", domain="input_datetime", service="reload"),
        cmd("input_datetime/delete", input_datetime_id="alarm"),
        cmd("tag/create", tag_id="abc", name="Front door", description="Porch"),
        cmd("tag/create", tag_id="abc"),
        cmd("tag/create", tag_id="abc", name="Renamed"),
        cmd("tag/create", tag_id="xyz", last_scanned="2024-01-02T03:04:05.123456+01:00", device_id="dev1"),
        cmd("tag/create", name="No id"),
        cmd("tag/create", tag_id="bad", name=""),
        cmd("tag/create", tag_id="bad", last_scanned="nope"),
        cmd("tag/create", tag_id="bad", nope=1),
        cmd("tag/list"),
        cmd("tag/update", tag_id="abc", last_scanned="2025-05-05 05:05:05", device_id="dev2"),
        cmd("tag/update", tag_id="xyz", name="Gate"),
        cmd("tag/update", tag_id="xyz", description="Back"),
        cmd("tag/update", tag_id="nope", name="x"),
        cmd("tag/list"),
        cmd("config/entity_registry/get", entity_id="tag.front_door"),
        cmd("tag/delete", tag_id="xyz"),
        cmd("tag/list"),
        *[{"send": json.dumps({"id": nid(), "type": "subscribe_events", "event_type": "timer." + ev})}
          for ev in ("started", "restarted", "paused", "cancelled", "finished", "changed")],
        cmd("timer/create", name="Tea", duration="00:03:00"),
        cmd("timer/create", name="Egg", duration=90, restore=True, icon="mdi:egg"),
        cmd("timer/create", name="Long", duration={"hours": 1, "minutes": 30}),
        cmd("timer/create", name="Back", duration=-5),
        cmd("timer/create", name="Bad", duration="abc"),
        cmd("timer/create", name="Bad", duration={"weeks": 1}),
        cmd("timer/create", name="Bad", duration="99999999999:00"),
        cmd("timer/create", name="Bad", nope=1),
        cmd("timer/create", duration=5),
        cmd("timer/list"),
        svc("timer", "start", "timer.tea"),
        svc("timer", "start", "timer.tea"),
        svc("timer", "pause", "timer.tea"),
        svc("timer", "pause", "timer.tea"),
        svc("timer", "start", "timer.tea"),
        svc("timer", "change", "timer.tea", duration=-30),
        svc("timer", "change", "timer.tea", duration=600),
        svc("timer", "change", "timer.tea", duration="-1:00:00"),
        svc("timer", "cancel", "timer.tea"),
        svc("timer", "cancel", "timer.tea"),
        svc("timer", "change", "timer.tea", duration=10),
        svc("timer", "finish", "timer.tea"),
        svc("timer", "start", "timer.egg", duration="0:00:05.5"),
        svc("timer", "finish", "timer.egg"),
        svc("timer", "start", "timer.egg", duration="x"),
        svc("timer", "start", "timer.long", duration={"minutes": 2}),
        cmd("timer/update", timer_id="long", name="Long", duration="2:00:00", restore=True),
        cmd("timer/update", timer_id="tea", name="Tea", duration=300),
        svc("timer", "pause", "timer.long"),
        cmd("timer/list"),
        cmd("call_service", domain="timer", service="reload"),
        cmd("timer/delete", timer_id="long"),
        # Only these two: the others' states depend on the time of the run.
        {"send": json.dumps({"id": nid(), "type": "subscribe_entities",
                             "entity_ids": ["schedule.always", "schedule.never"]})},
        cmd("schedule/create", name="Always", icon="mdi:calendar", **{d: [{'from': '00:00', 'to': '24:00', 'data': {'mode': 'eco', 'level': 2}}] for d in
            ("monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday")}),
        cmd("schedule/create", name="Never"),
        cmd("schedule/create", name="Week", friday=None, tuesday={"from": "7:00", "to": "8:30:15"},
            monday=[{"from": "10:00", "to": "24:00"}, {"from": "07:00", "to": "10:00", "data": {"on": True, "x": 1.5}}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "07:00", "to": "09:00"}, {"from": "08:00", "to": "10:00"}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "09:00", "to": "08:00"}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "07:00", "to": "00:00"}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "07:00", "to": "ab:00"}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "ab:00", "to": "08:00"}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "07:00", "to": "25:00"}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "07:00", "to": 9}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "07:00", "to": "09:00", "data": 5}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "07:00", "to": "09:00", "data": {"a": [1]}}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "07:00", "to": "09:00", "x": 1}]),
        cmd("schedule/create", name="Bad", monday=[{"from": "07:00"}]),
        cmd("schedule/create", name="Bad", monday=5),
        cmd("schedule/create", name=""),
        cmd("schedule/create", name=5),
        cmd("schedule/list"),
        cmd("call_service", domain="schedule", service="get_schedule", target={"entity_id": ["schedule.week", "schedule.never"]},
            return_response=True),
        cmd("call_service", domain="schedule", service="get_schedule", target={"entity_id": "schedule.week"}),
        cmd("config/entity_registry/get", entity_id="schedule.always"),
        cmd("schedule/update", schedule_id="never", name="Never", icon="mdi:cancel", sunday=[]),
        cmd("schedule/update", schedule_id="always", name="Always", **{d: [{"from": "00:00", "to": "24:00"}] for d in
            ("monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday")}),
        cmd("schedule/list"),
        cmd("call_service", domain="schedule", service="reload"),
        cmd("schedule/delete", schedule_id="week"),
        cmd("call_service", domain="counter", service="reload"),
        cmd("call_service", domain="input_text", service="reload"),
        cmd("call_service", domain="input_select", service="reload"),
        cmd("input_text/delete", input_text_id="note"),
        cmd("input_select/delete", input_select_id="mode"),
        cmd("counter/delete", counter_id="visits"),
        cmd("input_boolean/delete", input_boolean_id="guest"),
        cmd("input_button/delete", input_button_id="doorbell"),
        cmd("input_number/delete", input_number_id="volume"),
        cmd("input_number/delete", input_number_id="volume"),
    ]


def core_services() -> list[dict[str, Any]]:
    def ha(service: str, target: Any = None, **data: Any) -> dict[str, Any]:
        fields: dict[str, Any] = {"domain": "homeassistant", "service": service, "service_data": data}
        if target is not None:
            fields["target"] = target
        return cmd("call_service", **fields)

    return [
        {"send": json.dumps({"id": nid(), "type": "subscribe_entities", "include": {"domains": ["input_boolean"]}})},
        cmd("subscribe_events", event_type="core_config_updated"),
        cmd("input_boolean/create", name="Lamp"),
        cmd("input_boolean/create", name="Fan"),
        ha("turn_on", {"entity_id": "input_boolean.lamp"}),
        ha("toggle", {"entity_id": ["input_boolean.lamp", "input_boolean.fan", "sensor.nothing"]}),
        ha("turn_off"),
        ha("turn_off", {"entity_id": "homeassistant.x"}),
        ha("turn_off", {"entity_id": "all", "exclude": {"entity_id": ["input_boolean.fan"]}}),
        ha("turn_on", {"entity_id": "input_boolean.lamp"}, brightness=5),
        ha("turn_on", {"entity_id": "bad id"}),
        ha("update_entity", {"entity_id": ["input_boolean.lamp", "sensor.none"]}),
        ha("update_entity"),
        ha("set_location", latitude=100, longitude=4.8922),
        ha("set_location", latitude=52.3731),
        ha("set_location", latitude=52.3731, longitude=4.8922, elevation="x"),
        ha("set_location", latitude="52.3", longitude=4.8922, elevation=7.9),
        cmd("get_config"),
        ha("set_location", latitude=52.3731, longitude=4.8922),
        ha("restart", safe_mode="x"),
        ha("stop", x=1),
        ha("check_config"),
        ha("check_config", x=1),
        ha("reload_core_config"),
        ha("reload_custom_templates"),
        ha("reload_config_entry"),
        ha("reload_config_entry", entry_id="nope"),
        ha("reload_config_entry", {"entity_id": "input_boolean.lamp"}),
        ha("save_persistent_states"),
        ha("reload_all"),
        cmd("input_boolean/delete", input_boolean_id="lamp"),
        cmd("input_boolean/delete", input_boolean_id="fan"),
    ]


def groups() -> list[dict[str, Any]]:
    def grp(service: str, **data: Any) -> dict[str, Any]:
        return cmd("call_service", domain="group", service=service, service_data=data)

    return [
        {"send": json.dumps({"id": nid(), "type": "subscribe_entities", "include": {"domains": ["group", "input_boolean"]}})},
        cmd("input_boolean/create", name="Ga"),
        cmd("input_boolean/create", name="Gb"),
        {"set_state": ["cover.x", "open", {}]},
        grp("set", object_id="g", name="My Group", entities=["input_boolean.ga", "Input_Boolean.gb"]),
        cmd("call_service", domain="input_boolean", service="turn_on", target={"entity_id": "input_boolean.ga"}),
        grp("set", object_id="nested", entities=["group.g"]),
        grp("set", object_id="covers", entities=["cover.x", "sensor.y"]),
        grp("set", object_id="mixed", entities=["cover.x", "group.g"], all=True),
        grp("set", object_id="empty"),
        {"set_state": ["cover.x", "closed", {"assumed_state": True}]},
        grp("set", object_id="g", remove_entities=["input_boolean.ga"]),
        grp("set", object_id="g", add_entities=["input_boolean.gb"]),
        grp("set", object_id="g", icon="mdi:x", all=True, name="Renamed"),
        cmd("call_service", domain="homeassistant", service="turn_off", target={"entity_id": "group.g"}),
        grp("set", object_id="Bad Id"),
        grp("set", object_id="g", entities=["input_boolean.ga"], add_entities=["input_boolean.gb"]),
        grp("set", object_id="g", entities="nope"),
        grp("set"),
        grp("remove", object_id="nope"),
        grp("reload"),
        {"remove_state": "cover.x"},
        grp("remove", object_id="g"),
        grp("remove", object_id="nested"),
        grp("remove", object_id="covers"),
        grp("remove", object_id="mixed"),
        grp("remove", object_id="empty"),
        cmd("input_boolean/delete", input_boolean_id="ga"),
        cmd("input_boolean/delete", input_boolean_id="gb"),
    ]


YAML_PEOPLE = """\
zone:
  - name: Beach
    latitude: 1.5
    longitude: 2.5
    radius: 50
    icon: mdi:beach
  - name: Cave
    latitude: 3
    longitude: 4
    passive: true
person:
  - id: yann
    name: Yann
    user_id: {owner_id}
    device_trackers: device_tracker.yphone
  - id: ghost
    name: Ghost
    user_id: nope
  - id: yann
    name: Duplicate
  -
"""


def yaml_people() -> list[dict[str, Any]]:
    """zone and person from configuration.yaml, through their reload services."""
    ents = nid()

    def reload() -> list[dict[str, Any]]:
        return [cmd("call_service", domain=d, service="reload") for d in ("zone", "person")]

    changed = YAML_PEOPLE.replace("radius: 50", "radius: 75").replace("name: Yann", "name: Yann B")
    changed = changed.replace("    device_trackers: device_tracker.yphone\n", "")
    return [
        {"send": json.dumps({"id": ents, "type": "subscribe_entities", "include": {"domains": ["zone", "person"]}})},
        {"config_yaml": YAML_PEOPLE},
        *reload(),
        cmd("person/list"),
        cmd("zone/list"),
        cmd("person/create", name="Zed", user_id="{owner_id}"),
        cmd("person/update_own_profile", picture=None),
        {"set_state": ["device_tracker.yphone", "home", {"source_type": "gps", "latitude": 1.5, "longitude": 2.5,
                                                          "gps_accuracy": 5, "in_zones": ["zone.beach"]}]},
        {"config_yaml": changed},
        *reload(),
        cmd("person/list"),
        {"config_yaml": "zone:\n  - name: Bad\n    latitude: 100\n    longitude: 4\nperson:\n  - name: X\n"},
        *reload(),
        {"config_yaml": None},
        *reload(),
        cmd("person/list"),
        {"remove_state": "device_tracker.yphone"},
    ]


YAML_HELPERS = """\
input_boolean:
  y_bool:
    name: YAML bool
    initial: true
  y_bare:
input_button:
  y_button:
input_number:
  y_num:
    min: 0
    max: 10
    step: 0.5
    initial: 3
input_text:
  y_text:
    name: YAML text
    initial: hi
  y_empty:
input_select:
  y_sel:
    options: [a, b, a]
    initial: b
input_datetime:
  y_date:
    has_date: true
    initial: "2024-01-02"
timer:
  y_timer:
    duration: 90
schedule:
  y_sched:
    name: YAML schedule
"""

HELPER_DOMAINS = ["input_boolean", "input_button", "input_number", "input_text", "input_select",
                  "input_datetime", "timer", "schedule"]


def yaml_helpers() -> list[dict[str, Any]]:
    """The helpers from configuration.yaml, through their reload services
    (counter has none: its YAML counters, set up at start, are gone with
    the states the recorder removes)."""
    ents = nid()

    def reload() -> list[dict[str, Any]]:
        return [cmd("call_service", domain=d, service="reload") for d in HELPER_DOMAINS]

    changed = YAML_HELPERS.replace("name: YAML bool", "name: YAML bool 2").replace("  y_bare:\n", "")
    return [
        {"send": json.dumps({"id": ents, "type": "subscribe_entities", "include": {"domains": HELPER_DOMAINS}})},
        cmd("call_service", domain="counter", service="reload"),
        {"config_yaml": YAML_HELPERS},
        *reload(),
        cmd("input_boolean/list"),
        cmd("input_boolean/create", name="Y bool"),
        cmd("input_boolean/delete", input_boolean_id="y_bool_2"),
        cmd("call_service", domain="input_boolean", service="toggle", target={"entity_id": "input_boolean.y_bool"}),
        {"config_yaml": changed},
        *reload(),
        {"config_yaml": "input_number:\n  y_num:\n    min: 5\n    max: 1\n"},
        cmd("call_service", domain="input_number", service="reload"),
        {"config_yaml": None},
        *reload(),
    ]


def templates() -> list[dict[str, Any]]:
    return [
        cmd("input_boolean/create", name="Tpl"),
        cmd("call_service", domain="template", service="reload"),
        {"send": json.dumps({"id": nid(), "type": "subscribe_entities", "entity_ids": ["sensor.ws_template"]})},
        cmd("call_service", domain="input_boolean", service="turn_on", target={"entity_id": "input_boolean.tpl"}),
        cmd("input_boolean/delete", input_boolean_id="tpl"),
    ]


def core_config() -> list[dict[str, Any]]:
    upd = "config/core/update"
    return [
        cmd("subscribe_events", event_type="core_config_updated"),
        cmd(upd, latitude=100),
        cmd(upd, country="XX"),
        cmd(upd, currency="ABC"),
        cmd(upd, language="xx"),
        cmd(upd, external_url="ftp://x.example.com"),
        cmd(upd, external_url="http://x.example.com/path"),
        cmd(upd, internal_url="http://"),
        cmd(upd, radius=-1),
        cmd(upd, elevation="high"),
        cmd(upd, unit_system="foo"),
        cmd(upd, foo=1),
        cmd(upd, time_zone="Mars/Base"),
        cmd(upd, location_name="Moved", latitude="40.5", elevation="10", external_url=" https://ext.example.com/ ",
            internal_url=None, unit_system="Imperial", update_units=True, country="ES", currency="USD",
            language="es", radius=200, time_zone="Europe/Madrid"),
        cmd("get_config"),
        cmd(upd, location_name="Hago Golden", latitude=52.3731, elevation=2, external_url=None, unit_system="metric",
            country="NL", currency="EUR", language="en", radius=150, time_zone="Europe/Amsterdam"),
        cmd("network/configure", config={"configured_adapters": 5}),
        cmd("network/configure", config={"foo": 1}),
        cmd("network/configure", config=[]),
        cmd("network/configure"),
    ]


YAML_CORE = """\
homeassistant:
  name: YAML Home
  latitude: '51.5'
  longitude: -0.12
  elevation: 11
  radius: 80
  unit_system: imperial
  currency: GBP
  country: GB
  language: en-GB
  customize:
    input_boolean.lamp:
      friendly_name: Lampy
      icon: mdi:lamp
  customize_domain:
    input_boolean:
      assumed_state: true
  customize_glob:
    input_boolean.l*:
      x: 1
"""


def yaml_core() -> list[dict[str, Any]]:
    """The homeassistant section of configuration.yaml, through
    reload_core_config: the options override core.config and customize
    reaches the next state write."""
    ents = nid()

    def reload() -> dict[str, Any]:
        return cmd("call_service", domain="homeassistant", service="reload_core_config")

    def update() -> dict[str, Any]:
        return cmd("call_service", domain="homeassistant", service="update_entity",
                   service_data={"entity_id": "input_boolean.lamp"})

    return [
        {"send": json.dumps({"id": ents, "type": "subscribe_entities", "include": {"domains": ["input_boolean"]}})},
        cmd("subscribe_events", event_type="core_config_updated"),
        cmd("input_boolean/create", name="Lamp"),
        {"config_yaml": YAML_CORE},
        reload(),
        cmd("get_config"),
        update(),
        {"config_yaml": "homeassistant:\n  latitude: 100\n  bogus: 1\n"},
        reload(),
        {"config_yaml": "homeassistant: !include nope.yaml\n"},
        reload(),
        {"config_yaml": None},
        reload(),
        cmd("get_config"),
        update(),
        cmd("input_boolean/delete", input_boolean_id="lamp"),
    ]


def yaml_frontend() -> list[dict[str, Any]]:
    """The frontend and lovelace sections: a YAML dashboard (file loaded
    on demand, cached until it changes, read-only) and YAML themes through
    set_theme and reload_themes."""

    def config(**kw: Any) -> dict[str, Any]:
        return cmd("lovelace/config", url_path="yaml-dash", **kw)

    def themes(name: str) -> dict[str, Any]:
        return cmd("call_service", domain="frontend", service=name)

    return [
        cmd("subscribe_events", event_type="lovelace_updated"),
        cmd("subscribe_events", event_type="themes_updated"),
        cmd("lovelace/dashboards/list"),
        config(),
        {"write_file": ["yaml-dash.yaml", "title: Hi\nviews:\n  - title: V\n    cards: []\n"]},
        config(),
        config(),
        config(force=True),
        cmd("lovelace/config/save", url_path="yaml-dash", config={"views": []}),
        cmd("lovelace/config/delete", url_path="yaml-dash"),
        cmd("lovelace/dashboards/create", url_path="yaml-dash", title="Dup"),
        cmd("call_service", domain="lovelace", service="reload_resources"),
        cmd("frontend/get_themes"),
        cmd("call_service", domain="frontend", service="set_theme", service_data={"name": "golden"}),
        cmd("call_service", domain="frontend", service="set_theme", service_data={"name": "golden", "mode": "dark"}),
        cmd("frontend/get_themes"),
        {"config_yaml": "frontend:\n  themes:\n    other:\n      app-header-background-color: '#abcdef'\n"
         + "    5:\n      x: 1\n    bad:\n      modes: {}\n"},
        themes("reload_themes"),
        cmd("frontend/get_themes"),
        {"config_yaml": "frontend:\n  themes:\n    x:\n      a:\n        b: c\n"},
        themes("reload_themes"),
        {"config_yaml": None},
        themes("reload_themes"),
        cmd("frontend/get_themes"),
    ]


def revoke() -> list[dict[str, Any]]:
    return [
        dict(cmd("auth/refresh_tokens"), capture={"current_token_id": "cur"}),
        raw('{"id":{id},"type":"auth/delete_refresh_token","refresh_token_id":"{cur}"}'),
    ]


def revoke_all() -> list[dict[str, Any]]:
    return [cmd("auth/delete_all_refresh_tokens")]


def exposed() -> list[dict[str, Any]]:
    """Exposed entities of entities without a registry entry."""
    expose = "homeassistant/expose_entity"
    new = "homeassistant/expose_new_entities"
    return [
        cmd(new + "/get", assistant="conversation"),
        cmd(new + "/get", assistant="cloud.alexa"),
        cmd(new + "/get", assistant="bogus"),
        {"set_state": ["sensor.temp", "20", {"device_class": "temperature"}]},
        {"set_state": ["sensor.power", "5", {"device_class": "power"}]},
        {"set_state": ["light.x", "on", {}]},
        cmd(expose, assistants=["conversation"], entity_ids=["sensor.temp", "sensor.power", "light.x", "light.none"],
            should_expose=True),
        cmd(expose, assistants=["conversation"], entity_ids=["sensor.power"], should_expose=True),
        cmd(expose, assistants=["cloud.alexa", "conversation"], entity_ids=["light.x"], should_expose=False),
        cmd(expose, assistants=["bogus"], entity_ids=["light.x"], should_expose=True),
        cmd(expose, assistants=["conversation"], entity_ids=["light.x"], should_expose="yes"),
        cmd(expose, assistants=["conversation"], entity_ids=["light.x"]),
        cmd(new + "/set", assistant="cloud.alexa", expose_new=True),
        cmd(new + "/get", assistant="cloud.alexa"),
        cmd(new + "/set", assistant="cloud.alexa", expose_new=1),
        cmd(expose, assistants=["cloud.alexa"], entity_ids=["sensor.temp", "light.none"], should_expose=True),
        cmd(expose + "/list"),
    ]


AUTH_SCENARIOS = [
    ("auth_no_token", '{"type":"auth"}'),
    ("auth_wrong_type", '{"type":"login"}'),
    ("auth_both", '{"type":"auth","access_token":"x","api_password":"y"}'),
    ("auth_int_token", '{"type":"auth","access_token":5}'),
    ("auth_bad_json", "not json"),
    ("auth_list", "[]"),
    ("auth_extra", '{"type":"auth","access_token":"{token}","extra":1}'),
    ("auth_bad_token", '{"type":"auth","access_token":"nope"}'),
]


def scenarios() -> list[dict[str, Any]]:
    out: list[dict[str, Any]] = [
        {"name": name, "auth_raw": text, "steps": []} for name, text in AUTH_SCENARIOS
    ]
    out += [
        # First, before other scenarios add states: HA's conversation
        # stores the default exposure of every new entity.
        {"name": "exposed", "auth": "token", "steps": exposed()},
        {"name": "main1", "auth": "token", "steps": main_part1()},
        {"name": "nonadmin", "auth": "kidtoken", "steps": nonadmin()},
        {"name": "main2", "auth": "token", "steps": main_part2()},
        {"name": "frontend", "auth": "token", "steps": frontend_steps()},
        {"name": "registries", "auth": "token", "steps": registries()},
        {"name": "boot", "auth": "token", "steps": boot()},
        {"name": "people", "auth": "token", "steps": people()},
        {"name": "helpers", "auth": "token", "steps": helpers()},
        {"name": "core_services", "auth": "token", "steps": core_services()},
        {"name": "groups", "auth": "token", "steps": groups()},
        {"name": "templates", "auth": "token", "steps": templates()},
        {"name": "yaml_people", "auth": "token", "steps": yaml_people()},
        {"name": "yaml_helpers", "auth": "token", "steps": yaml_helpers()},
        {"name": "core_config", "auth": "token", "steps": core_config()},
        {"name": "yaml_core", "auth": "token", "steps": yaml_core()},
        {"name": "yaml_frontend", "auth": "token", "steps": yaml_frontend()},
        {"name": "revoke", "auth": "token2", "steps": revoke()},
        {"name": "revoke_all", "auth": "token3", "steps": revoke_all()},
    ]
    # The barrier ping of a step must be above every id sent so far (ids
    # have to increase) and below the next step's ids, which go up by 100.
    for sc in out:
        last = 0
        for st in sc["steps"]:
            if "login" in st:
                continue
            ids = [int(x) for x in re.findall(r'"id":\s*(\d+)[,}]', st.get("send", ""))]
            last = max([last, *ids]) + 1
            st["barrier"] = last
    return out


# Normalization, mirrored by the Go replay.
ULID = re.compile(r'"[0-9A-HJKMNP-TV-Z]{26}"')
HEX32 = re.compile(r"\b[0-9a-f]{32}\b")
ISOTIME = re.compile(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?(?:[+-]\d\d:\d\d)?")
FLOATTIME = re.compile(r'"(lc|lu|created_at|modified_at)":\d+(?:\.\d+)?')
AUTHSIG = re.compile(r"authSig=[A-Za-z0-9_.-]+")
COMPONENTS = re.compile(r'"components":\[[^\]]*\]')
# A paused timer's remaining time depends on when the second turns.
REMAINING = re.compile(r'"remaining":"-?\d+:\d\d:\d\d"')


class Normalizer:
    """Replace run-specific values by stable placeholders."""

    def __init__(self, known_hex: set[str], config_dir: str) -> None:
        self.known = known_hex
        self.config_dir = config_dir
        self.ulids: dict[str, str] = {}
        self.hexes: dict[str, str] = {}

    def __call__(self, s: str, env: dict[str, str]) -> str:
        for k, v in sorted(env.items(), key=lambda kv: -len(kv[1])):
            if v and len(v) > 8:
                s = s.replace(v, "{%s}" % k)
        s = s.replace(self.config_dir, "{config}")
        s = AUTHSIG.sub("authSig={sig}", s)
        s = COMPONENTS.sub('"components":[...]', s)
        s = ULID.sub(lambda m: '"{ulid%s}"' % self._num(self.ulids, m.group(0)), s)
        s = HEX32.sub(lambda m: m.group(0) if m.group(0) in self.known else "{hex%s}" % self._num(self.hexes, m.group(0)), s)
        s = ISOTIME.sub("{time}", s)
        s = REMAINING.sub('"remaining":"{remaining}"', s)
        return FLOATTIME.sub(r'"\1":{ts}', s)

    @staticmethod
    def _num(d: dict[str, str], k: str) -> str:
        if k not in d:
            d[k] = str(len(d) + 1)
        return d[k]


def subst(s: str, env: dict[str, str]) -> str:
    for k, v in env.items():
        s = s.replace("{%s}" % k, v)
    return s


def capture(frames: list[str], spec: dict[str, str], env: dict[str, str]) -> None:
    for frame in frames:
        msg = json.loads(frame)
        if msg.get("type") != "result" or not msg.get("success"):
            continue
        for path, var in spec.items():
            if path == "current_token_id":
                env[var] = next(t["id"] for t in msg["result"] if t["is_current"])
                continue
            v: Any = msg
            for part in path.split("."):
                v = v[part]
            env[var] = v


async def login(session: Any, base: str, user: str, password: str) -> str:
    async with session.post(base + "/auth/login_flow", json={
        "client_id": C, "handler": ["homeassistant", None], "redirect_uri": C}) as r:
        flow = (await r.json())["flow_id"]
    async with session.post(base + f"/auth/login_flow/{flow}", json={
        "client_id": C, "username": user, "password": password}) as r:
        body = await r.json()
        if "result" not in body:
            raise RuntimeError(f"login of {user} failed: {body}")
        code = body["result"]
    async with session.post(base + "/auth/token", data={
        "grant_type": "authorization_code", "client_id": C, "code": code}) as r:
        return (await r.json())["access_token"]


def answer_ids(text: str) -> set[int]:
    """Ids of the commands in a sent text that will get a result or pong."""
    try:
        msg = json.loads(text)
    except ValueError:
        return set()
    items = msg if isinstance(msg, list) else [msg]
    return {
        m["id"] for m in items
        if isinstance(m, dict) and type(m.get("id")) is int and m["id"] > 0 and isinstance(m.get("type"), str)
    }


async def recv_answers(ws: Any, ids: set[int], frames: list[str]) -> bool:
    """Read frames until every id got its result or pong; True if closed."""
    import aiohttp  # noqa: PLC0415

    while ids:
        try:
            msg = await ws.receive(timeout=10)
        except TimeoutError:
            return False
        if msg.type != aiohttp.WSMsgType.TEXT:
            return True
        frames.append(msg.data)
        m = json.loads(msg.data)
        if m.get("type") in ("result", "pong"):
            ids.discard(m.get("id"))
    return False


async def recv_until_pong(ws: Any, barrier: int, frames: list[str]) -> tuple[list[str], bool]:
    import aiohttp  # noqa: PLC0415

    while True:
        try:
            msg = await ws.receive(timeout=5)
        except TimeoutError:
            return frames, False
        if msg.type != aiohttp.WSMsgType.TEXT:
            return frames, True
        if msg.data == json.dumps({"id": barrier, "type": "pong"}, separators=(",", ":")):
            return frames, False
        frames.append(msg.data)


async def run(hass: Any, port: int, norm: Normalizer) -> list[dict[str, Any]]:
    import aiohttp  # noqa: PLC0415

    base = f"http://127.0.0.1:{port}"
    env: dict[str, str] = {}
    out = []
    # HA always sets up its default integrations (frontend, backup, zone,
    # ...); hago has none of their entities yet, so both start stateless.
    await hass.async_block_till_done()
    from homeassistant.helpers import device_registry as dr, entity_registry as er  # noqa: PLC0415

    ent_reg, dev_reg = er.async_get(hass), dr.async_get(hass)
    for entry in list(ent_reg.entities.values()):
        ent_reg.async_remove(entry.entity_id)
    for device in list(dev_reg.devices):
        dev_reg.async_remove_device(device.id)
    await hass.async_block_till_done()
    for state in hass.states.async_all():
        hass.states.async_remove(state.entity_id)
    await asyncio.sleep(1)
    await hass.async_block_till_done()
    if os.environ.get("HAGO_WS_DEBUG"):
        print("LEFT", [s.entity_id for s in hass.states.async_all()], file=sys.stderr)
    async with aiohttp.ClientSession() as session:
        for var in ("token", "token2", "token3"):
            env[var] = await login(session, base, *OWNER)
        owner = next(u for u in await hass.auth.async_get_users() if u.is_owner)
        env["owner_id"] = owner.id
        for sc in scenarios():
            rec: dict[str, Any] = {"name": sc["name"], "steps": []}
            async with session.ws_connect(base + "/api/websocket") as ws:
                first = await ws.receive(timeout=5)
                rec["hello"] = norm(first.data, env)
                if "auth_raw" in sc:
                    await ws.send_str(subst(sc["auth_raw"], env))
                    frames = []
                    while True:
                        msg = await ws.receive(timeout=5)
                        if msg.type != aiohttp.WSMsgType.TEXT:
                            break
                        frames.append(norm(msg.data, env))
                    rec["auth"] = {"send": sc["auth_raw"], "recv": frames, "closed": True}
                    out.append(rec)
                    continue
                await ws.send_str(json.dumps({"type": "auth", "access_token": env[sc["auth"]]}))
                rec["auth"] = {"recv": [norm((await ws.receive(timeout=5)).data, env)]}
                closed = False
                for st in sc["steps"]:
                    if closed:
                        break
                    if "login" in st:
                        env[st["capture"]] = await login(session, base, *st["login"])
                        rec["steps"].append({"login": st["login"], "capture": st["capture"]})
                        continue
                    frames: list[str] = []
                    if "set_state" in st:
                        hass.states.async_set(*st["set_state"])
                    elif "remove_state" in st:
                        hass.states.async_remove(st["remove_state"])
                    elif "config_yaml" in st:
                        # None restores the configuration.yaml of the start.
                        text = st["config_yaml"]
                        text = CONFIGURATION_YAML.format(port=port) if text is None else subst(text, env)
                        (Path(hass.config.config_dir) / "configuration.yaml").write_text(text)
                    elif "write_file" in st:
                        name, text = st["write_file"]
                        (Path(hass.config.config_dir) / name).write_text(text)
                    else:
                        await ws.send_str(subst(st["send"], env))
                        closed = await recv_answers(ws, answer_ids(st["send"]), frames)
                    if not closed:
                        barrier = st["barrier"]
                        await ws.send_str(json.dumps({"id": barrier, "type": "ping"}))
                        frames, closed = await recv_until_pong(ws, barrier, frames)
                    if st.get("capture"):
                        capture(frames, st["capture"], env)
                    rec["steps"].append({**st, "recv": [norm(f, env) for f in frames], "closed": closed})
                    if os.environ.get("HAGO_WS_DEBUG"):
                        print("STEP", st.get("send") or st, frames, file=sys.stderr)
            out.append(rec)
    return out


async def _main(config_dir: Path, port: int, norm: Normalizer) -> list[dict[str, Any]]:
    from homeassistant import bootstrap  # noqa: PLC0415
    from homeassistant.runner import RuntimeConfig  # noqa: PLC0415

    hass = await bootstrap.async_setup_hass(
        RuntimeConfig(config_dir=str(config_dir), skip_pip=True)
    )
    assert hass is not None, "Home Assistant failed to set up"
    await hass.async_start()
    try:
        return await run(hass, port, norm)
    finally:
        await hass.async_stop()


def known_hex(storage: Path) -> set[str]:
    found: set[str] = set()
    for f in storage.iterdir():
        found.update(HEX32.findall(f.read_text()))
    return found


def main() -> int:
    from homeassistant import runner  # noqa: PLC0415
    from onboarding_transcript import english_translations  # noqa: PLC0415

    out_path, pinned, work = sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3])
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    if work.exists():
        raise SystemExit(f"{work} exists; remove it first")
    # Only the storage the websocket API reads: without config entries,
    # registries and helper collections, both sides set up the same few
    # integrations and start with the same states.
    (work / ".storage").mkdir(parents=True)
    for key in STORAGE_KEYS:
        shutil.copy(pinned / ".storage" / key, work / ".storage" / key)
    shutil.copy(pinned / ".HA_VERSION", work / ".HA_VERSION")
    (work / "configuration.yaml").write_text(CONFIGURATION_YAML.format(port=port))
    norm = Normalizer(known_hex(pinned / ".storage"), str(work.resolve()))
    # The service errors' messages come from these domains' translations,
    # as in a release.
    with english_translations(TRANSLATED):
        loop = runner.create_event_loop()
        asyncio.set_event_loop(loop)
        recs = loop.run_until_complete(_main(work, port, norm))
        loop.close()
        asyncio.set_event_loop(None)
    fd = os.open(out_path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o644)
    os.write(fd, (json.dumps({"client_id": C, "configuration_yaml": CONFIGURATION_YAML, "scenarios": recs}, indent=1, ensure_ascii=False) + "\n").encode())
    os.close(fd)
    return 0


if __name__ == "__main__":
    sys.exit(main())
