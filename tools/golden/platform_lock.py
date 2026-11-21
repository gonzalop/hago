"""Record lock platform goldens: python tools/golden/platform_lock.py <out.json>.

The default code comes from the entity registry options ({"options": ...}
steps), so the entities that use it have a unique_id.
"""

from platform_common import run

from homeassistant.components.lock import LockEntity, LockEntityDescription, LockEntityFeature


class Lock(LockEntity):
    """LockEntity with the spec's int features as LockEntityFeature (HA tests `in`)."""

    @property
    def supported_features(self) -> LockEntityFeature:
        return LockEntityFeature(self._attr_supported_features)


LOCKED = {"is_locked": True}
UNLOCKED = {"is_locked": False}
METHODS = {"async_lock": LOCKED, "async_unlock": UNLOCKED, "async_open": {"is_open": True}}
CODE = r"^\d{4}$"

SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Locked", "attrs": {"is_locked": True, "changed_by": "keypad"}},
            {"name": "Unlocked", "attrs": {"is_locked": False, "code_format": CODE}},
            {"name": "Unknown"},
            {"name": "Busy", "attrs": {"is_locked": True, "is_jammed": True, "is_opening": True,
                                       "is_locking": True, "is_open": True, "is_unlocking": True}},
            {"name": "Desc", "attrs": {"is_locked": False}, "description": {"key": "d", "icon": "mdi:lock"}},
        ],
        "steps": [
            {"set": [3, {"is_jammed": False}]},
            {"set": [3, {"is_opening": False}]},
            {"set": [3, {"is_locking": False}]},
            {"set": [3, {"is_open": False}]},
            {"set": [3, {"is_unlocking": False}]},
            {"set": [3, {"is_locked": None, "is_unlocking": None}]},
            {"set": [0, {"changed_by": None, "code_format": ""}]},
            {"set": [0, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {"name": "Front", "attrs": {"is_locked": False, "supported_features": 1}, "methods": METHODS},
            {"name": "Coded", "unique_id": "coded", "attrs": {"is_locked": False, "code_format": CODE},
             "methods": METHODS},
            {"name": "Bare", "attrs": {"is_locked": True, "supported_features": 1}},
            {"name": "Broken", "attrs": {"is_locked": True}, "raise": {"async_unlock": "boom"}},
            {"name": "Free", "unique_id": "free", "attrs": {"is_locked": True}, "methods": METHODS},
        ],
        "steps": [
            {"call": ["lock", "unlock", {"entity_id": "lock.front"}]},
            {"call": ["lock", "lock", {"entity_id": "lock.front", "code": "abc"}]},
            {"call": ["lock", "open", {"entity_id": "lock.front", "code": ""}]},
            {"call": ["lock", "open", {"entity_id": "lock.coded"}]},
            {"call": ["lock", "lock", {"entity_id": "lock.coded"}]},
            {"call": ["lock", "lock", {"entity_id": "lock.coded", "code": "12"}]},
            {"call": ["lock", "lock", {"entity_id": "lock.coded", "code": 1234}]},
            {"call": ["lock", "unlock", {"entity_id": "lock.coded", "code": "12345"}]},
            {"options": [1, "lock", {"default_code": "99"}]},
            {"call": ["lock", "unlock", {"entity_id": "lock.coded"}]},
            {"options": [1, "lock", {"default_code": "9999"}]},
            {"call": ["lock", "unlock", {"entity_id": "lock.coded"}]},
            {"call": ["lock", "lock", {"entity_id": "lock.coded", "code": ""}]},
            {"call": ["lock", "lock", {"entity_id": "lock.coded", "code": "4321"}]},
            {"options": [1, "lock", {"default_code": ""}]},
            {"call": ["lock", "lock", {"entity_id": "lock.coded"}]},
            {"options": [4, "lock", {"default_code": "1111"}]},
            {"call": ["lock", "unlock", {"entity_id": "lock.free"}]},
            {"call": ["lock", "unlock", {"entity_id": "lock.bare"}]},
            {"call": ["lock", "open", {"entity_id": "lock.bare"}]},
            {"call": ["lock", "unlock", {"entity_id": "lock.broken"}]},
            {"call": ["lock", "lock", {"entity_id": "all"}]},
        ],
    },
]

if __name__ == "__main__":
    run("lock", Lock, SCENARIOS, LockEntityDescription)
