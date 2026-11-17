"""Record select platform goldens: python tools/golden/platform_select.py <out.json>."""

from platform_common import run

from homeassistant.components.select import SelectEntity, SelectEntityDescription

ABC = ["a", "b", "c"]
SEL = {"async_select_option": {}}


def call(service, entity_id, **data):
    return {"call": ["select", service, {"entity_id": entity_id, **data}]}


SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Cur", "attrs": {"options": ABC, "current_option": "b"}},
            {"name": "None", "attrs": {"options": ABC}},
            {"name": "Invalid", "attrs": {"options": ABC, "current_option": "z"}},
            {"name": "Desc", "attrs": {"current_option": "y"}, "description": {"key": "d", "options": ["x", "y"], "icon": "mdi:list"}},
            {"name": "Attr wins", "attrs": {"options": ["p"], "current_option": "p"}, "description": {"key": "d", "options": ["q"]}},
            {"name": "Empty", "attrs": {"options": [], "current_option": "a"}},
            {"name": "Extra", "attrs": {"options": ABC, "current_option": "a", "extra_state_attributes": {"k": 1}}},
        ],
        "steps": [
            {"set": [1, {"current_option": "c"}]},
            {"set": [0, {"options": ["a", "c"]}]},
            {"set": [2, {"options": ["z"]}]},
            {"set": [0, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {"name": "S", "attrs": {"options": ABC, "current_option": "b"}, "methods": SEL},
            {"name": "First", "attrs": {"options": ABC, "current_option": "a"}, "methods": SEL},
            {"name": "Last", "attrs": {"options": ABC, "current_option": "c"}, "methods": SEL},
            {"name": "Unset", "attrs": {"options": ABC}, "methods": SEL},
            {"name": "Bogus", "attrs": {"options": ABC, "current_option": "zz"}, "methods": SEL},
            {"name": "Empty", "attrs": {"options": []}, "methods": SEL},
            {"name": "Broken", "attrs": {"options": ABC, "current_option": "a"}, "raise": {"async_select_option": "boom"}},
            {"name": "Off", "attrs": {"options": ABC, "available": False}, "methods": SEL},
        ],
        "steps": [
            call("select_option", "select.s", option="c"),
            call("select_option", "select.s", option="zz"),
            call("select_option", "select.empty", option="a"),
            call("select_option", "select.s", option=5),
            call("select_option", "select.s", option=["a"]),
            call("select_option", "select.s"),
            call("select_option", "select.s", option="a", cycle=True),
            call("select_option", "select.broken", option="b"),
            call("select_first", "select.s"),
            call("select_last", "select.s"),
            call("select_first", "select.empty"),
            call("select_last", "select.empty"),
            call("select_first", "select.s", cycle=True),
            call("select_next", ["select.s", "select.first", "select.last", "select.unset", "select.bogus"]),
            call("select_next", ["select.s", "select.first", "select.last", "select.unset", "select.bogus"], cycle=False),
            call("select_previous", ["select.s", "select.first", "select.last", "select.unset", "select.bogus"]),
            call("select_previous", ["select.s", "select.first", "select.last", "select.unset", "select.bogus"], cycle=False),
            call("select_next", "select.empty"),
            call("select_previous", "select.empty", cycle=False),
            call("select_next", "select.s", cycle="yes"),
            call("select_next", "select.s", cycle=1),
            call("select_previous", "select.s", cycle=None),
            call("select_next", "select.off"),
            call("select_next", "all"),
            {"set": [0, {"current_option": "c"}]},
            call("select_next", "select.s", cycle=False),
            call("select_next", "select.s"),
        ],
    },
]

if __name__ == "__main__":
    run("select", SelectEntity, SCENARIOS, SelectEntityDescription)
