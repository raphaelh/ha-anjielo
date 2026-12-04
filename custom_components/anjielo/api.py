"""Client for the Anjielo bridge HTTP API.

Independent of Home Assistant (aiohttp only) so it can be tested on its own.
"""

from __future__ import annotations

import json
from collections.abc import AsyncIterator
from typing import Any
from urllib.parse import urlencode

import aiohttp


class AnjieloError(Exception):
    """Generic bridge error."""


class AnjieloAuthError(AnjieloError):
    """Token rejected (401)."""


class AnjieloConnectionError(AnjieloError):
    """Bridge unreachable or invalid response."""


class AnjieloVersionError(AnjieloError):
    """The bridge speaks another API version than this integration."""


def check_api_version(info: dict[str, Any], expected: int) -> None:
    """Raise AnjieloVersionError unless /api/info reports the expected version."""
    got = info.get("api_version")
    if got != expected:
        raise AnjieloVersionError(
            f"bridge API version {got if got is not None else 'unknown (pre-v1)'}, "
            f"this integration needs {expected}: install the bridge add-on and the "
            "integration of the same release"
        )


# SSE lines are split by hand (aiohttp's readline caps at 128 kB); upper bound
# against a stream with no line ending.
_MAX_SSE_LINE = 8 * 1024 * 1024


class AnjieloApi:
    """REST + SSE access to the bridge."""

    def __init__(self, session: aiohttp.ClientSession, host: str, port: int, token: str) -> None:
        self._session = session
        self.host = host
        self.port = port
        self.token = token
        self.base = f"http://{host}:{port}"

    @property
    def _headers(self) -> dict[str, str]:
        return {"Authorization": f"Bearer {self.token}"} if self.token else {}

    async def _request(
        self,
        method: str,
        path: str,
        *,
        data: str | None = None,
        timeout: float = 10,  # noqa: ASYNC109 - aiohttp's own request timeout
    ) -> aiohttp.ClientResponse:
        try:
            resp = await self._session.request(
                method,
                self.base + path,
                headers=self._headers,
                data=data,
                timeout=aiohttp.ClientTimeout(total=timeout),
            )
        except (TimeoutError, aiohttp.ClientError) as err:
            raise AnjieloConnectionError(f"{method} {path}: {err}") from err
        if resp.status == 401:
            resp.release()
            raise AnjieloAuthError("token rejected")
        return resp

    async def _get_json(self, path: str) -> Any:
        resp = await self._request("GET", path)
        async with resp:
            if resp.status != 200:
                raise AnjieloConnectionError(f"GET {path}: HTTP {resp.status}")
            try:
                return await resp.json(content_type=None)
            except (ValueError, aiohttp.ClientError) as err:
                raise AnjieloConnectionError(f"GET {path}: {err}") from err

    async def info(self) -> dict[str, Any]:
        info: dict[str, Any] = await self._get_json("/api/info")
        return info

    async def discovery(self) -> list[dict[str, Any]]:
        return await self._get_json("/api/discovery") or []

    async def state(self) -> dict[str, str]:
        return await self._get_json("/api/state") or {}

    async def image(self, kind: str, event_id: str | None = None, index: int | None = None) -> bytes | None:
        """Latest photo (doorbell|motion|alert|gate|lock), or photo `index` of
        an event's series; None if there is none."""
        path = f"/api/image/{kind}"
        if event_id is not None and index is not None:
            path += f"?{urlencode({'event': event_id, 'index': index})}"
        resp = await self._request("GET", path)
        async with resp:
            if resp.status == 404:
                return None
            if resp.status != 200:
                raise AnjieloConnectionError(f"image {kind}: HTTP {resp.status}")
            return await resp.read()

    async def command(self, rel: str, payload: str) -> None:
        """Command for an entity key (e.g. "open_gate", "motion_detection")."""
        resp = await self._request("POST", f"/api/cmd/{rel}", data=payload)
        async with resp:
            if resp.status >= 300:
                raise AnjieloError(f"command {rel}: HTTP {resp.status}")

    async def set_detection_zones(self, zones: list[dict[str, Any]]) -> list[dict[str, Any]]:
        """Write the detection zones (DP 239) and return them as the intercom
        echoed them (it rounds some x by 1)."""
        body = json.dumps({"zones": zones})
        resp = await self._request("POST", "/api/cmd/detection_zone", data=body, timeout=15)
        async with resp:
            if resp.status == 400:
                raise AnjieloError(f"invalid detection zones: {(await resp.text()).strip()}")
            if resp.status == 503:
                raise AnjieloConnectionError("the intercom is disconnected")
            if resp.status == 504:
                raise AnjieloError("the intercom did not confirm the detection zones")
            if resp.status != 200:
                raise AnjieloError(f"detection zones: HTTP {resp.status}")
            out = await resp.json(content_type=None)
            kept: list[dict[str, Any]] = out.get("zones", [])
            return kept

    async def snapshot(self) -> bytes:
        """A picture taken from the live stream now (opens the media for it)."""
        resp = await self._request("GET", "/api/snapshot", timeout=25)
        async with resp:
            if resp.status != 200:
                raise AnjieloConnectionError(f"snapshot: HTTP {resp.status}")
            return await resp.read()

    async def viewer(self, viewer_id: str, seconds: float) -> None:
        """Viewer lease (the talk card is being watched); seconds 0 ends it."""
        body = json.dumps({"id": viewer_id, "seconds": seconds})
        resp = await self._request("POST", "/api/viewer", data=body, timeout=5)
        async with resp:
            if resp.status >= 300:
                raise AnjieloError(f"viewer: HTTP {resp.status}")

    async def talk_end(self) -> None:
        """End the push-to-talk call at once (the talk card's Talk released)."""
        resp = await self._request("POST", "/api/talk/end", timeout=5)
        async with resp:
            if resp.status >= 300:
                raise AnjieloError(f"talk end: HTTP {resp.status}")

    async def events(self) -> AsyncIterator[tuple[str, Any]]:
        """SSE stream: ("hello", {...}) then ("msg", {topic, payload, retain}).

        The bridge pings every 25 s: 60 s without a byte means a dead connection.
        """
        try:
            resp = await self._session.get(
                self.base + "/api/events",
                headers=self._headers,
                timeout=aiohttp.ClientTimeout(total=None, connect=10, sock_read=60),
            )
        except (TimeoutError, aiohttp.ClientError) as err:
            raise AnjieloConnectionError(f"SSE: {err}") from err
        async with resp:
            if resp.status == 401:
                raise AnjieloAuthError("token rejected")
            if resp.status != 200:
                raise AnjieloConnectionError(f"SSE: HTTP {resp.status}")
            parser = SSEParser()
            try:
                async for chunk in resp.content.iter_any():
                    for event, data in parser.feed(chunk):
                        try:
                            yield event, json.loads(data)
                        except ValueError:
                            continue
            except (TimeoutError, aiohttp.ClientError) as err:
                raise AnjieloConnectionError(f"SSE: {err}") from err
        raise AnjieloConnectionError("SSE: stream closed by the bridge")


class SSEParser:
    """Splits a text/event-stream into (event, data)."""

    def __init__(self) -> None:
        self._buf = b""
        self._event = "message"
        self._data: list[str] = []

    def feed(self, chunk: bytes) -> list[tuple[str, str]]:
        self._buf += chunk
        out: list[tuple[str, str]] = []
        while True:
            idx = self._buf.find(b"\n")
            if idx < 0:
                if len(self._buf) > _MAX_SSE_LINE:
                    raise AnjieloConnectionError("SSE: line too long")
                return out
            line = self._buf[:idx].rstrip(b"\r").decode("utf-8", "replace")
            self._buf = self._buf[idx + 1 :]
            if not line:
                if self._data:
                    out.append((self._event, "\n".join(self._data)))
                self._event, self._data = "message", []
            elif line.startswith(":"):
                continue  # comment (ping)
            else:
                field, _, value = line.partition(":")
                value = value.removeprefix(" ")
                if field == "event":
                    self._event = value
                elif field == "data":
                    self._data.append(value)
