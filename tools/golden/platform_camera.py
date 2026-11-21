"""Record camera platform goldens: python tools/golden/platform_camera.py <out.json>.

The access tokens are hex(getrandbits(256))[2:]; getrandbits is replaced
by a counter from 0x1000, so the tokens are 1000, 1001, ... in the order
the entities are created and async_update_token is called.
"""

import itertools
from unittest.mock import patch

from platform_common import run

from homeassistant.components.camera import Camera, CameraEntityDescription, CameraEntityFeature
from homeassistant.components.camera import entity as camera_entity


class GoldenCamera(Camera):
    """Camera whose JSON supported_features is the CameraEntityFeature flag."""

    @property
    def supported_features(self) -> CameraEntityFeature:
        return CameraEntityFeature(self._attr_supported_features)


SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Plain"},
            {"name": "Full", "attrs": {"brand": "Acme", "model": "C1", "motion_detection_enabled": True,
                                       "supported_features": 3}},
            {"name": "Empty brand", "attrs": {"brand": "", "model": "", "motion_detection_enabled": False}},
            {"name": "Rec", "attrs": {"is_recording": True, "is_streaming": True}},
            {"name": "Stream", "attrs": {"is_streaming": True}},
            {"name": "Picture", "attrs": {"entity_picture": "/local/cam.png"}},
            {"name": "Off", "attrs": {"is_on": False}},
            {"description": {"key": "d", "name": "Desc", "icon": "mdi:cctv"}},
        ],
        "steps": [
            {"method": [0, "async_update_token", []]},
            {"method": [0, "async_update_token", []]},
            {"set": [0, {"is_recording": True}]},
            {"set": [0, {"is_recording": False, "model": "M2"}]},
            {"set": [5, {"entity_picture": None}]},
            {"set": [6, {"is_on": True}]},
            {"set": [1, {"available": False}]},
        ],
    },
    {
        "name": "services",
        "entities": [
            {"name": "Cam", "methods": {"async_turn_on": {"is_on": True}, "async_turn_off": {"is_on": False},
                                       "async_enable_motion_detection": {"motion_detection_enabled": True}},
             "raise": {"async_disable_motion_detection": "nope"}},
            {"name": "Bare"},
        ],
        "steps": [
            {"call": ["camera", "turn_off", {"entity_id": "camera.cam"}]},
            {"call": ["camera", "turn_on", {"entity_id": "camera.cam"}]},
            {"call": ["camera", "turn_off", {"entity_id": "camera.bare"}]},
            {"call": ["camera", "turn_on", {"entity_id": "camera.bare"}]},
            {"call": ["camera", "enable_motion_detection", {"entity_id": "camera.cam"}]},
            {"call": ["camera", "disable_motion_detection", {"entity_id": "camera.cam"}]},
            {"call": ["camera", "enable_motion_detection", {"entity_id": "camera.bare"}]},
            {"call": ["camera", "snapshot", {"entity_id": "camera.cam", "filename": "/nonexistent/snap.jpg"}]},
            {"call": ["camera", "snapshot",
                      {"entity_id": "camera.cam", "filename": "/nonexistent/{{ 'a' ~ 'b' }}.jpg"}]},
            {"call": ["camera", "snapshot", {"entity_id": "camera.cam", "filename": "{{ x"}]},
            {"call": ["camera", "snapshot", {"entity_id": "camera.cam"}]},
            {"call": ["camera", "play_stream", {"entity_id": "camera.cam", "media_player": "media_player.tv"}]},
            {"call": ["camera", "play_stream", {"entity_id": "camera.cam", "media_player": "light.tv"}]},
            {"call": ["camera", "play_stream",
                      {"entity_id": "camera.cam", "media_player": "media_player.tv", "format": "mp4"}]},
            {"call": ["camera", "record", {"entity_id": "camera.cam", "filename": "/nonexistent/r.mp4"}]},
            {"call": ["camera", "record",
                      {"entity_id": "camera.cam", "filename": "/nonexistent/r.mp4", "duration": "x"}]},
        ],
    },
]

if __name__ == "__main__":
    counter = itertools.count(0x1000)
    with patch.object(camera_entity._RND, "getrandbits", side_effect=lambda _bits: next(counter)):
        run("camera", GoldenCamera, SCENARIOS, CameraEntityDescription)
