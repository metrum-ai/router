# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Run a local SQLite router with disposable credentials and a loopback upstream."""

import argparse
import contextlib
import http.server
import json
import os
from pathlib import Path
import secrets
import signal
import socket
import subprocess
import tempfile
import threading
import time


class MockProvider(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        payload = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))
        body = json.dumps({"id": "chat-local", "object": "chat.completion", "model": "local",
                           "choices": [{"index": 0, "message": {"role": "assistant", "content": "ok"},
                                        "finish_reason": "stop"}],
                           "usage": {"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2}}).encode()
        if payload.get("tools"):
            result = json.loads(body)
            name = payload["tools"][0]["function"]["name"]
            result["choices"][0] = {"index": 0, "finish_reason": "tool_calls", "message": {"role": "assistant",
                "tool_calls": [{"id": "call-local", "type": "function", "function": {"name": name, "arguments": "{}"}}]}}
            body = json.dumps(result).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *_):
        pass


def port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def migrate(bindir, root, env, scope, db):
    migrator = str(bindir / "metrum-ai-router-migrate")
    for attempt in range(40):
        action = "apply" if attempt % 2 == 0 else "maintenance"
        args = ["--scope", scope, "--db", db, "--action", action, "--runner", "admin-test"]
        if action == "maintenance":
            args.extend(["--backup-evidence-ref", "disposable-fixture"])
        result = subprocess.run([migrator, *args], cwd=root, env=env, capture_output=True)
        if action == "apply" and result.returncode == 0:
            break
        if result.returncode and b"requires explicit maintenance runner" not in result.stderr and b"requires its declared runner mode" not in result.stderr:
            raise RuntimeError("config database migration failed")
    else:
        raise RuntimeError("config database migration did not converge")


@contextlib.contextmanager
def instance(bindir, full=False):
    with tempfile.TemporaryDirectory(prefix="router-admin-") as directory, \
            http.server.ThreadingHTTPServer(("127.0.0.1", 0), MockProvider) as mock:
        root = Path(directory)
        env = {"PATH": os.environ["PATH"], "HOME": directory, "XDG_STATE_HOME": directory,
               "XDG_CONFIG_HOME": directory, "XDG_DATA_HOME": directory}
        cli = str(bindir / "metrum-ai-routerctl")
        def run(binary, *args):
            result = subprocess.run([binary, *args], cwd=root, env=env, capture_output=True)
            if result.returncode:
                raise RuntimeError(f"{Path(binary).name} {args[0]} failed (exit {result.returncode})")
            return result.stdout
        key = root / "operator.key"
        generated = run(cli, "adminkeys", "generate", "--key-id", "operator", "--token-out", key)
        env["ADMIN_TEST_VERIFIER"] = json.loads(generated)["token_hash"]
        if key.stat().st_mode & 0o777 != 0o600:
            raise RuntimeError("operator credential permissions must be 0600")
        serving, admin = port(), port()
        while admin == serving:
            admin = port()
        db = root / "config.sqlite"
        addr = lambda p: f"127.0.0.1:{p}"
        cfg = {
            "admin": {"enabled": True, "listen": addr(admin),
                      "tls": {"mode": "off"}},
            "server": {"listen": addr(serving), "default_model_group": "local",
                       "identifiers": {"mode": "passthrough"},
                       "logging": {"path": str(root / "requests.jsonl")},
                       "usage_db": {"enabled": True, "driver": "sqlite", "path": str(root / "usage.sqlite"),
                                    "migration_policy": "auto-safe"},
                       "admin_reports": {"enabled": True, "export_markdown": True, "security": {"enabled": True}},
                       "admin_auth": {"api_keys": [{"key_id": "operator", "subject": "adminkey:operator",
                                      "domain": "*", "key_hash_env": "ADMIN_TEST_VERIFIER",
                                      "permissions": ["config:read"]}],
                                      "authorization": {"enabled": True, "policy": [
                                          "p, adminkey:operator, *, *, .*", "g, adminkey:operator, security-admin, *"]}}},
            "users": [{"id": "tester", "name": "Tester", "type": "service_account", "status": "active"}],  # Router user type enum.  # nosemgrep: generic.secrets.security.detected-google-gcm-service-account.detected-google-gcm-service-account
            "projects": [{"id": "demo", "name": "Demo", "status": "active", "environments": [{"id": "dev", "status": "active"}, {"id": "canary", "status": "active"}]}],
            "project_memberships": [{"user_id": "tester", "project": "demo", "role": "developer", "status": "active"}],
            "state_path": str(root / "router-state.json"),
            "providers": {"mock": {"dialect": "openai-chat",
                          "base_url": f"http://127.0.0.1:{mock.server_port}/v1",
                          "models": {"local": {"model": "local"}}}},
            "models": {"local": {"strategy": "static", "targets": [{"provider": "mock", "model_ref": "local"}]}}}
        env["ADMIN_TEST_BROWSER_HASH"] = "$2a$10$" + "".join(secrets.choice("./ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789") for _ in range(53))
        cfg["server"]["admin_auth"]["basic"] = {"enabled": True, "users": [{"username": "reader", "password_hash_env": "ADMIN_TEST_BROWSER_HASH", "domain": "default", "permissions": ["config:read"]}]}
        cfg["server"]["admin_api"] = {"rate_limit": {"read_rps": 1000, "read_burst": 1000, "write_rps": 1000, "write_burst": 1000}}
        reader = run(cli, "adminkeys", "generate", "--key-id", "reader", "--token-out", root / "reader.key")
        env["ADMIN_TEST_READER"] = json.loads(reader)["token_hash"]
        cfg["server"]["admin_auth"]["api_keys"].append({"key_id": "reader", "key_hash_env": "ADMIN_TEST_READER",
            "domain": "default", "permissions": ["config:read"]})
        cfg["server"]["admin_auth"]["authorization"]["policy"].append("p, adminkey:reader, *, admin:config, read")
        cfg["providers"]["mock"]["models"]["second"] = {"model": "second"}
        env["CONTENT_CAPTURE_LOCAL_KEY"] = secrets.token_hex(32)
        cfg["server"]["content_capture"] = {"enabled": True, "capture_request": True, "retention_days": 2,
            "encryption": {"enabled": True, "local_key_id": "fixture"}}
        cfg["server"]["tool_firewall"] = {"mode": "enforce", "approval_timeout_ms": 60000,
            "sequences": [{"first_tool": "lookup", "then_tool": "summarize", "within_turns": 3, "action": "hold"}]}
        cfg["models"]["local"]["targets"][0].update({"tool_support": {"openai_chat": ["tools", "tool_choice"]},
            "request_shape_support": {"supported_inbound_dialects": ["openai-chat"], "validation_status": "passed"}})
        if full:
            cfg["admin"]["tls"]["client_auth"] = "none"
            cfg["admin"]["authentication"] = {"api_keys": {"enabled": True}}
        cfg["server"]["quota_defaults"] = {"day": {"requests": 1000, "tokens": 4000000}, "month": {"requests": 31000, "tokens": 80000000}, "lifetime_tokens": 400000000, "soft_pct": 80, "key_soft_pct": 90}
        cfg["projects"].append({"id": "retiring", "name": "Retiring", "status": "active",
            "environments": [{"id": "dev", "status": "active"}, {"id": "prod", "status": "active"}]})
        cfg["project_memberships"].append({"user_id": "tester", "project": "retiring", "environment": "dev",
                                           "role": "developer", "status": "active"})
        cfg["providers"]["retiring"] = cfg["providers"]["mock"].copy()
        webhook = root/"webhook.key"
        webhook.touch(mode=0o600)
        webhook.write_text(secrets.token_hex(32))
        env["ADMIN_TEST_WEBHOOK"] = webhook.read_text()
        cfg["server"]["config_source"] = {"mode": "database", "driver": "sqlite", "runtime_scope": "prod",
                                          "path": str(db)}
        cfg["server"]["containment_webhook"] = {"enabled": True, "secret_env": "ADMIN_TEST_WEBHOOK"}
        cfg["server"]["admin_auth"]["authorization"]["policy"].append("p, role:containment, *, admin:containment, contain")
        config = root / "config.yaml"
        config.write_text(json.dumps(cfg))
        migrate(bindir, root, env, "router-config", db)
        common = ["--offline", "--db", db, "--scope", "prod", "--actor", "admin-test"]
        imported = run(cli, "config", "import", "--yaml", config, "--name", "seed", *common)
        run(cli, "config", "activate", "--set-id", json.loads(imported)["set_id"], *common)
        cfg["server"]["config_source"] = {"mode": "database", "driver": "sqlite", "runtime_scope": "prod",
                                          "path": str(db)}
        boot = root / "bootstrap.yaml"
        boot.write_text(json.dumps(cfg))
        threading.Thread(target=mock.serve_forever, daemon=True).start()
        router = subprocess.Popen([bindir / "metrum-ai-router", "--config", boot], env=env, cwd=root,
                                  stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        try:
            for _ in range(300):
                if router.poll() is not None:
                    raise RuntimeError("local router exited during startup")
                try:
                    with socket.create_connection(("127.0.0.1", admin), timeout=0.2):
                        break
                except OSError:
                    time.sleep(0.1)
            else:
                raise RuntimeError("local admin listener timed out")
            yield root, f"http://{addr(serving)}", f"http://{addr(admin)}", key, env, router
        finally:
            router.terminate()
            try:
                router.wait(10)
            except subprocess.TimeoutExpired:
                router.kill()
                router.wait()
            mock.shutdown()


if __name__ == "__main__":
    parser = argparse.ArgumentParser()
    parser.add_argument("--bindir", required=True, type=Path)
    parser.add_argument("--full", action="store_true")
    parser.add_argument("--stop", action="store_true")
    args = parser.parse_args()
    bindir = args.bindir.resolve()
    endpoint = bindir / "admin-stop.sock"
    with socket.socket(socket.AF_UNIX) as control:
        if args.stop:
            control.connect(str(endpoint))
        else:
            stop = threading.Event()
            for sig in (signal.SIGTERM, signal.SIGINT):
                signal.signal(sig, lambda *_: stop.set())
            control.bind(str(endpoint))
            try:
                endpoint.chmod(0o600)
                control.listen(1)
                control.settimeout(0.25)
                with instance(bindir, args.full) as (_, serving, admin, key, _, _):
                    print(serving, admin, key, sep="\n", flush=True)
                    while not stop.is_set():
                        try:
                            connection, _ = control.accept()
                        except TimeoutError:
                            continue
                        connection.close()
                        break
            finally:
                endpoint.unlink(missing_ok=True)
