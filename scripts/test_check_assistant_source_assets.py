# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

import subprocess
import tempfile
import unittest
from pathlib import Path

from check_assistant_source_assets import ASSETS, check


class SourceAssetsTest(unittest.TestCase):
    def test_rejects_staged_payloads_and_executables(self):
        for name, mode, data in (
                ("pi-agent.tar.gz", 0o644, b"fixture"),
                ("nested/node.gz.2", 0o644, b"fixture"),
                ("node.gz", 0o644, b"fixture"),
                ("frame.js", 0o755, b"source"),
                ("frame.js", 0o644, b"\x7fELF"),
                ("node", 0o644, b"unreviewed"),
        ):
            with self.subTest(name=name, mode=mode), tempfile.TemporaryDirectory() as tmp:
                subprocess.run(["git", "init", "-q", tmp], check=True)
                path = Path(tmp) / ASSETS / name
                path.parent.mkdir(parents=True)
                path.write_bytes(data)
                path.chmod(mode)
                check(tmp)  # Generated files outside the index are permitted.
                subprocess.run(["git", "add", "--", str(path)], cwd=tmp, check=True)
                path.write_text("different working copy")
                path.chmod(0o644)
                with self.assertRaises(ValueError):
                    check(tmp)
