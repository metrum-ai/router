# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

"""Exercise quota migration and rollback using binaries extracted from release archives."""

import argparse
import json
import secrets
import subprocess
import tempfile
import time
from pathlib import Path

from local_launch_path_smoke import free_port, request, token_hash, token_identity


def serve(binary, config, port, tokens, state):
    state.mkdir()
    with subprocess.Popen([binary, "-config", config], cwd=state, stdout=subprocess.DEVNULL,
                          stderr=subprocess.DEVNULL) as process:
        try:
            origin = f"http://127.0.0.1:{port}"
            deadline = time.monotonic() + 20
            while time.monotonic() < deadline:
                if process.poll() is not None:
                    raise RuntimeError(f"{binary.name} exited before readiness")
                try:
                    if request(origin, "/readyz")[0] == 200:
                        break
                except OSError:
                    pass
                time.sleep(0.1)
            else:
                raise RuntimeError("router readiness timed out")
            for token in tokens:
                status, body, _ = request(origin, "/v1/models", token=token)
                if status != 200 or "demo" not in [m["id"] for m in json.loads(body)["data"]]:
                    raise RuntimeError("caller could not list the configured model group")
        finally:
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()


def certify(old, candidate, ctl, work, limits):
    port = free_port()
    ids = ["upgrade-writer", "upgrade-reader"]
    callers = []
    tokens = []
    for caller in ids:
        token_id, token = token_identity(secrets.token_hex(16))
        tokens.append(token)
        callers.append(dict(id=caller, user="local-user", project="local-project", environment="local",
                            status="active", token_id=token_id, token_hash=token_hash(token), allow=["demo"]))
    original = json.dumps({
        "server": {"listen": f"127.0.0.1:{port}", "default_model_group": "demo",
                   "identifiers": {"mode": "passthrough"},
                   "usage_db": {"enabled": True, "driver": "sqlite", "path": "usage.sqlite",
                                "migration_policy": "auto-safe"}},
        "providers": {"local": {"base_url": "http://127.0.0.1:1/v1", "dialect": "openai"}},
        "models": {"demo": {"strategy": "static", "targets": [{"provider": "local", "model": "small"}]}},
        "callers": callers,
    }).encode()
    config = work / "config.yaml"
    config.write_bytes(original)
    serve(old, config, port, tokens, work / "before")
    rejected = subprocess.run([candidate, "-config", config], cwd=work, capture_output=True,
                              text=True, timeout=15)
    diagnostic = rejected.stderr + rejected.stdout
    if rejected.returncode <= 0 or any(s not in diagnostic for s in [*ids, "--quota-defaults"]):
        raise RuntimeError("missing-quota rejection must identify both callers and the migration")
    migrate = [ctl, "config", "migrate", "--quota-defaults", "--config", config, *limits]
    for mode in ("--dry-run", "--write"):
        result = subprocess.run([*migrate, mode], cwd=work, capture_output=True, timeout=20)
        if result.returncode:
            raise RuntimeError(f"quota migration {mode} failed")
        if mode == "--dry-run" and config.read_bytes() != original:
            raise RuntimeError("dry run modified the config")
    migrated = config.read_bytes()
    if migrated == original or b"quota_defaults" not in migrated:
        raise RuntimeError("migration did not write quota defaults")
    for binary, label in [(candidate, "upgraded"), (old, "rollback")]:
        serve(binary, config, port, tokens, work / label)
        if config.read_bytes() != migrated:
            raise RuntimeError(f"{label} changed the migrated file")


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("old_router", "candidate_router", "candidate_ctl"):
        parser.add_argument(name, type=Path)
    parser.add_argument("limits", nargs=argparse.REMAINDER)
    args = parser.parse_args()
    with tempfile.TemporaryDirectory(prefix="quota-upgrade-") as raw:
        certify(args.old_router.resolve(), args.candidate_router.resolve(), args.candidate_ctl.resolve(),
                Path(raw), args.limits)
