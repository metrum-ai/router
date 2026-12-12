#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Run the weekly Semgrep packs and report locations without matched source."""

import hashlib
import json
import subprocess
import sys
import tempfile
from pathlib import Path

ROOT = Path(__file__).resolve().parents[1]
VENDOR = Path("docs-site/static/vendor/elevenlabs")
WIDGET = VENDOR / "convai-widget-embed-0.16.3.js"
WIDGET_SHA256 = "7316d8d048a3a963ab7986c8163b5e4deda966d1f03254566bf07183066038fc"
PACKS = ("p/default", "p/golang", "p/secrets", "p/dockerfile")


def prepare_widget(source: bytes) -> bytes:
    """Disambiguate seven reviewed JavaScript tokens on a scan-only copy."""
    if hashlib.sha256(source).hexdigest() != WIDGET_SHA256:
        raise ValueError(
            "widget changed; verify Semgrep parser coverage for the new bundle"
        )
    # The JS lexer treats '?' before a decimal digit as a ternary operator.
    # Semgrep also mistakes literal HTML comment delimiters inside four regular
    # expressions for comments. Hex escapes in the regex match the same bytes.
    replacements = (
        (b"zb())?.5", b"zb())? .5"),
        (b"/^Win/.test(t)?.6", b"/^Win/.test(t)? .6"),
        (b"/^Mac/.test(t)?.5", b"/^Mac/.test(t)? .5"),
        (b"FW=/-->/", rb"FW=/--\x3e/"),
        (rb"[/^\s*<!--/,FW]", rb"[/^\s*\x3c!--/,FW]"),
        (b"[^-])*?-->/i.exec", rb"[^-])*?--\x3e/i.exec"),
        (
            rb"mQ=/<!--(?:-?>|[\s\S]*?(?:-->|$))/",
            rb"mQ=/\x3c!--(?:-?>|[\s\S]*?(?:--\x3e|$))/",
        ),
    )
    for original, replacement in replacements:
        if source.count(original) != 1:
            raise ValueError("expected exactly one reviewed widget token")
        source = source.replace(original, replacement)
    return source


def main() -> int:
    with tempfile.TemporaryDirectory() as directory:
        copy = Path(directory) / WIDGET.name
        copy.write_bytes(prepare_widget((ROOT / WIDGET).read_bytes()))
        # Directory scans skip vendor by default. Explicitly include the shipped
        # bundles and map the temporary copy back to its original source lines.
        bundles = sorted((ROOT / VENDOR).glob("*.js"))
        targets = [
            str(copy) if path == ROOT / WIDGET else str(path.relative_to(ROOT))
            for path in bundles
        ]
        args = [
            "semgrep",
            "scan",
            "--strict",
            "--metrics=off",
            "--json",
            "--timeout",
            "0",
            "--timeout-threshold",
            "0",
            "--max-target-bytes",
            "4000000",
        ]
        for pack in PACKS:
            args.extend(["--config", pack])
        result = subprocess.run(  # noqa: S603  # nosec B603  # Fixed scanner and packs, with checkout-owned paths.
            [*args, ".", *targets], cwd=ROOT, capture_output=True
        )
        if not result.stdout:
            print("Semgrep produced no JSON report", file=sys.stderr)
            return result.returncode or 1
        report = json.loads(result.stdout)

        def source_path(path: str) -> str:
            return str(WIDGET) if Path(path).resolve() == copy else path

        for finding in report["results"]:
            print(
                source_path(finding["path"]),
                finding["start"]["line"],
                finding["check_id"],
                sep="\t",
            )
        for error in report["errors"]:
            kind = error.get("type", "scanner error")
            print(
                source_path(error.get("path") or ""),
                kind[0] if isinstance(kind, list) else kind,
                file=sys.stderr,
            )
        scanned = {source_path(path) for path in report["paths"]["scanned"]}
        if not all(str(path.relative_to(ROOT)) in scanned for path in bundles):
            print("weekly scan missed a shipped documentation bundle", file=sys.stderr)
            return 1
        print(
            f"{len(scanned)} paths scanned, {len(report['results'])} findings, {len(report['errors'])} errors",
            file=sys.stderr,
        )
        return result.returncode or int(bool(report["errors"]))


if __name__ == "__main__":
    sys.exit(main())
