#!/usr/bin/env python3
"""Replace library copies of seeding torrent files with hard links to them.

Indexes SOURCE_DIRS (torrent data) by size, then for each file under
TARGET_DIRS with identical bytes, swaps it for a hard link to the source so
the torrent keeps its inode. Both trees must share one mount.
"""

import filecmp
import os
import sys
from collections import defaultdict
from pathlib import Path


def env_paths(name):
    return [Path(p) for p in os.environ.get(name, "").split(":") if p]


SOURCES, TARGETS = env_paths("SOURCE_DIRS"), env_paths("TARGET_DIRS")
EXCLUDES = set(env_paths("EXCLUDE_DIRS"))
EXTS = set(os.environ.get("EXTENSIONS", "epub,pdf,mobi,azw,azw3,fb2,cbz,cbr,cb7,m4b,m4a,mp3,opus").split(","))
MIN_SIZE = int(os.environ.get("MIN_SIZE", "4096"))
DRY_RUN = os.environ.get("DRY_RUN", "false").lower() == "true"


def files(roots):
    for root in roots:
        for dirpath, dirs, names in os.walk(root):
            dirs[:] = [d for d in dirs if Path(dirpath, d) not in EXCLUDES]
            for name in names:
                path = Path(dirpath, name)
                try:
                    st = path.lstat()
                except OSError:
                    continue
                if path.suffix[1:].lower() in EXTS and path.is_file() and not path.is_symlink() and st.st_size >= MIN_SIZE:
                    yield path, st


def main():
    if not SOURCES or not TARGETS:
        sys.exit("SOURCE_DIRS and TARGET_DIRS are required")
    by_size = defaultdict(list)
    for path, st in files(SOURCES):
        by_size[st.st_size].append((path, st))

    counts = dict(linked=0, already=0, failed=0)
    for path, st in files(TARGETS):
        for src, sst in by_size.get(st.st_size, ()):
            if sst.st_ino == st.st_ino and sst.st_dev == st.st_dev:
                counts["already"] += 1
                break
            if sst.st_dev != st.st_dev or not filecmp.cmp(src, path, shallow=False):
                continue
            tmp = path.with_name(f".{path.name}.relink")
            try:
                if not DRY_RUN:
                    os.link(src, tmp)
                    os.replace(tmp, path)
                print(f"{'would link' if DRY_RUN else 'linked'} {path} -> {src}")
                counts["linked"] += 1
            except OSError as e:
                tmp.unlink(missing_ok=True)
                print(f"failed {path} -> {src}: {e}", file=sys.stderr)
                counts["failed"] += 1
            break
    print(" ".join(f"{k}={v}" for k, v in counts.items()), f"dry_run={DRY_RUN}")
    sys.exit(1 if counts["failed"] else 0)


if __name__ == "__main__":
    main()
