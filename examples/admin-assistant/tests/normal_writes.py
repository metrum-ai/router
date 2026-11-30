# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Exercise fresh startup, persistent upgrade and a confirmed form with a loopback model."""
import base64
from contextlib import contextmanager
from http.cookiejar import CookieJar
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import socket
import subprocess
import tempfile
import threading
import time
from urllib.error import URLError
from urllib.request import build_opener, HTTPCookieProcessor, Request

from upgrade_quota import EXAMPLE, TEST_HASH, TEST_PASSWORD


class Model(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if body["messages"][-1]["role"] == "tool":
            delta, finish = {"content": "Done"}, "stop"
        else:
            args = {"operation": "issueCaller", "params": {"project": "demo", "environment": "prod"},
                    "fields": ["owner_user", "allow"]}
            delta = {"tool_calls": [{"index": 0, "id": "form", "type": "function",
                                     "function": {"name": "request_input", "arguments": json.dumps(args)}}]}
            finish = "tool_calls"
        chunk = {"id": "local", "object": "chat.completion.chunk", "model": "local",
                 "choices": [{"index": 0, "delta": dict(role="assistant", **delta), "finish_reason": finish}]}
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        self.wfile.write(b"data: " + json.dumps(chunk).encode() + b"\n\ndata: [DONE]\n\n")


@contextmanager
def serving(data, binary, opt_out=False, eval_mode=False):
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        port = s.getsockname()[1]
    env = dict(os.environ, DATA_DIR=str(data), ROUTER_BIN=str(binary), PORT=str(port),
               OPENAI_API_KEY="local-test", DEMO_LOCAL_MODEL_TOKEN="offline", ROUTER_ADMIN_PASSWORD_HASH=TEST_HASH)
    for key in list(env):
        if key.startswith("ASSISTANT_EVAL") or key == "PREVIEW_CONSOLE_WRITES":
            del env[key]
    if opt_out:
        env["PREVIEW_CONSOLE_WRITES"] = "0"
    if eval_mode:
        env["ASSISTANT_EVAL"] = "1"
    proc = subprocess.Popen([EXAMPLE/"start.sh"], env=env, stdout=subprocess.DEVNULL)
    origin = f"http://127.0.0.1:{port}"
    browser = build_opener(HTTPCookieProcessor(CookieJar()))
    headers = {"Origin": origin, "Content-Type": "application/json",
               "Authorization": "Basic " + base64.b64encode(("admin:"+TEST_PASSWORD).encode()).decode()}

    def call(path, body=None):
        request = Request(origin+"/admin/api/assistant/"+path, headers=headers,
                          data=None if body is None else json.dumps(body).encode())
        return browser.open(request, timeout=30)

    try:
        deadline = time.monotonic()+120
        while True:
            try:
                with call("csrf") as response:
                    headers["X-CSRF-Token"] = json.load(response)["csrf_token"]
                break
            except URLError:
                if proc.poll() is not None or time.monotonic()>deadline:
                    raise
                time.sleep(.2)
        yield call
    finally:
        proc.terminate()
        proc.wait(timeout=90)


def exercise(binary, model_port):
    with tempfile.TemporaryDirectory(prefix="demo-write-") as tmp:
        data = Path(tmp)
        state = data/"database"

        def config(action, *args):
            env = dict(os.environ, ROUTER_ADMIN_PASSWORD_HASH=TEST_HASH, OPENAI_API_KEY="local-test", DEMO_LOCAL_MODEL_TOKEN="offline")
            return subprocess.check_output([binary.parent/"metrum-ai-routerctl", "config", action,
                "--offline", "--db", "config.sqlite", "--driver", "sqlite", "--scope", "prod",
                "--actor", "test", *args], cwd=state, env=env)

        def edit(doc):
            path = data/"edit.yaml"
            path.write_bytes(doc)
            rev = json.loads(config("import","--yaml",path,"--name","operator-edit"))["set_id"]
            config("activate","--set-id",rev)

        with serving(data,binary,opt_out=True):
            pass
        before = config("export")
        assert b"allow_console_writes: true" not in before
        custom = before.replace(b"name: Demo User", b"name: Operator kept", 1)
        lines = custom.splitlines(keepends=True)
        for i, line in enumerate(lines):
            if line.strip() == b"api_key_env: OPENAI_API_KEY":
                indent = line[:len(line)-len(line.lstrip())]
                lines[i:i+1] = [indent + setting + b"\n" for setting in [
                    b"api_key_env: DEMO_LOCAL_MODEL_TOKEN", b"api: openai-completions",
                    f"base_url: http://127.0.0.1:{model_port}/v1".encode()]]
                break
        else:
            raise AssertionError("missing example assistant provider")
        edit(b"".join(lines))
        traffic = (state/"traffic.json").read_bytes()
        with serving(data,binary) as call:
            doc = config("export")
            assert b"allow_console_writes: true" in doc and b"name: Operator kept" in doc
            assert (state/"traffic.json").read_bytes() == traffic
            with call("sandbox/read", {"name":"listModelCatalog","args":{}}) as response:
                assert "gpt-6-luna" in response.read().decode()
            with call("sandbox/read", {"name":"getReportSummary","args":{"since":"24h"}}) as response:
                assert json.load(response)["requests"] > 0
            turn = {"runId":"normal","threadId":"test","messages":[{"role":"user","content":"Issue a demo caller"}]}
            with call("run",turn) as stream:
                for line in stream:
                    if not line.startswith(b"data: "):
                        continue
                    event = json.loads(line[6:])
                    if event.get("name") == "request_input" and event["type"] == "CUSTOM":
                        form = event["value"]["form_id"]
                        break
                else:
                    raise AssertionError("normal admin login did not open a form")
                with call("forms") as response:
                    forms = json.load(response)["forms"]
                    assert any(f["form_id"] == form and f["operation"] == "issueCaller" for f in forms)
                with call("forms/submit", {"form_id":form,"values":{"owner_user":"alex","allow":["summary"]}}) as response:
                    proposal = json.load(response)["proposal"]["proposal_id"]
                with call("apply", {"proposal_id":proposal,"confirmation":""}) as response:
                    assert response.status == 201 and json.load(response)["token"]
                assert any(b'RUN_FINISHED' in line for line in stream)
        after = config("export")
        assert b"alex-demo-prod" in after and b"alex-demo-staging" in after
        with serving(data,binary):
            pass
        assert config("export") == after
        with serving(data,binary,opt_out=True):
            pass
        assert b"allow_console_writes: true" not in config("export")
        with serving(data,binary):
            pass
        assert b"allow_console_writes: true" not in config("export")

    for evaluation in (False,True):
        with tempfile.TemporaryDirectory(prefix="demo-new-") as tmp:
            data=Path(tmp)
            state=data/"database"
            with serving(data,binary,eval_mode=evaluation):
                pass
            assert (b"allow_console_writes: true" in config("export")) == (not evaluation)


if __name__ == "__main__":
    with ThreadingHTTPServer(("127.0.0.1",0), Model) as server:
        threading.Thread(target=server.serve_forever,daemon=True).start()
        try:
            exercise(Path(os.environ["ROUTER_BIN"]).resolve(strict=True),server.server_port)
        finally:
            server.shutdown()
    print("PASS fresh and existing demo, eval isolation, catalog, 24h and confirmed caller issuance")
