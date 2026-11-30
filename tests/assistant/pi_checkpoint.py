# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Compare native Pi entry ancestry across a real fixture restart."""
from contextlib import closing
import hashlib
import json
import sqlite3


def checkpoint_entries(directory):
    uri = (directory / "database" / "usage.sqlite").as_uri() + "?mode=ro"
    with closing(sqlite3.connect(uri, uri=True)) as db:
        rows = db.execute("SELECT thread_id, checkpoint FROM assistant_agent_states WHERE backend = 'external_process'").fetchall()
    if len(rows) != 1:
        return None
    thread, raw = rows[0]
    header, *entries = [json.loads(line) for line in raw.splitlines()]
    if header.get("type") != "session" or header.get("version") != 3:
        return None
    chain = []
    for entry in entries:
        digest = hashlib.sha256(json.dumps(entry, sort_keys=True).encode()).digest()
        chain.append((entry["id"], entry.get("parentId"), entry.get("message", {}).get("role"), digest))
    return thread, chain


def continued_checkpoint(before, after):
    if not before or not after or before[0] != after[0]:
        return False
    previous, current = before[1], after[1]
    if not previous or previous[-1][2] != "assistant" or current[:len(previous)] != previous:
        return False
    appended = current[len(previous):]
    parent = previous[-1][0]
    seen = {entry[0] for entry in previous}
    for entry_id, parent_id, _, _ in appended:
        if not entry_id or entry_id in seen or parent_id != parent:
            return False
        seen.add(entry_id)
        parent = entry_id
    roles = [entry[2] for entry in appended if entry[2]]
    # The native CLI may record its active system prompt again on resume.
    if roles[:1] == ["system"]:
        roles = roles[1:]
    return len(roles) >= 2 and roles[0] == "user" and roles[-1] == "assistant"
