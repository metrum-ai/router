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
import shlex
import signal
import socket
import ssl
import sqlite3
import stat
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
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.send_header("Connection", "close")
        self.end_headers()
        for delta, finish in [({"role":"assistant","content":"Complete."}, None), ({}, "stop")]:
            chunk = dict(id="fixture", object="chat.completion.chunk", model="fixture-model",
                         created=1, choices=[dict(index=0, delta=delta, finish_reason=finish)])
            self.wfile.write(b"data: " + json.dumps(chunk).encode() + b"\n\n")
        self.wfile.write(b"data: [DONE]\n\n")


def stop(proc):
    if proc.poll() is None:
        proc.terminate()
        try:
            proc.wait(timeout=35)
        except subprocess.TimeoutExpired:
            os.killpg(proc.pid, signal.SIGKILL)
            proc.wait()
            raise


def start(stack, parent, binary, pi, user, absolute_files=False):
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
    agent_dir, session_dir = base/"operator-agent", base/"operator-sessions"
    agent_dir.mkdir()
    session_dir.mkdir()
    (agent_dir/"models.json").write_text(json.dumps({"providers": {"fixture": {
        "api": "openai-completions", "baseUrl": f"http://127.0.0.1:{model.server_port}/v1",
        "apiKey": model.fixture_key, "models": [{"id": "fixture-model", "name": "Fixture model",
        "contextWindow": 128000, "maxTokens": 2048, "input": ["text"]}]
    }}}))
    backend = {"mode": "external_process", "external_process": {
        "executable": str(pi), "agent_dir": str(agent_dir), "session_dir": str(session_dir)
    }}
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
    template = config.read_text()
    embedded = "      backend: {mode: embedded}"
    assert template.splitlines().count(embedded) == 1, "expected one embedded assistant backend in preview fixture"
    config.write_text(template.replace("server:\n", "server:\n"+tls, 1)
                      .replace("127.0.0.1:8080", f"127.0.0.1:{port}")
                      .replace(embedded, "      backend: " + json.dumps(backend))
                      .replace("      provider: openai", "      provider: fixture")
                      .replace("      model: gpt-6-luna", "      model: fixture-model")
                      .replace("      api_key_env: OPENAI_API_KEY\n", ""))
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
                            env=dict(PATH=os.defpath, FIXTURE_DNS_TOKEN="fixture",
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
            runtime = json.loads(api("info"))["runtime"]
        except HTTPError:
            raise
        except URLError:
            time.sleep(.25)
            continue
        assert runtime["mode"] == "external-rpc", runtime
        if runtime["state"] == "ready":
            break
        assert runtime["state"] == "starting", runtime
        time.sleep(.25)
    else:
        raise AssertionError(f"external Pi discovery timed out or router exited ({proc.poll()})")

    def run():
        csrf = json.loads(api("csrf"))["csrf_token"]
        body = dict(threadId="fixture", runId="fixture", messages=[{"role":"user","content":"Say complete."}])
        data = api("run", body, csrf)
        events = [json.loads(line[5:]) for line in data.splitlines() if line.startswith(b"data:")]
        assert events[-1]["type"] == "RUN_FINISHED", "assistant did not finish"
    return base, proc, model, run


def private_resources(base, node):
    def first(pattern):
        return next(base.rglob(pattern))
    rpc = first("rpc.sock")
    session, = (base/"operator-sessions").glob("router-rpc-*/turn.jsonl")
    paths = [base/"preview.yaml", base/"usage.sqlite", session, base/"operator-agent/models.json",
             rpc.parent/"router-extension.mjs", next((base/"tls/certs").glob("*.json"))]
    assert (base/"tls/account").is_dir()
    with sqlite3.connect((base/"usage.sqlite").as_uri()+"?mode=ro", uri=True) as db:
        assert db.execute("SELECT count(*) FROM sqlite_schema WHERE type='table'").fetchone()[0] > 0
    assert stat.S_ISSOCK(rpc.stat().st_mode)
    assert stat.S_IMODE(rpc.parent.stat().st_mode) == 0o700
    assert all(path.is_file() for path in paths)
    run_dirs = [rpc.parent/name for name in ("home", "work", "tmp")]
    run_dirs.extend([base/"operator-agent", base/"operator-sessions", session.parent])
    for path in run_dirs:
        assert path.is_dir() and stat.S_IMODE(path.stat().st_mode) == 0o700
        assert path.stat().st_uid == base.stat().st_uid
    # Validate the live executable and private cwd/HOME, even when the runner
    # also has system Node on PATH. Ignore unrelated processes exiting mid-scan.
    for process in Path("/proc").glob("[0-9]*"):
        try:
            if process.stat().st_uid != base.stat().st_uid or not (process/"exe").samefile(node):
                continue
            if not (process/"cwd").samefile(rpc.parent/"work"):
                continue
            environment = (process/"environ").read_bytes().split(b"\0")
            assert os.fsencode("HOME="+str(rpc.parent/"home")) in environment
            assert os.fsencode("PI_CODING_AGENT_DIR="+str(base/"operator-agent")) in environment
            assert os.fsencode("PI_CODING_AGENT_SESSION_DIR="+str(session.parent)) in environment
            break
        except (FileNotFoundError, PermissionError, ProcessLookupError):
            continue
    else:
        raise AssertionError("no live system Node / operator Pi process in the private working directory")
    return paths + run_dirs, rpc


def check_denied(user, files, rpc):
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
""", rpc, *files], **identity(user), check=True)


def main(binary, left, right, node, cli, mode="relative"):
    node, cli = Path(node).resolve(strict=True), Path(cli).resolve(strict=True)
    assert mode in ("absolute", "relative")
    assert os.geteuid() == 0 and identity(left)["user"] != identity(right)["user"]
    with tempfile.TemporaryDirectory(prefix="mi-") as temporary, ExitStack() as stack:
        parent = Path(temporary)
        parent.chmod(0o755)
        executable = parent/"router"
        shutil.copyfile(binary, executable)
        executable.chmod(0o755)
        # The router scrubs PATH. Select the operator's system Node explicitly.
        pi = parent/"pi"
        pi.write_text("#!/bin/sh\nexec " + shlex.join([str(node), str(cli)]) + ' "$@"\n')
        pi.chmod(0o755)
        a, b = (start(stack, parent, executable, pi, user, mode == "absolute") for user in (left, right))
        with concurrent.futures.ThreadPoolExecutor(2) as pool:
            jobs = [pool.submit(instance[3]) for instance in (a,b)]
            try:
                for instance in (a,b):
                    assert instance[2].entered.wait(40), "Pi did not reach the local model"
                for owner, peer in [(a,right),(b,left)]:
                    files, rpc = private_resources(owner[0], node)
                    assert all(p.stat().st_uid == owner[0].stat().st_uid for p in [*files,rpc])
                    check_denied(peer, files, rpc)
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
    print("Two distinct OS users served concurrent TLS and external operator Pi requests in isolated instances.")


if __name__ == "__main__":
    main(*sys.argv[1:])
