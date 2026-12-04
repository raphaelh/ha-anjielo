"""Detection zones: the anjielo.set_detection_zones service and the zone card's picture."""

from __future__ import annotations

import pytest
import voluptuous as vol
from homeassistant.core import HomeAssistant
from homeassistant.exceptions import HomeAssistantError, ServiceValidationError

from custom_components.anjielo import LOCALE_URL, ZONE_CARD_URL, _card_digest
from custom_components.anjielo.const import DOMAIN
from custom_components.anjielo.zones import SNAPSHOT_URL

from .conftest import FakeBridge
from .test_anjielo import _eid, _setup

A = [10, 10, 50, 10, 90, 10, 90, 50, 90, 90, 50, 90, 10, 90, 10, 50]
B = [40, 30, 50, 30, 60, 30, 60, 50, 60, 70, 50, 70, 40, 70, 40, 50]


async def _set(hass: HomeAssistant, data: dict) -> dict:
    return await hass.services.async_call(
        DOMAIN, "set_detection_zones", data, blocking=True, return_response=True
    )


async def test_set_zones(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    await _setup(hass, fake_bridge)
    resp = await _set(hass, {"zones": [{"points": A}, {"points": B}]})
    assert fake_bridge.zone_bodies == [{"zones": [{"points": A}, {"points": B}]}]
    assert resp == {"zones": [{"ispoly": 0, "points": A}, {"ispoly": 0, "points": B}]}
    assert fake_bridge.commands == []  # not a plain command


async def test_set_zones_for_an_entity(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    await _setup(hass, fake_bridge)
    eid = _eid(hass, "switch", "motion_detection")
    await _set(hass, {"zones": [{"points": A}], "entity_id": eid})
    assert len(fake_bridge.zone_bodies) == 1
    with pytest.raises(ServiceValidationError) as err:
        await _set(hass, {"zones": [{"points": A}], "entity_id": "light.kitchen"})
    assert err.value.translation_key == "no_intercom"


@pytest.mark.parametrize(
    "zones",
    [
        [],
        [{"points": [30, 30, 70, 30, 70, 70, 30, 70]}],  # 4 vertices: the intercom clears the zone
        [{"points": [101, *A[1:]]}],
        [{"points": [-1, *A[1:]]}],
        [{"points": [10.5, *A[1:]]}],
        [{"points": A}] * 5,
    ],
)
async def test_invalid_zones_not_sent(hass: HomeAssistant, fake_bridge: FakeBridge, zones: list) -> None:
    await _setup(hass, fake_bridge)
    with pytest.raises(vol.Invalid):
        await _set(hass, {"zones": zones})
    assert fake_bridge.zone_bodies == []


@pytest.mark.parametrize("status", [503, 504])
async def test_set_zones_bridge_error(hass: HomeAssistant, fake_bridge: FakeBridge, status: int) -> None:
    await _setup(hass, fake_bridge)
    fake_bridge.zone_status = status
    with pytest.raises(HomeAssistantError) as err:
        await _set(hass, {"zones": [{"points": A}]})
    assert err.value.translation_key == "zones_not_saved"
    assert err.value.translation_placeholders["error"]


async def test_snapshot_view(
    hass: HomeAssistant, fake_bridge: FakeBridge, hass_client, hass_client_no_auth
) -> None:
    await _setup(hass, fake_bridge)
    anon = await hass_client_no_auth()
    assert (await anon.get(SNAPSHOT_URL)).status == 401

    client = await hass_client()
    resp = await client.get(SNAPSHOT_URL)
    assert resp.status == 503  # intercom offline: the card falls back
    fake_bridge.snapshot = b"\xff\xd8live"
    resp = await client.get(SNAPSHOT_URL, params={"entity_id": _eid(hass, "switch", "motion_detection")})
    assert resp.status == 200
    assert resp.headers["Content-Type"] == "image/jpeg"
    assert await resp.read() == b"\xff\xd8live"
    assert fake_bridge.snapshots == 2


async def test_zone_card_served(hass: HomeAssistant, fake_bridge: FakeBridge, hass_client) -> None:
    await _setup(hass, fake_bridge)
    client = await hass_client()
    resp = await client.get(ZONE_CARD_URL)
    assert resp.status == 200
    assert "anjielo-zone-card" in await resp.text()


async def test_shared_locale_module_served(hass: HomeAssistant, fake_bridge: FakeBridge, hass_client) -> None:
    """The cards import anjielo-locale.js next to them, with their own ?v=."""
    await _setup(hass, fake_bridge)
    client = await hass_client()
    resp = await client.get(LOCALE_URL)
    assert resp.status == 200
    assert "export function formatTime" in await resp.text()


def test_card_version_covers_the_shared_module(tmp_path) -> None:
    """A change to the shared module changes every card's ?v= (browsers reload them)."""
    (tmp_path / "card.js").write_text("card")
    (tmp_path / "anjielo-locale.js").write_text("v1")
    before = _card_digest(tmp_path, "card.js")
    (tmp_path / "anjielo-locale.js").write_text("v2")
    assert _card_digest(tmp_path, "card.js") != before
