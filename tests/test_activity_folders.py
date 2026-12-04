"""Activity photos: one folder per intercom, so that intercoms never purge each other's photos."""

from __future__ import annotations

from datetime import timedelta
from pathlib import Path

import pytest
from homeassistant.core import HomeAssistant
from homeassistant.util import dt as dt_util

from custom_components.anjielo.activity import ActivityLog, thumb_of

from .conftest import FakeBridge
from .test_anjielo import _setup


@pytest.fixture
def media(hass: HomeAssistant, tmp_path: Path) -> Path:
    hass.config.media_dirs = {"local": str(tmp_path)}
    return tmp_path / "anjielo" / "pictures"


def _log(hass: HomeAssistant) -> ActivityLog:
    return hass.config_entries.async_entries("anjielo")[0].runtime_data.activity


async def test_photos_in_the_intercom_folder(hass, fake_bridge: FakeBridge, media) -> None:
    await _setup(hass, fake_bridge)
    log = _log(hass)
    assert log.dir == media / "devtest"


async def test_purge_only_its_own_folder(hass, fake_bridge: FakeBridge, media) -> None:
    """Another intercom's day folders (and anything else) are left alone."""
    await _setup(hass, fake_bridge)
    old = (dt_util.now().date() - timedelta(days=40)).isoformat()
    (media / "devtest" / old).mkdir(parents=True)
    (media / "other_intercom" / old).mkdir(parents=True)
    await _log(hass).async_purge()
    assert not (media / "devtest" / old).exists()
    assert (media / "other_intercom" / old).is_dir()


async def test_photos_of_older_releases_move_to_the_intercom_folder(
    hass, fake_bridge: FakeBridge, media, hass_storage
) -> None:
    """Logs written before the per-intercom folders point at <date>/<name>.jpg:
    the files move under the intercom's folder and the log follows."""
    day = dt_util.now().date().isoformat()
    (media / day).mkdir(parents=True)
    (media / day / "101010_doorbell.jpg").write_bytes(b"jpg")
    (media / day / "101010_doorbell.thumb.jpg").write_bytes(b"thumb")
    hass_storage["anjielo_activity_devtest"] = {
        "version": 1,
        "key": "anjielo_activity_devtest",
        "data": {
            "lines": [
                {
                    "id": "l1",
                    "time": dt_util.utcnow().isoformat(),
                    "kind": "doorbell",
                    "photos": [f"{day}/101010_doorbell.jpg", f"{day}/missing.jpg"],
                }
            ]
        },
    }
    await _setup(hass, fake_bridge)
    line = _log(hass).lines[0]
    moved = f"devtest/{day}/101010_doorbell.jpg"
    assert line["photos"] == [moved, f"devtest/{day}/missing.jpg"]
    assert (media / moved).read_bytes() == b"jpg"
    assert (media / thumb_of(moved)).read_bytes() == b"thumb"
    assert not (media / day).exists()  # empty old day folder removed
