# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

import json
import tempfile
import unittest
from pathlib import Path

from guarded_relay import provider_outcomes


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
