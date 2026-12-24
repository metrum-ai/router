#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Tests for the shared SSH policy, including a loopback sshd when one is available.

The sshd tests need OpenSSH 9.9 or later for `ssh` on PATH and for `sshd`. They
skip otherwise. Set PQC_SSH_TEST_SSHD to an absolute sshd path to choose one, or
PQC_SSH_TEST_REQUIRED=1 to fail instead of skipping.
"""
from __future__ import annotations

import getpass
import os
import re
import shutil
import socket
import subprocess
import sys
import tempfile
import time
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "scripts"))

import pqc_ssh  # noqa: E402

K13_CALLERS = (
    "scripts/release_gate.py",
    "examples/fine-tune-qwen3p8-27b/run3/retrieve_adapter.py",
    "examples/case-studies/coding-agent/run.py",
    "examples/expert-routing-benchmark/diagnose_ssh.py",
    "examples/expert-routing-benchmark/capture.py",
    "examples/expert-routing-benchmark/stop_one.py",
)


def banner(text):
    return lambda argv, **_kwargs: subprocess.CompletedProcess(argv, 0, text.encode())


class VersionTest(unittest.TestCase):
    def test_accepts_supported_versions(self):
        for text, version in (("OpenSSH_9.9p1, OpenSSL 3.0.13", (9, 9)),
                              ("OpenSSH_9.9p2, LibreSSL 3.3.6", (9, 9)),
                              ("OpenSSH_10.6p2, OpenSSL 3.0.13", (10, 6)),
                              ("OpenSSH_for_Windows_10.0p2, LibreSSL", (10, 0))):
            with self.subTest(text=text):
                self.assertEqual(pqc_ssh.require_openssh(run=banner(text)), version)

    def test_refuses_old_versions_with_a_clear_message(self):
        for text in ("OpenSSH_9.6p1 Ubuntu-3ubuntu13.20", "OpenSSH_9.8p1", "OpenSSH_for_Windows_9.5p1"):
            with self.subTest(text=text), self.assertRaises(pqc_ssh.SSHPolicyError) as caught:
                pqc_ssh.require_openssh(run=banner(text))
            self.assertIn("OpenSSH 9.9 or later is required", str(caught.exception))
            self.assertIn(text, str(caught.exception))

    def test_refuses_unknown_or_missing_clients(self):
        def missing(*_args, **_kwargs):
            raise FileNotFoundError("ssh")

        for run in (banner("Dropbear v2025.88"), banner(""), missing):
            with self.assertRaisesRegex(pqc_ssh.SSHPolicyError, "OpenSSH 9.9 or later is required"):
                pqc_ssh.require_openssh(run=run)


class OptionsTest(unittest.TestCase):
    def test_pins_key_exchange_and_host_key(self):
        args = pqc_ssh.options("/state/known_hosts", identity="/state/key", connect_timeout=5)
        self.assertEqual(args[:4], ["-i", "/state/key", "-o", "IdentitiesOnly=yes"])
        for value in ("KexAlgorithms=mlkem768x25519-sha256", "StrictHostKeyChecking=yes",
                      'UserKnownHostsFile="/state/known_hosts"', "ConnectTimeout=5"):
            self.assertIn(value, args)

    def test_first_use_trust_is_explicit(self):
        self.assertNotIn("StrictHostKeyChecking=accept-new", pqc_ssh.options("/k"))
        self.assertIn("StrictHostKeyChecking=accept-new", pqc_ssh.options("/k", trust_first_use=True))

    def test_every_caller_uses_the_helper(self):
        for name in K13_CALLERS:
            with self.subTest(name=name):
                source = (ROOT / name).read_text()
                self.assertIn("pqc_ssh.options(", source)
                self.assertIn("pqc_ssh.require_openssh(", source)
                self.assertNotRegex(source, r"StrictHostKeyChecking|KexAlgorithms")


def find_sshd():
    """Return (sshd path, None) or (None, reason)."""
    try:
        pqc_ssh.require_openssh()
    except pqc_ssh.SSHPolicyError as error:
        return None, str(error)
    chosen = os.environ.get("PQC_SSH_TEST_SSHD")
    path = chosen or shutil.which("sshd", path="/usr/local/sbin:/usr/sbin:" + os.environ.get("PATH", ""))
    if not path or not os.path.isfile(path):
        return None, "no sshd found"
    result = subprocess.run([path, "-V"], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    version = pqc_ssh.parse_version(result.stdout)
    if version is None or version < pqc_ssh.MIN_OPENSSH:
        return None, f"sshd is older than 9.9: {result.stdout.strip()[:100]}"
    return path, None


class LoopbackSshdTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.sshd, reason = find_sshd()
        if reason:
            if os.environ.get("PQC_SSH_TEST_REQUIRED") == "1":
                raise RuntimeError(f"loopback sshd test required: {reason}")
            raise unittest.SkipTest(reason)

    def setUp(self):
        temp = tempfile.TemporaryDirectory(prefix="pqc ssh ")
        self.addCleanup(temp.cleanup)
        self.dir = Path(temp.name)
        for name in ("host", "other", "user"):
            subprocess.run(["ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", str(self.dir / name)], check=True)

    def start(self, kex):
        with socket.socket() as probe:
            probe.bind(("127.0.0.1", 0))
            self.port = probe.getsockname()[1]
        config = self.dir / "sshd_config"
        config.write_text(
            f"ListenAddress 127.0.0.1\nPort {self.port}\nHostKey \"{self.dir / 'host'}\"\n"
            f"AuthorizedKeysFile \"{self.dir / 'user.pub'}\"\nStrictModes no\nPidFile none\n"
            f"PasswordAuthentication no\nKexAlgorithms {kex}\nSubsystem sftp internal-sftp\n")
        with (self.dir / "sshd.log").open("w") as log:
            server = subprocess.Popen([self.sshd, "-D", "-e", "-f", str(config)], stdout=log, stderr=log)
        self.addCleanup(server.wait)
        self.addCleanup(server.terminate)
        for _ in range(100):
            if server.poll() is not None:
                break
            try:
                socket.create_connection(("127.0.0.1", self.port), timeout=1).close()
                return
            except OSError:
                time.sleep(0.05)
        self.fail("sshd did not start: " + (self.dir / "sshd.log").read_text())

    def known_hosts(self, key="host"):
        path = self.dir / f"known_hosts_{key}"
        path.write_text(f"[127.0.0.1]:{self.port} {(self.dir / (key + '.pub')).read_text()}")
        return path

    def ssh(self, args):
        return subprocess.run(["ssh", "-F", "none", "-v", *args, "-p", str(self.port),
                               f"{getpass.getuser()}@127.0.0.1", "printf policy-ok"],
                              stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=30)

    def test_hybrid_server_is_accepted_for_ssh_and_scp(self):
        self.start("mlkem768x25519-sha256,curve25519-sha256")
        args = pqc_ssh.options(self.known_hosts(), identity=self.dir / "user")
        result = self.ssh(args)
        self.assertEqual((result.returncode, result.stdout), (0, "policy-ok"), result.stderr)
        self.assertIsNotNone(re.search(r"kex: algorithm: mlkem768x25519-sha256\b", result.stderr), result.stderr)
        source, copied = self.dir / "source", self.dir / "copied"
        source.write_text("payload")
        copy = subprocess.run(["scp", "-F", "none", "-q", *args, "-P", str(self.port), str(source),
                               f"{getpass.getuser()}@127.0.0.1:{copied}"],
                              stdin=subprocess.DEVNULL, capture_output=True, text=True, timeout=30)
        self.assertEqual(copy.returncode, 0, copy.stderr)
        self.assertEqual(copied.read_text(), "payload")

    def test_classical_only_server_is_refused(self):
        self.start("curve25519-sha256")
        args = pqc_ssh.options(self.known_hosts(), identity=self.dir / "user")
        result = self.ssh(args)
        self.assertEqual(result.returncode, 255)
        self.assertIn("no matching key exchange method", result.stderr)
        # The same server accepts a client without the policy, so the refusal
        # above comes from the key exchange and not from the test setup.
        classical = [a.replace(pqc_ssh.KEX_ALGORITHM, "curve25519-sha256") for a in args]
        self.assertEqual(self.ssh(classical).returncode, 0)

    def test_unpinned_or_changed_host_key_is_refused(self):
        self.start("mlkem768x25519-sha256")
        empty = self.dir / "known_hosts_empty"
        empty.touch()
        for path in (empty, self.known_hosts("other")):
            with self.subTest(path=path.name):
                before = path.read_text()
                result = self.ssh(pqc_ssh.options(path, identity=self.dir / "user"))
                self.assertEqual(result.returncode, 255)
                self.assertIn("Host key verification failed", result.stderr)
                self.assertEqual(path.read_text(), before)


if __name__ == "__main__":
    unittest.main()
