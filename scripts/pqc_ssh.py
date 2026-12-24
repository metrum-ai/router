# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Shared SSH and SCP policy: hybrid post-quantum key exchange only.

Every script that opens an SSH connection takes its options from `options()` and
calls `require_openssh()` before the first connection. There is no classical
fallback: a peer without `mlkem768x25519-sha256` is refused.
"""
from __future__ import annotations

import re
import subprocess

KEX_ALGORITHM = "mlkem768x25519-sha256"
MIN_OPENSSH = (9, 9)
_VERSION = re.compile(r"OpenSSH_(?:for_Windows_)?(\d+)\.(\d+)")


class SSHPolicyError(RuntimeError):
    """The local SSH client cannot meet the key exchange policy."""


def parse_version(banner):
    match = _VERSION.search(banner or "")
    return (int(match.group(1)), int(match.group(2))) if match else None


def require_openssh(env=None, run=subprocess.run):
    """Return the client version, or raise SSHPolicyError when it is too old.

    Pass the same `env` as the later connection, so both resolve the same `ssh`.
    """
    need = f"OpenSSH {MIN_OPENSSH[0]}.{MIN_OPENSSH[1]} or later is required for {KEX_ALGORITHM}"
    try:
        result = run(["ssh", "-V"], env=env, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                     stderr=subprocess.STDOUT, timeout=10)
    except (OSError, subprocess.TimeoutExpired) as error:
        raise SSHPolicyError(f"{need}; could not run `ssh -V` ({type(error).__name__})") from error
    banner = (result.stdout or b"").decode("utf-8", "replace").strip()
    version = parse_version(banner)
    if version is None:
        raise SSHPolicyError(f"{need}; unrecognized `ssh -V` output: {banner[:200]!r}")
    if version < MIN_OPENSSH:
        raise SSHPolicyError(f"{need}; found {banner[:200]}. Upgrade the SSH client on this machine.")
    return version


def options(known_hosts, identity=None, connect_timeout=10, trust_first_use=False):
    """Return `ssh`/`scp` arguments that enforce the policy.

    `trust_first_use` is only for a host created moments ago whose key cannot be
    known yet. All other callers must supply a pinned `known_hosts` file.
    """
    args = ["-i", str(identity), "-o", "IdentitiesOnly=yes"] if identity else []
    values = [
        f"KexAlgorithms={KEX_ALGORITHM}",
        # A multiplexed master from the user's ssh_config may have been
        # negotiated with a classical key exchange.
        "ControlPath=none",
        "BatchMode=yes",
        f"StrictHostKeyChecking={'accept-new' if trust_first_use else 'yes'}",
        f'UserKnownHostsFile="{known_hosts}"',
        # Only the supplied file may vouch for the host.
        "GlobalKnownHostsFile=/dev/null",
        f"ConnectTimeout={connect_timeout}",
    ]
    for value in values:
        args += ["-o", value]
    return args
