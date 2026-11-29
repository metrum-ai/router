# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Exercise a release binary under two real Linux accounts. Run as root in CI."""
import base64
import concurrent.futures
import hashlib
import json
import os
from pathlib import Path
import pwd
import shutil
import signal
import socket
import ssl
import subprocess
import sys
import tempfile
import threading
import time
from contextlib import ExitStack
from datetime import datetime, timedelta, timezone
from http.cookiejar import CookieJar
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.error import HTTPError, URLError
from urllib.request import HTTPCookieProcessor, HTTPSHandler, Request, build_opener

ROOT = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(ROOT / "examples/admin-assistant"))
from preview import configure
sys.path.insert(0, str(ROOT / "tests/assistant"))
from run import TEST_HASH, TEST_PASSWORD


def identity(name):
    account = pwd.getpwnam(name)
    assert account.pw_uid != 0
    return dict(user=account.pw_uid, group=account.pw_gid, extra_groups=[])


def seed_cache(base):
    cache = base / "tls/certs"
    cache.mkdir(parents=True)
    domain = "localhost.test"
    cert, key = base / "cert.pem", base / "key.pem"
    subprocess.run(["openssl", "req", "-new", "-x509", "-newkey", "ec", "-pkeyopt",
                    "ec_paramgen_curve:P-256", "-nodes", "-subj", "/CN=" + domain,
                    "-addext", "subjectAltName=DNS:" + domain + ",IP:127.0.0.1",
                    "-days", "90", "-keyout", key, "-out", cert], check=True, stderr=subprocess.DEVNULL)
    now = datetime.now(timezone.utc)
    record = dict(domains=[domain], certificate_pem=base64.b64encode(cert.read_bytes()).decode(),
                  private_key_pem=base64.b64encode(key.read_bytes()).decode(), issuer="fixture",
                  not_before=now.isoformat(), not_after=(now+timedelta(days=90)).isoformat(),
                  issued_at=now.isoformat(), key_type="ecdsa_p256")
    key.unlink()
    record_path = cache / (hashlib.sha256(domain.encode()).hexdigest()[:16] + ".json")
    record_path.write_text(json.dumps(record))
    return ssl.create_default_context(cafile=str(cert))


class HeldModel(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        if (self.path != "/v1/chat/completions" or body.get("model") != "fixture-model"
                or self.headers.get("Authorization") != "Bearer " + self.server.fixture_key):
            self.send_error(403)
            return
        self.server.entered.set()
        if not self.server.release.wait(90):
            self.send_error(504)
            return
        response = json.dumps({"choices": [{"message": {"role": "assistant", "content": "Complete."}}],
                               "usage": {"completion_tokens": 2, "total_tokens": 12}}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(response)))
        self.end_headers()
        self.wfile.write(response)


def stop(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=35)
        except subprocess.TimeoutExpired:
            os.killpg(proc.pid, signal.SIGKILL)
            proc.wait()
            raise


def start(stack, parent, binary, user, absolute_files=False):
    base = parent / user
    base.mkdir(mode=0o700)
    cred = identity(user)
    context = seed_cache(base)
    model = ThreadingHTTPServer(("127.0.0.1", 0), HeldModel)
    model.fixture_key = "fixture-" + user
    model.entered, model.release = threading.Event(), threading.Event()
    threading.Thread(target=model.serve_forever, daemon=True).start()
    stack.callback(model.server_close)
    stack.callback(model.shutdown)
    config, _ = configure(base, model.server_port)
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    tls = """  tls:
    mode: router
    certificate_source: acme
    acme:
      domains: [localhost.test]
      accept_tos: true
      directory_url: https://127.0.0.1:1/directory
      renewal: {use_ari: false}
      dns: {provider: cloudflare, credentials: {api_token_env: FIXTURE_DNS_TOKEN}}
"""
    config.write_text(config.read_text().replace("server:\n", "server:\n"+tls, 1)
                      .replace("127.0.0.1:8080", f"127.0.0.1:{port}")
                      .replace("      provider: openai", f"      provider: openai\n      base_url: http://127.0.0.1:{model.server_port}/v1")
                      .replace("      model: gpt-6-luna", "      model: fixture-model")
                      .replace("admin:\n  enabled: false", 'admin:\n  enabled: true\n  unix_socket: {path: admin.sock, mode: "0600"}'))
    if absolute_files:
        config_text = config.read_text()
        for name in ("state.json", "requests.jsonl", "usage.sqlite"):
            config_text = config_text.replace(name, str(base/name))
        config.write_text(config_text)
    for path in [base, *base.rglob("*")]:
        os.chown(path, cred["user"], cred["group"])
        path.chmod(0o700 if path.is_dir() else 0o600)
    # Both processes share a read-only working directory and receive no DATA_DIR.
    proc = subprocess.Popen([binary, "-config", config], cwd=parent, **cred, start_new_session=True,
                            env=dict(PATH=os.defpath, OPENAI_API_KEY=model.fixture_key, FIXTURE_DNS_TOKEN="fixture",
                                     ROUTER_ADMIN_PASSWORD_HASH=TEST_HASH))
    stack.callback(stop, proc)
    stack.callback(model.release.set)
    origin = f"https://127.0.0.1:{port}"
    auth = base64.b64encode(("admin:"+TEST_PASSWORD).encode()).decode()

    client = build_opener(HTTPSHandler(context=context), HTTPCookieProcessor(CookieJar()))

    def api(path, body=None, csrf=""):
        req = Request(origin + "/admin/api/assistant/" + path,
                      data=None if body is None else json.dumps(body).encode(),
                      headers={"Authorization":"Basic "+auth, "Origin":origin,
                               "Content-Type":"application/json", "X-CSRF-Token":csrf})
        with client.open(req, timeout=100) as res:
            return res.read()

    deadline = time.monotonic() + 90
    while time.monotonic() < deadline and proc.poll() is None:
        try:
            info = json.loads(api("info"))
        except HTTPError:
            raise
        except URLError:
            time.sleep(.25)
            continue
        assert "default" in info["agents"]
        break
    else:
        raise AssertionError(f"embedded discovery timed out or router exited ({proc.poll()})")

    def run():
        csrf = json.loads(api("csrf"))["csrf_token"]
        body = dict(threadId="fixture", runId="fixture", messages=[{"role":"user","content":"Say complete."}])
        data = api("run", body, csrf)
        events = [json.loads(line[5:]) for line in data.splitlines() if line.startswith(b"data:")]
        assert events[-1]["type"] == "RUN_FINISHED", "assistant did not finish"
    return base, proc, model, run


def private_resources(base):
    cache, = (base / "tls" / "certs").glob("*.json")
    files = [base / "preview.yaml", base / "usage.sqlite", cache]
    assert all(path.is_file() for path in files)
    listener = base / "admin.sock"
    assert listener.is_socket()
    return files, listener


def check_denied(user, files, listener):
    subprocess.run([sys.executable, "-c", """
import os, socket, sys
for path in sys.argv[2:]:
    for mode in (os.O_RDONLY, os.O_WRONLY):
        try: fd = os.open(path, mode)
        except PermissionError: continue
        os.close(fd)
        raise AssertionError("foreign file accessible")
for directory in {os.path.dirname(p) for p in sys.argv[1:]}:
    try: fd = os.open(os.path.join(directory, "peer-probe"), os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
    except PermissionError: continue
    os.close(fd)
    raise AssertionError("foreign directory writable")
with socket.socket(socket.AF_UNIX) as sock:
    try: sock.connect(sys.argv[1])
    except PermissionError: pass
    else: raise AssertionError("foreign socket accessible")
""", listener, *files], **identity(user), check=True)


def main(binary, left, right, mode="relative"):
    assert mode in ("absolute", "relative")
    assert os.geteuid() == 0 and identity(left)["user"] != identity(right)["user"]
    with tempfile.TemporaryDirectory(prefix="mi-") as temporary, ExitStack() as stack:
        parent = Path(temporary)
        parent.chmod(0o755)
        executable = parent/"router"
        shutil.copyfile(binary, executable)
        executable.chmod(0o755)
        a, b = (start(stack, parent, executable, user, mode == "absolute") for user in (left, right))
        with concurrent.futures.ThreadPoolExecutor(2) as pool:
            jobs = [pool.submit(instance[3]) for instance in (a,b)]
            try:
                for instance in (a,b):
                    assert instance[2].entered.wait(40), "Embedded agent did not reach the local model"
                for owner, peer in [(a,right),(b,left)]:
                    files, listener = private_resources(owner[0])
                    assert all(p.stat().st_uid == owner[0].stat().st_uid for p in [*files, listener])
                    check_denied(peer, files, listener)
                a[2].release.set()
                jobs[0].result(timeout=20)
                stop(a[1])
                assert b[1].poll() is None
                b[2].release.set()
                jobs[1].result(timeout=20)
                b[3]()
            finally:
                for instance in (a,b):
                    instance[2].release.set()
    print("Two distinct OS users served concurrent TLS and embedded assistant requests in isolated instances.")


if __name__ == "__main__":
    main(*sys.argv[1:])
