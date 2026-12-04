"""Every text of the integration exists in English and in French."""

from __future__ import annotations

import json
from pathlib import Path
from typing import Any

import pytest
from homeassistant.core import HomeAssistant

from .conftest import FakeBridge
from .test_anjielo import _setup

ROOT = Path(__file__).parent.parent / "custom_components" / "anjielo"


def _keys(d: dict[str, Any], prefix: str = "") -> set[str]:
    out: set[str] = set()
    for k, v in d.items():
        path = f"{prefix}.{k}" if prefix else k
        out |= _keys(v, path) if isinstance(v, dict) else {path}
    return out


def _load(name: str) -> dict[str, Any]:
    return json.loads((ROOT / name).read_text(encoding="utf-8"))


@pytest.mark.parametrize("name", ["translations/en.json", "translations/fr.json"])
def test_same_keys_as_strings(name: str) -> None:
    assert _keys(_load(name)) == _keys(_load("strings.json"))


def test_french_texts_not_empty_nor_english() -> None:
    en, fr = _load("translations/en.json"), _load("translations/fr.json")

    def leaves(d: dict[str, Any], prefix: str = "") -> dict[str, str]:
        out: dict[str, str] = {}
        for k, v in d.items():
            path = f"{prefix}.{k}" if prefix else k
            out |= leaves(v, path) if isinstance(v, dict) else {path: v}
        return out

    en_l, fr_l = leaves(en), leaves(fr)
    assert all(fr_l.values())
    # Words that read the same in both languages (and placeholders) are fine;
    # whole sentences copied from English are not.
    same = [k for k, v in fr_l.items() if v == en_l[k] and len(v.split()) > 2]
    assert not same, same


def test_addon_options_in_english_and_french() -> None:
    """The add-on's option labels (Supervisor translations) exist in both languages."""
    import yaml

    base = Path(__file__).parent.parent / "anjielo_bridge" / "translations"
    en = yaml.safe_load((base / "en.yaml").read_text(encoding="utf-8"))
    fr = yaml.safe_load((base / "fr.yaml").read_text(encoding="utf-8"))
    assert _keys(fr) == _keys(en)


def test_every_entity_has_an_icon_in_icons_json() -> None:
    """Icons come from icons.json (state-dependent ones included), one per entity."""
    icons = _load("icons.json")["entity"]
    strings = _load("strings.json")["entity"]
    for platform, entities in strings.items():
        for key in entities:
            assert key in icons.get(platform, {}), f"{platform}.{key} has no icon"
            entry = icons[platform][key]
            assert entry.get("default", "").startswith("mdi:"), f"{platform}.{key}"
    for platform, entities in icons.items():
        for key in entities:
            assert key in strings.get(platform, {}), f"icon for unknown {platform}.{key}"
    assert set(_load("icons.json")["services"]) == set(_load("strings.json")["services"])


async def test_icons_not_forced_by_code(hass: HomeAssistant, fake_bridge: FakeBridge) -> None:
    """Known entities take their icon from icons.json, not from the bridge or the code."""
    await _setup(hass, fake_bridge)
    forced = [
        s.entity_id
        for s in hass.states.async_all()
        if s.entity_id.split(".")[1].startswith("intercom") and s.attributes.get("icon")
    ]
    assert not forced, forced
