# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Resolve the sealed evaluation bank without copying prompts to a product branch."""
import hashlib
import json
from pathlib import Path
import subprocess

ROOT = Path(__file__).resolve().parents[2]
SEALED_COMMIT = "cbd211ce393a51992251f812c5dd8b61fea1595d"
SEALED_IDS = tuple(f"holdout-{i:02d}" for i in range(1, 21))
SEALED_DIGEST = "a7bb1a5e8b03ede38ae5f36058340e24284a82c39a1d0ee5347b124e22a01573"


def case_files(directory, staging, include_heldout):
    paths = list(directory.glob("*.yaml"))
    if any(p.stem.startswith("holdout-") and p.stem not in SEALED_IDS for p in paths):
        raise ValueError("Unexpected held-out ID")
    if not include_heldout:
        return sorted(p for p in paths if p.stem not in SEALED_IDS)
    digest = hashlib.sha256()
    for identity in SEALED_IDS:
        path = directory / (identity + ".yaml")
        if path.is_file():
            raw = path.read_bytes()
        else:
            blob = f"{SEALED_COMMIT}:tests/assistant/cases/{path.name}"
            raw = subprocess.check_output(["git","show",blob],cwd=ROOT)
            path = staging / path.name
            path.write_bytes(raw)
            paths.append(path)
        if json.loads(raw)["id"] != identity:
            raise ValueError("Held-out ID mismatch")
        digest.update(raw)
    if digest.hexdigest() != SEALED_DIGEST:
        raise ValueError("Held-out case bytes differ from the sealed commit")
    return sorted(paths,key=lambda p:p.name)


def cohort(case):
    return "heldout" if case["id"] in SEALED_IDS else case["tier"]
