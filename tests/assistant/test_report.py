# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
import unittest

from report import summarize
from run import estimated_cost


class TrialReportTest(unittest.TestCase):
    def summary(self, tier, outcomes):
        attempts = [dict(case="example", trial=n, passed=passed, failures=[] if passed else ["render"])
                    for n, passed in outcomes]
        return summarize([{"id": "example", "tier": tier}], attempts, "real")[0]

    def test_thresholds_and_missing_trials(self):
        mixed = [(1, True), (2, False), (3, True)]
        self.assertFalse(self.summary("core", mixed)["passed"])
        self.assertTrue(self.summary("extended", mixed)["passed"])
        self.assertFalse(self.summary("extended", [(1, True), (2, True)])["passed"])
        self.assertFalse(self.summary("core", [(1, True)] * 3)["passed"])

    def test_estimate_uses_cached_input_and_preserves_unknowns(self):
        rates = {"input": 1, "cacheRead": 0.1, "output": 3}
        call = {"status": 200, "prompt_tokens": 1000, "cached_tokens": 100, "completion_tokens": 50}
        self.assertEqual(0.00106, estimated_cost([call], rates))
        self.assertIsNone(estimated_cost([{"status": 200}], rates))
