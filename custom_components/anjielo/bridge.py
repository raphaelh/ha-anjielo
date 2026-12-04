"""Shared state: SSE connection to the bridge, retained state, per-topic listeners."""

from __future__ import annotations

import asyncio
import logging
import time
from collections.abc import Callable
from typing import Any

from homeassistant.core import CALLBACK_TYPE, HomeAssistant, callback

from .api import AnjieloApi, AnjieloAuthError, AnjieloError

_LOGGER = logging.getLogger(__name__)

# The add-on restarting (update, new options) closes the event stream for a few
# seconds: only a bridge still away after this long is worth a warning.
LOST_WARNING_AFTER = 30.0

Listener = Callable[[str, str], None]  # (relative topic, payload)


# How long a closed view still counts (the bridge's leaseGrace).
VIEWER_GRACE = 10.0


def viewer_clock() -> float:
    """Clock of the viewer leases (replaced in tests)."""
    return time.monotonic()


def viewer_epoch() -> int:
    """Start time of the viewing session tokens (replaced in tests)."""
    return int(time.time())


class AnjieloBridge:
    """Holds the /api/events stream and dispatches messages to entities."""

    def __init__(
        self,
        hass: HomeAssistant,
        api: AnjieloApi,
        info: dict[str, Any],
        discovery: list[dict[str, Any]],
        state: dict[str, str],
        rtsp_port: int,
    ) -> None:
        self.hass = hass
        self.api = api
        self.info = info
        self.discovery = discovery
        self.state = dict(state)
        self.rtsp_port = rtsp_port
        # The registry id of the Anjielo Bridge add-on's device, when installed.
        self.app_device: str | None = None
        self.activity: Any = None  # ActivityLog, set up with the config entry
        self.device_id: str = info["device_id"]
        self.connected = False
        self._listeners: dict[str, set[Listener]] = {}
        self._avail_listeners: set[Callable[[], None]] = set()
        # Viewing sessions of the leased (talk) paths: see note_viewer.
        # Token "<start>-<n>": n counts the sessions; the start time keeps the
        # tokens of a reloaded integration from repeating those of the previous
        # run, which go2rtc may still hold as a stuck source.
        self.view_session = 0
        self._session_base = viewer_epoch()
        self._viewers: dict[str, float] = {}  # viewer id -> end of its lease (viewer_clock)

    # --- viewers -----------------------------------------------------------
    @property
    def view_token(self) -> str | None:
        """Token of the current viewing session for the talk URLs, or None."""
        return f"{self._session_base}-{self.view_session}" if self.view_session else None

    def note_viewer(self, viewer_id: str, seconds: float) -> None:
        """A card renews (seconds > 0) or closes (0) its view, as on the bridge.

        A view that starts while nobody watches opens a new viewing session:
        its number goes into the talk URLs (rtsp_url), so HA re-registers the
        stream in go2rtc with a fresh source. A source go2rtc left stuck
        ("start from CONN state") then freezes no later view. A closed view
        counts for VIEWER_GRACE more, like the bridge's leaseGrace.
        """
        now = viewer_clock()
        active = any(until > now for until in self._viewers.values())
        if seconds <= 0:
            if (until := self._viewers.get(viewer_id)) is not None:
                self._viewers[viewer_id] = min(until, now + VIEWER_GRACE)
            return
        if not active:
            self.view_session += 1
        self._viewers = {v: u for v, u in self._viewers.items() if u > now}
        self._viewers[viewer_id] = now + seconds

    # --- topics ------------------------------------------------------------
    @staticmethod
    def rel(topic: str | None) -> str | None:
        """Discovery topic (already relative to the API), or None."""
        return topic or None

    @staticmethod
    def cmd_rel(topic: str) -> str:
        """command_topic "cmd/<key>" -> path under /api/cmd/."""
        return topic.removeprefix("cmd/")

    @property
    def available(self) -> bool:
        return (
            self.connected
            and self.state.get("bridge", "online") == "online"
            and self.state.get("availability", "online") == "online"
        )

    # --- listeners ---------------------------------------------------------
    @callback
    def subscribe(self, topic: str, cb: Listener) -> CALLBACK_TYPE:
        self._listeners.setdefault(topic, set()).add(cb)

        @callback
        def _remove() -> None:
            self._listeners.get(topic, set()).discard(cb)

        return _remove

    @callback
    def subscribe_availability(self, cb: Callable[[], None]) -> CALLBACK_TYPE:
        self._avail_listeners.add(cb)
        return lambda: self._avail_listeners.discard(cb)

    @callback
    def _dispatch(self, topic: str, payload: str) -> None:
        for cb in list(self._listeners.get(topic, ())):
            try:
                cb(topic, payload)
            except Exception:  # a faulty entity must not break the stream
                _LOGGER.exception("Anjielo: error while handling %s", topic)
        if topic in ("bridge", "availability"):
            self._notify_availability()

    @callback
    def _notify_availability(self) -> None:
        for cb in list(self._avail_listeners):
            cb()

    @callback
    def _set_connected(self, value: bool) -> None:
        if self.connected != value:
            self.connected = value
            self._notify_availability()

    # --- SSE loop ----------------------------------------------------------
    async def run(self) -> None:
        """Endless loop (cancelled when the config entry is unloaded)."""
        backoff = 2.0
        lost_at: float | None = None  # when the bridge was last lost
        warned = False  # "bridge lost" already logged for this outage
        while True:
            try:
                async for event, data in self.api.events():
                    if event == "hello":
                        # subscribed before taking the state snapshot: no message lost
                        state = await self.api.state()
                        self.state.update(state)
                        self._set_connected(True)
                        backoff = 2.0
                        if warned:
                            _LOGGER.warning("Anjielo: bridge %s back", self.api.base)
                        else:
                            _LOGGER.info("Anjielo: connected to bridge %s", self.api.base)
                        lost_at, warned = None, False
                        for topic, payload in state.items():
                            self._dispatch(topic, payload)
                    elif event == "msg" and isinstance(data, dict):
                        topic = data.get("topic", "")
                        payload = data.get("payload", "")
                        if data.get("retain"):
                            self.state[topic] = payload
                        self._dispatch(topic, payload)
            except asyncio.CancelledError:
                raise
            except AnjieloAuthError:
                _LOGGER.error("Anjielo: token rejected by bridge %s", self.api.base)
                backoff = 60.0
            except AnjieloError as err:
                now = time.monotonic()
                if lost_at is None:
                    lost_at = now
                if not warned and now - lost_at >= LOST_WARNING_AFTER:
                    _LOGGER.warning("Anjielo: bridge lost (%s), reconnecting", err)
                    warned = True
                else:
                    _LOGGER.debug("Anjielo: bridge unreachable (%s), reconnecting", err)
            self._set_connected(False)
            delay = backoff
            if lost_at is not None and not warned:
                # wake up in time to warn about a long outage
                delay = max(0.1, min(backoff, LOST_WARNING_AFTER - (time.monotonic() - lost_at)))
            await asyncio.sleep(delay)
            backoff = min(backoff * 2, 60.0)
