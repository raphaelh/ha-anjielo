"""Diagnostics ("Download diagnostics") for bug reports, without secrets."""

from __future__ import annotations

import re
from typing import Any

from homeassistant.components.diagnostics import async_redact_data
from homeassistant.const import CONF_API_TOKEN, CONF_HOST
from homeassistant.core import HomeAssistant

from . import AnjieloConfigEntry

TO_REDACT = {CONF_API_TOKEN, CONF_HOST, "device_id", "token"}
_IPV4 = re.compile(r"\b(?:\d{1,3}\.){3}\d{1,3}\b")


def _mask_ips(value: Any) -> Any:
    """IPv4 addresses replaced by x.x.x.x, in strings, lists and dicts."""
    if isinstance(value, str):
        return _IPV4.sub("x.x.x.x", value)
    if isinstance(value, dict):
        return {k: _mask_ips(v) for k, v in value.items()}
    if isinstance(value, list):
        return [_mask_ips(v) for v in value]
    return value


async def async_get_config_entry_diagnostics(
    hass: HomeAssistant, entry: AnjieloConfigEntry
) -> dict[str, Any]:
    bridge = entry.runtime_data
    info = bridge.info
    diag: dict[str, Any] = _mask_ips(
        {
            "entry": async_redact_data(dict(entry.data), TO_REDACT),
            "bridge": {
                "connected": bridge.connected,
                "available": bridge.available,
                "version": info.get("version"),
                "api_version": info.get("api_version"),
                "rtsp": info.get("rtsp"),
            },
            "discovery": [{"component": d.get("component"), "key": d.get("key")} for d in bridge.discovery],
            # Retained state as last received (photo notices carry only time and size).
            "state": async_redact_data(dict(sorted(bridge.state.items())), TO_REDACT),
        }
    )
    return diag
