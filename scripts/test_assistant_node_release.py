# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Run the release executable with an empty PATH and a loopback-only model."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import contextmanager
import base64
import json
import runpy
import socket
import subprocess
import sys
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from urllib.error import URLError
from urllib.request import ProxyHandler, Request, build_opener

ROOT = Path(__file__).resolve().parents[1]
FIXTURE = ROOT / "internal/router/testdata/assistant/openai-chart-tool.json"


class Model(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        finish = "stop"
        delta = {"role": "assistant", "content": "Chart ready."}
        if request["messages"][-1]["role"] != "tool":
            calls = json.loads(FIXTURE.read_text())["choices"][0]["message"]["tool_calls"]
            calls[0]["index"] = 0
            delta = {"role": "assistant", "tool_calls": calls}
            finish = "tool_calls"
        chunk = {"id": "fixture", "model": request["model"], "usage": {"completion_tokens": 5, "total_tokens": 50, "prompt_tokens": 45}, "choices": [
            {"index": 0, "delta": delta, "finish_reason": finish}]}
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        self.wfile.write(f"data: {json.dumps(chunk)}\n\ndata: [DONE]\n\n".encode())


@contextmanager
def running_router(binary, work, port, data_dir=None):
    work.mkdir(mode=0o700)
    config_dir = work / "config"
    config_dir.mkdir(mode=0o700)
    configure = runpy.run_path(str(ROOT / "examples/admin-assistant/preview.py"))["configure"]
    config, _ = configure(config_dir, port)
    if data_dir:
        config.write_text(config.read_text().replace("server:\n", f"server:\n  data_dir: {data_dir}\n", 1))
    config.write_text(config.read_text().replace("      provider: openai",
                      f"      base_url: http://127.0.0.1:{port}/v1\n      provider: openai"))
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        listen = f"127.0.0.1:{sock.getsockname()[1]}"
    empty = work / "empty"
    empty.mkdir()
    env = {"PATH": str(empty), "HOME": str(work),
           "OPENAI_API_KEY": "fixture",
           "ROUTER_ADMIN_PASSWORD_HASH": "$2b$12$/dXf9mgbkGtoT/F9hhs41uE6EWwvk8Yymaa96nqsrRRfb7ran40ze"}
    proc = subprocess.Popen([binary, "-config", config, "-listen", listen], cwd=work, env=env)
    try:
        http = build_opener(ProxyHandler({}))
        api = f"http://{listen}/admin/api/assistant/"
        headers = {"Authorization": "Basic " + base64.b64encode(b"admin:fixture").decode(),
                   "Origin": f"https://{listen}", "X-Forwarded-Proto": "https"}
        deadline = time.monotonic() + 30
        while True:
            try:
                with http.open(Request(api + "csrf", headers=headers), timeout=5) as response:
                    headers["Cookie"] = response.headers["Set-Cookie"].split(";", 1)[0]
                    headers["X-CSRF-Token"] = json.load(response)["csrf_token"]
                break
            except URLError as error:
                if hasattr(error, "code") or proc.poll() is not None or time.monotonic() >= deadline:
                    raise
                time.sleep(0.1)
        def turn():
            body = {"threadId": "test", "runId": "run",
                    "messages": [{"role": "user", "content": "Chart requests by hour"}]}
            headers["Content-Type"] = "application/json"
            with http.open(Request(api + "agent/default/run", json.dumps(body).encode(), headers),
                           timeout=90) as response:
                stream = response.read().decode()
            for marker in ("TOOL_CALL_RESULT", "chart_metrics", "Chart ready.", "RUN_FINISHED"):
                if marker not in stream:
                    raise RuntimeError(f"Missing {marker} in assistant response: {stream}")
            agent = config_dir / (data_dir or "") / "agent"
            if not (agent / "runtime").is_dir() or (work / "agent").exists():
                raise RuntimeError("assistant runtime was not isolated under its config base")
        yield turn
    finally:
        proc.terminate()
        try:
            proc.wait(timeout=10)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()


if __name__ == "__main__":
    with tempfile.TemporaryDirectory() as tmp, HTTPServer(("127.0.0.1", 0), Model) as model:
        threading.Thread(target=model.serve_forever, daemon=True).start()
        try:
            binary = Path(sys.argv[1]).resolve(strict=True)
            with running_router(binary, Path(tmp) / "first", model.server_port) as first:
                with running_router(binary, Path(tmp) / "second", model.server_port, "private") as second:
                    with ThreadPoolExecutor(max_workers=2) as pool:
                        turns = [pool.submit(call) for call in (first, second)]
                        for turn in turns:
                            turn.result()
                first()
            print("Two isolated release routers completed concurrent tool turns; the survivor served another turn")
        finally:
            model.shutdown()
