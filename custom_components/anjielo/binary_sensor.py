"""Connection of the bridge to the intercom: on while the intercom session is
up, off while the intercom is unreachable (its "since" attribute: when that
last changed), unavailable while the bridge itself cannot be reached. The
talk card tells "Intercom offline since 06:58" from "Bridge unreachable" with
it."""

from __future__ import annotations

from datetime import datetime
from typing import Any

from homeassistant.components.binary_sensor import BinarySensorDeviceClass, BinarySensorEntity
from homeassistant.const import EntityCategory
from homeassistant.core import HomeAssistant, callback
from homeassistant.helpers.entity_platform import AddConfigEntryEntitiesCallback

from . import AnjieloConfigEntry
from .bridge import AnjieloBridge
from .entity import device_info

# Push updates from the bridge: no polling, no limit on parallel commands.
PARALLEL_UPDATES = 0

SINCE_TOPIC = "availability_since"


async def async_setup_entry(
    hass: HomeAssistant,
    entry: AnjieloConfigEntry,
    async_add_entities: AddConfigEntryEntitiesCallback,
) -> None:
    async_add_entities([AnjieloConnectionSensor(entry.runtime_data)])


class AnjieloConnectionSensor(BinarySensorEntity):
    """The intercom session, as the bridge reports it."""

    _attr_has_entity_name = True
    _attr_translation_key = "connection"
    _attr_device_class = BinarySensorDeviceClass.CONNECTIVITY
    _attr_entity_category = EntityCategory.DIAGNOSTIC
    _attr_should_poll = False

    def __init__(self, bridge: AnjieloBridge) -> None:
        self.bridge = bridge
        self._attr_unique_id = f"anjielo_{bridge.device_id}_connection"
        self._attr_device_info = device_info(bridge)

    @property
    def available(self) -> bool:
        """The bridge is reachable (and running): it knows the intercom's state."""
        b = self.bridge
        return b.connected and b.state.get("bridge", "online") == "online"

    @property
    def is_on(self) -> bool:
        return self.bridge.state.get("availability", "online") == "online"

    @property
    def extra_state_attributes(self) -> dict[str, Any] | None:
        since = self.bridge.state.get(SINCE_TOPIC)
        try:
            return {"since": datetime.fromisoformat(since).isoformat()} if since else None
        except ValueError:
            return None

    async def async_added_to_hass(self) -> None:
        b = self.bridge
        self.async_on_remove(b.subscribe_availability(self.async_write_ha_state))
        self.async_on_remove(b.subscribe(SINCE_TOPIC, self._on_since))

    @callback
    def _on_since(self, _topic: str, _payload: str) -> None:
        self.async_write_ha_state()
