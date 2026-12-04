"""Home Assistant integration for the Anjielo video intercom (100% local, via the Anjielo bridge).

The bridge holds the device's ONLY local session. This integration reads the
bridge's API (state, events over SSE, commands) and hands the bridge's RTSP
stream to HA for the camera. It also serves a dashboard card to answer the
intercom (www/anjielo-talk-card.js: video, sound and microphone over HA's own
WebRTC, on the "Talk" camera).
"""

from __future__ import annotations

import hashlib
from pathlib import Path

from homeassistant.components.frontend import add_extra_js_url
from homeassistant.components.http import StaticPathConfig
from homeassistant.config_entries import ConfigEntry
from homeassistant.const import CONF_API_TOKEN, CONF_HOST, CONF_PORT
from homeassistant.core import HomeAssistant
from homeassistant.exceptions import ConfigEntryAuthFailed, ConfigEntryNotReady
from homeassistant.helpers import config_validation as cv
from homeassistant.helpers import device_registry as dr
from homeassistant.helpers.aiohttp_client import async_get_clientsession
from homeassistant.helpers.typing import ConfigType

from .activity import ActivityLog
from .api import (
    AnjieloApi,
    AnjieloAuthError,
    AnjieloError,
    AnjieloVersionError,
    check_api_version,
)
from .bridge import AnjieloBridge
from .const import (
    API_VERSION,
    CONF_KEEP_DAYS,
    CONF_RTSP_PORT,
    DEFAULT_KEEP_DAYS,
    DEFAULT_RTSP_PORT,
    DOMAIN,
    PLATFORMS,
)
from .views import register_views
from .zones import register_zones

type AnjieloConfigEntry = ConfigEntry[AnjieloBridge]

CONFIG_SCHEMA = cv.config_entry_only_config_schema(DOMAIN)

CARD_URL = "/anjielo/anjielo-talk-card.js"
ACTIVITY_CARD_URL = "/anjielo/anjielo-activity-card.js"
ZONE_CARD_URL = "/anjielo/anjielo-zone-card.js"
CARDS = {
    CARD_URL: "anjielo-talk-card.js",
    ACTIVITY_CARD_URL: "anjielo-activity-card.js",
    ZONE_CARD_URL: "anjielo-zone-card.js",
}
# Imported by every card from next to it (dates, times and numbers in the
# formats of the user's profile), with the card's own ?v=.
LOCALE_URL = "/anjielo/anjielo-locale.js"
LOCALE_FILE = "anjielo-locale.js"


def _card_digest(www: Path, name: str) -> str:
    """Version of a card: its file and the shared module it imports."""
    h = hashlib.sha256((www / name).read_bytes())
    h.update((www / LOCALE_FILE).read_bytes())
    return h.hexdigest()[:12]


async def async_setup(hass: HomeAssistant, config: ConfigType) -> bool:
    """Serve the cards (loaded in every dashboard) and the activity API."""
    www = Path(__file__).parent / "www"
    await hass.http.async_register_static_paths(
        [
            StaticPathConfig(url, str(www / name), False)
            for url, name in {**CARDS, LOCALE_URL: LOCALE_FILE}.items()
        ]
    )
    for url, name in CARDS.items():
        # A hash in the URL makes browsers fetch the card (and the module it imports) again
        # when either changes.
        digest = await hass.async_add_executor_job(_card_digest, www, name)
        if "frontend" in hass.config.components:
            add_extra_js_url(hass, f"{url}?v={digest}")
    register_views(hass)
    register_zones(hass)
    return True


async def async_setup_entry(hass: HomeAssistant, entry: AnjieloConfigEntry) -> bool:
    api = AnjieloApi(
        async_get_clientsession(hass),
        entry.data[CONF_HOST],
        entry.data[CONF_PORT],
        entry.data.get(CONF_API_TOKEN, ""),
    )
    try:
        info = await api.info()
        # Not ready (retried) rather than failed: updating the bridge fixes it.
        check_api_version(info, API_VERSION)
        discovery = await api.discovery()
        state = await api.state()
    except AnjieloAuthError as err:
        raise ConfigEntryAuthFailed(str(err)) from err
    except AnjieloVersionError as err:
        raise ConfigEntryNotReady(translation_domain=DOMAIN, translation_key="incompatible_version") from err
    except AnjieloError as err:
        raise ConfigEntryNotReady(
            translation_domain=DOMAIN,
            translation_key="cannot_connect",
            translation_placeholders={"error": str(err)},
        ) from err

    bridge = AnjieloBridge(
        hass,
        api,
        info,
        discovery,
        state,
        entry.data.get(CONF_RTSP_PORT, DEFAULT_RTSP_PORT),
    )
    bridge.app_device = _app_device(hass)
    entry.runtime_data = bridge
    # Listening before the event stream starts: no event lost.
    activity = ActivityLog(hass, bridge)
    activity.keep_days = entry.options.get(CONF_KEEP_DAYS, DEFAULT_KEEP_DAYS)
    await activity.async_load()
    activity.async_start()
    bridge.activity = activity
    entry.async_on_unload(activity.async_stop)
    await hass.config_entries.async_forward_entry_setups(entry, PLATFORMS)
    entry.async_create_background_task(hass, bridge.run(), "anjielo_sse")
    return True


def _app_device(hass: HomeAssistant) -> str | None:
    """The registry id of the Anjielo Bridge add-on's device, created by the
    Supervisor integration (slug "local_anjielo_bridge", or
    "<repository>_anjielo_bridge")."""
    reg = dr.async_get(hass)
    for entry in hass.config_entries.async_entries("hassio"):
        for device in dr.async_entries_for_config_entry(reg, entry.entry_id):
            for domain, ident in device.identifiers:
                if domain == "hassio" and (ident == "anjielo_bridge" or ident.endswith("_anjielo_bridge")):
                    return device.id
    return None


async def async_unload_entry(hass: HomeAssistant, entry: AnjieloConfigEntry) -> bool:
    return await hass.config_entries.async_unload_platforms(entry, PLATFORMS)
