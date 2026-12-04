"""Detection zones (DP 239): the anjielo.set_detection_zones service and the
zone card's picture.

service anjielo.set_detection_zones {"zones": [{"points": [16 integers]}, …], "entity_id"?}
  1 to 4 zones of 8 vertices (x1, y1, …, x8, y8), integers 0-100 (% of the
  picture), any order. Checked here as well as by the bridge: the intercom
  silently clears a zone it does not like. entity_id: any entity of the
  intercom (default: the first one). Returns {"zones": [...]} as the intercom
  echoed them (it rounds some x by 1).

GET /api/anjielo/snapshot   (Home Assistant auth)
    ?entity_id=  any entity of the intercom (default: the first one)
  -> a JPEG taken from the live stream now. Opening the media also brings
     DP 239 (it comes in the DP burst), so the zone sensor is read again.
     503 when the intercom is offline.
"""

from __future__ import annotations

from typing import Any

import voluptuous as vol
from aiohttp import web
from homeassistant.components.http import HomeAssistantView
from homeassistant.core import HomeAssistant, ServiceCall, ServiceResponse, SupportsResponse
from homeassistant.exceptions import HomeAssistantError, ServiceValidationError
from homeassistant.helpers import config_validation as cv

from .api import AnjieloError
from .const import DOMAIN
from .views import _bridge_for

SERVICE_SET_ZONES = "set_detection_zones"
SNAPSHOT_URL = "/api/anjielo/snapshot"
MAX_ZONES = 4
ZONE_VALUES = 16  # 8 vertices

_COORD = vol.All(vol.Coerce(int, msg="integer expected"), vol.Range(min=0, max=100))


def _integer(value: Any) -> Any:
    # vol.Coerce(int) would turn 10.5 into 10: refuse anything but a whole number.
    if isinstance(value, bool) or not isinstance(value, (int, float, str)):
        raise vol.Invalid("integer expected")
    if isinstance(value, float) and not value.is_integer():
        raise vol.Invalid("integer expected")
    return value


ZONE_SCHEMA = vol.Schema(
    {
        vol.Required("points"): vol.All(
            [vol.All(_integer, _COORD)],
            vol.Length(min=ZONE_VALUES, max=ZONE_VALUES, msg="8 vertices (16 values) expected"),
        )
    }
)

SERVICE_SCHEMA = vol.Schema(
    {
        vol.Required("zones"): vol.All(
            [ZONE_SCHEMA], vol.Length(min=1, max=MAX_ZONES, msg="1 to 4 zones expected")
        ),
        vol.Optional("entity_id"): cv.entity_id,
    }
)


def bridge_for(hass: HomeAssistant, entity_id: str | None) -> Any:
    """The bridge of an intercom entity, the first one without entity_id;
    None if there is none."""
    if entity_id:
        return _bridge_for(hass, entity_id)
    entries = hass.config_entries.async_loaded_entries(DOMAIN)
    return entries[0].runtime_data if entries else None


def register_zones(hass: HomeAssistant) -> None:
    async def set_zones(call: ServiceCall) -> ServiceResponse:
        bridge = bridge_for(hass, call.data.get("entity_id"))
        if bridge is None:
            raise ServiceValidationError(translation_domain=DOMAIN, translation_key="no_intercom")
        try:
            zones = await bridge.api.set_detection_zones(
                [{"points": z["points"]} for z in call.data["zones"]]
            )
        except AnjieloError as err:
            raise HomeAssistantError(
                translation_domain=DOMAIN,
                translation_key="zones_not_saved",
                translation_placeholders={"error": str(err)},
            ) from err
        return {"zones": zones}

    hass.services.async_register(
        DOMAIN,
        SERVICE_SET_ZONES,
        set_zones,
        schema=SERVICE_SCHEMA,
        supports_response=SupportsResponse.OPTIONAL,
    )
    hass.http.register_view(SnapshotView())


class SnapshotView(HomeAssistantView):
    url = SNAPSHOT_URL
    name = "api:anjielo:snapshot"
    requires_auth = True

    async def get(self, request: web.Request) -> web.Response:
        hass: HomeAssistant = request.app["hass"]
        bridge = bridge_for(hass, request.query.get("entity_id"))
        if bridge is None:
            return self.json_message("No intercom", 404)
        try:
            jpeg = await bridge.api.snapshot()
        except AnjieloError as err:
            return self.json_message(str(err), 503)
        return web.Response(body=jpeg, content_type="image/jpeg", headers={"Cache-Control": "no-store"})
