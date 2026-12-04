"""Anjielo integration against a fake bridge: config flow, entities, SSE, commands."""

from __future__ import annotations

import asyncio
import logging

import pytest
import voluptuous as vol
from homeassistant import config_entries
from homeassistant.const import CONF_API_TOKEN, CONF_HOST, CONF_PORT, STATE_UNAVAILABLE, EntityCategory
from homeassistant.core import HomeAssistant
from homeassistant.data_entry_flow import FlowResultType
from homeassistant.helpers import device_registry as dr
from homeassistant.helpers import entity_registry as er
from homeassistant.helpers.service_info.hassio import HassioServiceInfo
from pytest_homeassistant_custom_component.common import MockConfigEntry
from pytest_homeassistant_custom_component.components.diagnostics import (
    get_diagnostics_for_config_entry,
)

from custom_components.anjielo import CARD_URL, entity
from custom_components.anjielo.api import SSEParser
from custom_components.anjielo.camera import rtsp_url
from custom_components.anjielo.const import CONF_RTSP_PORT, DOMAIN

from .conftest import JPEG, TOKEN, FakeBridge


def _data(fb: FakeBridge, token: str = TOKEN) -> dict:
    return {CONF_HOST: "127.0.0.1", CONF_PORT: fb.port, CONF_RTSP_PORT: 8564, CONF_API_TOKEN: token}


async def _setup(hass: HomeAssistant, fb: FakeBridge) -> MockConfigEntry:
    entry = MockConfigEntry(domain=DOMAIN, unique_id="devtest", data=_data(fb))
    entry.add_to_hass(hass)
    assert await hass.config_entries.async_setup(entry.entry_id)
    await _settle(hass)
    return entry


async def _settle(hass: HomeAssistant) -> None:
    for _ in range(20):
        await asyncio.sleep(0.02)
        await hass.async_block_till_done()


def _eid(hass: HomeAssistant, platform: str, key: str) -> str:
    eid = er.async_get(hass).async_get_entity_id(platform, DOMAIN, f"anjielo_devtest_{key}")
    assert eid, f"{platform} {key} missing"
    return eid


async def test_sse_parser_long_line_and_split_chunks():
    p = SSEParser()
    big = "a" * 300_000
    raw = (": ping\n\nevent: msg\ndata: " + big + "\n\nevent: hello\ndata: {}\n\n").encode()
    out = []
    for i in range(0, len(raw), 7000):
        out += p.feed(raw[i : i + 7000])
    assert out == [("msg", big), ("hello", "{}")]


async def test_config_flow(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    result = await hass.config_entries.flow.async_init(DOMAIN, context={"source": config_entries.SOURCE_USER})
    assert result["type"] is FlowResultType.FORM
    result = await hass.config_entries.flow.async_configure(result["flow_id"], _data(fake_bridge, "wrong"))
    assert result["errors"] == {"base": "invalid_auth"}
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {**_data(fake_bridge), CONF_HOST: " 127.0.0.1 "}
    )
    assert result["type"] is FlowResultType.CREATE_ENTRY
    assert result["title"] == "Intercom"
    assert result["result"].unique_id == "devtest"
    assert result["data"][CONF_HOST] == "127.0.0.1"
    await _settle(hass)


async def test_config_flow_cannot_connect(hass: HomeAssistant, socket_enabled) -> None:
    result = await hass.config_entries.flow.async_init(DOMAIN, context={"source": config_entries.SOURCE_USER})
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"],
        {CONF_HOST: "127.0.0.1", CONF_PORT: 1, CONF_RTSP_PORT: 8564, CONF_API_TOKEN: "x"},
    )
    assert result["errors"] == {"base": "cannot_connect"}


async def test_entities_state_and_push(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    entry = await _setup(hass, fake_bridge)
    sw = _eid(hass, "switch", "motion_detection")
    sel = _eid(hass, "select", "motion_sensitivity")
    sd = _eid(hass, "sensor", "sd_card")
    doors = _eid(hass, "sensor", "doors")
    assert hass.states.get(sw).state == "on"
    assert hass.states.get(sel).state == "high"
    assert hass.states.get(sd).state == "normal"
    assert hass.states.get(doors).attributes["doors"] == ["Door 1"]
    assert hass.states.get(sw).name == "Intercom Motion detection"
    assert hass.states.get(sd).name == "Intercom SD card"

    await fake_bridge.publish("state/motion_detection", "false")
    await fake_bridge.publish("state/motion_sensitivity", "low")
    await fake_bridge.publish("state/sd_card", "no_card")
    await _settle(hass)
    assert hass.states.get(sw).state == "off"
    assert hass.states.get(sel).state == "low"
    assert hass.states.get(sd).state == "no_card"

    # unavailable while the intercom session is lost, then back
    await fake_bridge.publish("availability", "offline")
    await _settle(hass)
    assert hass.states.get(sw).state == STATE_UNAVAILABLE
    await fake_bridge.publish("availability", "online")
    await _settle(hass)
    assert hass.states.get(sw).state == "off"
    assert await hass.config_entries.async_unload(entry.entry_id)


async def test_commands(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    await _setup(hass, fake_bridge)
    await hass.services.async_call(
        "button", "press", {"entity_id": _eid(hass, "button", "open_lock")}, blocking=True
    )
    await hass.services.async_call(
        "switch",
        "turn_off",
        {"entity_id": _eid(hass, "switch", "motion_detection")},
        blocking=True,
    )
    await hass.services.async_call(
        "select",
        "select_option",
        {"entity_id": _eid(hass, "select", "motion_sensitivity"), "option": "medium"},
        blocking=True,
    )
    assert fake_bridge.commands == [
        ("open_lock", "PRESS"),
        ("motion_detection", "false"),
        ("motion_sensitivity", "medium"),
    ]


async def test_event_and_image(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    await _setup(hass, fake_bridge)
    ev = _eid(hass, "event", "doorbell")
    img = _eid(hass, "image", "doorbell_photo")
    assert hass.states.get(ev).state == "unknown"
    assert hass.states.get(img).state == "unknown"
    await fake_bridge.publish(
        "event/doorbell", '{"event_type":"ring","dp":"212","raw_subtype":"x"}', retain=False
    )
    await _settle(hass)
    st = hass.states.get(ev)
    assert st.state != "unknown"
    assert st.attributes["event_type"] == "ring"
    assert st.attributes["dp"] == "212"
    assert st.name == "Intercom Doorbell"

    # The photo is announced later; its state is the notice time, and the JPEG
    # is only downloaded when someone asks for it (then cached).
    await fake_bridge.publish_image("doorbell", JPEG, "2026-11-20T11:41:16.146Z")
    await _settle(hass)
    assert hass.states.get(img).state == "2026-11-20T11:41:16.146000+00:00"
    assert fake_bridge.image_requests == 0
    ent = hass.data["image"].get_entity(img)
    assert await ent.async_image() == JPEG
    assert await ent.async_image() == JPEG
    assert fake_bridge.image_requests == 1

    # A new photo invalidates the cache.
    fake_bridge.image = b"\xff\xd8new"
    await fake_bridge.publish("image/doorbell", '{"time":"2026-11-20T11:50:00Z","size":5}')
    await _settle(hass)
    assert await ent.async_image() == b"\xff\xd8new"


async def test_image_from_state_on_start(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    fake_bridge.image = JPEG
    fake_bridge.state["image/doorbell"] = '{"time":"2026-11-20T11:41:16Z","size":1}'
    await _setup(hass, fake_bridge)
    img = _eid(hass, "image", "doorbell_photo")
    assert hass.states.get(img).state == "2026-11-20T11:41:16+00:00"
    ent = hass.data["image"].get_entity(img)
    assert await ent.async_image() == JPEG


async def test_incompatible_bridge(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    """A bridge without api_version (or another one) is refused with a clear error."""
    fake_bridge.api_version = None
    result = await hass.config_entries.flow.async_init(DOMAIN, context={"source": config_entries.SOURCE_USER})
    result = await hass.config_entries.flow.async_configure(result["flow_id"], _data(fake_bridge))
    assert result["errors"] == {"base": "incompatible_version"}

    fake_bridge.api_version = 2
    entry = MockConfigEntry(domain=DOMAIN, unique_id="devtest", data=_data(fake_bridge))
    entry.add_to_hass(hass)
    assert not await hass.config_entries.async_setup(entry.entry_id)
    assert entry.state is config_entries.ConfigEntryState.SETUP_RETRY
    assert entry.reason is not None and "different releases" in entry.reason


async def test_connection_sensor(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    """On / off with the intercom (with the time of the change), unavailable
    without the bridge: the talk card tells the two cases apart."""
    entry = await _setup(hass, fake_bridge)
    conn = _eid(hass, "binary_sensor", "connection")
    st = hass.states.get(conn)
    assert st.state == "on"
    assert st.name == "Intercom Connection"
    assert st.attributes["device_class"] == "connectivity"
    await fake_bridge.publish("availability_since", "2026-11-26T06:58:23+01:00")
    await fake_bridge.publish("availability", "offline")
    await _settle(hass)
    st = hass.states.get(conn)
    assert st.state == "off"
    assert st.attributes["since"] == "2026-11-26T06:58:23+01:00"
    await fake_bridge.publish("bridge", "offline")
    await _settle(hass)
    assert hass.states.get(conn).state == STATE_UNAVAILABLE
    await fake_bridge.publish("bridge", "online")
    await fake_bridge.publish("availability", "online")
    await _settle(hass)
    assert hass.states.get(conn).state == "on"
    assert await hass.config_entries.async_unload(entry.entry_id)


async def _until(hass: HomeAssistant, cond, tries: int = 60) -> None:
    for _ in range(tries):
        await asyncio.sleep(0.1)
        await hass.async_block_till_done()
        if cond():
            return


async def test_bridge_restart_is_not_a_warning(
    hass: HomeAssistant, fake_bridge: FakeBridge, caplog: pytest.LogCaptureFixture
) -> None:
    """The add-on restarting closes the event stream: back within seconds, it is
    logged at debug level only, not as a warning on every update."""
    await _setup(hass, fake_bridge)
    sw = _eid(hass, "switch", "motion_detection")
    caplog.clear()
    await fake_bridge.drop_clients()
    await _until(hass, lambda: hass.states.get(sw).state != STATE_UNAVAILABLE)
    assert hass.states.get(sw).state != STATE_UNAVAILABLE
    assert not [r for r in caplog.records if r.levelno >= logging.WARNING and "anjielo" in r.name]


async def test_bridge_gone_for_long_is_a_warning(
    hass: HomeAssistant,
    fake_bridge: FakeBridge,
    caplog: pytest.LogCaptureFixture,
    monkeypatch: pytest.MonkeyPatch,
) -> None:
    """A bridge that stays away past LOST_WARNING_AFTER is reported once as a warning."""
    from custom_components.anjielo import bridge as bridge_mod

    monkeypatch.setattr(bridge_mod, "LOST_WARNING_AFTER", 0.5)
    await _setup(hass, fake_bridge)
    caplog.clear()
    await fake_bridge.stop()
    await _until(hass, lambda: "Anjielo: bridge lost" in caplog.text)
    lost = [r for r in caplog.records if "bridge lost" in r.getMessage()]
    assert len(lost) == 1 and lost[0].levelno == logging.WARNING


async def test_reconnect(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    await _setup(hass, fake_bridge)
    sw = _eid(hass, "switch", "motion_detection")
    fake_bridge.state["state/motion_detection"] = "false"  # changed while disconnected
    await fake_bridge.drop_clients()
    await _settle(hass)
    assert hass.states.get(sw).state == STATE_UNAVAILABLE
    assert hass.states.get(_eid(hass, "button", "open_lock")).state == STATE_UNAVAILABLE
    # Past facts keep their value (and stay restorable) while the bridge is away.
    assert hass.states.get(_eid(hass, "event", "doorbell")).state != STATE_UNAVAILABLE
    assert hass.states.get(_eid(hass, "image", "doorbell_photo")).state != STATE_UNAVAILABLE
    for _ in range(40):  # reconnects after 2 s
        await asyncio.sleep(0.1)
        await hass.async_block_till_done()
        if hass.states.get(sw).state != STATE_UNAVAILABLE:
            break
    assert hass.states.get(sw).state == "off"


async def test_camera(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    entry = await _setup(hass, fake_bridge)
    cam = _eid(hass, "camera", "camera")
    assert cam == "camera.intercom"
    assert hass.states.get(cam).state != STATE_UNAVAILABLE
    url = rtsp_url(entry.runtime_data)
    assert url == f"rtsp://anjielo:{TOKEN}@127.0.0.1:8564/anjielo_video"
    assert rtsp_url(entry.runtime_data, "av") == f"rtsp://anjielo:{TOKEN}@127.0.0.1:8564/anjielo"
    assert rtsp_url(entry.runtime_data, "talk") == f"rtsp://anjielo:{TOKEN}@127.0.0.1:8564/anjielo_talk"

    # Talk camera: registered disabled (opening it starts a call), streams /anjielo.
    reg = er.async_get(hass)
    talk = _eid(hass, "camera", "camera_talk")
    assert talk == "camera.intercom_talk_card_stream_hd"
    assert reg.async_get(talk).disabled_by is er.RegistryEntryDisabler.INTEGRATION
    assert hass.states.get(talk) is None
    sd = _eid(hass, "camera", "camera_talk_sd")
    assert sd == "camera.intercom_talk_card_stream_sd"
    assert reg.async_get(sd).disabled_by is er.RegistryEntryDisabler.INTEGRATION
    assert rtsp_url(entry.runtime_data, "talk_sd") == f"rtsp://anjielo:{TOKEN}@127.0.0.1:8564/anjielo_talk_sd"


async def test_device_page(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    """Device page: talk cameras under Diagnostic; the bridge's version is
    not shown as the intercom's firmware; the model when the user gave one."""
    entry = await _setup(hass, fake_bridge)
    reg = er.async_get(hass)
    for key in ("camera_talk", "camera_talk_sd"):
        assert reg.async_get(_eid(hass, "camera", key)).entity_category is EntityCategory.DIAGNOSTIC
    assert reg.async_get(_eid(hass, "camera", "camera")).entity_category is None
    # Talk cameras: named with the card's other entities, an icon in place of
    # an empty thumbnail (enabled here to see their state).
    for key in ("camera_talk", "camera_talk_sd"):
        reg.async_update_entity(_eid(hass, "camera", key), disabled_by=None)
    await hass.config_entries.async_reload(entry.entry_id)
    await _settle(hass)
    talk = hass.states.get(_eid(hass, "camera", "camera_talk"))
    assert talk.attributes["friendly_name"] == "Intercom Talk card: stream (HD)"
    # Its icon comes from icons.json (by translation key), not a state attribute.
    assert "icon" not in talk.attributes
    assert reg.async_get(talk.entity_id).translation_key == "talk"
    assert "entity_picture" not in talk.attributes
    sd = hass.states.get(_eid(hass, "camera", "camera_talk_sd"))
    assert sd.attributes["friendly_name"] == "Intercom Talk card: stream (SD)"
    assert "entity_picture" in hass.states.get(_eid(hass, "camera", "camera")).attributes
    [dev] = dr.async_entries_for_config_entry(dr.async_get(hass), entry.entry_id)
    assert dev.sw_version == "Bridge 0.1.0"
    assert dev.model is None
    assert dev.via_device_id is None


async def test_device_via_app(hass: HomeAssistant, fake_bridge: FakeBridge, caplog) -> None:
    """With the add-on: linked to its device, no firmware; model shown."""
    fake_bridge.model = "DEKCE_IDS07_KXT_M70"
    other = MockConfigEntry(domain="hassio")
    other.add_to_hass(hass)
    app = dr.async_get(hass).async_get_or_create(
        config_entry_id=other.entry_id,
        identifiers={("hassio", "local_anjielo_bridge")},
        name="Anjielo Bridge",
    )
    entry = await _setup(hass, fake_bridge)
    [dev] = dr.async_entries_for_config_entry(dr.async_get(hass), entry.entry_id)
    assert dev.via_device_id == app.id
    assert dev.sw_version is None
    assert dev.model == "DEKCE_IDS07_KXT_M70"
    # via_device is deprecated (an error for cameras in HA 2026.11): via_device_id.
    assert "via_device" not in caplog.text
    assert "deprecated" not in caplog.text
    assert hass.states.get("camera.intercom").state != STATE_UNAVAILABLE


def test_device_info_not_mutated(monkeypatch: pytest.MonkeyPatch) -> None:
    """DeviceInfo is a dataclass since HA 2026.12: setting a key after creation is deprecated."""

    class FrozenInfo(dict):
        def __setitem__(self, key, value):
            raise AssertionError(f"DeviceInfo[{key!r}] set after creation")

    monkeypatch.setattr(entity, "DeviceInfo", FrozenInfo)
    bridge = type("B", (), {"info": {"version": "0.1.0"}, "device_id": "dev", "app_device": "app-id"})()
    assert entity.device_info(bridge)["via_device_id"] == "app-id"


async def test_video_quality(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    await _setup(hass, fake_bridge)
    q = _eid(hass, "select", "video_quality")
    assert hass.states.get(q).state == "hd"
    assert hass.states.get(q).attributes["options"] == ["hd", "sd"]
    await hass.services.async_call("select", "select_option", {"entity_id": q, "option": "sd"}, blocking=True)
    assert hass.states.get(q).state == "sd"
    assert not fake_bridge.commands  # a card setting: nothing sent to the bridge


async def test_upload_test(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    """The upload test sets the video quality from the measured upload."""
    from unittest.mock import AsyncMock, patch

    from homeassistant.exceptions import HomeAssistantError

    from custom_components.anjielo.uplink import UplinkTestError, quality_for

    assert quality_for(0.48) == "sd" and quality_for(2.9) == "sd" and quality_for(3.0) == "hd"
    await _setup(hass, fake_bridge)
    q = _eid(hass, "select", "video_quality")
    btn = _eid(hass, "button", "test_upload")
    up = _eid(hass, "sensor", "upload_speed")

    with patch("custom_components.anjielo.button.measure_upload", AsyncMock(return_value=0.48)):
        await hass.services.async_call("button", "press", {"entity_id": btn}, blocking=True)
    await hass.async_block_till_done()
    assert hass.states.get(q).state == "sd"
    assert float(hass.states.get(up).state) == 0.48

    with patch("custom_components.anjielo.button.measure_upload", AsyncMock(return_value=12.3)):
        await hass.services.async_call("button", "press", {"entity_id": btn}, blocking=True)
    await hass.async_block_till_done()
    assert hass.states.get(q).state == "hd"

    with patch(
        "custom_components.anjielo.button.measure_upload", AsyncMock(side_effect=UplinkTestError("boom"))
    ):
        try:
            await hass.services.async_call("button", "press", {"entity_id": btn}, blocking=True)
        except HomeAssistantError as err:
            assert err.translation_key == "upload_test_failed"
            assert "Upload test failed: boom" in str(err)
        else:
            raise AssertionError("no error on a failed test")
    assert hass.states.get(q).state == "hd"  # unchanged


async def test_measure_upload(socket_enabled) -> None:
    """measure_upload against a local server: grows the upload, returns a rate."""
    from unittest.mock import patch

    import aiohttp
    from aiohttp import web

    from custom_components.anjielo import uplink

    sizes = []

    async def up(req: web.Request) -> web.Response:
        sizes.append(len(await req.read()))
        return web.Response(text="")

    app = web.Application(client_max_size=64 << 20)
    app.router.add_post("/__up", up)
    runner = web.AppRunner(app)
    await runner.setup()
    site = web.TCPSite(runner, "127.0.0.1", 0)
    await site.start()
    port = site._server.sockets[0].getsockname()[1]
    try:
        async with aiohttp.ClientSession() as session:
            with patch.object(uplink, "UPLOAD_URL", f"http://127.0.0.1:{port}/__up"):
                rate = await uplink.measure_upload(session, budget=5)
    finally:
        await runner.cleanup()
    assert rate > 1
    assert sizes[0] == 256 * 1024 and sizes[1] == 4 * sizes[0]  # grows until a round takes 3 s


async def test_reconfigure(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    entry = await _setup(hass, fake_bridge)
    result = await entry.start_reconfigure_flow(hass)
    assert result["type"] is FlowResultType.FORM
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {**_data(fake_bridge), CONF_RTSP_PORT: 9999}
    )
    assert result["type"] is FlowResultType.ABORT
    assert result["reason"] == "reconfigure_successful"
    assert entry.data[CONF_RTSP_PORT] == 9999
    await _settle(hass)


async def test_reconfigure_keeps_token_hidden(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    """The token is never sent back to the browser: masked, not prefilled, and an
    empty field keeps the current one."""
    entry = await _setup(hass, fake_bridge)
    result = await entry.start_reconfigure_flow(hass)
    schema = result["data_schema"].schema
    key = next(k for k in schema if k == CONF_API_TOKEN)
    assert key.default is vol.UNDEFINED  # not prefilled
    selector = schema[key]
    assert selector.config.get("type") == "password"
    result = await hass.config_entries.flow.async_configure(
        result["flow_id"], {**_data(fake_bridge), CONF_API_TOKEN: "", CONF_RTSP_PORT: 9999}
    )
    assert result["reason"] == "reconfigure_successful"
    assert entry.data[CONF_API_TOKEN] == TOKEN
    await _settle(hass)


async def test_reauth_token_masked(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    entry = await _setup(hass, fake_bridge)
    result = await entry.start_reauth_flow(hass)
    schema = result["data_schema"].schema
    key = next(k for k in schema if k == CONF_API_TOKEN)
    assert schema[key].config.get("type") == "password"
    await _settle(hass)


def _hassio_info(fb: FakeBridge, token: str = TOKEN) -> HassioServiceInfo:
    return HassioServiceInfo(
        config={"host": "127.0.0.1", "port": fb.port, "rtsp_port": 8564, "api_token": token},
        name="Anjielo Bridge",
        slug="local_anjielo_bridge",
        uuid="1234",
    )


async def test_hassio_discovery(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    """The add-on announces the bridge: one click creates the entry."""
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": config_entries.SOURCE_HASSIO}, data=_hassio_info(fake_bridge)
    )
    assert result["type"] is FlowResultType.FORM
    assert result["step_id"] == "hassio_confirm"
    result = await hass.config_entries.flow.async_configure(result["flow_id"], {})
    assert result["type"] is FlowResultType.CREATE_ENTRY
    assert result["result"].unique_id == "devtest"
    assert result["data"] == _data(fake_bridge)
    await _settle(hass)


async def test_hassio_discovery_updates_entry(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    """An entry made by hand for the same intercom follows the add-on."""
    entry = MockConfigEntry(
        domain=DOMAIN,
        unique_id="devtest",
        data={**_data(fake_bridge), CONF_HOST: "192.0.2.2", CONF_API_TOKEN: "old"},
    )
    entry.add_to_hass(hass)
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": config_entries.SOURCE_HASSIO}, data=_hassio_info(fake_bridge)
    )
    assert result["type"] is FlowResultType.ABORT
    assert result["reason"] == "already_configured"
    assert entry.data[CONF_HOST] == "127.0.0.1"
    assert entry.data[CONF_API_TOKEN] == TOKEN
    await _settle(hass)


async def test_hassio_discovery_reloads_loaded_entry(
    hass: HomeAssistant, fake_bridge: FakeBridge, caplog: pytest.LogCaptureFixture
) -> None:
    """When the add-on announces a new address, a running entry is reloaded on
    it by Home Assistant itself: no update listener in the way (from HA 2026.12
    an entry with one is no longer reloaded by the flow)."""
    entry = await _setup(hass, fake_bridge)
    first = entry.runtime_data
    info = _hassio_info(fake_bridge)
    info.config["rtsp_port"] = 18564  # the add-on moved its RTSP port
    result = await hass.config_entries.flow.async_init(
        DOMAIN, context={"source": config_entries.SOURCE_HASSIO}, data=info
    )
    assert result["reason"] == "already_configured"
    await _settle(hass)
    assert entry.state is config_entries.ConfigEntryState.LOADED
    assert entry.runtime_data is not first  # reloaded
    assert "update listener" not in caplog.text


async def test_diagnostics(hass: HomeAssistant, fake_bridge: FakeBridge, hass_client) -> None:
    """The bug-report dump carries the bridge state but no token, device id,
    host nor IP address (users post it publicly)."""
    fake_bridge.state["dp/999"] = "media from 192.0.2.77:40000"
    entry = await _setup(hass, fake_bridge)
    diag = await get_diagnostics_for_config_entry(hass, hass_client, entry)
    assert diag["bridge"]["connected"] is True
    assert diag["bridge"]["api_version"] == 1
    assert diag["bridge"]["version"] == "0.1.0"
    assert {"component": "event", "key": "doorbell"} in diag["discovery"]
    assert diag["state"]["state/motion_sensitivity"] == "high"
    assert diag["entry"][CONF_API_TOKEN] == "**REDACTED**"
    dump = str(diag)
    assert TOKEN not in dump
    assert "devtest" not in dump
    assert diag["entry"]["host"] == "**REDACTED**"
    assert "192.0.2.77" not in dump
    assert diag["state"]["dp/999"] == "media from x.x.x.x:40000"


async def test_talk_card_served(hass: HomeAssistant, fake_bridge: FakeBridge, hass_client) -> None:
    from homeassistant.components.frontend import DATA_EXTRA_MODULE_URL, UrlManager

    # Stand-in for the frontend (its build is not installed in tests).
    hass.data[DATA_EXTRA_MODULE_URL] = UrlManager(lambda *_: None, [])
    hass.config.components.add("frontend")
    await _setup(hass, fake_bridge)
    urls = [u for u in hass.data[DATA_EXTRA_MODULE_URL].urls if u.startswith(CARD_URL)]
    assert urls, "card not loaded in dashboards"
    resp = await (await hass_client()).get(urls[0])
    assert resp.status == 200
    assert "anjielo-talk-card" in await resp.text()


async def test_viewer_lease(hass: HomeAssistant, fake_bridge: FakeBridge, hass_ws_client) -> None:
    """Talk paths carry ?lease=1 when the bridge enforces leases; the card
    renews them through anjielo/viewer. An older bridge: no marker, no-op."""
    entry = await _setup(hass, fake_bridge)
    assert rtsp_url(entry.runtime_data, "talk").endswith("/anjielo_talk")
    talk = _eid(hass, "camera", "camera_talk")
    ws = await hass_ws_client(hass)
    await ws.send_json(
        {"id": 1, "type": "anjielo/viewer", "entity_id": talk, "viewer_id": "phone", "seconds": 90}
    )
    msg = await ws.receive_json()
    assert msg["success"] and msg["result"] == {"lease": False}
    assert fake_bridge.viewers == []
    await hass.config_entries.async_unload(entry.entry_id)

    fake_bridge.viewer_lease = True
    assert await hass.config_entries.async_reload(entry.entry_id)
    await _settle(hass)
    bridge = hass.config_entries.async_get_entry(entry.entry_id).runtime_data
    for key, path in (("talk", "anjielo_talk"), ("talk_sd", "anjielo_talk_sd")):
        assert rtsp_url(bridge, key) == f"rtsp://anjielo:{TOKEN}@127.0.0.1:8564/{path}?lease=1"
    assert rtsp_url(bridge, "video").endswith("/anjielo_video")  # HA's camera: never leased
    assert rtsp_url(bridge, "av").endswith("/anjielo")

    await ws.send_json(
        {"id": 2, "type": "anjielo/viewer", "entity_id": talk, "viewer_id": "phone", "seconds": 90}
    )
    msg = await ws.receive_json()
    assert msg["success"] and msg["result"] == {"lease": True}
    await ws.send_json(
        {"id": 3, "type": "anjielo/viewer", "entity_id": talk, "viewer_id": "phone", "seconds": 0}
    )
    assert (await ws.receive_json())["success"]
    assert fake_bridge.viewers == [{"id": "phone", "seconds": 90.0}, {"id": "phone", "seconds": 0.0}]

    await ws.send_json(
        {"id": 4, "type": "anjielo/viewer", "entity_id": "camera.nope", "viewer_id": "phone", "seconds": 90}
    )
    msg = await ws.receive_json()
    assert not msg["success"] and msg["error"]["code"] == "not_found"


async def test_viewer_session_token(
    hass: HomeAssistant, fake_bridge: FakeBridge, hass_ws_client, monkeypatch
) -> None:
    """Each viewing session (a view after nobody watched) gets a new token in
    the talk URLs, so HA re-registers the stream in go2rtc with a fresh source:
    a source go2rtc left stuck does not freeze the next views. Renewals, a
    second viewer and a view reopened within the grace keep the token."""
    clock = [1000.0]
    monkeypatch.setattr("custom_components.anjielo.bridge.viewer_clock", lambda: clock[0])
    boot = [7]  # the token starts with the integration's start time: unique across reloads
    monkeypatch.setattr("custom_components.anjielo.bridge.viewer_epoch", lambda: boot[0])
    fake_bridge.viewer_lease = True
    entry = await _setup(hass, fake_bridge)
    bridge = entry.runtime_data
    talk = _eid(hass, "camera", "camera_talk")
    ws = await hass_ws_client(hass)
    n = 0

    async def view(viewer: str, seconds: float) -> None:
        nonlocal n
        n += 1
        await ws.send_json(
            {"id": n, "type": "anjielo/viewer", "entity_id": talk, "viewer_id": viewer, "seconds": seconds}
        )
        assert (await ws.receive_json())["success"]

    def url(key: str = "talk") -> str:
        return rtsp_url(bridge, key)

    assert url().endswith("/anjielo_talk?lease=1")  # nobody watched yet
    await view("phone", 60)
    assert url().endswith("/anjielo_talk?lease=1&s=7-1")
    assert url("talk_sd").endswith("/anjielo_talk_sd?lease=1&s=7-1")
    assert url("video").endswith("/anjielo_video")  # never leased
    clock[0] += 30
    await view("phone", 60)  # renewal
    await view("tablet", 60)  # a second viewer joins
    assert url().endswith("&s=7-1")
    await view("phone", 0)
    await view("tablet", 0)
    clock[0] += 5
    await view("phone", 60)  # reopened within the grace (page reload)
    assert url().endswith("&s=7-1")
    await view("phone", 0)
    clock[0] += 11
    await view("phone", 60)  # a new session
    assert url().endswith("&s=7-2")
    clock[0] += 61  # the lease ran out on its own (frozen page)
    await view("phone", 60)
    assert url().endswith("&s=7-3")

    # Reloaded integration: the count starts over, the start time does not
    # repeat, so no token of the previous run comes back (go2rtc may still
    # hold that source, stuck).
    boot[0] = 8
    assert await hass.config_entries.async_reload(entry.entry_id)
    await _settle(hass)
    bridge = hass.config_entries.async_get_entry(entry.entry_id).runtime_data
    await view("phone", 60)
    assert url().endswith("/anjielo_talk?lease=1&s=8-1")


async def test_talk_end(hass: HomeAssistant, fake_bridge: FakeBridge, hass_ws_client) -> None:
    """Talk released on the card: anjielo/talk_end ends the call on the bridge
    at once. An older bridge: no marker, nothing sent (silence ends the call)."""
    entry = await _setup(hass, fake_bridge)
    talk = _eid(hass, "camera", "camera_talk")
    ws = await hass_ws_client(hass)
    await ws.send_json({"id": 1, "type": "anjielo/talk_end", "entity_id": talk})
    msg = await ws.receive_json()
    assert msg["success"] and msg["result"] == {"ended": False}
    assert fake_bridge.talk_ends == 0
    await hass.config_entries.async_unload(entry.entry_id)

    fake_bridge.talk_end = True
    assert await hass.config_entries.async_reload(entry.entry_id)
    await _settle(hass)
    await ws.send_json({"id": 2, "type": "anjielo/talk_end", "entity_id": talk})
    msg = await ws.receive_json()
    assert msg["success"] and msg["result"] == {"ended": True}
    assert fake_bridge.talk_ends == 1

    await ws.send_json({"id": 3, "type": "anjielo/talk_end", "entity_id": "camera.nope"})
    msg = await ws.receive_json()
    assert not msg["success"] and msg["error"]["code"] == "not_found"
