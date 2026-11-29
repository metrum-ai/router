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
        mixed = [(1, True), (2, False), (3, True), (4, True), (5, True)]
        self.assertFalse(self.summary("core", mixed)["passed"])
        self.assertTrue(self.summary("extended", mixed)["passed"])
        self.assertFalse(self.summary("extended", [(1, True), (2, True)])["passed"])
        self.assertFalse(self.summary("core", [(1, True)] * 3)["passed"])

    def test_estimate_uses_cached_input_and_preserves_unknowns(self):
        rates = {"input": 1, "cacheRead": 0.1, "output": 3}
        call = {"status": 200, "prompt_tokens": 1000, "cached_tokens": 100, "completion_tokens": 50}
        self.assertEqual(0.00106, estimated_cost([call], rates))
        self.assertIsNone(estimated_cost([{"status": 200}], rates))

    def test_preview_compares_complete_case_outcomes_and_retains_strict_fail(self):
        from copy import deepcopy
        from report import preview_gate, write_report
        import tempfile
        import json
        from pathlib import Path
        cases = [dict(id=str(i), tier="core") for i in range(30)]
        cases[0].update(change_reason="Verify the complete tuple.", bugs=["https://github.com/metrum-ai/router/issues/1263"])
        def trials(passing):
            return [dict(case=c["id"], trial=n, passed=i in passing, failures=[] if i in passing else ["render"])
                    for i,c in enumerate(cases) for n in range(1,6)]
        metadata = dict(mode="real",selection="core",model="test",build_commit="test")
        with tempfile.TemporaryDirectory() as d:
            report = Path(d, "report.json")
            write_report(d,metadata,cases,trials({0}))
            baseline = json.loads(report.read_text())
            baseline["trials"] = [t for t in baseline["trials"] if t["trial"]<=3]
            self.assertFalse(baseline["preview_eligible"])
            self.assertFalse(write_report(d,metadata,cases,trials({0,1}),baseline))
            candidate = json.loads(report.read_text())
            self.assertFalse(candidate["preview_eligible"])
            self.assertTrue(candidate["core_comparison"]["eligible"])
            self.assertIn(cases[0]["change_reason"],Path(d,"report.md").read_text())
            self.assertEqual(candidate["case_changes"][0]["reason"],cases[0]["change_reason"])
            self.assertFalse(preview_gate(candidate,candidate)["eligible"])
            write_report(d,metadata,cases,trials({1,2,3}),baseline)
            self.assertEqual(json.loads(report.read_text())["core_comparison"]["lost"],["0"])
            for field,value in [("mode","replay"),("trials",candidate["trials"][:-1]),("selection","one")]:
                self.assertFalse(preview_gate({**candidate,field:value},baseline)["eligible"])
            broken = deepcopy(baseline)
            broken["trials"][1]["trial"] = 1
            self.assertFalse(preview_gate(candidate,broken)["eligible"])

    def test_change_reason_without_optional_issue_links(self):
        from report import write_report
        from tempfile import TemporaryDirectory
        from pathlib import Path
        import json
        with TemporaryDirectory() as directory:
            write_report(directory,dict(mode="real",selection="one",model="test",build_commit="test"),
                         [dict(id="example",tier="core",change_reason="Verify exact counts.")],[])
            result=json.loads(Path(directory,"report.json").read_text())
            self.assertEqual(result["case_changes"],[dict(id="example",reason="Verify exact counts.",issues=[])])
            self.assertIn("Verify exact counts.",Path(directory,"report.md").read_text())

    def test_fixture_budget_only_in_eval(self):
        from runpy import run_path
        from pathlib import Path
        from tempfile import TemporaryDirectory
        from unittest.mock import patch
        import os
        configure = run_path(str(Path(__file__).resolve().parents[2] / "examples/admin-assistant/preview.py"))["configure"]
        with TemporaryDirectory() as d:
            for flag in ("0","1"):
                with patch.dict(os.environ, {"ASSISTANT_EVAL":flag,"DATA_DIR":d}):
                    config, _ = configure(Path(d),1234)
                    text = config.read_text()
                for setting in ("daily_token_budget: 4000000","requests_per_minute: 90"):
                    self.assertEqual(int(flag),text.count("      " + setting + "\n"))


class PairedMetricsTest(unittest.TestCase):
    def test_overlap_preserves_missing_baseline_measurements(self):
        from report import paired_metrics
        old = dict(case="same", trial=1, passed=True, input_tokens=12, output_tokens=7, estimated_cost_usd=0.01)
        new = dict(old, passed=False, reasoning_tokens=3, latency_ms=700)
        metrics = paired_metrics({"trials":[new, dict(new,case="added")]},{"trials":[old]})
        self.assertEqual(metrics["unmatched_candidate_trials"], 1)
        self.assertEqual(metrics["candidate"]["mean_latency_ms"], 700)
        self.assertIsNone(metrics["baseline"]["reasoning_tokens"])
        self.assertIsNone(metrics["baseline"]["mean_latency_ms"])
        self.assertEqual(metrics["candidate"]["passed"], 0)
        self.assertEqual(metrics["candidate"]["output_tokens"], 7)

class DecisionIntervalTest(unittest.TestCase):
    def test_known_wilson_intervals(self):
        from report import wilson95
        self.assertIsNone(wilson95(0,0))
        for k,bounds in [(0,(0,.43448)),(3,(.23072,.88238)),(5,(.56552,1))]:
            for value,expected in zip(wilson95(k,5),bounds):
                self.assertAlmostEqual(value,expected,places=4)

    def test_real_subset_rejected_before_fixture_or_provider(self):
        import subprocess, sys
        from pathlib import Path
        result=subprocess.run([sys.executable,str(Path(__file__).with_name("run.py")),"--select","core"],
                              capture_output=True,text=True)
        self.assertEqual(result.returncode,2)
        self.assertIn("full case bank",result.stderr)
