# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
from pathlib import Path
import socket
import subprocess
import sys
import tempfile
import unittest

from fixture_transport import fixture_endpoints, router_identity


@unittest.skipUnless(sys.platform.startswith("linux"), "uses Linux peer credentials and socket ownership")
class TransportTest(unittest.TestCase):
    def test_foreign_listeners_get_no_application_bytes(self):
        sleeper = subprocess.Popen([sys.executable, "-c", "import time; time.sleep(30)"])
        self.addCleanup(sleeper.wait)
        self.addCleanup(sleeper.terminate)
        with tempfile.TemporaryDirectory() as tmp, socket.socket() as foreign, socket.socket(socket.AF_UNIX) as other:
            directory = Path(tmp)
            foreign.bind(("127.0.0.1", 0))
            foreign.listen()
            other.bind(str(directory/"oracle.sock"))
            other.listen()
            with self.assertRaisesRegex(RuntimeError, "fixture-router-owner"):
                router_identity(sleeper, directory, Path(sys.executable))
            other.accept()[0].close()
            with fixture_endpoints(sleeper.pid, foreign.getsockname()[1], directory) as (url, oracle):
                from urllib.parse import urlsplit
                with socket.create_connection(("127.0.0.1", urlsplit(url).port)) as client:
                    client.sendall(b"synthetic request")
                    with foreign.accept()[0] as wrong:
                        wrong.settimeout(5)
                        self.assertEqual(wrong.recv(64), b"")
                with socket.socket(socket.AF_UNIX) as client:
                    client.connect(str(oracle))
                    client.sendall(b"synthetic oracle request")
                    with other.accept()[0] as wrong:
                        wrong.settimeout(5)
                        self.assertEqual(wrong.recv(64), b"")
                sleeper.terminate()
                sleeper.wait()
                # The pinned process exited. A 401 from an unrelated server
                # at the same port cannot re-admit the instance.
                with socket.create_connection(("127.0.0.1", urlsplit(url).port)) as client:
                    client.sendall(b"synthetic request")
                    foreign.settimeout(.3)
                    with self.assertRaises(TimeoutError):
                        foreign.accept()
