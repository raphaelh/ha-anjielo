"""The activity list view refuses a malformed ?before= (400) instead of failing (500)."""

from __future__ import annotations

import pytest

from custom_components.anjielo.views import LIST_URL

from .test_activity import freezer, media  # noqa: F401 - fixtures
from .test_anjielo import _setup


@pytest.mark.parametrize(
    "before",
    ["not-a-date", "2026-11-30T10:00:00"],  # unreadable, no time zone
)
async def test_bad_before_refused(hass, fake_bridge, media, freezer, hass_client, before) -> None:  # noqa: F811
    await _setup(hass, fake_bridge)
    client = await hass_client()
    resp = await client.get(LIST_URL, params={"before": before})
    assert resp.status == 400


async def test_before_with_time_zone_accepted(hass, fake_bridge, media, freezer, hass_client) -> None:  # noqa: F811
    await _setup(hass, fake_bridge)
    client = await hass_client()
    resp = await client.get(LIST_URL, params={"before": "2026-11-30T10:00:00+01:00"})
    assert resp.status == 200
