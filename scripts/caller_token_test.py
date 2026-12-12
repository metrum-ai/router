# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Exercise the Python verifier against credentials minted by routerctl."""

import subprocess
import tempfile
import unittest
from pathlib import Path

from caller_token import verifier


class CallerTokenTest(unittest.TestCase):
    def test_router_generated_v2(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "caller"
            subprocess.run(
                ["go", "run", "./cmd/metrum-ai-routerctl", "callers", "generate",
                 "--owner-user", "test", "--project", "matrix", "--env", "dev",
                 "--key", "local", "--allow", "chat", "--token-out", str(path)],
                cwd=Path(__file__).resolve().parents[1], stdout=subprocess.DEVNULL, check=True,
            )
            token = path.read_text().strip()
        self.assertEqual(verifier(token)[1], "rtr_metrum_test_matrix_dev_local")
        changed = "0" if token[-1] != "0" else "1"
        with self.assertRaises(ValueError):
            verifier(token[:-1] + changed)

    def test_legacy_secret_contains_underscores(self):
        token_id = "rtr_metrum_test_matrix_dev_local"  # noqa: S105  # nosec B105  # Public caller lookup ID; authentication uses the separate token verifier.
        self.assertEqual(verifier(token_id + "_part_one_two")[1], token_id)

    def test_missing_secret(self):
        with self.assertRaises(ValueError):
            verifier("rtr_metrum_test_matrix_dev_local_")


if __name__ == "__main__":
    unittest.main()
