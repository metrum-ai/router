# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Supervise a local mock, router and synthetic traffic in one foreground service."""
import base64
import hashlib
import itertools
import json
import os
from pathlib import Path
import secrets
import signal
import subprocess
import threading
import time
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen


class Mock(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        count = len(body["messages"][-1]["content"].split())
        reply = dict(id="chatcmpl-demo", object="chat.completion", created=int(time.time()),
                     model=body["model"], choices=[dict(index=0, finish_reason="stop",
                     message=dict(role="assistant", content="Sample complete."))],
                     usage=dict(prompt_tokens=count, completion_tokens=2, total_tokens=count + 2))
        payload = json.dumps(reply).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


def encode(value):
    return base64.urlsafe_b64encode(value).decode().rstrip("=")


def configure(work, mock_port):
    config = Path(__file__).with_name("config.yaml").read_text().replace("MOCK_PORT", str(mock_port))
    config += "\ncallers:\n"
    tokens = []
    for name in ("writer", "analyst", "reviewer"):
        token_id = f"rtr_demo_{name}"
        token = token_id + "_" + secrets.token_urlsafe(32)
        salt = secrets.token_bytes(32)
        digest = hashlib.pbkdf2_hmac("sha3_512", token.encode(), salt, 20000)
        config += f"""  - id: {name}
    owner_user: demo-user
    project: demo
    environment: prod
    token_id: {token_id}
    token_hash: pbkdf2-sha3-512:i=20000:{encode(salt)}:{encode(digest)}
    allow: [summary, analysis]
    rate: {{rpm: 60, tpm: 100000, concurrent: 2}}
"""
        tokens.append(token)
    path = work / "preview.yaml"
    path.write_text(config)
    return path, tokens


def main():
    os.umask(0o077)
    binary = Path(os.environ["ROUTER_BIN"]).resolve(strict=True)
    work = Path(os.environ["DATA_DIR"]).resolve(strict=True)
    port = int(os.environ.get("PORT", 8080))
    url = f"http://127.0.0.1:{port}"
    stopping = threading.Event()
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, lambda *_: stopping.set())
    with HTTPServer(("127.0.0.1", 0), Mock) as mock:
        thread = threading.Thread(target=mock.serve_forever, daemon=True)
        thread.start()
        config, tokens = configure(work, mock.server_port)
        proc = subprocess.Popen([binary, "-config", config, "-listen", f"127.0.0.1:{port}"], cwd=work)
        try:
            deadline = time.monotonic() + 55
            for i in itertools.count():
                if stopping.is_set():
                    return
                if proc.poll() is not None or not thread.is_alive():
                    raise SystemExit("router or mock exited")
                size = (8, 24, 64)[i % 3]
                data = dict(model=("summary", "analysis")[i % 2],
                            messages=[dict(role="user", content="sample " * size)])
                request = Request(url + "/v1/chat/completions", data=json.dumps(data).encode(),
                                  headers={"Content-Type": "application/json",
                                           "Authorization": "Bearer " + tokens[i % 3]})
                try:
                    with urlopen(request, timeout=5) as response:
                        response.read()
                except HTTPError as error:
                    raise SystemExit(f"synthetic request returned HTTP {error.code}")
                except URLError:
                    if time.monotonic() >= deadline:
                        raise SystemExit("router unavailable")
                    stopping.wait(0.5)
                    continue
                deadline = 0
                stopping.wait(3)
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=70)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
            mock.shutdown()


if __name__ == "__main__":
    main()
