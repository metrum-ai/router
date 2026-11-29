# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
import sqlite3
import sys
import tempfile
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path

EXAMPLE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(EXAMPLE))
from seed_history import seed_history


class HistoryTest(unittest.TestCase):
    def test_rolling_windows_and_refresh(self):
        schema = EXAMPLE.parents[1] / "internal/router/testdata/usage-v4.8.0-schema.sql"
        now = datetime(2026, 11, 29, 10, 17, tzinfo=timezone.utc)
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "usage.sqlite"
            with sqlite3.connect(path) as db:
                db.executescript(schema.read_text())
                seed_history(path, now)
                original = list(db.iterdump())
                seed_history(path, now)
                self.assertEqual(original, list(db.iterdump()))
                now += timedelta(days=2)
                seed_history(path, now)
                for days in (1, 7):
                    start = (now - timedelta(days=days)).isoformat().replace("+00:00", "Z")
                    totals = db.execute("""
                        SELECT count(*), sum(status >= 400), sum(fallback_used), sum(total_tokens),
                               round(sum(cost_billed_usd), 3), count(distinct target_provider)
                        FROM request_usage WHERE ts >= ? AND attempts > 0
                    """, (start,)).fetchone()
                    self.assertEqual(totals, (20*days, 4*days, 4*days, 20000*days, .048*days, 2))
                    denied = db.execute("""
                        SELECT count(*) FROM security_access_events
                        WHERE event_type='api_authz_failed' AND ts >= ?
                    """, (start,)).fetchone()[0]
                    self.assertEqual(denied, 4*days)
                self.assertEqual(db.execute("SELECT count(*) FROM request_attempts").fetchone(), (168,))
                self.assertEqual(db.execute("SELECT count(*) FROM request_usage").fetchone(), (168,))

    def test_security_event_available_just_after_utc_midnight(self):
        schema = EXAMPLE.parents[1] / "internal/router/testdata/usage-v4.8.0-schema.sql"
        now = datetime(2026, 11, 29, 0, 2, tzinfo=timezone.utc)
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "usage.sqlite"
            with sqlite3.connect(path) as db:
                db.executescript(schema.read_text())
                seed_history(path, now)
                events = db.execute("""
                    SELECT request_id FROM security_access_events
                    WHERE client='assistant-fixture' AND date(ts)=? AND datetime(ts)<=datetime(?)
                """, (now.date().isoformat(), now.isoformat())).fetchall()
                self.assertEqual(events, [("assistant-fixture-history-000",)])
                self.assertEqual(db.execute(
                    "SELECT DISTINCT typeof(ip_version), ip_version FROM security_access_events"
                ).fetchall(), [("integer", 4)])
