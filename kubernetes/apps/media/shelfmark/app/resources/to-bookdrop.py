#!/usr/bin/env python3
"""Shelfmark custom script: move chosen users' downloads into Grimmory's bookdrop.

Shelfmark saves every user's downloads under INGEST_DIR (/media/downloads/shelfmark/{User}).
For users listed in BOOKDROP_USERS, this moves the finished files into BOOKDROP_DIR so
Grimmory picks them up for review. Everyone else's files stay put. A move within one mount
keeps hard links to torrent data intact.

Needs CUSTOM_SCRIPT_JSON_PAYLOAD=true; the payload has no username, so the user is the
last part of paths.destination.
"""

import json
import os
import sys
from pathlib import Path

USERS = {u.strip() for u in os.environ.get("BOOKDROP_USERS", "").split(",") if u.strip()}
BOOKDROP = Path(os.environ.get("BOOKDROP_DIR", "/media/books/inbox"))


def free_path(path):
    """Return path, or path with ' (n)' before the suffix if it already exists."""
    n = 1
    candidate = path
    while candidate.exists():
        candidate = path.with_name(f"{path.stem} ({n}){path.suffix}")
        n += 1
    return candidate


def main():
    raw = sys.stdin.read()
    if not raw.strip():
        sys.exit("JSON payload is empty; set CUSTOM_SCRIPT_JSON_PAYLOAD=true")
    paths = json.loads(raw).get("paths") or {}
    destination = Path(paths.get("destination") or "")
    if destination.name not in USERS:
        return

    for src in map(Path, paths.get("final_paths") or []):
        if not src.is_file():
            continue
        try:
            rel = src.relative_to(destination)
        except ValueError:
            rel = Path(src.name)
        dst = free_path(BOOKDROP / rel)
        dst.parent.mkdir(parents=True, exist_ok=True)
        os.rename(src, dst)
        print(f"moved {src} -> {dst}", file=sys.stderr)

        # Drop folders the move left empty, up to the user's destination.
        parent = src.parent
        while parent != destination and destination in parent.parents:
            try:
                parent.rmdir()
            except OSError:
                break
            parent = parent.parent


if __name__ == "__main__":
    main()
