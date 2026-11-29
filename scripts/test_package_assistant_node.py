# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Regression tests for the generated, single-file Node payload."""

import gzip
import hashlib
from pathlib import Path
import tempfile
import unittest

from package_assistant_node import check_assets


class NodePayloadTest(unittest.TestCase):
    def test_generated_gzip_and_decompressed_contents_are_locked(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            executable = b"runtime fixture"
            compressed = gzip.compress(executable, mtime=0)
            notice = b"upstream notice"
            (root / "node.gz").write_bytes(compressed)
            (root / "LICENSE").write_bytes(notice)
            lock = {
                "node_sha256": hashlib.sha256(executable).hexdigest(),
                "gzip_sha256": hashlib.sha256(compressed).hexdigest(),
                "license_sha256": hashlib.sha256(notice).hexdigest(),
                "node_bytes": len(executable),
            }
            check_assets(root, lock)
            for field in ("node_sha256", "gzip_sha256", "license_sha256", "node_bytes"):
                with self.subTest(field=field), self.assertRaises(ValueError):
                    check_assets(root, {**lock, field: 0})
            (root / "node.gz").rename(root / "node.gz.1")
            with self.assertRaises(FileNotFoundError):
                check_assets(root, lock)
