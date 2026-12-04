"""Check that relative links in Markdown files point to existing files.

Usage: python3 .github/scripts/check_links.py FILE.md...
External links (http, https, mailto) and pure anchors are not checked.
"""

import re
import sys
from pathlib import Path

LINK = re.compile(r"\]\(([^)\s]+)(?:\s+\"[^\"]*\")?\)")


def broken_links(md: Path) -> list[str]:
    """Relative link targets of md that do not exist."""
    text = md.read_text(encoding="utf-8")
    # Links inside fenced code blocks are examples, not links.
    text = re.sub(r"```.*?```", "", text, flags=re.DOTALL)
    broken = []
    for target in LINK.findall(text):
        if re.match(r"^[a-z]+:", target) or target.startswith("#"):
            continue
        path = target.split("#", 1)[0]
        if path and not (md.parent / path).exists():
            broken.append(target)
    return broken


def main(files: list[str]) -> int:
    status = 0
    for name in files:
        for target in broken_links(Path(name)):
            print(f"{name}: broken link {target}")
            status = 1
    return status


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
