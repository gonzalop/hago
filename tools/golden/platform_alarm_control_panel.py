"""Record alarm_control_panel platform goldens: python tools/golden/platform_alarm_control_panel.py <out.json>.

Calls are recorded with their arguments by name (bind=True):
async_handle_alarm_* passes code positionally while async_alarm_trigger
receives call.data as keyword arguments.
"""

from platform_common import run

from homeassistant.components.alarm_control_panel import (
    AlarmControlPanelEntity,
    AlarmControlPanelEntityDescription,
    AlarmControlPanelEntityFeature,
)


class Alarm(AlarmControlPanelEntity):
    """AlarmControlPanelEntity with int features as AlarmControlPanelEntityFeature."""

    @property
    def supported_features(self) -> AlarmControlPanelEntityFeature:
        return AlarmControlPanelEntityFeature(self._attr_supported_features)


ALL = 63
METHODS = {
    "async_alarm_disarm": {"alarm_state": "disarmed"},
    "async_alarm_arm_home": {"alarm_state": "armed_home"},
    "async_alarm_arm_away": {"alarm_state": "armed_away"},
    "async_alarm_arm_night": {"alarm_state": "armed_night"},
    "async_alarm_arm_vacation": {"alarm_state": "armed_vacation"},
    "async_alarm_arm_custom_bypass": {"alarm_state": "armed_custom_bypass"},
    "async_alarm_trigger": {"alarm_state": "triggered"},
}

SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Unknown"},
            {
                "name": "Main",
                "attrs": {
                    "alarm_state": "disarmed",
                    "code_format": "number",
                    "changed_by": "keypad",
                    "code_arm_required": False,
                    "supported_features": ALL,
                },
            },
            {
                "name": "Desc",
                "attrs": {"alarm_state": "armed_home"},
                "description": {"key": "d", "icon": "mdi:shield"},
            },
        ],
        "steps": [
            {"set": [1, {"alarm_state": "arming"}]},
            {"set": [1, {"alarm_state": "armed_away"}]},
            {"set": [1, {"alarm_state": "pending"}]},
            {"set": [1, {"alarm_state": "triggered"}]},
            {"set": [1, {"alarm_state": "disarming"}]},
            {"set": [1, {"alarm_state": "armed_night", "code_format": "text"}]},
            {"set": [1, {"alarm_state": "armed_vacation", "code_arm_required": True}]},
            {"set": [1, {"alarm_state": "armed_custom_bypass", "changed_by": None, "code_format": None}]},
            {"set": [1, {"alarm_state": None}]},
            {"set": [0, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {
                "name": "Full",
                "unique_id": "full",
                "attrs": {"alarm_state": "disarmed", "supported_features": ALL, "code_arm_required": True},
                "methods": METHODS,
            },
            {
                "name": "NoCode",
                "unique_id": "nocode",
                "attrs": {"alarm_state": "disarmed", "supported_features": ALL, "code_arm_required": False},
                "methods": METHODS,
            },
            {
                "name": "HomeOnly",
                "attrs": {"alarm_state": "disarmed", "supported_features": 1, "code_arm_required": False},
                "methods": METHODS,
            },
            {
                "name": "Bare",
                "attrs": {"alarm_state": "disarmed", "supported_features": ALL, "code_arm_required": False},
            },
            {
                "name": "BareReq",
                "attrs": {"alarm_state": "disarmed", "supported_features": ALL, "code_arm_required": True},
            },
            {
                "name": "Broken",
                "attrs": {"alarm_state": "armed_away", "supported_features": ALL, "code_arm_required": False},
                "raise": {"async_alarm_disarm": "boom"},
            },
        ],
        "steps": [
            {"call": ["alarm_control_panel", "alarm_arm_home", {"entity_id": "alarm_control_panel.full"}]},
            {"call": ["alarm_control_panel", "alarm_arm_home", {"entity_id": "alarm_control_panel.full", "code": ""}]},
            {"call": ["alarm_control_panel", "alarm_arm_home", {"entity_id": "alarm_control_panel.full", "code": "1234"}]},
            {"call": ["alarm_control_panel", "alarm_arm_away", {"entity_id": "alarm_control_panel.full", "code": 5678}]},
            {"call": ["alarm_control_panel", "alarm_arm_away", {"entity_id": "alarm_control_panel.full", "code": None}]},
            {"call": ["alarm_control_panel", "alarm_disarm", {"entity_id": "alarm_control_panel.full"}]},
            {"call": ["alarm_control_panel", "alarm_disarm", {"entity_id": "alarm_control_panel.full", "code": ""}]},
            {"options": [0, "alarm_control_panel", {"default_code": "9999"}]},
            {"call": ["alarm_control_panel", "alarm_arm_night", {"entity_id": "alarm_control_panel.full"}]},
            {"call": ["alarm_control_panel", "alarm_arm_vacation", {"entity_id": "alarm_control_panel.full", "code": ""}]},
            {"call": ["alarm_control_panel", "alarm_arm_custom_bypass", {"entity_id": "alarm_control_panel.full", "code": "1111"}]},
            {"call": ["alarm_control_panel", "alarm_disarm", {"entity_id": "alarm_control_panel.full"}]},
            {"call": ["alarm_control_panel", "alarm_trigger", {"entity_id": "alarm_control_panel.full"}]},
            {"call": ["alarm_control_panel", "alarm_trigger", {"entity_id": "alarm_control_panel.full", "code": ""}]},
            {"call": ["alarm_control_panel", "alarm_trigger", {"entity_id": "alarm_control_panel.full", "code": "2222"}]},
            {"options": [0, "alarm_control_panel", {"default_code": ""}]},
            {"call": ["alarm_control_panel", "alarm_arm_home", {"entity_id": "alarm_control_panel.full"}]},
            {"call": ["alarm_control_panel", "alarm_arm_home", {"entity_id": "alarm_control_panel.nocode"}]},
            {"call": ["alarm_control_panel", "alarm_arm_away", {"entity_id": "alarm_control_panel.nocode", "code": ""}]},
            {"options": [1, "alarm_control_panel", {"default_code": "8888"}]},
            {"call": ["alarm_control_panel", "alarm_arm_night", {"entity_id": "alarm_control_panel.nocode"}]},
            {"call": ["alarm_control_panel", "alarm_arm_home", {"entity_id": "alarm_control_panel.homeonly"}]},
            {"call": ["alarm_control_panel", "alarm_arm_away", {"entity_id": "alarm_control_panel.homeonly"}]},
            {"call": ["alarm_control_panel", "alarm_trigger", {"entity_id": "alarm_control_panel.homeonly"}]},
            {"call": ["alarm_control_panel", "alarm_disarm", {"entity_id": "alarm_control_panel.bare"}]},
            {"call": ["alarm_control_panel", "alarm_arm_home", {"entity_id": "alarm_control_panel.barereq"}]},
            {"call": ["alarm_control_panel", "alarm_disarm", {"entity_id": "alarm_control_panel.broken"}]},
            {"call": ["alarm_control_panel", "alarm_trigger", {"entity_id": "all", "code": "0000"}]},
        ],
    },
]

if __name__ == "__main__":
    run("alarm_control_panel", Alarm, SCENARIOS, AlarmControlPanelEntityDescription, bind=True)
