# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Signal the actual router after receiving its first text delta. Uses a local provider."""
import base64
import http.cookiejar
import importlib.util
import json
import os
from pathlib import Path
import signal
import socket
import subprocess
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.request import Request, HTTPCookieProcessor, build_opener
from urllib.error import URLError

spec = importlib.util.spec_from_file_location("preview", Path(__file__).resolve().parents[1] / "preview.py")
preview = importlib.util.module_from_spec(spec)
spec.loader.exec_module(preview)


def check(binary, complete, password, password_hash):
    resume = threading.Event()

    class Model(BaseHTTPRequestHandler):
        def log_message(self, *_):
            pass

        def do_POST(self):
            self.rfile.read(int(self.headers["Content-Length"]))
            self.send_response(200)
            self.send_header("Content-Type", "text/event-stream")
            self.end_headers()
            for text, finish in [("First part", None), (" and last.", "stop")]:
                record = {"id": "signal-test", "model": "gpt-6-luna", "choices": [
                    {"index": 0, "delta": {"role": "assistant", "content": text}, "finish_reason": finish}]}
                try:
                    self.wfile.write(b"data: " + json.dumps(record).encode() + b"\n\n")
                    self.wfile.flush()
                except OSError:
                    return
                if finish is None:
                    resume.wait(20)
            try:
                self.wfile.write(b"data: [DONE]\n\n")
            except OSError:
                pass

    with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(("127.0.0.1", 0), Model) as provider:
        work = Path(tmp)
        threading.Thread(target=provider.serve_forever, daemon=True).start()
        config, _ = preview.configure(work, provider.server_port)
        config.write_text(config.read_text().replace("      provider: openai", f"      provider: openai\n      base_url: http://127.0.0.1:{provider.server_port}/v1\n      shutdown_grace: 11s"))
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            addr = "127.0.0.1:" + str(s.getsockname()[1])
        env = dict(os.environ, OPENAI_API_KEY="local-test-only", DATA_DIR=tmp, ROUTER_ADMIN_PASSWORD_HASH=password_hash)
        proc = subprocess.Popen([binary, "-config", config, "-listen", addr], cwd=tmp, env=env)
        try:
            url = "http://" + addr
            headers = {"Authorization": "Basic " + base64.b64encode(("admin:" + password).encode()).decode()}
            client = build_opener(HTTPCookieProcessor(http.cookiejar.CookieJar()))
            deadline = time.monotonic() + 15
            while True:
                try:
                    with client.open(Request(url+"/admin/api/assistant/csrf", headers=headers)) as response:
                        token = json.load(response)["csrf_token"]
                    break
                except URLError:
                    if proc.poll() is not None or time.monotonic() > deadline:
                        raise
                    time.sleep(.1)
            headers.update({"Origin": url, "X-CSRF-Token": token, "Content-Type": "application/json"})
            body = {"runId":"signal-test","threadId":"thread","messages":[{"role":"user","content":"Test streaming"}]}
            events = []
            with client.open(Request(url+"/admin/api/assistant/run", headers=headers, data=json.dumps(body).encode()), timeout=30) as stream:
                for line in stream:
                    if line.startswith(b"data: "):
                        event = json.loads(line[6:])
                        if event["type"] == "TEXT_MESSAGE_CONTENT" and not events.count("TEXT_MESSAGE_CONTENT"):
                            proc.send_signal(signal.SIGTERM)
                            if complete:
                                resume.set()
                        events.append(event["type"])
                        if event["type"] == "RUN_ERROR":
                            assert event["code"] == "router-restarting", event
            assert "TEXT_MESSAGE_CONTENT" in events and events[-1] == ("RUN_FINISHED" if complete else "RUN_ERROR"), events
            assert proc.wait(timeout=6) == 0
        finally:
            resume.set()
            if proc.poll() is None:
                proc.kill()
                proc.wait()
            provider.shutdown()


if __name__ == "__main__":
    binary = str(Path(os.environ["ROUTER_BIN"]).resolve(strict=True))
    for complete in (True, False):
        check(binary, complete, os.environ["ASSISTANT_TEST_PASSWORD"], os.environ["ROUTER_ADMIN_PASSWORD_HASH"])
        print("SIGTERM during text stream:", "RUN_FINISHED" if complete else "router-restarting", flush=True)
