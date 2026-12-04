"""Activity log: one line per intercom event, with its photos kept on disk.

Lines come from the bridge's events (doorbell, motion, alert, gate / lock
opened). Each photo the bridge announces afterwards on image/<kind> is
downloaded at once and saved under <media>/anjielo/pictures/<device>/<date>/, with a
small thumbnail for the dashboard card. The log itself is kept in
.storage/anjielo_activity_<device>, so the history survives restarts of Home
Assistant and of the bridge add-on.

Rules:
- an alert only gets its own line when no doorbell or motion event happens
  within ALERT_WINDOW of it (before or after: the device reports one detection
  on both): it is held that long before it is written;
- motion events closer than MOTION_MERGE to the last motion line are merged
  into it (count + 1, up to MAX_PHOTOS photos);
- after an event's first photo the bridge announces its series on
  photos/<kind> (up to MAX_SERIES more photos, one per second): they go to
  the line of that event, after its first photo (photos[0] stays the first
  photo), and only for the events whose first photo the line kept;
  line["photo_meta"] gives each photo's [event_id, index, time] (index 0 =
  first photo; time = when it was taken, missing in older logs);
- a photo belongs to the line of the event it names (its notice's
  "event_id", however late it comes: up to a minute for a ring); a photo that
  names no event (older bridges) belongs to the most recent line of its kind
  that is at most PHOTO_WINDOW older than it;
- a gate / lock opening is marked source "home_assistant" when its open
  button was pressed in Home Assistant at most OPEN_WINDOW before (one press,
  one opening). The device does not say who opened: any other opening (monitor,
  Smart Life app) gets no source rather than a guess.

Lines and photos older than the "keep_days" option are deleted every night
at PURGE_HOUR, and when the integration starts; the series photos go after
SERIES_KEEP_DAYS (each event keeps its first photo).

Everything is recorded; what the dashboard shows (hidden open buttons, motion
detection off) is decided when the log is read.
"""

from __future__ import annotations

import logging
import shutil
import uuid
from dataclasses import dataclass
from datetime import datetime, timedelta
from io import BytesIO
from pathlib import Path
from typing import Any

from homeassistant.core import CALLBACK_TYPE, HomeAssistant, callback
from homeassistant.helpers.event import async_call_later, async_track_time_change
from homeassistant.helpers.storage import Store
from homeassistant.util import dt as dt_util

from .api import AnjieloError
from .bridge import AnjieloBridge
from .const import DEFAULT_KEEP_DAYS, DOMAIN
from .entity import parse_json

_LOGGER = logging.getLogger(__name__)

EVENT_ACTIVITY = f"{DOMAIN}_activity"  # bus event: the log changed (the card reloads)

ALERT_WINDOW = timedelta(seconds=5)
MOTION_MERGE = timedelta(seconds=20)
PHOTO_WINDOW = timedelta(seconds=30)
OPEN_WINDOW = timedelta(seconds=15)
MAX_PHOTOS = 3  # events with photos per line (merged motions)
MAX_SERIES = 4  # series photos per event, after its first photo
SERIES_KEEP_DAYS = 7
MAX_LINES = 2000
THUMB_WIDTH = 320
PURGE_HOUR = 4  # local time

STORAGE_VERSION = 1
SAVE_DELAY = 10  # seconds

# event/<topic> -> line kind (also the photo kind: image/<kind>)
EVENT_KINDS = {
    "event/doorbell": "doorbell",
    "event/motion": "motion",
    "event/alert": "alert",
    "event/gate_opened": "gate",
    "event/lock_opened": "lock",
}
PHOTO_KINDS = tuple(EVENT_KINDS.values())


def pictures_dir(hass: HomeAssistant) -> Path:
    """<media>/anjielo/pictures ("/media" on Home Assistant OS)."""
    media = hass.config.media_dirs.get("local") or hass.config.path("media")
    return Path(media) / DOMAIN / "pictures"


@dataclass
class _Notice:
    """A photo announced on image/<kind> and not yet given to a line."""

    time: datetime
    size: int | None
    event_id: str | None = None  # the event it was taken for (bridge's "event_id")
    index: int = 0  # 0 = the event's first photo (image/<kind>), 1… = its series


class ActivityLog:
    """The log of one intercom (one config entry)."""

    def __init__(self, hass: HomeAssistant, bridge: AnjieloBridge) -> None:
        self.hass = hass
        self.bridge = bridge
        self.root = pictures_dir(hass)  # photo paths in the log are relative to it
        # This intercom's photos: its own folder, so that the purge of one
        # intercom never deletes another's.
        self.dir = self.root / bridge.device_id
        self._store: Store[dict[str, Any]] = Store(
            hass, STORAGE_VERSION, f"{DOMAIN}_activity_{bridge.device_id}"
        )
        self.lines: list[dict[str, Any]] = []  # oldest first
        self._last: dict[str, datetime] = {}  # last doorbell / motion event
        self._held: list[tuple[dict[str, Any], CALLBACK_TYPE]] = []  # alerts on hold
        self._seen: dict[str, str] = {}  # image/<kind> notice already handled (its "time")
        self._orphans: dict[str, _Notice] = {}  # photo that came before its line
        self._open_commands: dict[str, datetime] = {}  # gate / lock: open button pressed in HA
        self._unsubs: list[CALLBACK_TYPE] = []
        self.keep_days = DEFAULT_KEEP_DAYS

    # --- life cycle -----------------------------------------------------------
    async def async_load(self) -> None:
        data = await self._store.async_load() or {}
        self.lines = list(data.get("lines", []))
        await self._move_old_photos()
        # The bridge replays its last notices (retained) on every connection:
        # those photos are not new.
        for kind in PHOTO_KINDS:
            if t := parse_json(self.bridge.state.get(f"image/{kind}", "")).get("time"):
                self._seen[kind] = t

    async def _move_old_photos(self) -> None:
        """Logs of older releases point at <date>/<name>.jpg: move those files
        under this intercom's folder, and the log with them."""
        prefix = f"{self.bridge.device_id}/"
        old = [rel for line in self.lines for rel in line.get("photos", []) if not rel.startswith(prefix)]
        if not old:
            return
        await self.hass.async_add_executor_job(_move_photos, self.root, prefix, old)
        for line in self.lines:
            line["photos"] = [
                rel if rel.startswith(prefix) else prefix + rel for rel in line.get("photos", [])
            ]
        await self._store.async_save(self._data())

    @callback
    def async_start(self) -> None:
        for topic in EVENT_KINDS:
            self._unsubs.append(self.bridge.subscribe(topic, self._on_event))
        for kind in PHOTO_KINDS:
            self._unsubs.append(self.bridge.subscribe(f"image/{kind}", self._on_photo))
            self._unsubs.append(self.bridge.subscribe(f"photos/{kind}", self._on_series))
        self._unsubs.append(
            async_track_time_change(self.hass, self._on_purge_time, hour=PURGE_HOUR, minute=0, second=0)
        )
        self._on_purge_time(dt_util.utcnow())

    async def async_stop(self) -> None:
        for unsub in self._unsubs:
            unsub()
        self._unsubs.clear()
        for line, cancel in self._held:  # write the alerts on hold rather than lose them
            cancel()
            self._add(line)
        self._held.clear()
        await self._store.async_save(self._data())

    # --- purge ----------------------------------------------------------------
    @callback
    def _on_purge_time(self, _now: datetime) -> None:
        self.hass.async_create_background_task(self.async_purge(), f"{DOMAIN}_activity_purge")

    async def async_purge(self) -> None:
        """Delete the lines older than keep_days, and the photo folders of the
        days before (a day's folder goes with its last line)."""
        now = dt_util.utcnow()
        cutoff = now - timedelta(days=self.keep_days)
        kept = [ln for ln in self.lines if _time(ln) >= cutoff]
        removed = len(self.lines) - len(kept)
        if removed:
            self.lines[:] = kept
        series_cutoff = now - timedelta(days=SERIES_KEEP_DAYS)
        dropped: list[str] = []
        for line in self.lines:
            if _time(line) < series_cutoff:
                dropped += _drop_series(line)
        if dropped:
            await self.hass.async_add_executor_job(_remove_photos, self.root, dropped)
            _LOGGER.info("Anjielo activity: %d series photos deleted", len(dropped))
        if removed or dropped:
            self._store.async_delay_save(self._data, SAVE_DELAY)
            self.hass.bus.async_fire(EVENT_ACTIVITY, {"device_id": self.bridge.device_id})
        days = await self.hass.async_add_executor_job(
            _remove_days_before, self.dir, dt_util.as_local(cutoff).strftime("%Y-%m-%d")
        )
        if removed or days:
            _LOGGER.info("Anjielo activity: %d lines and %d days of photos deleted", removed, days)

    def _data(self) -> dict[str, Any]:
        return {"lines": self.lines}

    @callback
    def _changed(self, line: dict[str, Any]) -> None:
        self._store.async_delay_save(self._data, SAVE_DELAY)
        self.hass.bus.async_fire(EVENT_ACTIVITY, {"device_id": self.bridge.device_id, "id": line["id"]})

    # --- open commands --------------------------------------------------------
    @callback
    def note_open_command(self, kind: str) -> None:
        """The gate / lock open button was pressed in Home Assistant."""
        self._open_commands[kind] = dt_util.utcnow()

    @callback
    def cancel_open_command(self, kind: str) -> None:
        """The open command failed: the next opening is not from it."""
        self._open_commands.pop(kind, None)

    def _from_home_assistant(self, kind: str, now: datetime) -> bool:
        sent = self._open_commands.pop(kind, None)
        return sent is not None and timedelta(0) <= now - sent <= OPEN_WINDOW

    # --- events ---------------------------------------------------------------
    @callback
    def _on_event(self, topic: str, payload: str) -> None:
        kind = EVENT_KINDS[topic]
        data = parse_json(payload)
        now = dt_util.utcnow()
        line: dict[str, Any] = {
            "id": uuid.uuid4().hex[:12],
            "time": now.isoformat(),
            "kind": kind,
            "photos": [],
        }
        if isinstance(eid := data.get("event_id"), str) and eid:
            line["event_ids"] = [eid]
        et = data.get("event_type")
        if kind == "alert":
            line["subtype"] = et
        elif kind == "motion" and data.get("subtype") == "human":
            line["subtype"] = "human"
        elif kind in ("gate", "lock") and self._from_home_assistant(kind, now):
            line["source"] = "home_assistant"

        if kind in ("doorbell", "motion"):
            self._last[kind] = now
            self._drop_held_alerts(now)
        if kind == "alert":
            if self._near_detection(now):
                _LOGGER.debug("Anjielo activity: alert %s dropped (doorbell / motion)", et)
                return
            self._hold(line)
            return
        if (
            kind == "motion"
            and (last := self._last_line("motion")) is not None
            and now - _time(last, "last") <= MOTION_MERGE
        ):
            last["count"] = last.get("count", 1) + 1
            last["last"] = now.isoformat()
            if eid := line.get("event_ids"):  # its photo comes to this line
                last["event_ids"] = last.get("event_ids", []) + eid
            if line.get("subtype") == "human":
                last["subtype"] = "human"
            self._changed(last)
            return
        self._add(line)

    def _near_detection(self, now: datetime) -> bool:
        return any(now - t <= ALERT_WINDOW for t in self._last.values())

    @callback
    def _hold(self, line: dict[str, Any]) -> None:
        @callback
        def _release(_now: datetime) -> None:
            self._held[:] = [(ln, c) for ln, c in self._held if ln is not line]
            self._add(line)

        cancel = async_call_later(self.hass, ALERT_WINDOW, _release)
        self._held.append((line, cancel))

    @callback
    def _drop_held_alerts(self, now: datetime) -> None:
        keep = []
        for line, cancel in self._held:
            if now - _time(line) <= ALERT_WINDOW:
                cancel()
                _LOGGER.debug("Anjielo activity: alert %s dropped (doorbell / motion)", line.get("subtype"))
            else:
                keep.append((line, cancel))
        self._held = keep

    @callback
    def _add(self, line: dict[str, Any]) -> None:
        self.lines.append(line)
        if len(self.lines) > MAX_LINES:
            del self.lines[: len(self.lines) - MAX_LINES]
        notice = self._orphans.get(line["kind"])
        if notice and self._belongs(line, notice):
            del self._orphans[line["kind"]]
            self._fetch(line, notice)
        self._changed(line)

    def _last_line(self, kind: str) -> dict[str, Any] | None:
        for line in self.lines[::-1]:
            if line["kind"] == kind:
                return line
        return None

    # --- photos ---------------------------------------------------------------
    @callback
    def _on_photo(self, topic: str, payload: str) -> None:
        kind = topic.removeprefix("image/")
        notice = parse_json(payload)
        t = notice.get("time")
        if not isinstance(t, str) or self._seen.get(kind) == t:
            return
        self._seen[kind] = t
        when = dt_util.parse_datetime(t) or dt_util.utcnow()
        size = notice.get("size") if isinstance(notice.get("size"), int) else None
        eid = notice.get("event_id")
        n = _Notice(when, size, eid if isinstance(eid, str) and eid else None)
        line = self._line_of(kind, n.event_id) if n.event_id else self._last_line(kind)
        if line is not None and self._belongs(line, n):
            if self._room_for(line, n):
                self._fetch(line, n)
        else:
            self._orphans[kind] = n  # its line may still come (alert on hold)

    @callback
    def _on_series(self, topic: str, payload: str) -> None:
        """A photo of an event's series (photos/<kind>): to that event's line."""
        kind = topic.removeprefix("photos/")
        notice = parse_json(payload)
        eid, index = notice.get("event_id"), notice.get("index")
        if not isinstance(eid, str) or not eid or not isinstance(index, int) or index < 1:
            return
        t = notice.get("time")
        when = (dt_util.parse_datetime(t) if isinstance(t, str) else None) or dt_util.utcnow()
        size = notice.get("size") if isinstance(notice.get("size"), int) else None
        n = _Notice(when, size, eid, index)
        line = self._line_of(kind, eid)
        if line is not None and self._room_for(line, n):
            self._fetch(line, n)

    @staticmethod
    def _room_for(line: dict[str, Any], notice: _Notice) -> bool:
        """MAX_PHOTOS events with photos per line, MAX_SERIES series photos
        per event."""
        meta = _meta(line)
        events = {m[0] for m in meta}
        if notice.index == 0:
            return sum(1 for m in meta if m[1] == 0) < MAX_PHOTOS
        if sum(1 for m in meta if m[0] == notice.event_id and m[1] > 0) >= MAX_SERIES:
            return False
        return notice.event_id in events or len(events) < MAX_PHOTOS

    def _line_of(self, kind: str, event_id: str) -> dict[str, Any] | None:
        """The line of that event (recent lines first)."""
        for line in self.lines[::-1]:
            if line["kind"] == kind and event_id in line.get("event_ids", ()):
                return line
        return None

    @staticmethod
    def _belongs(line: dict[str, Any], notice: _Notice) -> bool:
        """The photo was taken for this line: it names one of its events, or,
        naming none, it was taken shortly after the line's last event."""
        if notice.event_id:
            return notice.event_id in line.get("event_ids", ())
        return -ALERT_WINDOW <= notice.time - _time(line, "last") <= PHOTO_WINDOW

    @callback
    def _fetch(self, line: dict[str, Any], notice: _Notice) -> None:
        self.hass.async_create_background_task(self._save_photo(line, notice), f"{DOMAIN}_activity_photo")

    async def _save_photo(self, line: dict[str, Any], notice: _Notice) -> None:
        kind = line["kind"]
        try:
            if notice.index:
                jpeg = await self.bridge.api.image(kind, notice.event_id, notice.index)
            else:
                jpeg = await self.bridge.api.image(kind)
        except AnjieloError as err:
            _LOGGER.warning("Anjielo activity: %s photo not downloaded (%s)", kind, err)
            return
        if not jpeg or (notice.size is not None and len(jpeg) != notice.size):
            # Already replaced by a newer photo: that one has its own notice.
            _LOGGER.debug("Anjielo activity: %s photo replaced before download", kind)
            return
        if not self._room_for(line, notice):
            return
        try:
            rel = (
                self.bridge.device_id
                + "/"
                + await self.hass.async_add_executor_job(
                    _write_photo, self.dir, dt_util.as_local(notice.time), kind, jpeg
                )
            )
        except OSError as err:
            _LOGGER.warning("Anjielo activity: %s photo not saved (%s)", kind, err)
            return
        if not self._room_for(line, notice):  # filled by photos saved in the meantime
            await self.hass.async_add_executor_job(_remove_photos, self.root, [rel])
            return
        _insert(line, rel, notice.event_id, notice.index, notice.time.isoformat())
        self._changed(line)


def _meta(line: dict[str, Any]) -> list[list[Any]]:
    """[event_id, index(, time)] of each photo of a line (lines written before
    the series have none: their photos are first photos of unknown events)."""
    meta = line.get("photo_meta")
    if not isinstance(meta, list) or len(meta) != len(line["photos"]):
        meta = [[None, 0] for _ in line["photos"]]
    return meta


def _insert(line: dict[str, Any], rel: str, event_id: str | None, index: int, time: str) -> None:
    """Add a photo in event order (the line's event_ids), then index order:
    an event's first photo stays before its series whatever arrives first."""
    order = line.get("event_ids", [])

    def key(eid: str | None, idx: int) -> tuple[int, int]:
        return (order.index(eid) if eid in order else len(order), idx)

    meta = _meta(line)
    new = key(event_id, index)
    pos = len(meta)
    while pos > 0 and key(*meta[pos - 1][:2]) > new:
        pos -= 1
    line["photos"].insert(pos, rel)
    meta.insert(pos, [event_id, index, time])
    line["photo_meta"] = meta


def _drop_series(line: dict[str, Any]) -> list[str]:
    """Remove a line's series photos (index > 0); returns their paths."""
    meta = _meta(line)
    if not any(m[1] > 0 for m in meta):
        return []
    keep = [(r, m) for r, m in zip(line["photos"], meta, strict=False) if m[1] == 0]
    dropped = [r for r, m in zip(line["photos"], meta, strict=False) if m[1] > 0]
    line["photos"] = [r for r, _ in keep]
    line["photo_meta"] = [m for _, m in keep]
    return dropped


def _move_photos(root: Path, prefix: str, rels: list[str]) -> None:
    """Move photos (and thumbnails) from root/<rel> to root/<prefix><rel>, then
    remove the day folders left empty. A missing file is skipped."""
    days = set()
    for rel in rels:
        for name in (rel, thumb_of(rel)):
            src, dst = root / name, root / (prefix + name)
            if src.is_file():
                dst.parent.mkdir(parents=True, exist_ok=True)
                src.replace(dst)
        days.add((root / rel).parent)
    for day in days:
        if day != root and day.is_dir() and not any(day.iterdir()):
            day.rmdir()


def _remove_photos(root: Path, rels: list[str]) -> None:
    """Delete photos (paths from the log) and their thumbnails."""
    for rel in rels:
        for p in (root / rel, root / thumb_of(rel)):
            p.unlink(missing_ok=True)


def _time(line: dict[str, Any], key: str = "time") -> datetime:
    return dt_util.parse_datetime(line.get(key) or line["time"]) or dt_util.utcnow()


def _write_photo(root: Path, when: datetime, kind: str, jpeg: bytes) -> str:
    """Write <root>/<date>/<HHMMSS>_<kind>.jpg and its thumbnail
    (<HHMMSS>_<kind>.thumb.jpg); returns the photo's path relative to root."""
    day = root / when.strftime("%Y-%m-%d")
    day.mkdir(parents=True, exist_ok=True)
    stem = f"{when.strftime('%H%M%S')}_{kind}"
    # The name is reserved by an exclusive create ("x"): photos are written by
    # parallel executor jobs, and two of the same kind in the same second must
    # not both take the same free name.
    n = 1
    while True:
        name = stem if n == 1 else f"{stem}_{n}"
        path = day / f"{name}.jpg"
        try:
            with path.open("xb") as f:
                f.write(jpeg)
            break
        except FileExistsError:
            n += 1
    try:
        _write_thumb(jpeg, day / f"{name}.thumb.jpg")
    except Exception as err:
        _LOGGER.debug("Anjielo activity: no thumbnail for %s (%s)", path.name, err)
    return f"{day.name}/{name}.jpg"


def _write_thumb(jpeg: bytes, path: Path) -> None:
    from PIL import Image  # Home Assistant core dependency

    with Image.open(BytesIO(jpeg)) as img:
        img.thumbnail((THUMB_WIDTH, THUMB_WIDTH))
        img.convert("RGB").save(path, "JPEG", quality=75)


def thumb_of(rel: str) -> str:
    """Thumbnail of a photo path from the log."""
    return rel.removesuffix(".jpg") + ".thumb.jpg"


def _remove_days_before(root: Path, first_day: str) -> int:
    """Delete the day folders (YYYY-MM-DD) before first_day; returns how many."""
    if not root.is_dir():
        return 0
    n = 0
    for day in root.iterdir():
        # ISO dates sort as strings; anything else in the folder is left alone.
        if day.is_dir() and len(day.name) == 10 and day.name[4] == "-" and day.name < first_day:
            shutil.rmtree(day, ignore_errors=True)
            n += 1
    return n
