#!/usr/bin/env python3
"""Check that the add-on, the integration and its cards carry the same version (and the tag's).

    check_versions.py            the two versions must match
    check_versions.py v1.2.3     they must also match the tag

Both are released together: one version for the whole repository.
"""

from __future__ import annotations

import json
import re
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]


def addon_version() -> str:
    text = (ROOT / "anjielo_bridge" / "config.yaml").read_text(encoding="utf-8")
    match = re.search(r'^version:\s*"?([^"\s]+)"?\s*$', text, re.MULTILINE)
    if not match:
        sys.exit("anjielo_bridge/config.yaml: no version")
    return match.group(1)


def integration_version() -> str:
    manifest = ROOT / "custom_components" / "anjielo" / "manifest.json"
    version: str = json.loads(manifest.read_text(encoding="utf-8"))["version"]
    return version


def card_versions() -> dict[str, str]:
    """VERSION of each dashboard card (shown in the browser console)."""
    out = {}
    for card in sorted((ROOT / "custom_components" / "anjielo" / "www").glob("*-card.js")):
        text = card.read_text(encoding="utf-8")
        match = re.search(r'^const VERSION = "([^"]+)";', text, re.MULTILINE)
        out[f"card ({card.name})"] = match.group(1) if match else "none"
    return out


def main() -> int:
    versions = {
        "add-on (anjielo_bridge/config.yaml)": addon_version(),
        "integration (manifest.json)": integration_version(),
        **card_versions(),
    }
    if len(sys.argv) > 1:
        versions["tag"] = sys.argv[1].removeprefix("refs/tags/").removeprefix("v")
    for name, version in versions.items():
        print(f"{name}: {version}")
    if len(set(versions.values())) != 1:
        print(
            "Versions differ: one version for the add-on, the integration and its cards.",
            file=sys.stderr,
        )
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
