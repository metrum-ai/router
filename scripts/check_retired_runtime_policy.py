# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Reject obsolete deployment instructions and runtime enforcement surfaces."""

from pathlib import Path
import re
import subprocess
import sys

# Match product-specific vocabulary. Provider entitlements and copyright notices
# use different terms. The SQL migration and config rejection diagnostic must
# still be able to name retired fields.
TERMS = re.compile(
    r"\b(?:unlicensed|licensed (?:deployment|router|config)|runtime[- ]licen[cs](?:e|ing)|"
    r"signed licen[cs]e|licen[cs]e[- ](?:enforcement|checks?|gate|state|status|"
    r"renewal|expiry|grace|validation|signing|files?|paths?|sku|key|retention|volume|failures?|inputs?)|dev_no_license|"
    r"licen[cs]eSecretRef|licen[cs]e[.]json|license_compile_mode|metrum-ai-router-license)\b",
    re.IGNORECASE,
)
CONFIG = re.compile(r"\bserver[.]license\b|^\s*license\s*:(?:\s|$)")
# Match live ORM bindings and runtime flags without matching migration SQL that
# drops the legacy columns or tests which recreate the released layout.
BINDING = re.compile(r'column:license_|yaml:"license(?:,|")|json:"license_enabled|--license[-_]')
SUFFIXES = {".go", ".py", ".sh", ".ts", ".tsx", ".js", ".md", ".mdx",
            ".yaml", ".yml", ".json", ".sql"}
ROOT = Path(__file__).resolve().parents[1]


def main():
    paths = subprocess.check_output(["git", "ls-files", "-z"], cwd=ROOT).decode().split("\0")  # noqa: S607  # nosec B603, B607  # The repository tool invokes git from the toolchain PATH with fixed arguments.
    failed = False
    for name in filter(None, paths):
        path = ROOT / name
        if path == Path(__file__).resolve() or (path.suffix not in SUFFIXES and path.name != "Makefile"):
            continue
        if (name in {"CHANGELOG.md", "THIRD_PARTY_NOTICES.md", "MODEL_LICENSES.md"}
                or "/release-notes/" in name or name.startswith("benchmarks/overhead/evidence/a100-")):
            continue
        for number, line in enumerate(path.read_text().splitlines(), 1):
            if (name == "examples/expert-routing-benchmark/PLAN.md"
                    and line == "commercial use under its terms. Verify license files, dependencies and current"):
                continue
            # The upgrade guide must quote the diagnostic for the retired key.
            if name == "docs/UPGRADE-v5.2.0.md" and "config key server.license is rejected in 4.0.0; remove the server.license block" in line:
                line = line.replace("server.license", "")
            if TERMS.search(line) or BINDING.search(line) or (path.suffix in {".yaml", ".yml", ".md", ".mdx"} and CONFIG.search(line)):
                print(f"{name}:{number}: obsolete router deployment policy", file=sys.stderr)
                failed = True
    return int(failed)


if __name__ == "__main__":
    sys.exit(main())
