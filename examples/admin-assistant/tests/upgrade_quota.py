# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Exercise a real previous preview and candidate on one persistent instance."""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import signal
import shutil
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
from contextlib import contextmanager
from urllib.request import Request, urlopen

EXAMPLE = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(EXAMPLE.parents[1] / "tests/assistant"))
from run import TEST_HASH, TEST_PASSWORD


@contextmanager
def running(example, binary, data, port, eval_mode):
    env = dict(os.environ, DATA_DIR=str(data), ROUTER_BIN=str(binary), PORT=str(port),
               ROUTER_ADMIN_PASSWORD_HASH=TEST_HASH, ASSISTANT_EVAL=eval_mode, OPENAI_API_KEY="fixture")
    proc = subprocess.Popen([sys.executable, "-B", example/"preview.py"], env=env,
                            stdout=subprocess.DEVNULL)
    try:
        deadline = time.monotonic() + 120
        while time.monotonic() < deadline:
            if proc.poll() is not None:
                raise RuntimeError(f"preview exited before serving (exit {proc.returncode})")
            try:
                traffic = json.loads((data/"database/traffic.json").read_text())
                req = Request(f"http://127.0.0.1:{port}/v1/models",
                              headers={"Authorization": "Bearer "+traffic["tokens"][0]})
                with urlopen(req, timeout=2) as res:
                    assert res.status == 200
                    break
            except OSError:
                time.sleep(.2)
        else:
            raise TimeoutError("preview did not serve the original caller")
        yield
    finally:
        if proc.poll() is None:
            proc.send_signal(signal.SIGTERM)
        proc.wait(timeout=90)


def exercise(old_example, old, candidate, eval_mode):
    with tempfile.TemporaryDirectory(prefix="preview-upgrade-") as temp, socket.socket() as port_socket:
        data = Path(temp)
        state = data/"database"
        port_socket.bind(("127.0.0.1",0))
        port = port_socket.getsockname()[1]
        port_socket.close()
        def quota_status():
            auth = base64.b64encode(("admin:"+TEST_PASSWORD).encode()).decode()
            request = Request(f"http://127.0.0.1:{port}/admin/api/reports/quota-status",
                              headers={"Authorization":"Basic "+auth})
            with urlopen(request, timeout=10) as response:
                return {c["caller_id"]:c["quota"]["day"] for c in json.load(response)["callers"]}

        with running(old_example, old, data, port, eval_mode):
            previous = quota_status()
            assert previous["exhausted"]["remaining_requests"] == 0
            assert previous["near-limit"]["requests"] == 95

        env = dict(os.environ, ROUTER_ADMIN_PASSWORD_HASH=TEST_HASH, OPENAI_API_KEY="fixture")
        if eval_mode == "1":
            env["PREVIEW_ORACLE_HASH"] = (state/"oracle.hash").read_text()
        def config(binary, action, *args):
            cmd = [binary.parent/"metrum-ai-routerctl","config",action,"--offline","--db","config.sqlite",
                   "--driver","sqlite","--scope","prod","--actor","upgrade-test",*args]
            return subprocess.run(cmd,cwd=state,env=env,check=True,capture_output=True).stdout
        original = config(old,"export")
        edited = original.replace(b"name: Demo User", b"name: Operator kept this display name",1)
        assert original != edited
        assert edited.count(b"requests: 100\n") == 1
        edited = edited.replace(b"requests: 100\n",b"requests: 317\n")
        path = data/"edited.yaml"
        path.write_bytes(edited)
        operator_id = json.loads(config(old,"import","--yaml",str(path),"--name","operator-edit"))["set_id"]
        config(old,"activate","--set-id",operator_id)
        preserved = {name: hashlib.sha256((state/name).read_bytes()).digest()
                     for name in ["traffic.json","bootstrap.yaml"] + (["oracle.key","oracle.hash"] if eval_mode == "1" else [])}
        def inventory():
            with sqlite3.connect(state/"config.sqlite") as db:
                return dict(db.execute("SELECT id,status FROM router_config_sets WHERE runtime_scope='prod'"))
        before = inventory()
        assert before[operator_id] == "active"
        with sqlite3.connect(state/"usage.sqlite") as db:
            db.execute("CREATE TABLE operator_upgrade_marker(value TEXT)")
            db.execute("INSERT INTO operator_upgrade_marker VALUES ('preserved')")

        # Direct product startup must still reject the legacy policy and must
        # leave the operator's active revision intact.
        refusal = subprocess.run([candidate,"-config","bootstrap.yaml","-listen",f"127.0.0.1:{port}"],
                                 cwd=state,env=env,capture_output=True,timeout=30)
        assert refusal.returncode and b"routerctl config migrate --quota-defaults" in refusal.stderr
        assert inventory() == before
        # Interrupt the real CLI sequence after import, before activation.
        # The next boot must pick up its existing draft.
        interrupted = data/"interrupted-bin"
        interrupted.mkdir()
        shutil.copy2(candidate, interrupted/candidate.name)
        (interrupted/"seed-client").symlink_to(candidate.parent/"seed-client")
        ctl = interrupted/"metrum-ai-routerctl"
        ctl.write_text('#!/bin/sh\nif [ "$1" = config ] && [ "$2" = activate ]; then exit 19; fi\nexec "$REAL_CTL" "$@"\n')
        ctl.chmod(0o700)
        stopped = subprocess.run([sys.executable,"-B",EXAMPLE/"preview.py"],capture_output=True,timeout=60,
            env=dict(env, ROUTER_BIN=str(interrupted/candidate.name), DATA_DIR=str(data), PORT=str(port),
                     ASSISTANT_EVAL=eval_mode, REAL_CTL=str(candidate.parent/"metrum-ai-routerctl")))
        assert stopped.returncode and b"quota configuration activation failed" in stopped.stderr
        pending = inventory()
        assert len(pending) == len(before)+1 and pending[operator_id] == "active"
        assert config(old,"export") == edited
        with running(EXAMPLE,candidate,data,port,eval_mode):
            after = inventory()
            assert set(after) == set(pending)
            current = quota_status()
            limits = {caller: day["configured_requests"] for caller, day in current.items()}
            assert limits["writer"] == limits["alex-demo-staging"] == 0
            assert limits["near-limit"] == 317 and limits["reviewer"] == 600
            for caller in ("exhausted", "near-limit"):
                assert current[caller]["requests"] == previous[caller]["requests"]
        assert len(after) == len(before)+1 and set(before) < set(after)
        assert after[operator_id] != "active" and list(after.values()).count("active") == 1
        assert config(candidate,"export","--set-id",operator_id) == edited
        upgraded = config(candidate,"export")
        assert b"Operator kept this display name" in upgraded and b"quota_defaults:" in upgraded and upgraded.count(b"unlimited: true") == 2
        if eval_mode == "0":
            assert b"max_tokens: 16384" in upgraded
        with running(EXAMPLE,candidate,data,port,eval_mode):
            assert inventory() == after
        assert config(candidate,"export") == upgraded
        assert all(hashlib.sha256((state/name).read_bytes()).digest()==digest for name,digest in preserved.items())
        with sqlite3.connect(state/"usage.sqlite") as db:
            assert db.execute("SELECT value FROM operator_upgrade_marker").fetchall() == [("preserved",)]
        print("Previous preview served, same instance upgraded, operator edit and usage retained, restart idempotent.")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for flag in ["previous-example","previous-bin","candidate-bin"]:
        parser.add_argument("--"+flag,required=True,type=lambda s:Path(s).resolve(strict=True))
    args=parser.parse_args()
    for eval_mode in ("0","1"):
        exercise(args.previous_example,args.previous_bin,args.candidate_bin,eval_mode)
