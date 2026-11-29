# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Check the Git index, independently of ignored release outputs on disk."""
from pathlib import Path
import os
import subprocess
import sys

ASSETS = Path("internal/router/assistantassets")
SOURCES = {"LICENSE.txt", "frame.js", "node-linux-x64/LICENSE", "node-linux-x64/lock.json"}


def check(repo):
    entries = subprocess.check_output(
        ["git", "ls-files", "--stage", "-z", "--", str(ASSETS)], cwd=repo)
    for entry in entries.split(b"\0"):
        if not entry:
            continue
        fields, name = entry.split(b"\t", 1)
        mode, oid, stage = fields.decode().split()
        path = Path(os.fsdecode(name))
        if path.name == "pi-agent.tar.gz" or path.name.startswith("node.gz"):
            raise ValueError(f"generated assistant payload is tracked: {path}")
        if mode != "100644" or stage != "0":
            raise ValueError(f"expected regular non-executable tracked source: {path}")
        if path.relative_to(ASSETS).as_posix() not in SOURCES:
            raise ValueError(f"unreviewed assistant asset in source tree: {path}")
        # Even an allowed filename must contain a source file, including when
        # the checkout differs from the version staged for publication.
        size = int(subprocess.check_output(["git", "cat-file", "-s", oid], cwd=repo))
        if size > 1024 * 1024:
            raise ValueError(f"oversized assistant source: {path}")
        data = subprocess.check_output(["git", "cat-file", "blob", oid], cwd=repo)
        if data.startswith((b"#!", b"MZ", b"\x7fELF")) or b"\0" in data:
            raise ValueError(f"binary or executable assistant source: {path}")
        try:
            data.decode("utf-8")
        except UnicodeDecodeError as exc:
            raise ValueError(f"expected UTF-8 assistant source: {path}") from exc


if __name__ == "__main__":
    try:
        check(Path(__file__).resolve().parents[1])
    except ValueError as exc:
        sys.exit(str(exc))
