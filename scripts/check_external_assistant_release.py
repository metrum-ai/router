#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Check that router release recipes and Go embed inputs do not ship Node or Pi."""
from pathlib import Path
import os
import re
import subprocess


def main():
    root = Path(__file__).resolve().parents[1]
    rules = [root / "Makefile", *(root / ".github/workflows").glob("*.y*ml")]
    obsolete = re.compile(r"\b(?:assistant_embed(?:ded_node)?|assistant-release-(?:assets|pi|node)|package_assistant_(?:node|agent)\.py)\b")
    failures = []
    for path in rules:
        for number, line in enumerate(path.read_text().splitlines(), 1):
            if obsolete.search(line):
                failures.append(f"{path.relative_to(root)}:{number} invokes retired packaging")

    # Ask Go for the actual files selected by its embed directives, including
    # transitive dependencies and the release configurations used on each OS.
    for target, arch in (("linux", "amd64"), ("linux", "arm64"), ("windows", "amd64")):
        output = subprocess.check_output([
            "go", "list", "-deps", "-f", "{{range .EmbedFiles}}{{println .}}{{end}}",
            "./cmd/metrum-ai-router",
        ], cwd=root, text=True, env={**os.environ, "CGO_ENABLED": "0", "GOOS": target, "GOARCH": arch})
        for item in output.splitlines():
            path = Path(item)
            if ("node_modules" in path.parts or path.name in {"node", "node.exe", "pi-agent.tar.gz"}
                    or path.name.startswith("node.gz")):
                failures.append(f"{target}/{arch} embeds {item}")
    if failures:
        raise SystemExit("\n".join(failures))
    print("Release recipes and Go embed inputs contain no bundled Node or Pi runtime.")


if __name__ == "__main__":
    main()
