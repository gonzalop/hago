"""Record image platform goldens: python tools/golden/platform_image.py <out.json>.

The access tokens are hex(getrandbits(256))[2:]; getrandbits is replaced
by a counter from 0x1000, so the tokens are 1000, 1001, ... in the order
the entities are created and async_update_token is called.
"""

import collections
from datetime import datetime
import itertools
from unittest.mock import patch

from platform_common import run

from homeassistant.components.image import ImageEntity, ImageEntityDescription
from homeassistant.components.image import entity as image_entity


class GoldenImage(ImageEntity):
    """ImageEntity that parses ISO strings for _attr_image_last_updated."""

    def __init__(self) -> None:
        self._client = None
        self.access_tokens = collections.deque(maxlen=2)
        self.async_update_token()

    @property
    def image_last_updated(self):
        v = self._attr_image_last_updated
        return datetime.fromisoformat(v) if isinstance(v, str) else v


SCENARIOS = [
    {
        "name": "states and attributes",
        "entities": [
            {"name": "Plain"},
            {"name": "Updated", "attrs": {"image_last_updated": "2026-06-15T12:00:00+00:00"}},
            {"name": "Offset", "attrs": {"image_last_updated": "2026-06-15T12:00:00.500000+02:00"}},
            {"name": "Picture", "attrs": {"entity_picture": "/local/img.png"}},
            {"description": {"key": "d", "name": "Desc", "icon": "mdi:image"}},
        ],
        "steps": [
            {"method": [0, "async_update_token", []]},
            {"method": [0, "async_update_token", []]},
            {"set": [0, {"image_last_updated": "2026-06-15T13:00:00+00:00"}]},
            {"set": [3, {"entity_picture": None}]},
            {"set": [1, {"available": False}]},
        ],
    },
    {
        "name": "snapshot",
        "entities": [
            {"name": "Bare"},
        ],
        "steps": [
            {"call": ["image", "snapshot", {"entity_id": "image.bare", "filename": "/nonexistent/snap.jpg"}]},
            {"call": ["image", "snapshot", {"entity_id": "image.bare"}]},
            {"call": ["image", "snapshot", {"entity_id": "image.bare", "filename": "/nonexistent/x.jpg", "extra": 1}]},
        ],
    },
]

if __name__ == "__main__":
    counter = itertools.count(0x1000)
    with patch.object(image_entity._RND, "getrandbits", side_effect=lambda _bits: next(counter)):
        run("image", GoldenImage, SCENARIOS, ImageEntityDescription)
