"""Record Home Assistant's Z-Wave JS value -> entity discovery output for curated fixtures."""

from collections import defaultdict
import json
from pathlib import Path
import sys
from unittest.mock import MagicMock

from zwave_js_server.model.endpoint import Endpoint
from zwave_js_server.model.node import EndpointGroup, Node

from homeassistant.components.zwave_js.discovery import async_discover_node_values
from homeassistant.components.zwave_js.discovery_data_template import (
    ConfigurableFanValueMappingDataTemplate,
    CoverTiltDataTemplate,
    DynamicCurrentTempClimateDataTemplate,
    FixedFanValueMappingDataTemplate,
    NumericSensorDataTemplateData,
)
from homeassistant.components.zwave_js.entity import NewZwaveDiscoveryInfo
from homeassistant.components.zwave_js.helpers import (
    endpoint_devices,
    get_unique_id,
)

CURATED_FIXTURES = [
    "aeon_smart_switch_6_state.json",
    "aeotec_ltd_zwa046_state.json",
    "aeotec_radiator_thermostat_state.json",
    "aeotec_zw164_siren_state.json",
    "bulb_6_multi_color_state.json",
    "central_scene_node_state.json",
    "climate_adc_t3000_state.json",
    "climate_heatit_z_trm3_state.json",
    "cover_fibaro_fgr223_state.json",
    "enbrighten_55258_zw4002_state.json",
    "fan_hs_fc200_state.json",
    "fibaro_fgms001_v2_8_state.json",
    "fortrezz_ssa1_siren_state.json",
    "hoppe_ehandle_connectsense_state.json",
    "lock_august_asl03_state.json",
    "zooz_zse43_state.json",
]

FAKE_HOME_ID = 3245146787


def serialize_info(driver, info) -> dict:
    rec: dict = {
        "primary_value_id": info.primary_value.value_id,
        "unique_id": get_unique_id(driver, info.primary_value.value_id),
        "platform": str(info.platform),
        "assumed_state": bool(info.assumed_state),
        "discovery_suppressed": bool(info.discovery_suppressed),
        "additional_value_ids_to_watch": sorted(info.additional_value_ids_to_watch),
    }
    if isinstance(info, NewZwaveDiscoveryInfo):
        ed = info.entity_description
        rec["is_new"] = True
        rec["entity_class"] = info.entity_class.__name__
        rec["entity_description_key"] = str(ed.key)
        rec["entity_registry_enabled_default"] = bool(ed.entity_registry_enabled_default)
        rec["entity_category"] = str(ed.entity_category) if ed.entity_category else ""
        rec["device_class"] = str(ed.device_class) if ed.device_class else ""
        if getattr(ed, "native_unit_of_measurement", None):
            rec["native_unit"] = str(ed.native_unit_of_measurement)
        if getattr(ed, "states", None):
            rec["states"] = sorted(int(s) for s in ed.states)
        if getattr(ed, "state_key", None) is not None:
            rec["state_key"] = int(ed.state_key)
    else:
        rec["is_new"] = False
        rec["platform_hint"] = info.platform_hint or ""
        rec["entity_registry_enabled_default"] = bool(info.entity_registry_enabled_default)
        rec["entity_category"] = str(info.entity_category) if info.entity_category else ""

    if isinstance(info.platform_data, NumericSensorDataTemplateData):
        rec["numeric_sensor_key"] = info.platform_data.entity_description_key or ""
        rec["numeric_sensor_unit"] = info.platform_data.unit_of_measurement or ""

    tmpl = info.platform_data_template
    if isinstance(tmpl, CoverTiltDataTemplate):
        rec["cover_tilt_current"] = tmpl.current_tilt_value(info.platform_data).value_id
        rec["cover_tilt_target"] = tmpl.target_tilt_value(info.platform_data).value_id
    elif isinstance(tmpl, DynamicCurrentTempClimateDataTemplate):
        cur = tmpl.current_temperature_value(info.platform_data)
        rec["dynamic_current_temp"] = cur.value_id if cur else ""
    elif isinstance(tmpl, (FixedFanValueMappingDataTemplate, ConfigurableFanValueMappingDataTemplate)):
        fm = tmpl.get_fan_value_mapping(info.platform_data)
        if fm is not None:
            rec["fan_speeds"] = [[a, b] for a, b in fm.speeds]
            if fm.presets:
                rec["fan_presets"] = {str(k): v for k, v in sorted(fm.presets.items())}

    return rec


def run_fixture(driver, client, fixture_path: Path) -> dict:
    data = json.loads(fixture_path.read_text())
    node = Node(client, data)
    dev = MagicMock(id="dev-1", name=fixture_path.stem, name_by_user=None)
    discovered: dict[str, set[str]] = defaultdict(set)
    infos = list(async_discover_node_values(node, dev, discovered))
    non_sup = [i for i in infos if not i.discovery_suppressed]
    ep_map = endpoint_devices(node, non_sup)

    serialized = [serialize_info(driver, i) for i in infos]
    # Sort deterministically by (primary_value_id, platform, is_new, key/hint)
    serialized.sort(
        key=lambda r: (
            r["primary_value_id"],
            r["platform"],
            r["is_new"],
            r.get("entity_description_key", ""),
            r.get("platform_hint", ""),
            r.get("device_class", ""),
            tuple(r.get("states", [])),
        )
    )

    ep_out = {}
    for vid, ep_dev in sorted(ep_map.items()):
        if isinstance(ep_dev, EndpointGroup):
            ep_out[vid] = f"group:{ep_dev.id}:{ep_dev.label}"
        elif isinstance(ep_dev, Endpoint):
            ep_out[vid] = f"endpoint:{ep_dev.index}:{ep_dev.endpoint_label}"

    return {
        "fixture": fixture_path.name,
        "node_state": data,
        "discoveries": serialized,
        "endpoint_devices": ep_out,
    }


def main() -> None:
    out_path = Path(sys.argv[1])
    fixtures_dir = Path("tests/components/zwave_js/fixtures")
    client = MagicMock()
    driver = MagicMock()
    driver.controller.home_id = FAKE_HOME_ID

    cases = [run_fixture(driver, client, fixtures_dir / name) for name in CURATED_FIXTURES]
    out_path.parent.mkdir(parents=True, exist_ok=True)
    out_path.write_text(json.dumps({"home_id": FAKE_HOME_ID, "cases": cases}, indent=2) + "\n")
    total = sum(len(c["discoveries"]) for c in cases)
    print(f"wrote {len(cases)} fixtures ({total} discoveries) to {out_path}")


if __name__ == "__main__":
    main()
