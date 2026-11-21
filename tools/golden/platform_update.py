"""Record update platform goldens: python tools/golden/platform_update.py <out.json>.

Calls are recorded with their arguments by name (run(..., bind=True)): HA
passes version and backup positionally to async_install.
"""

from platform_common import run

from homeassistant.components.update import UpdateEntity, UpdateEntityDescription, UpdateEntityFeature


class Update(UpdateEntity):
    """UpdateEntity with the spec's int features as UpdateEntityFeature (HA tests `in`)."""

    @property
    def supported_features(self) -> UpdateEntityFeature:
        return UpdateEntityFeature(self._attr_supported_features)


V1 = {"installed_version": "1.0.0", "latest_version": "1.1.0"}

SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Current", "attrs": {"installed_version": "1.0.0", "latest_version": "1.0.0"}},
            {"name": "Newer", "attrs": {**V1, "title": "Firmware", "release_url": "https://example.com/r",
                                        "release_summary": "é" * 300, "auto_update": True}},
            {"name": "Older", "attrs": {"installed_version": "2.0", "latest_version": "1.0"}},
            {"name": "Unknown", "attrs": {"installed_version": "1.0"}},
            {"name": "Special", "attrs": {"installed_version": "1.0", "latest_version": "dev"}},
            {"name": "Special same", "attrs": {"installed_version": "latest", "latest_version": "stable"}},
            {"name": "Odd", "attrs": {"installed_version": "1.0", "latest_version": "abc"}},
            {"name": "Progress", "attrs": {**V1, "supported_features": 4, "in_progress": True,
                                           "update_percentage": 42.5}},
            {"name": "No progress", "attrs": {**V1, "in_progress": True, "update_percentage": 10}},
            {"name": "Desc", "attrs": V1,
             "description": {"key": "d", "device_class": "firmware", "display_precision": 2}},
            {"name": "Precision", "attrs": {**V1, "display_precision": 1},
             "description": {"key": "d", "display_precision": 3}},
        ],
        "steps": [
            {"set": [1, {"latest_version": "1.0.0"}]},
            {"set": [1, {"installed_version": None}]},
            {"set": [7, {"in_progress": False}]},
            {"set": [7, {"in_progress": None}]},
            {"set": [7, {"in_progress": True, "update_percentage": 100}]},
            {"set": [3, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {"name": "Full", "attrs": {**V1, "supported_features": 15},
             "methods": {"async_install": {"installed_version": "1.1.0"}}},
            {"name": "Basic", "attrs": {"installed_version": "1.0", "latest_version": "2.0", "supported_features": 1},
             "methods": {"async_install": {}}},
            {"name": "Bare", "attrs": {**V1, "supported_features": 1}},
            {"name": "Auto", "attrs": {**V1, "auto_update": True}},
            {"name": "No install", "attrs": V1},
            {"name": "Broken", "attrs": {**V1, "supported_features": 1}, "raise": {"async_install": "boom"}},
            {"name": "Busy", "attrs": {**V1, "supported_features": 5, "in_progress": True},
             "methods": {"async_install": {}}},
            {"name": "Busy none", "attrs": {**V1, "supported_features": 5, "in_progress": None},
             "methods": {"async_install": {}}},
            {"name": "Unknown", "attrs": {"installed_version": "1.0", "supported_features": 1},
             "methods": {"async_install": {}}},
        ],
        "steps": [
            {"call": ["update", "install", {"entity_id": "update.full"}]},
            {"call": ["update", "install", {"entity_id": "update.full"}]},
            {"call": ["update", "install", {"entity_id": "update.full", "version": "0.9", "backup": "yes"}]},
            {"call": ["update", "install", {"entity_id": "update.basic", "version": "1.5"}]},
            {"call": ["update", "install", {"entity_id": "update.basic", "backup": True}]},
            {"call": ["update", "install", {"entity_id": "update.basic"}]},
            {"call": ["update", "install", {"entity_id": "update.bare"}]},
            {"call": ["update", "install", {"entity_id": "update.no_install"}]},
            {"call": ["update", "install", {"entity_id": "update.broken"}]},
            {"call": ["update", "install", {"entity_id": "update.busy"}]},
            {"call": ["update", "install", {"entity_id": "update.busy_none"}]},
            {"call": ["update", "install", {"entity_id": "update.unknown"}]},
            {"call": ["update", "install", {"entity_id": "update.unknown", "version": "2.0"}]},
            {"call": ["update", "skip", {"entity_id": "update.basic"}]},
            {"set": [1, {"latest_version": "3.0"}]},
            {"call": ["update", "skip", {"entity_id": "update.basic"}]},
            {"call": ["update", "clear_skipped", {"entity_id": "update.basic"}]},
            {"call": ["update", "skip", {"entity_id": "update.basic"}]},
            {"set": [1, {"installed_version": "3.0"}]},
            {"call": ["update", "skip", {"entity_id": "update.basic"}]},
            {"call": ["update", "skip", {"entity_id": "update.auto"}]},
            {"call": ["update", "clear_skipped", {"entity_id": "update.auto"}]},
            {"call": ["update", "skip", {"entity_id": "update.unknown"}]},
            {"call": ["update", "skip", {"entity_id": "update.no_install"}]},
            {"call": ["update", "skip", {"entity_id": "all"}]},
        ],
    },
]

if __name__ == "__main__":
    run("update", Update, SCENARIOS, UpdateEntityDescription, bind=True)
