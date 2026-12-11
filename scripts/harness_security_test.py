#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

"""Static security regression checks for live E2E harness scripts."""

from __future__ import annotations

import re
from pathlib import Path


ROOT = Path(__file__).resolve().parents[1]


def require(condition: bool, message: str) -> None:
    if not condition:
        raise AssertionError(message)


def main() -> int:
    live_c = (ROOT / "scripts/live_cli_c_e2e.sh").read_text(encoding="utf-8")
    admin_e2e = (ROOT / "e2e/admin-api/run_e2e.py").read_text(encoding="utf-8")

    require("docker run" in live_c, "C candidate execution must go through docker run")
    require("--network none" in live_c, "C sandbox must disable networking")
    require("--read-only" in live_c, "C sandbox must use a read-only root filesystem")
    require("--pids-limit" in live_c and "--memory" in live_c and "--cpus" in live_c, "C sandbox must set resource limits")
    require(not re.search(r"\n\s*cc\s+-std=c11", live_c), "live C harness must not compile directly on host")
    require(not re.search(r'\n\s*if "\$bin_file"', live_c), "live C harness must not execute generated binary on host")

    require('urllib.request.Request(r1.admin_base + "/admin/v1/config/groups/agent-default/targets"' in admin_e2e,
            "malformed admin request must use the dedicated admin listener")
    print("harness security self-test passed")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
