# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Reject machine-wide storage path literals in shipped router and agent code."""
from pathlib import Path
import re
import subprocess
import sys

ROOT = Path(__file__).resolve().parents[2]
SYSTEM_ROOT = r"(?:etc|var|run|tmp|home|root|srv|mnt|media|opt|private|Users|Library|usr|Volumes)"
LITERAL = re.compile(r"""["'`](?:/""" + SYSTEM_ROOT + r"""(?=[/'"`])|~/|[A-Za-z]:\\)[^"'\n`]*""")
# The doctor migration diagnostic only probes an old installation. It must
# never become the default used to create the store.
LEGACY = "/var/lib/metrum-ai-router/tls"


def violations(paths):
    for path in paths:
        if path.suffix not in {".go", ".js", ".mjs", ".cjs", ".ts", ".tsx", ".py", ".sh"}:
            continue
        if path.stem.endswith(("_test", ".test", ".spec")) or {"testdata", "tests", "e2e", "node_modules"} & set(path.parts):
            continue
        for n, line in enumerate((ROOT/path).read_text().splitlines(), 1):
            if line.lstrip().startswith(("//", "#", "*")):
                continue
            for match in LITERAL.finditer(line):
                if path.as_posix() in {
                    "services/learned-routing-policy/lrp/judge/sandbox.py",
                    "services/learned-routing-policy/lrp/judge/worker.py",
                } and match.group()[1:] in {"/usr/bin", "/usr/bin/python3"}:
                    continue  # Executables in the sandbox image.
                if ("doctor" in path.stem and path.parts[:2] == ("cmd", "metrum-ai-routerctl")
                        and match.group()[1:] == LEGACY):
                    continue
                yield f"{path}:{n}: machine-wide filesystem path"


if __name__ == "__main__":
    names = subprocess.check_output(["git", "ls-files", "-z", "--", "cmd", "internal", "pkg", "agent", "services"], cwd=ROOT)
    failures = list(violations(Path(name.decode()) for name in names.split(b"\0") if name))
    for failure in failures:
        print(failure, file=sys.stderr)
    sys.exit(bool(failures))
