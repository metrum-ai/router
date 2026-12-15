# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

import json
import tempfile
import unittest
from pathlib import Path

from guarded_relay import NoUpstreamRedirects, checked_upstream_base, provider_outcomes


class UpstreamPolicyTest(unittest.TestCase):
    def test_accepts_https_and_loopback_fixture_addresses(self):
        for base in ("", "https://relay.example.invalid/prefix", "http://127.0.0.1:8000", "http://[::1]:8000"):
            self.assertEqual(checked_upstream_base(base), base)

    def test_rejects_invalid_upstream_configuration(self):
        for base in ("http://relay.example.invalid", "file:///tmp/fixture", "https:///path", "https://user@host", "https://host?q=1"):
            with self.subTest(base=base), self.assertRaises(ValueError):
                checked_upstream_base(base)

    def test_redirect_handler_declines_followup_requests(self):
        handler = NoUpstreamRedirects()
        for code in (301, 302, 303, 307, 308):
            self.assertIsNone(handler.redirect_request(None, None, code, "", {}, "https://example.invalid"))


class ProviderOutcomesTest(unittest.TestCase):
    def test_only_completed_attempts_in_this_interval_are_counted(self):
        with tempfile.TemporaryDirectory() as directory:
            records = Path(directory) / "usage.jsonl"
            self.assertEqual(provider_outcomes(records, 0)["status_counts"], {})
            records.write_text('{"status": 403}\n')
            offset = records.stat().st_size
            rows = [
                {"status": 200, "usage": {"input_tokens": 5, "output_tokens": 1}},
                {"status": 200, "usage": {"total_tokens": 0}},
                {"status": 401, "unexpected": "private"},
                {"status": 599},
            ]
            with records.open("a") as stream:
                for row in rows:
                    stream.write(json.dumps(row) + "\n")
            self.assertEqual(provider_outcomes(records, offset), {
                "status_counts": {"200": 2, "401": 1, "599": 1},
                "responses_with_token_usage": 1,
            })


if __name__ == "__main__":
    unittest.main()
