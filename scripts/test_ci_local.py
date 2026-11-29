# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

"""Check the local runner's snapshot boundary without running the CI suites."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import unittest


class LocalRunnerTest(unittest.TestCase):
    def test_worktree_edits_during_run_and_dirty_entry(self):
        with tempfile.TemporaryDirectory() as tmp:
            root = Path(tmp)
            scripts = root / 'scripts'
            scripts.mkdir()
            for name in ('ci-local.sh', 'ci-local-postgres.sh'):
                shutil.copy(Path(__file__).with_name(name), scripts / name)
            (scripts / 'check_dco.py').write_text(
                'import os, time\nfrom pathlib import Path\n'
                'gate = Path(os.environ["GATE"])\n'
                'gate.touch()\n'
                'while gate.exists(): time.sleep(0.01)\n'
            )
            for name in ('go', 'gofmt'):
                exe = root / name
                exe.write_text('#!/bin/sh\nexit 0\n')
                exe.chmod(0o755)
            def git(*args):
                return subprocess.check_output(['git', *args], cwd=root, text=True).strip()
            git('init', '-q')
            git('add', '.')
            git('-c', 'user.email=fixture@example.invalid', '-c', 'user.name=Fixture',
                '-c', 'commit.gpgsign=false', 'commit', '-qm', 'fixture')
            head = git('rev-parse', 'HEAD')
            gate = root / 'entered'
            env = dict(os.environ, PATH=f'{root}:{os.environ["PATH"]}', GATE=str(gate),
                       CI_BASE_SHA=head)
            script = scripts / 'ci-local.sh'
            (root / 'unrelated').touch()
            with subprocess.Popen([script, '--fast'], cwd=root, env=env) as run:
                try:
                    for _ in range(500):
                        if gate.exists() or run.poll() is not None:
                            break
                        time.sleep(0.01)
                    self.assertTrue(gate.exists())
                    script.write_text(script.read_text().replace('verdict=PASS', 'exit 42\nverdict=PASS'))
                    gate.unlink()
                    self.assertEqual(run.wait(timeout=10), 0)
                finally:
                    gate.unlink(missing_ok=True)
                    if run.poll() is None:
                        run.kill()
            summary = (root / 'audit/ci-local' / f'{head}.fast.txt').read_text()
            self.assertIn(f'runner {head}\n', summary)
            self.assertIn('fast PASS (4 jobs passed, 0 failed)', summary)
            dirty = subprocess.run([script, '--fast'], cwd=root, env=env, capture_output=True,
                                   timeout=10, text=True)
            self.assertNotEqual(dirty.returncode, 0)
            self.assertIn('Commit changes', dirty.stderr)
