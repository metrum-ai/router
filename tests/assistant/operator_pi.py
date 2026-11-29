# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Provision the operator-owned Pi installation and per-fixture provider configuration."""
import hashlib
import json
from pathlib import Path
import os
import shlex
import shutil
import subprocess


def install_pi(source, prefix):
    prefix.mkdir(mode=0o700)
    for name in ("package.json", "package-lock.json"):
        shutil.copyfile(source / name, prefix / name)
    subprocess.run(["npm", "ci", "--prefix", str(prefix), "--ignore-scripts", "--no-audit",
                    "--no-fund", "--prefer-offline"], check=True, stdout=subprocess.DEVNULL)
    installed = prefix / "node_modules/@earendil-works/pi-coding-agent"
    package = json.loads((installed / "package.json").read_text())
    locked = json.loads((prefix / "package-lock.json").read_text())["packages"]
    if package["version"] != locked["node_modules/@earendil-works/pi-coding-agent"]["version"]:
        raise ValueError("Installed Pi version differs from the lockfile")
    cli = (installed / package["bin"]["pi"]).resolve(strict=True)
    # The external child has a minimal environment. The npm bin shebang
    # uses env node, which cannot locate an operator-installed Node without PATH.
    node = Path(shutil.which("node")).resolve(strict=True)
    launcher = prefix / "pi"
    launcher.write_text(f'#!/bin/sh\nexec {shlex.quote(str(node))} {shlex.quote(str(cli))} "$@"\n')
    launcher.chmod(0o700)
    return launcher, {"version": package["version"],
                 "lock_sha256": hashlib.sha256((prefix / "package-lock.json").read_bytes()).hexdigest()}


def operator_env(directory, meter):
    agent = directory / "operator-agent"
    sessions = directory / "operator-sessions"
    agent.mkdir(mode=0o700)
    sessions.mkdir(mode=0o700)
    provider = {"baseUrl": meter.base_url,
                "headers": {"X-Eval-Operator-Route": "operator-provider"}}
    with (agent / "models.json").open("x") as f:
        json.dump({"providers": {"openai": provider}}, f)
    # The upstream API key belongs only to the meter. Pi reads its private,
    # short-lived loopback credential using the normal operator auth store.
    with os.fdopen(os.open(agent / "auth.json", os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w") as f:
        json.dump({"openai": {"type": "api_key", "key": meter.token}}, f)
    return {"PI_CODING_AGENT_DIR": str(agent), "PI_CODING_AGENT_SESSION_DIR": str(sessions)}
