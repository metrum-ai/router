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
import secrets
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
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.error import HTTPError, URLError
from urllib.request import HTTPSHandler, Request, build_opener

def identity(name):
    account = pwd.getpwnam(name)
    if account.pw_uid == 0:
        raise ValueError("fixture accounts must be unprivileged")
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
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        port = sock.getsockname()[1]
    token_id = "rtr_isolation_" + user.replace("-", "")
    token = token_id + "_" + secrets.token_hex(32)
    salt = secrets.token_bytes(32)
    digest = hashlib.pbkdf2_hmac("sha3_512", token.encode(), salt, 20000)
    def encode(value):
        return base64.urlsafe_b64encode(value).decode().rstrip("=")
    def instance_path(name):
        return str(base / name) if absolute_files else name
    config = base / "router.json"
    config.write_text(json.dumps({
        "admin": {"enabled": True, "unix_socket": {"path": instance_path("admin.sock"), "mode": "0600"}},
        "server": {
            "listen": f"127.0.0.1:{port}", "default_model_group": "chat",
            "identifiers": {"mode": "passthrough"}, "quota_defaults": {"day": {"requests": 100, "tokens": 100000}},
            "cache": {"enabled": False}, "logging": {"path": instance_path("requests.jsonl")},
            "usage_db": {"enabled": True, "driver": "sqlite", "path": instance_path("usage.sqlite"), "migration_policy": "auto-safe"},
            "tls": {"mode": "router", "certificate_source": "acme", "acme": {
                "cache_dir": instance_path("tls"), "domains": ["localhost.test"], "accept_tos": True,
                "directory_url": "https://127.0.0.1:1/directory", "renewal": {"use_ari": False},
                "dns": {"provider": "cloudflare", "credentials": {"api_token_env": "FIXTURE_DNS_TOKEN"}}
            }}
        },
        "state_path": instance_path("state.json"),
        "providers": {"mock": {"dialect": "openai-chat", "api_key": "${MOCK_PROVIDER_KEY}",
                               "api_key_env": "MOCK_PROVIDER_KEY",
                               "base_url": f"http://127.0.0.1:{model.server_port}/v1"}},
        "models": {"chat": {"strategy": "static", "targets": [{"provider": "mock", "model": "fixture-model"}]}},
        "callers": [{"id": user, "token_id": token_id, "allow": ["chat"],
                     "token_hash": f"pbkdf2-sha3-512:i=20000:{encode(salt)}:{encode(digest)}"}]
    }))
    for path in [base, *base.rglob("*")]:
        os.chown(path, cred["user"], cred["group"])
        path.chmod(0o700 if path.is_dir() else 0o600)
    # Both processes share a read-only working directory and receive no DATA_DIR.
    proc = subprocess.Popen([binary, "-config", config], cwd=parent, **cred, start_new_session=True,
                            env=dict(PATH=os.defpath, MOCK_PROVIDER_KEY=model.fixture_key, FIXTURE_DNS_TOKEN="fixture"))
    stack.callback(stop, proc)
    stack.callback(model.release.set)
    origin = f"https://127.0.0.1:{port}"
    client = build_opener(HTTPSHandler(context=context))
    deadline = time.monotonic() + 90
    while time.monotonic() < deadline and proc.poll() is None:
        try:
            with client.open(origin + "/readyz", timeout=3) as response:
                if response.status == 200:
                    break
        except URLError:
            time.sleep(.25)
    else:
        raise AssertionError(f"router readiness timed out or process exited ({proc.poll()})")

    def run():
        body = {"model": "chat", "max_tokens": 8, "messages": [{"role": "user", "content": "Say complete."}]}
        request = Request(origin + "/v1/chat/completions", data=json.dumps(body).encode(),
                          headers={"Content-Type": "application/json", "Authorization": "Bearer " + token})
        try:
            with client.open(request, timeout=100) as response:
                assert json.load(response)["choices"][0]["message"]["content"] == "Complete."
        except HTTPError as exc:
            raise AssertionError(f"inference returned HTTP {exc.code}: {exc.read(512)!r}") from exc
    return base, proc, model, run


def private_resources(base):
    cache, = (base / "tls" / "certs").glob("*.json")
    files = [base / "router.json", base / "usage.sqlite", cache]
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
    if mode not in ("absolute", "relative"):
        raise ValueError("fixture mode must be absolute or relative")
    if os.geteuid() != 0 or identity(left)["user"] == identity(right)["user"]:
        raise ValueError("the fixture requires root and two distinct unprivileged accounts")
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
                for instance, job in zip((a, b), jobs):
                    deadline = time.monotonic() + 40
                    while not instance[2].entered.wait(.1):
                        if job.done():
                            job.result()
                        if time.monotonic() >= deadline:
                            raise AssertionError("Router did not reach its configured upstream")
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
    print("Two distinct OS users served concurrent TLS inference requests in isolated instances.")


if __name__ == "__main__":
    main(*sys.argv[1:])
