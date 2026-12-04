"""Activity log: lines, alert / motion deduplication, photos on disk, persistence."""

from __future__ import annotations

import asyncio
import io
import json
from collections.abc import Callable
from datetime import timedelta
from pathlib import Path

import pytest
from homeassistant.core import HomeAssistant
from homeassistant.helpers import entity_registry as er
from homeassistant.util import dt as dt_util
from PIL import Image
from pytest_homeassistant_custom_component.common import async_capture_events

from custom_components.anjielo import ACTIVITY_CARD_URL, activity
from custom_components.anjielo.activity import EVENT_ACTIVITY, thumb_of
from custom_components.anjielo.views import LIST_URL, _resolve

from .conftest import FakeBridge
from .test_anjielo import _setup


def _jpeg(color: str = "red") -> bytes:
    buf = io.BytesIO()
    Image.new("RGB", (1280, 720), color).save(buf, "JPEG")
    return buf.getvalue()


SCALE = 0.1  # 1 s of the log's windows lasts 100 ms in these tests


@pytest.fixture
def freezer(monkeypatch) -> None:
    """Shorter windows (real time: freezegun would also stop aiohttp's clock)."""
    for name in ("ALERT_WINDOW", "MOTION_MERGE", "PHOTO_WINDOW", "OPEN_WINDOW"):
        monkeypatch.setattr(activity, name, getattr(activity, name) * SCALE)


@pytest.fixture
def media(hass: HomeAssistant, tmp_path: Path) -> Path:
    hass.config.media_dirs = {"local": str(tmp_path)}
    return tmp_path / "anjielo" / "pictures"


async def _event(fb: FakeBridge, key: str, **data) -> None:
    await fb.publish(f"event/{key}", json.dumps(data), retain=False)


async def _photo(fb: FakeBridge, kind: str, jpeg: bytes, event_id: str | None = None) -> None:
    await fb.publish_image(kind, jpeg, dt_util.utcnow().isoformat(), event_id)


async def _quick(hass: HomeAssistant) -> None:
    """Let the SSE message arrive (~50 ms, small against the windows)."""
    for _ in range(5):
        await asyncio.sleep(0.01)
        await hass.async_block_till_done()


async def _until(hass: HomeAssistant, cond: Callable[[], bool]) -> None:
    """Wait until cond() holds (at most 5 s): a photo's download and save run in
    threads, so under load they can take longer than _quick's ~50 ms."""
    async with asyncio.timeout(5):
        while not cond():
            await asyncio.sleep(0.01)
            await hass.async_block_till_done()


async def _tick(hass: HomeAssistant, _freezer, seconds: float) -> None:
    await asyncio.sleep(seconds * SCALE)
    await _quick(hass)


def _photo_count(hass: HomeAssistant, index: int = 0) -> int:
    """Photos saved on line `index` (0 while that line does not exist yet)."""
    lines = _lines(hass)
    return len(lines[index]["photos"]) if len(lines) > index else 0


def _lines(hass: HomeAssistant) -> list[dict]:
    entry = hass.config_entries.async_entries("anjielo")[0]
    return entry.runtime_data.activity.lines


async def test_doorbell_line_with_photo(hass, fake_bridge, media, freezer) -> None:
    changes = async_capture_events(hass, EVENT_ACTIVITY)
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "doorbell", event_type="ring")
    await _quick(hass)
    (line,) = _lines(hass)
    assert line["kind"] == "doorbell" and line["photos"] == []

    jpeg = _jpeg()
    await _tick(hass, freezer, 7)
    await _photo(fake_bridge, "doorbell", jpeg)
    await _until(hass, lambda: len(line["photos"]) == 1)
    (rel,) = line["photos"]
    assert (media / rel).read_bytes() == jpeg
    with Image.open(media / thumb_of(rel)) as t:
        assert t.size == (320, 180)
    assert len(changes) == 2  # new line, then its photo


async def test_photo_goes_to_its_event(hass, fake_bridge, media, freezer) -> None:
    """A photo naming its event goes to that event's line, however late, even
    when a newer line of the same kind came in between (a second ring)."""
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "doorbell", event_type="ring", event_id="ring1")
    await _quick(hass)
    await _tick(hass, freezer, 40)
    await _event(fake_bridge, "doorbell", event_type="ring", event_id="ring2")
    await _quick(hass)
    await _tick(hass, freezer, 10)
    await _photo(fake_bridge, "doorbell", _jpeg(), "ring1")  # 50 s after its ring
    first, second = _lines(hass)
    await _until(hass, lambda: len(first["photos"]) == 1)
    assert len(first["photos"]) == 1 and second["photos"] == []
    await _photo(fake_bridge, "doorbell", _jpeg(), "ring2")
    await _photo(fake_bridge, "doorbell", _jpeg(), "unknown")  # no such line: kept aside
    await _until(hass, lambda: len(second["photos"]) == 1)
    assert len(first["photos"]) == 1 and len(second["photos"]) == 1


async def test_photo_without_event_id(hass, fake_bridge, media, freezer) -> None:
    """Older bridges: a photo naming no event goes by time (PHOTO_WINDOW)."""
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "doorbell", event_type="ring")
    await _quick(hass)
    await _tick(hass, freezer, 60)
    await _photo(fake_bridge, "doorbell", _jpeg())
    await _quick(hass)
    (line,) = _lines(hass)
    assert line["photos"] == []


async def test_merged_motion_keeps_event_ids(hass, fake_bridge, media, freezer) -> None:
    """A motion merged into the previous line: its photo goes there too."""
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "motion", event_type="detected", event_id="m1")
    await _tick(hass, freezer, 5)
    await _event(fake_bridge, "motion", event_type="detected", event_id="m2")
    await _quick(hass)
    await _photo(fake_bridge, "motion", _jpeg(), "m2")
    await _until(hass, lambda: len(_lines(hass)[0]["photos"]) == 1)
    (line,) = _lines(hass)
    assert line["count"] == 2 and line["event_ids"] == ["m1", "m2"] and len(line["photos"]) == 1


async def test_gate_photo(hass, fake_bridge, media, freezer) -> None:
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "gate_opened", event_type="opened", source="gate", dp="236")
    await _tick(hass, freezer, 3)
    await _photo(fake_bridge, "gate", _jpeg())
    await _until(hass, lambda: len(_lines(hass)[0]["photos"]) == 1)
    (line,) = _lines(hass)
    assert line["kind"] == "gate" and len(line["photos"]) == 1


async def test_opening_source(hass, fake_bridge, media, freezer) -> None:
    """ "From Home Assistant" only for the opening that follows a press of its
    open button in HA (one press, one opening); any other: no source."""
    await _setup(hass, fake_bridge)
    button = er.async_get(hass).async_get_entity_id("button", "anjielo", "anjielo_devtest_open_lock")

    async def press() -> None:
        await hass.services.async_call("button", "press", {"entity_id": button}, blocking=True)

    await press()
    await _event(fake_bridge, "lock_opened", event_type="opened")  # pressed just before
    await _quick(hass)
    await _event(fake_bridge, "lock_opened", event_type="opened")  # the same press: not twice
    await _quick(hass)
    await press()
    await _tick(hass, freezer, 16)  # too long after the press (OPEN_WINDOW 15 s)
    await _event(fake_bridge, "lock_opened", event_type="opened")
    await _quick(hass)
    await press()
    await _event(fake_bridge, "gate_opened", event_type="opened")  # another opening
    await _quick(hass)
    assert [(ln["kind"], ln.get("source")) for ln in _lines(hass)] == [
        ("lock", "home_assistant"),
        ("lock", None),
        ("lock", None),
        ("gate", None),
    ]


async def test_alert_alone_is_held_then_written(hass, fake_bridge, media, freezer) -> None:
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "alert", event_type="tamper")
    await _quick(hass)
    assert _lines(hass) == []  # on hold
    await _tick(hass, freezer, 2)
    await _photo(fake_bridge, "alert", _jpeg())  # photo before the line: kept aside
    await _quick(hass)
    await _tick(hass, freezer, 4)
    await _until(hass, lambda: _photo_count(hass) == 1)
    (line,) = _lines(hass)
    assert line["kind"] == "alert" and line["subtype"] == "tamper"
    assert len(line["photos"]) == 1


@pytest.mark.parametrize("other", ["motion", "doorbell"])
async def test_alert_with_detection_dropped(hass, fake_bridge, media, freezer, other) -> None:
    await _setup(hass, fake_bridge)
    # alert first, detection 2 s later
    await _event(fake_bridge, "alert", event_type=other)
    await _tick(hass, freezer, 2)
    await _event(fake_bridge, other, event_type="detected")
    await _tick(hass, freezer, 10)
    assert [ln["kind"] for ln in _lines(hass)] == [other]
    # detection first, alert 3 s later
    await _tick(hass, freezer, 60)
    await _event(fake_bridge, other, event_type="detected")
    await _tick(hass, freezer, 3)
    await _event(fake_bridge, "alert", event_type="sound")
    await _tick(hass, freezer, 10)
    assert [ln["kind"] for ln in _lines(hass)] == [other, other]


async def test_motion_merged(hass, fake_bridge, media, freezer) -> None:
    await _setup(hass, fake_bridge)
    for color in ("red", "green", "blue", "white"):
        await _event(fake_bridge, "motion", event_type="detected")
        await _tick(hass, freezer, 2)
        await _photo(fake_bridge, "motion", _jpeg(color))
        await _tick(hass, freezer, 10)
    await _until(hass, lambda: _photo_count(hass) == 3)
    (line,) = _lines(hass)
    assert line["count"] == 4
    assert len(line["photos"]) == 3  # MAX_PHOTOS
    await _tick(hass, freezer, 30)
    await _event(fake_bridge, "motion", event_type="detected", subtype="human")
    await _quick(hass)
    assert len(_lines(hass)) == 2 and _lines(hass)[1]["subtype"] == "human"


async def test_old_photo_not_attached(hass, fake_bridge, media, freezer) -> None:
    # The bridge replays its last notice (retained) on connection: not a new photo.
    fake_bridge.images["doorbell"] = _jpeg()
    fake_bridge.state["image/doorbell"] = json.dumps(
        {"time": dt_util.utcnow().isoformat(), "size": len(fake_bridge.images["doorbell"])}
    )
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "doorbell", event_type="ring")
    await _quick(hass)
    await fake_bridge.drop_clients()  # reconnects (after 2 s): the notice comes again
    await asyncio.sleep(2.5)
    await _quick(hass)
    assert fake_bridge.queues, "not reconnected"
    (line,) = _lines(hass)
    assert line["photos"] == []


async def test_log_survives_reload(hass, fake_bridge, media, freezer) -> None:
    entry = await _setup(hass, fake_bridge)
    await _event(fake_bridge, "lock_opened", event_type="opened")
    await _event(fake_bridge, "alert", event_type="tamper")  # on hold: written at unload
    await _quick(hass)
    assert await hass.config_entries.async_reload(entry.entry_id)
    await _quick(hass)
    assert [ln["kind"] for ln in _lines(hass)] == ["lock", "alert"]


def _old_line(days: float, kind: str = "doorbell") -> dict:
    t = dt_util.utcnow() - timedelta(days=days)
    return {"id": f"old{days}", "time": t.isoformat(), "kind": kind, "photos": []}


async def test_purge(hass, fake_bridge, media, freezer) -> None:
    await _setup(hass, fake_bridge)
    log = hass.config_entries.async_entries("anjielo")[0].runtime_data.activity
    log.lines[:0] = [_old_line(40), _old_line(31), _old_line(2)]
    today = dt_util.now().date()
    own = media / "devtest"  # the intercom's folder
    for d in (40, 31, 2, 0):
        (own / (today - timedelta(days=d)).isoformat()).mkdir(parents=True)
    (own / "notes").mkdir()  # not a day folder: left alone
    await log.async_purge()  # default: 30 days
    assert [ln["id"] for ln in log.lines] == ["old2"]
    left = sorted(p.name for p in own.iterdir())
    assert left == sorted([(today - timedelta(days=d)).isoformat() for d in (2, 0)] + ["notes"])


async def test_keep_days_option(hass, fake_bridge, media, freezer) -> None:
    entry = await _setup(hass, fake_bridge)
    log = entry.runtime_data.activity
    assert log.keep_days == 30
    log.lines[:0] = [_old_line(10), _old_line(2)]
    result = await hass.config_entries.options.async_init(entry.entry_id)
    assert result["step_id"] == "init"
    result = await hass.config_entries.options.async_configure(result["flow_id"], {"keep_days": 7})
    await hass.async_block_till_done()
    assert entry.options == {"keep_days": 7}
    assert log is entry.runtime_data.activity  # applied without a reload
    assert log.keep_days == 7
    assert [ln["id"] for ln in log.lines] == ["old2"]


async def test_list_and_photo_views(
    hass, fake_bridge, media, freezer, hass_client, hass_client_no_auth
) -> None:
    await _setup(hass, fake_bridge)
    anon = await hass_client_no_auth()
    assert (await anon.get(LIST_URL)).status == 401

    jpeg = _jpeg()
    await _event(fake_bridge, "lock_opened", event_type="opened")
    await _tick(hass, freezer, 1)
    await _photo(fake_bridge, "lock", jpeg)
    await _until(hass, lambda: _photo_count(hass) == 1)
    await _tick(hass, freezer, 1)
    await _event(fake_bridge, "doorbell", event_type="ring")
    await _tick(hass, freezer, 1)
    await _event(fake_bridge, "motion", event_type="detected")
    await _quick(hass)

    client = await hass_client()
    body = await (await client.get(LIST_URL)).json()
    assert body["device_id"] == "devtest"
    # no gate button in the test discovery (counted as shown), motion detection on
    assert body["default_kinds"] == ["doorbell", "gate", "lock", "motion", "alert"]
    assert [ln["kind"] for ln in body["lines"]] == ["motion", "doorbell", "lock"]  # newest first

    (photo,) = body["lines"][2]["photos"]
    resp = await anon.get(photo["url"])  # signed: no token needed
    assert resp.status == 200
    assert await resp.read() == jpeg
    assert "immutable" in resp.headers["Cache-Control"]
    thumb = await anon.get(photo["thumb"])
    assert thumb.status == 200 and len(await thumb.read()) < len(jpeg)
    assert (await anon.get(photo["url"].replace("s=", "s=0"))).status == 403
    # same link on the next list (cacheable)
    again = await (await client.get(LIST_URL)).json()
    assert again["lines"][2]["photos"][0]["url"] == photo["url"]

    body = await (await client.get(LIST_URL, params={"kinds": "lock,doorbell", "limit": "1"})).json()
    assert [ln["kind"] for ln in body["lines"]] == ["doorbell"]
    before = body["lines"][0]["time"]
    body = await (await client.get(LIST_URL, params={"kinds": "lock,doorbell", "before": before})).json()
    assert [ln["kind"] for ln in body["lines"]] == ["lock"]


async def test_default_kinds_follow_device_page(hass, fake_bridge, media, freezer, hass_client) -> None:
    await _setup(hass, fake_bridge)
    reg = er.async_get(hass)
    lock = reg.async_get_entity_id("button", "anjielo", "anjielo_devtest_open_lock")
    reg.async_update_entity(lock, hidden_by=er.RegistryEntryHider.USER)
    await fake_bridge.publish("state/motion_detection", "false")
    await _quick(hass)
    client = await hass_client()
    body = await (await client.get(LIST_URL)).json()
    assert body["default_kinds"] == ["doorbell", "gate", "alert"]


def test_photo_path_stays_in_pictures(tmp_path) -> None:
    root = tmp_path / "pictures"
    (root / "2026-11-24").mkdir(parents=True)
    (root / "2026-11-24" / "a.jpg").write_bytes(b"x")
    (tmp_path / "secret.jpg").write_bytes(b"x")
    assert _resolve(root, "2026-11-24/a.jpg") is not None
    assert _resolve(root, "../secret.jpg") is None
    assert _resolve(root, "2026-11-24/missing.jpg") is None


async def test_activity_card_served_and_subscription(
    hass, fake_bridge, media, freezer, hass_client, hass_ws_client
) -> None:
    from homeassistant.components.frontend import DATA_EXTRA_MODULE_URL, UrlManager

    hass.data[DATA_EXTRA_MODULE_URL] = UrlManager(lambda *_: None, [])
    hass.config.components.add("frontend")
    await _setup(hass, fake_bridge)
    ws = await hass_ws_client(hass)  # before hass_client (it freezes the router)
    urls = [u for u in hass.data[DATA_EXTRA_MODULE_URL].urls if u.startswith(ACTIVITY_CARD_URL)]
    assert urls, "activity card not loaded in dashboards"
    resp = await (await hass_client()).get(urls[0])
    assert resp.status == 200 and "anjielo-activity-card" in await resp.text()

    await ws.send_json({"id": 1, "type": "anjielo/activity/subscribe"})
    assert (await ws.receive_json())["success"]
    await _event(fake_bridge, "doorbell", event_type="ring")
    msg = await ws.receive_json()
    assert msg["type"] == "event" and msg["event"]["device_id"] == "devtest"


async def _series(fb: FakeBridge, kind: str, event_id: str, index: int, jpeg: bytes) -> None:
    await fb.publish_series(kind, event_id, index, jpeg, dt_util.utcnow().isoformat())


async def test_series_follows_first_photo(hass, fake_bridge, media, freezer) -> None:
    """The series photos go to their event's line, after its first photo."""
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "motion", event_type="detected", event_id="m1")
    await _quick(hass)
    first = _jpeg("red")
    await _photo(fake_bridge, "motion", first, "m1")
    await _quick(hass)
    series = [_jpeg(c) for c in ("green", "blue")]
    for i, jpeg in enumerate(series, 1):
        await _series(fake_bridge, "motion", "m1", i, jpeg)
        await _until(hass, lambda i=i: _photo_count(hass) == 1 + i)
    (line,) = _lines(hass)
    assert [(media / r).read_bytes() for r in line["photos"]] == [first, *series]
    assert [m[:2] for m in line["photo_meta"]] == [["m1", 0], ["m1", 1], ["m1", 2]]
    for rel in line["photos"]:
        assert (media / thumb_of(rel)).exists()


async def test_series_order_kept(hass, fake_bridge, media, freezer) -> None:
    """A series photo saved before the first photo (slower download) still
    comes after it: photos[0] is always the first photo."""
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "doorbell", event_type="ring", event_id="r1")
    await _quick(hass)
    await _series(fake_bridge, "doorbell", "r1", 2, _jpeg("blue"))
    await _series(fake_bridge, "doorbell", "r1", 1, _jpeg("green"))
    await _quick(hass)
    first = _jpeg("red")
    await _photo(fake_bridge, "doorbell", first, "r1")
    await _until(hass, lambda: _photo_count(hass) == 3)
    (line,) = _lines(hass)
    assert [m[:2] for m in line["photo_meta"]] == [["r1", 0], ["r1", 1], ["r1", 2]]
    assert (media / line["photos"][0]).read_bytes() == first


async def test_series_limits(hass, fake_bridge, media, freezer) -> None:
    """At most MAX_SERIES photos per event, and none for an unknown event."""
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "gate_opened", event_type="opened", event_id="g1")
    await _quick(hass)
    await _photo(fake_bridge, "gate", _jpeg(), "g1")
    await _quick(hass)
    for i in range(1, 8):
        await _series(fake_bridge, "gate", "g1", i, _jpeg("green"))
    await _series(fake_bridge, "gate", "nope", 1, _jpeg("blue"))
    await _until(hass, lambda: _photo_count(hass) == 1 + activity.MAX_SERIES)
    await _quick(hass)  # any photo past the limit would show up now
    (line,) = _lines(hass)
    assert len(line["photos"]) == 1 + activity.MAX_SERIES
    indexes = [m[1] for m in line["photo_meta"]]  # downloads end in any order
    assert indexes[0] == 0 and len(set(indexes[1:])) == activity.MAX_SERIES and 0 not in indexes[1:]


async def test_merged_motion_series(hass, fake_bridge, media, freezer) -> None:
    """Merged motions: series only for the events whose first photo is kept
    (MAX_PHOTOS of them), in event order."""
    await _setup(hass, fake_bridge)
    for n in range(4):
        eid = f"m{n}"
        await _event(fake_bridge, "motion", event_type="detected", event_id=eid)
        await _quick(hass)
        await _photo(fake_bridge, "motion", _jpeg(), eid)
        await _quick(hass)
        await _series(fake_bridge, "motion", eid, 1, _jpeg("green"))
        await _until(hass, lambda n=n: _photo_count(hass) == 2 * min(n + 1, activity.MAX_PHOTOS))
        await _tick(hass, freezer, 5)
    (line,) = _lines(hass)
    assert line["count"] == 4
    assert [m[:2] for m in line["photo_meta"]] == [
        ["m0", 0],
        ["m0", 1],
        ["m1", 0],
        ["m1", 1],
        ["m2", 0],
        ["m2", 1],
    ]


async def test_series_purged_after_a_week(hass, fake_bridge, media, freezer) -> None:
    """After SERIES_KEEP_DAYS only the first photo of each event is kept; the
    series photos and their thumbnails are deleted."""
    await _setup(hass, fake_bridge)
    log = hass.config_entries.async_entries("anjielo")[0].runtime_data.activity
    lines = []
    for days in (8, 3):
        line = _old_line(days, "motion")
        day = media / "d"
        day.mkdir(parents=True, exist_ok=True)
        rels = []
        for i in range(3):
            rel = f"d/{days}_{i}.jpg"
            (media / rel).write_bytes(b"x")
            (media / thumb_of(rel)).write_bytes(b"t")
            rels.append(rel)
        line["photos"] = rels
        line["photo_meta"] = [["e", 0], ["e", 1], ["e", 2]]
        lines.append(line)
    log.lines[:0] = lines
    await log.async_purge()
    old, recent = log.lines[0], log.lines[1]
    assert old["photos"] == ["d/8_0.jpg"] and old["photo_meta"] == [["e", 0]]
    assert not (media / "d/8_1.jpg").exists() and not (media / thumb_of("d/8_1.jpg")).exists()
    assert (media / "d/8_0.jpg").exists()
    assert len(recent["photos"]) == 3


async def test_view_hides_photo_meta(hass, fake_bridge, media, freezer, hass_client) -> None:
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "motion", event_type="detected", event_id="m1")
    await _quick(hass)
    await _photo(fake_bridge, "motion", _jpeg(), "m1")
    await _quick(hass)
    await _series(fake_bridge, "motion", "m1", 1, _jpeg("green"))
    await _until(hass, lambda: _photo_count(hass) == 2)
    client = await hass_client()
    (line,) = (await (await client.get(LIST_URL)).json())["lines"]
    assert "photo_meta" not in line and len(line["photos"]) == 2


async def test_view_gives_each_photo_its_time(hass, fake_bridge, media, freezer, hass_client) -> None:
    """Each photo has the time it was taken (the series photos follow the
    first one by about a second each); photos saved without one (older logs)
    get the line's time."""
    await _setup(hass, fake_bridge)
    await _event(fake_bridge, "gate_opened", event_type="opened", event_id="g1")
    await _quick(hass)
    t0 = dt_util.utcnow()
    times = [(t0 + timedelta(seconds=s)).isoformat() for s in (0, 1, 2)]
    await fake_bridge.publish_image("gate", _jpeg(), times[0], "g1")
    await _quick(hass)
    for i in (1, 2):
        await fake_bridge.publish_series("gate", "g1", i, _jpeg("green"), times[i])
        await _until(hass, lambda i=i: _photo_count(hass) == 1 + i)
    client = await hass_client()
    (line,) = (await (await client.get(LIST_URL)).json())["lines"]
    assert [p["time"] for p in line["photos"]] == times

    (stored,) = _lines(hass)
    stored["photo_meta"] = [m[:2] for m in stored["photo_meta"]]  # written before photo times
    (line,) = (await (await client.get(LIST_URL)).json())["lines"]
    assert [p["time"] for p in line["photos"]] == [stored["time"]] * 3


def test_photo_names_never_collide(tmp_path: Path, monkeypatch: pytest.MonkeyPatch) -> None:
    """Two photos of the same kind in the same second, written by parallel
    executor jobs, get two files: the name is reserved atomically, not checked
    then written (the second job may see the name still free)."""
    when = dt_util.parse_datetime("2026-11-30T12:00:00+00:00")
    assert when is not None
    first = activity._write_photo(tmp_path, when, "motion", b"first")
    monkeypatch.setattr(Path, "exists", lambda self: False)  # the race window
    second = activity._write_photo(tmp_path, when, "motion", b"second")
    assert first != second
    assert (tmp_path / first).read_bytes() == b"first"
    assert (tmp_path / second).read_bytes() == b"second"
