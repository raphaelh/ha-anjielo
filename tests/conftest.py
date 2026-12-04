"""Fixtures for the integration tests: a fake bridge (aiohttp) on 127.0.0.1."""

from __future__ import annotations

import asyncio
import json

import pytest
from aiohttp import web

pytest_plugins = ["pytest_homeassistant_custom_component"]

TOKEN = "test-token"
JPEG = b"\xff\xd8\xff\xe0" + b"x" * 200_000 + b"\xff\xd9"


def _disc(component, key, **conf):
    return {"component": component, "key": key, "config": conf}


# Same shape as the bridge's GET /api/discovery (API v1), a subset of entities.
DISCOVERY = [
    _disc(
        "event",
        "doorbell",
        name="Doorbell",
        device_class="doorbell",
        event_types=["ring"],
        state_topic="event/doorbell",
        json_attributes_topic="event/doorbell",
    ),
    _disc(
        "image",
        "doorbell_photo",
        name="Doorbell photo",
        image_topic="image/doorbell",
        image_encoding="b64",
        content_type="image/jpeg",
    ),
    _disc("button", "open_lock", name="Open lock", command_topic="cmd/open_lock", payload_press="PRESS"),
    _disc(
        "switch",
        "motion_detection",
        name="Motion detection",
        entity_category="config",
        state_topic="state/motion_detection",
        command_topic="cmd/motion_detection",
        payload_on="true",
        payload_off="false",
    ),
    _disc(
        "select",
        "motion_sensitivity",
        name="Motion sensitivity",
        entity_category="config",
        options=["low", "medium", "high"],
        state_topic="state/motion_sensitivity",
        command_topic="cmd/motion_sensitivity",
    ),
    _disc(
        "sensor",
        "sd_card",
        name="SD card",
        entity_category="diagnostic",
        device_class="enum",
        options=["normal", "no_card"],
        state_topic="state/sd_card",
    ),
    _disc(
        "sensor", "doors", name="Doors", state_topic="state/doors", json_attributes_topic="state/doors_attr"
    ),
]


class FakeBridge:
    def __init__(self) -> None:
        self.state = {
            "bridge": "online",
            "availability": "online",
            "state/motion_detection": "true",
            "state/motion_sensitivity": "high",
            "state/sd_card": "normal",
            "state/doors": "Door 1",
            "state/doors_attr": json.dumps({"doors": ["Door 1"]}),
        }
        self.commands: list[tuple[str, str]] = []
        self.queues: list[asyncio.Queue] = []
        self.image: bytes | None = None
        self.images: dict[str, bytes] = {}  # per kind; falls back to self.image
        self.series: dict[tuple[str, str, int], bytes] = {}  # (kind, event_id, index) -> photo
        self.image_requests = 0
        self.api_version: int | None = 1
        self.port = 0
        self.runner: web.AppRunner | None = None
        self.model: str | None = None  # DEVICE_MODEL, given by the user
        self.viewer_lease = False  # /api/info "viewer_lease" (bridge >= 0.12)
        self.viewers: list[dict] = []  # POST /api/viewer bodies
        self.talk_end = False  # /api/info "talk_end" (bridge with POST /api/talk/end)
        self.talk_ends = 0  # POST /api/talk/end calls
        self.zone_bodies: list[dict] = []  # POST /api/cmd/detection_zone bodies
        self.zone_status = 200  # its answer: 200 echoes the zones, else that error
        self.snapshot: bytes | None = None  # GET /api/snapshot (None: 503)
        self.snapshots = 0  # GET /api/snapshot calls

    def _auth(self, req: web.Request) -> None:
        if req.headers.get("Authorization") != f"Bearer {TOKEN}":
            raise web.HTTPUnauthorized()

    async def info(self, req):
        self._auth(req)
        info = {
            "device_id": "devtest",
            "name": "Front door",
            "version": "0.1.0",
            "manufacturer": "Anjielo (Tuya)",
            "rtsp": {
                "addr": ":8564",
                "user": "anjielo",
                "paths": {
                    "av": "anjielo",
                    "video": "anjielo_video",
                    "talk": "anjielo_talk",
                    "talk_sd": "anjielo_talk_sd",
                },
            },
        }
        if self.api_version is not None:
            info["api_version"] = self.api_version
        if self.model:
            info["model"] = self.model
        if self.viewer_lease:
            info["viewer_lease"] = True
        if self.talk_end:
            info["talk_end"] = True
        return web.json_response(info)

    async def viewer(self, req):
        self._auth(req)
        self.viewers.append(json.loads(await req.text()))
        return web.Response(status=204)

    async def end_talk(self, req):
        self._auth(req)
        self.talk_ends += 1
        return web.Response(status=204)

    async def discovery(self, req):
        self._auth(req)
        return web.json_response(DISCOVERY)

    async def get_state(self, req):
        self._auth(req)
        return web.json_response(self.state)

    async def get_image(self, req):
        self._auth(req)
        self.image_requests += 1
        if "event" in req.query or "index" in req.query:
            key = (req.match_info["kind"], req.query.get("event", ""), int(req.query.get("index", "0")))
            img = self.series.get(key)
        else:
            img = self.images.get(req.match_info["kind"], self.image)
        if img is None:
            raise web.HTTPNotFound()
        return web.Response(body=img, content_type="image/jpeg")

    async def cmd(self, req):
        self._auth(req)
        self.commands.append((req.match_info["key"], await req.text()))
        return web.Response(status=202)

    async def detection_zone(self, req):
        self._auth(req)
        body = json.loads(await req.text())
        self.zone_bodies.append(body)
        if self.zone_status != 200:
            return web.Response(status=self.zone_status, text="refused")
        zones = [{"ispoly": 0, "points": z["points"]} for z in body["zones"]]
        return web.json_response({"zones": zones})

    async def get_snapshot(self, req):
        self._auth(req)
        self.snapshots += 1
        if self.snapshot is None:
            return web.Response(status=503, text="intercom disconnected")
        return web.Response(body=self.snapshot, content_type="image/jpeg")

    async def events(self, req):
        self._auth(req)
        resp = web.StreamResponse(headers={"Content-Type": "text/event-stream"})
        await resp.prepare(req)
        q: asyncio.Queue = asyncio.Queue()
        self.queues.append(q)
        try:
            await resp.write(b'event: hello\ndata: {"device_id":"devtest"}\n\n')
            while True:
                msg = await q.get()
                if msg is None:
                    break
                await resp.write(f"event: msg\ndata: {json.dumps(msg)}\n\n".encode())
        finally:
            self.queues.remove(q)
        return resp

    async def publish(self, topic: str, payload: str, retain: bool = True) -> None:
        if retain:
            self.state[topic] = payload
        for q in list(self.queues):
            await q.put({"topic": topic, "payload": payload, "retain": retain})

    async def publish_image(self, kind: str, jpeg: bytes, time: str, event_id: str | None = None) -> None:
        """Store the photo and announce it, like the bridge (notice only)."""
        self.image = jpeg
        notice = {"time": time, "size": len(jpeg)}
        if event_id:
            notice["event_id"] = event_id
        await self.publish("image/" + kind, json.dumps(notice))

    async def publish_series(self, kind: str, event_id: str, index: int, jpeg: bytes, time: str) -> None:
        """Store a series photo and announce it on photos/<kind> (not retained)."""
        self.series[(kind, event_id, index)] = jpeg
        notice = {
            "time": time,
            "size": len(jpeg),
            "width": 1280,
            "height": 720,
            "event_id": event_id,
            "index": index,
        }
        await self.publish("photos/" + kind, json.dumps(notice), retain=False)

    async def drop_clients(self) -> None:
        for q in list(self.queues):
            await q.put(None)

    async def start(self) -> None:
        app = web.Application()
        app.router.add_get("/api/info", self.info)
        app.router.add_get("/api/discovery", self.discovery)
        app.router.add_get("/api/state", self.get_state)
        app.router.add_get("/api/image/{kind}", self.get_image)
        app.router.add_post("/api/cmd/detection_zone", self.detection_zone)
        app.router.add_post("/api/cmd/{key}", self.cmd)
        app.router.add_get("/api/snapshot", self.get_snapshot)
        app.router.add_post("/api/viewer", self.viewer)
        app.router.add_post("/api/talk/end", self.end_talk)
        app.router.add_get("/api/events", self.events)
        self.runner = web.AppRunner(app, shutdown_timeout=0.1)
        await self.runner.setup()
        site = web.TCPSite(self.runner, "127.0.0.1", 0)
        await site.start()
        self.port = site._server.sockets[0].getsockname()[1]

    async def stop(self) -> None:
        await self.drop_clients()
        if self.runner:
            await self.runner.cleanup()


@pytest.fixture(autouse=True)
def auto_enable_custom_integrations(enable_custom_integrations):
    yield


@pytest.fixture
async def fake_bridge(socket_enabled):
    fb = FakeBridge()
    await fb.start()
    yield fb
    await fb.stop()
