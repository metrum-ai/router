# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
from contextlib import ExitStack, contextmanager
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import MagicMock, patch

import run


class TrialIsolationTest(unittest.TestCase):
    def test_each_attempt_owns_a_fresh_directory_until_the_browser_finishes(self):
        directories = []

        @contextmanager
        def fixture(binary, directory, meter, env):
            marker = directory / "attempt"
            with marker.open("x"):
                directories.append(directory)
                yield dict(env, MARKER=str(marker))

        def browser(path, mode, destination, env):
            self.assertTrue(Path(env["MARKER"]).is_file())
            return {"passed": True, "failures": []}

        with tempfile.TemporaryDirectory() as scratch, ExitStack() as stack:
            binary = Path(scratch) / "router"
            binary.touch()
            args = ["run.py", "--mode", "real", "--select", "cache-count",
                    "--binary", str(binary), "--output", str(Path(scratch) / "results")]
            stack.enter_context(patch.object(sys, "argv", args))
            stack.enter_context(patch.object(run.subprocess, "check_output",
                                            side_effect=["a" * 40, "commit=" + "a" * 40]))
            stack.enter_context(patch.object(run.subprocess, "run"))
            meter = MagicMock()
            meter.trial.return_value.__enter__.return_value.result = {
                "requests": 1, "prompt_tokens": 1, "completion_tokens": 1,
                "calls": [{"status": 200, "prompt_tokens": 1, "completion_tokens": 1}],
                "transports": ["chat-completions"], "reasoning_efforts": [], "relay_attempts": 0,
                "reasoning_tokens": None, "cached_tokens": None, "cost": 0.25, "cost_currency": "USD"}
            stack.enter_context(patch.object(run, "Meter")).return_value.__enter__.return_value = meter
            stack.enter_context(patch.object(run, "fixture", fixture))
            stack.enter_context(patch.object(run, "browser_trial", browser))
            report = stack.enter_context(patch.object(run, "write_report", return_value=True))
            self.assertEqual(run.main(), 0)
            trials = report.call_args.args[3]
            self.assertEqual(len(trials), 3)
            for trial in trials:
                self.assertEqual(trial["provider_http_statuses"], [200])
                self.assertEqual((trial["provider_reported_cost"], trial["cost_currency"]), (0.25, "USD"))
                self.assertEqual(trial["router_relay_requests"], 1)
        self.assertEqual(len(directories), 3)
        self.assertEqual(len(set(directories)), 3)
        self.assertTrue(all(not path.exists() for path in directories))
