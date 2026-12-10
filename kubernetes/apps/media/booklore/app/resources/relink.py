#!/usr/bin/env python3
"""Replace Grimmory library copies of torrent files with hard links.

Grimmory's bookdrop import copies files into the library, so a book that
Shelfmark hard linked into bookdrop ends up stored twice: once under the
qBittorrent save path (still seeding) and once in the library. This finds
library files that are byte-identical to a seeding file and swaps the library
copy for a hard link to the seeding file, keeping the torrent's inode.

Both trees must be on the same mount inside this container.
"""

import filecmp
import os
import sys
from collections import defaultdict
from pathlib import Path

SOURCE_DIRS = [Path(p) for p in os.environ.get("SOURCE_DIRS", "").split(":") if p]
TARGET_DIRS = [Path(p) for p in os.environ.get("TARGET_DIRS", "").split(":") if p]
EXCLUDE_DIRS = [Path(p) for p in os.environ.get("EXCLUDE_DIRS", "").split(":") if p]
EXTENSIONS = {
    e.strip().lower().lstrip(".")
    for e in os.environ.get(
        "EXTENSIONS", "epub,pdf,mobi,azw,azw3,fb2,cbz,cbr,cb7,m4b,m4a,mp3,opus"
    ).split(",")
    if e.strip()
}
MIN_SIZE = int(os.environ.get("MIN_SIZE", "4096"))
DRY_RUN = os.environ.get("DRY_RUN", "false").lower() == "true"


def walk(roots, excludes=()):
    for root in roots:
        for dirpath, dirnames, filenames in os.walk(root):
            here = Path(dirpath)
            dirnames[:] = [d for d in dirnames if here / d not in excludes]
            for name in filenames:
                if name.rsplit(".", 1)[-1].lower() not in EXTENSIONS:
                    continue
                path = here / name
                try:
                    st = path.lstat()
                except OSError:
                    continue
                if path.is_symlink() or st.st_size < MIN_SIZE:
                    continue
                yield path, st


def main() -> int:
    if not SOURCE_DIRS or not TARGET_DIRS:
        print("SOURCE_DIRS and TARGET_DIRS are required", file=sys.stderr)
        return 2

    by_size = defaultdict(list)
    for path, st in walk(SOURCE_DIRS):
        by_size[st.st_size].append((path, st))
    print(f"indexed {sum(map(len, by_size.values()))} seeding files")

    linked = failed = skipped = 0
    for path, st in walk(TARGET_DIRS, set(EXCLUDE_DIRS)):
        for src, src_st in by_size.get(st.st_size, ()):
            if (src_st.st_dev, src_st.st_ino) == (st.st_dev, st.st_ino):
                skipped += 1  # already linked
                break
            if src_st.st_dev != st.st_dev:
                continue
            try:
                if not filecmp.cmp(src, path, shallow=False):
                    continue
            except OSError as e:
                print(f"compare failed {path}: {e}", file=sys.stderr)
                continue
            if DRY_RUN:
                print(f"would link {path} -> {src}")
                linked += 1
                break
            tmp = path.with_name(f".{path.name}.relink")
            try:
                os.link(src, tmp)
                os.replace(tmp, path)
                print(f"linked {path} -> {src}")
                linked += 1
            except OSError as e:
                failed += 1
                print(f"link failed {path} -> {src}: {e}", file=sys.stderr)
                tmp.unlink(missing_ok=True)
            break

    print(f"done: linked={linked} already_linked={skipped} failed={failed} dry_run={DRY_RUN}")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
