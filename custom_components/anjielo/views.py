"""HTTP API of the activity card.

GET /api/anjielo/activity   (Home Assistant auth)
    ?device_id=  intercom (default: the first one)
    ?kinds=      doorbell,gate,lock,motion,alert (default: default_kinds below)
    ?before=     ISO time: lines before it (next page)
    ?limit=      lines (default 50, at most 500)
  -> {"device_id", "default_kinds", "lines": [newest first, each with
      "photos": [{"url", "thumb", "time" (when it was taken)}]]}

  default_kinds: doorbell and alert, plus gate / lock when their open button
  is not hidden on the device page (like the talk card), plus motion unless
  "Motion detection" is off.

websocket anjielo/activity/subscribe
  An event ({"device_id", "id"}) each time the log changes: the card reloads.
  (Home Assistant only lets admins subscribe to custom bus events.)

websocket anjielo/viewer {"entity_id", "viewer_id", "seconds"}
  The talk card renews its viewer lease on the bridge (seconds 0 ends it) while
  its pictures are painted on a visible screen; entity_id is its talk camera.
  -> {"lease": true} when the bridge enforces leases, false otherwise.

websocket anjielo/talk_end {"entity_id"}
  The talk card's Talk button is released: the bridge ends the call at once
  (instead of after 2 s without microphone packets) and renews the media
  session, which frees the indoor monitor; entity_id is its talk camera.
  -> {"ended": true}, or false with an older bridge (the call then ends on
  its own after the silence).

GET /api/anjielo/photo/<day>/<file>.jpg?s=<signature>
  A photo or thumbnail. An <img> cannot send the token, so the list gives
  signed links. Home Assistant's own signed paths carry their signing time:
  a new link on every list, and a photo downloaded again each time. Photos
  never change, so the signature here is a plain HMAC of the path: the same
  link until Home Assistant restarts (new secret), cached by the browser.
"""

from __future__ import annotations

import hashlib
import hmac
import secrets
from pathlib import Path
from typing import Any
from urllib.parse import quote

import voluptuous as vol
from aiohttp import web
from homeassistant.components import websocket_api
from homeassistant.components.http import HomeAssistantView
from homeassistant.core import Event, HomeAssistant, callback
from homeassistant.helpers import entity_registry as er
from homeassistant.util import dt as dt_util

from .activity import EVENT_ACTIVITY, PHOTO_KINDS, _meta, pictures_dir, thumb_of
from .api import AnjieloError
from .const import DOMAIN

LIST_URL = "/api/anjielo/activity"
PHOTO_URL = "/api/anjielo/photo"
DEFAULT_LIMIT = 50
MAX_LIMIT = 500
CACHE_FOREVER = "private, max-age=31536000, immutable"


def register_views(hass: HomeAssistant) -> None:
    secret = secrets.token_bytes(32)
    hass.http.register_view(ActivityListView(secret))
    hass.http.register_view(ActivityPhotoView(secret))
    websocket_api.async_register_command(hass, ws_subscribe_activity)
    websocket_api.async_register_command(hass, ws_viewer)
    websocket_api.async_register_command(hass, ws_talk_end)


@websocket_api.websocket_command({vol.Required("type"): "anjielo/activity/subscribe"})
@callback
def ws_subscribe_activity(
    hass: HomeAssistant, connection: websocket_api.ActiveConnection, msg: dict[str, Any]
) -> None:
    @callback
    def forward(event: Event) -> None:
        connection.send_message(websocket_api.event_message(msg["id"], dict(event.data)))

    connection.subscriptions[msg["id"]] = hass.bus.async_listen(EVENT_ACTIVITY, forward)
    connection.send_result(msg["id"])


def _bridge_for(hass: HomeAssistant, entity_id: str) -> Any:
    """The bridge of an Anjielo camera entity, or None."""
    entry = er.async_get(hass).async_get(entity_id)
    if entry and entry.platform == DOMAIN and entry.config_entry_id:
        ce = hass.config_entries.async_get_entry(entry.config_entry_id)
        return getattr(ce, "runtime_data", None) if ce else None
    return None


@websocket_api.websocket_command(
    {
        vol.Required("type"): "anjielo/viewer",
        vol.Required("entity_id"): str,
        vol.Required("viewer_id"): vol.All(str, vol.Length(min=1, max=64)),
        vol.Required("seconds"): vol.All(vol.Coerce(float), vol.Range(min=0, max=300)),
    }
)
@websocket_api.async_response
async def ws_viewer(
    hass: HomeAssistant, connection: websocket_api.ActiveConnection, msg: dict[str, Any]
) -> None:
    bridge = _bridge_for(hass, msg["entity_id"])
    if bridge is None:
        connection.send_error(msg["id"], "not_found", "not an Anjielo camera")
        return
    if not bridge.info.get("viewer_lease"):
        connection.send_result(msg["id"], {"lease": False})  # older bridge: nothing to renew
        return
    bridge.note_viewer(msg["viewer_id"], msg["seconds"])  # before the card's WebRTC offer
    try:
        await bridge.api.viewer(msg["viewer_id"], msg["seconds"])
    except AnjieloError as err:
        connection.send_error(msg["id"], "bridge_error", str(err))
        return
    connection.send_result(msg["id"], {"lease": True})


@websocket_api.websocket_command({vol.Required("type"): "anjielo/talk_end", vol.Required("entity_id"): str})
@websocket_api.async_response
async def ws_talk_end(
    hass: HomeAssistant, connection: websocket_api.ActiveConnection, msg: dict[str, Any]
) -> None:
    bridge = _bridge_for(hass, msg["entity_id"])
    if bridge is None:
        connection.send_error(msg["id"], "not_found", "not an Anjielo camera")
        return
    if not bridge.info.get("talk_end"):
        connection.send_result(msg["id"], {"ended": False})  # older bridge: silence ends it
        return
    try:
        await bridge.api.talk_end()
    except AnjieloError as err:
        connection.send_error(msg["id"], "bridge_error", str(err))
        return
    connection.send_result(msg["id"], {"ended": True})


def _sign(secret: bytes, rel: str) -> str:
    return hmac.new(secret, rel.encode(), hashlib.sha256).hexdigest()[:32]


def _link(secret: bytes, rel: str) -> str:
    return f"{PHOTO_URL}/{quote(rel)}?s={_sign(secret, rel)}"


def default_kinds(hass: HomeAssistant, device_id: str) -> list[str]:
    reg = er.async_get(hass)

    def entity(platform: str, key: str) -> er.RegistryEntry | None:
        eid = reg.async_get_entity_id(platform, DOMAIN, f"anjielo_{device_id}_{key}")
        return reg.async_get(eid) if eid else None

    kinds = ["doorbell"]
    for kind, button in (("gate", "open_gate"), ("lock", "open_lock")):
        e = entity("button", button)
        if e is None or (e.hidden_by is None and e.disabled_by is None):
            kinds.append(kind)
    sw = entity("switch", "motion_detection")
    state = hass.states.get(sw.entity_id) if sw else None
    if state is None or state.state != "off":
        kinds.append("motion")
    kinds.append("alert")
    return kinds


class ActivityListView(HomeAssistantView):
    url = LIST_URL
    name = "api:anjielo:activity"
    requires_auth = True

    def __init__(self, secret: bytes) -> None:
        self._secret = secret

    async def get(self, request: web.Request) -> web.Response:
        hass: HomeAssistant = request.app["hass"]
        q = request.query
        bridges = [
            e.runtime_data
            for e in hass.config_entries.async_loaded_entries(DOMAIN)
            if getattr(e.runtime_data, "activity", None) is not None
        ]
        if want := q.get("device_id"):
            bridges = [b for b in bridges if b.device_id == want]
        if not bridges:
            return self.json_message("No intercom", 404)
        bridge = bridges[0]

        defaults = default_kinds(hass, bridge.device_id)
        kinds = [k for k in q["kinds"].split(",") if k in PHOTO_KINDS] if "kinds" in q else defaults
        try:
            limit = max(1, min(MAX_LIMIT, int(q.get("limit", DEFAULT_LIMIT))))
        except ValueError:
            return self.json_message("Bad limit", 400)
        before = None
        if q.get("before"):
            # The card sends a line's own time, which carries its time zone: anything
            # else is a bad call (a naive time cannot be compared with the log's).
            before = dt_util.parse_datetime(q["before"])
            if before is None or before.tzinfo is None:
                return self.json_message("Bad before", 400)

        lines: list[dict[str, Any]] = []
        for line in reversed(bridge.activity.lines):
            if line["kind"] not in kinds:
                continue
            if before is not None and (dt_util.parse_datetime(line["time"]) or before) >= before:
                continue
            lines.append(line)
            if len(lines) >= limit:
                break

        root = pictures_dir(hass)
        rels = [p for line in lines for p in line["photos"]]
        thumbs = await hass.async_add_executor_job(_existing_thumbs, root, rels)
        out = []
        for line in lines:
            item = {k: v for k, v in line.items() if k not in ("photos", "photo_meta")}
            item["photos"] = [
                {
                    "url": _link(self._secret, rel),
                    "thumb": _link(self._secret, thumb_of(rel) if rel in thumbs else rel),
                    "time": m[2] if len(m) > 2 else line["time"],
                }
                for rel, m in zip(line["photos"], _meta(line), strict=False)
            ]
            out.append(item)
        return self.json({"device_id": bridge.device_id, "default_kinds": defaults, "lines": out})


def _existing_thumbs(root: Path, rels: list[str]) -> set[str]:
    return {rel for rel in rels if (root / thumb_of(rel)).is_file()}


class ActivityPhotoView(HomeAssistantView):
    url = PHOTO_URL + "/{rel:.+}"
    name = "api:anjielo:photo"
    requires_auth = False  # signed link (see the module docstring)

    def __init__(self, secret: bytes) -> None:
        self._secret = secret

    async def get(self, request: web.Request, rel: str) -> web.StreamResponse:
        sig = request.query.get("s", "")
        if not hmac.compare_digest(sig, _sign(self._secret, rel)):
            raise web.HTTPForbidden
        hass: HomeAssistant = request.app["hass"]
        root = pictures_dir(hass)
        path = await hass.async_add_executor_job(_resolve, root, rel)
        if path is None:
            raise web.HTTPNotFound
        return web.FileResponse(path, headers={"Cache-Control": CACHE_FOREVER, "Content-Type": "image/jpeg"})


def _resolve(root: Path, rel: str) -> Path | None:
    """The photo file, only inside root (signed paths come from the log anyway)."""
    path = (root / rel).resolve()
    if path.suffix != ".jpg" or not path.is_relative_to(root.resolve()) or not path.is_file():
        return None
    return path
