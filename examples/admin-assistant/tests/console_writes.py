# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Run fresh and persistent normal-host console write checks with a local model stub."""
import argparse
import base64
from contextlib import contextmanager
from http.cookiejar import CookieJar
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import shutil
import socket
import sqlite3
import subprocess
import tempfile
import threading
import time
from urllib.request import HTTPCookieProcessor, Request, build_opener

from upgrade_quota import EXAMPLE, TEST_HASH, TEST_PASSWORD


class Provider(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        tool = self.server.tool
        names = {t["function"]["name"] for t in request["tools"]}
        if tool not in names:
            self.send_error(400)
            return
        delta = {"role": "assistant", "content": "Review the proposal."}
        finish = "stop"
        if request["messages"][-1]["role"] != "tool":
            args = {"id": "analyst"}
            if tool == "proposeCallerEdit":
                args["patch"] = {"rate": {"rpm": 37}}
            elif tool == "proposeCallerQuota":
                args["quota"] = {"day": {"requests": 601, "tokens": 300000},
                                 "month": {"requests": 1000000, "tokens": 9000000}, "soft_pct": 85}
            delta = {"role": "assistant", "tool_calls": [{"index": 0, "id": "fixture-call", "type": "function",
                     "function": {"name": tool, "arguments": json.dumps(args)}}]}
            finish = "tool_calls"
        chunk = {"id": "fixture", "model": request["model"], "choices": [{"index": 0, "delta": delta,
                 "finish_reason": finish}], "usage": {"prompt_tokens": 20, "completion_tokens": 5, "total_tokens": 25}}
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        self.wfile.write(("data: " + json.dumps(chunk) + "\n\ndata: [DONE]\n\n").encode())


def test_env(data, binary, port):
    env = {k: v for k, v in os.environ.items() if not k.startswith("ASSISTANT_EVAL")}
    return dict(env, ROUTER_ADMIN_PASSWORD_HASH=TEST_HASH, OPENAI_API_KEY="fixture",
                DATA_DIR=str(data), ROUTER_BIN=str(binary), PORT=str(port))


@contextmanager
def serving(example, env):
    proc = subprocess.Popen([example / "start.sh"], env=env, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        yield
    finally:
        proc.terminate()
        proc.wait(timeout=90)


def exercise(previous, old_bin, candidate, provider, upgrade):
    with tempfile.TemporaryDirectory() as tmp:
        work = Path(tmp)
        data = work / "data"
        data.mkdir(mode=0o700)
        state = data / "database"
        with socket.socket() as sock:
            sock.bind(("127.0.0.1", 0))
            port = sock.getsockname()[1]
        origin = f"http://127.0.0.1:{port}"
        client = build_opener(HTTPCookieProcessor(CookieJar()))
        headers = {"Authorization": "Basic "+base64.b64encode(("admin:"+TEST_PASSWORD).encode()).decode(),
                   "Origin": origin, "Content-Type": "application/json"}
        def call(path, body=None):
            req = Request(origin + "/admin/api/assistant/" + path, headers=headers,
                          data=None if body is None else json.dumps(body).encode())
            with client.open(req, timeout=30) as res:
                return res.read()
        def ready():
            deadline = time.monotonic()+55
            while time.monotonic()<deadline:
                try:
                    if json.loads(call("info")).get("runtime", {}).get("state") == "ready":
                        return
                except OSError:
                    pass
                time.sleep(.2)
            raise TimeoutError("normal preview did not become ready")

        # Redirect only the private test copy's model provider. Host options
        # and start.sh are exactly those used by the normal preview.
        example = work / "example"
        shutil.copytree(previous if upgrade else EXAMPLE, example, ignore=shutil.ignore_patterns("bin"))
        config = example / "config.yaml"
        config.write_text(config.read_text().replace("      provider: openai", f"      provider: openai\n      base_url: http://127.0.0.1:{provider.server_port}/v1"))
        env = test_env(data, candidate, port)
        def ctl(action, *args):
            cmd = [candidate.parent / "metrum-ai-routerctl", "config", action, "--offline", "--db", "config.sqlite",
                   "--driver", "sqlite", "--scope", "prod", "--actor", "test", *args]
            return subprocess.run(cmd, cwd=state, env=env, check=True, capture_output=True).stdout
        if upgrade:
            with serving(example, test_env(data, old_bin, port)):
                ready()
            before = ctl("export")
            assert b"allow_console_writes: true" not in before
            edited = before.replace(b"name: Demo User", b"name: Operator preserved", 1)
            assert edited != before
            staged = work / "operator.yaml"
            staged.write_bytes(edited)
            rid = json.loads(ctl("import", "--yaml", staged, "--name", "operator"))["set_id"]
            ctl("activate", "--set-id", rid)
            tokens = (state/"traffic.json").read_bytes()
            with sqlite3.connect(state/"usage.sqlite") as db:
                db.execute("create table operator_marker(v int)")
                db.execute("insert into operator_marker values (17)")
            example = EXAMPLE
        with serving(example, env):
            ready()
            headers["X-CSRF-Token"] = json.loads(call("csrf"))["csrf_token"]
            for i,(tool,op) in enumerate([("proposeCallerQuota","updateCallerQuota"),("proposeCallerRevocation","revokeCaller"),("proposeCallerEdit","updateCaller")]):
                provider.tool = tool
                stream = call("agent/default/run", {"threadId":f"thread-{i}", "runId":f"run-{i}",
                              "messages":[{"role":"user","content":"Prepare the requested caller change."}]})
                events = [json.loads(line[6:]) for line in stream.splitlines() if line.startswith(b"data: {")]
                proposals = [e["value"] for e in events if e.get("name")=="proposal"]
                assert len(proposals)==1 and proposals[0]["operation_id"]==op, (tool, [e.get("type") for e in events])
            call("apply", {"proposal_id":proposals[0]["proposal_id"],"confirmation":""})
        after = ctl("export")
        assert b"rpm: 37" in after
        if upgrade:
            assert b"name: Operator preserved" in after and (state/"traffic.json").read_bytes()==tokens
            with sqlite3.connect(state/"usage.sqlite") as db:
                assert db.execute("select v from operator_marker").fetchone()==(17,)
        with serving(example, env):
            ready()
        assert ctl("export")==after


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    for arg in ("previous-example", "previous-bin", "candidate-bin"):
        parser.add_argument("--"+arg, required=True, type=lambda p:Path(p).resolve(strict=True))
    args = parser.parse_args()
    with ThreadingHTTPServer(("127.0.0.1",0),Provider) as provider:
        thread=threading.Thread(target=provider.serve_forever,daemon=True)
        thread.start()
        try:
            for upgrading in (False, True):
                exercise(args.previous_example,args.previous_bin,args.candidate_bin,provider,upgrading)
                print("PASS", "same DATA_DIR" if upgrading else "fresh DATA_DIR", flush=True)
        finally:
            provider.shutdown()
