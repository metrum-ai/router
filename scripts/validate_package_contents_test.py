#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

"""Self-test package content validation rules."""

from __future__ import annotations

import io
import json
import re
import tarfile
import tempfile
import zipfile
from pathlib import Path

import validate_package_contents

PACKAGE_DOCS = [
    "PACKAGE_README.md",
    "BINARY_INSTALL.md",
    "KUBERNETES_INSTALL.md",
    "PACKAGE_VALIDATION.md",
    "solution-brief.md",
    "LICENSE.md",
]


def markdown_section(document: str, heading: str) -> str:
    marker = f"## {heading}\n"
    start = document.find(marker)
    if start == -1:
        raise AssertionError(f"missing {heading!r} section")
    end = document.find("\n## ", start + len(marker))
    return document[start:] if end == -1 else document[start:end]


def assert_offline_package_documentation_contract() -> None:
    repository = Path(__file__).resolve().parent.parent
    makefile = (repository / "Makefile").read_text(encoding="utf-8")
    match = re.search(r"^PACKAGE_BINARIES := (.+)$", makefile, re.MULTILINE)
    if match is None:
        raise AssertionError("Makefile: missing PACKAGE_BINARIES")
    make_package_binaries = set(match.group(1).split())
    expected_binaries = {Path(path).name for path in validate_package_contents.PACKAGE_BINARIES}
    if make_package_binaries != expected_binaries:
        raise AssertionError(
            "package validator binary set differs from Makefile: "
            f"{make_package_binaries ^ expected_binaries}"
        )

    binary_manifest_sources = {
        repository / "docs/PACKAGE_README.md": "What Is Included",
        repository / "README.md": "Build And Package",
        repository / "docs/DEPLOYMENT.md": "Package Contents",
    }
    for path, heading in binary_manifest_sources.items():
        section = markdown_section(path.read_text(encoding="utf-8"), heading)
        for package_file in validate_package_contents.BINARY_PACKAGE_FILES:
            if package_file not in section:
                raise AssertionError(f"{path}: binary package manifest omits {package_file}")


def write_allowlist(root: Path) -> Path:
    allowlist = root / "allowlist.txt"
    allowlist.write_text("".join(f"docs/{doc}\n" for doc in PACKAGE_DOCS), encoding="utf-8")
    return allowlist


def elf(machine: int) -> bytes:
    header = bytearray(64)
    header[:4] = b"\x7fELF"
    header[4] = 2
    header[5] = 1
    header[18:20] = machine.to_bytes(2, "little")
    return bytes(header)


def write_tar(path: Path, files: dict[str, str | bytes]) -> None:
    with tarfile.open(path, "w:gz") as package:
        for name, content in files.items():
            data = content if isinstance(content, bytes) else content.encode("utf-8")
            info = tarfile.TarInfo(name)
            info.size = len(data)
            package.addfile(info, io.BytesIO(data))


def pe(machine: int) -> bytes:
    header = bytearray(90)
    header[:2] = b"MZ"
    header[0x3C:0x40] = (64).to_bytes(4, "little")
    header[64:68] = b"PE\0\0"
    header[68:70] = machine.to_bytes(2, "little")
    header[88:90] = (0x20B).to_bytes(2, "little")
    return bytes(header)


def write_zip(path: Path, files: dict[str, str | bytes]) -> None:
    with zipfile.ZipFile(path, "w") as package:
        for name, content in files.items():
            data = content if isinstance(content, bytes) else content.encode("utf-8")
            package.writestr(name, data)


def expect_errors(archive: Path, allowlist: Path, want: list[str]) -> None:
    errors = validate_package_contents.validate_archives([archive], allowlist)
    for expected in want:
        if not any(expected in error for error in errors):
            raise AssertionError(f"{archive}: missing {expected!r} in errors {errors!r}")


def expect_ok(archive: Path, allowlist: Path) -> None:
    errors = validate_package_contents.validate_archives([archive], allowlist)
    if errors:
        raise AssertionError(f"{archive}: unexpected errors {errors!r}")


def expect_advisory_snapshot(archive: Path, allowlist: Path) -> None:
    errors = validate_package_contents.validate_archives([archive], allowlist, require_advisory_snapshot=True)
    if errors:
        raise AssertionError(f"{archive}: unexpected advisory snapshot errors {errors!r}")


def expect_missing_advisory_snapshot(archive: Path, allowlist: Path) -> None:
    errors = validate_package_contents.validate_archives([archive], allowlist, require_advisory_snapshot=True)
    if not any("required package file is missing: bin/engine-advisories.json" in error for error in errors):
        raise AssertionError(f"{archive}: missing snapshot was not rejected: {errors!r}")


def binary_package_files(root: str = "metrum-ai-router-v1.0.0-linux-amd64") -> dict[str, str | bytes]:
    files: dict[str, str | bytes] = {
        f"{root}/bin/metrum-ai-router": elf(62),
        f"{root}/bin/metrum-ai-router-token-gen": elf(62),
        f"{root}/bin/metrum-ai-router-usage-report": elf(62),
        f"{root}/bin/metrum-ai-router-migrate": elf(62),
        f"{root}/bin/metrum-ai-routerctl": elf(62),
        f"{root}/config/config.example.yaml": "server: {}\n",
        f"{root}/config/config.dev.example.yaml": "server: {}\n",
        f"{root}/config/env.example.json": "{}\n",
        f"{root}/caddy/Caddyfile": ":80\n",
    }
    files.update(
        {
            f"{root}/{name}": "license notice\n"
            for name in ("LICENSE", "NOTICE", "THIRD_PARTY_NOTICES.md", "MODEL_LICENSES.md")
        }
    )
    for doc in PACKAGE_DOCS:
        files[f"{root}/docs/{doc}"] = "package-safe docs\n"
    return files


def windows_package_files(root: str = "metrum-ai-router-v1.0.0-windows-amd64") -> dict[str, str | bytes]:
    files = binary_package_files(root)
    for name in validate_package_contents.PACKAGE_BINARIES:
        linux_path = f"{root}/{name}"
        files.pop(linux_path)
        files[f"{root}/{name}.exe"] = pe(0x8664)
    return files


def main() -> int:
    assert_offline_package_documentation_contract()
    with tempfile.TemporaryDirectory() as temp:
        root = Path(temp)
        allowlist = write_allowlist(root)

        good = root / "metrum-ai-router-v1.0.0-linux-amd64.tar.gz"
        write_tar(good, binary_package_files())
        expect_ok(good, allowlist)
        expect_missing_advisory_snapshot(good, allowlist)

        with_advisories = root / "with-advisories.tar.gz"
        snapshot_files = binary_package_files()
        snapshot_files["metrum-ai-router-v1.0.0-linux-amd64/bin/engine-advisories.json"] = json.dumps(
            {"schema": "metrum.ai/engine-advisory-gate/v1", "images": [], "findings": []}
        )
        write_tar(with_advisories, snapshot_files)
        expect_advisory_snapshot(with_advisories, allowlist)

        invalid_advisories = root / "invalid-advisories.tar.gz"
        invalid_snapshot_files = binary_package_files()
        invalid_snapshot_files["metrum-ai-router-v1.0.0-linux-amd64/bin/engine-advisories.json"] = "{}\n"
        write_tar(invalid_advisories, invalid_snapshot_files)
        expect_errors(invalid_advisories, allowlist, ["engine advisory snapshot has an invalid schema"])

        good_windows = root / "metrum-ai-router-v1.0.0-windows-amd64.zip"
        write_zip(good_windows, windows_package_files())
        expect_ok(good_windows, allowlist)

        wrong_windows_arch = root / "metrum-ai-router-v1.0.0-windows-arm64.zip"
        write_zip(wrong_windows_arch, windows_package_files("metrum-ai-router-v1.0.0-windows-arm64"))
        expect_errors(wrong_windows_arch, allowlist, ["expected 0xaa64 for windows-arm64"])

        missing_windows_binary = root / "missing-windows-binary.zip"
        missing_windows_files = windows_package_files()
        del missing_windows_files["metrum-ai-router-v1.0.0-windows-amd64/bin/metrum-ai-routerctl.exe"]
        write_zip(missing_windows_binary, missing_windows_files)
        expect_errors(missing_windows_binary, allowlist, ["required package file is missing: bin/metrum-ai-routerctl.exe"])

        missing_cli = root / "missing-cli.tar.gz"
        missing_cli_files = binary_package_files()
        del missing_cli_files["metrum-ai-router-v1.0.0-linux-amd64/bin/metrum-ai-routerctl"]
        write_tar(missing_cli, missing_cli_files)
        expect_errors(missing_cli, allowlist, ["required package file is missing: bin/metrum-ai-routerctl"])

        retired_package = root / "metrum-ai-router-v1.0.0-docker-linux-amd64.tar.gz"
        write_tar(retired_package, binary_package_files())
        expect_errors(retired_package, allowlist, ["unsupported release package"])

        binary_source_path = root / "binary-source-path.tar.gz"
        binary_source_files = binary_package_files()
        binary_source_files["metrum-ai-router-v1.0.0-linux-amd64/cmd/metrum-ai-router/main.go"] = "package main\n"
        write_tar(binary_source_path, binary_source_files)
        expect_errors(binary_source_path, allowlist, ["forbidden source path"])

        apple_double = root / "appledouble.tar.gz"
        apple_files = binary_package_files()
        apple_files["metrum-ai-router-v1.0.0-linux-amd64/docs/._PACKAGE_README.md"] = "mac metadata\n"
        write_tar(apple_double, apple_files)
        expect_errors(apple_double, allowlist, ["AppleDouble metadata entry"])

        private_runbook = root / "private-runbook.tar.gz"
        runbook_files = binary_package_files()
        runbook_files["metrum-ai-router-v1.0.0-linux-amd64/docs/PRODUCTION_RUNBOOK.md"] = "private\n"
        write_tar(private_runbook, runbook_files)
        expect_errors(private_runbook, allowlist, ["forbidden local secret/state file", "not in package docs allowlist"])

        private_marker = root / "private-marker.tar.gz"
        marker_files = binary_package_files()
        marker_files["metrum-ai-router-v1.0.0-linux-amd64/docs/PACKAGE_README.md"] = "Host: 100.30.225.66\n"
        write_tar(private_marker, marker_files)
        expect_errors(private_marker, allowlist, ["private production host marker"])

        raw_token = root / "raw-token.tar.gz"
        token_files = binary_package_files()
        token_files["metrum-ai-router-v1.0.0-linux-amd64/docs/PACKAGE_README.md"] = (
            "token rtr_metrum_user_project_prod_key_abcdefghijklmnopqrstuvwxyz\n"
        )
        write_tar(raw_token, token_files)
        expect_errors(raw_token, allowlist, ["raw router token"])

        forbidden_files = root / "forbidden-files.tar.gz"
        bad_files = binary_package_files()
        bad_files.update(
            {
                "metrum-ai-router-v1.0.0-linux-amd64/config/env.json": "{}\n",
                "metrum-ai-router-v1.0.0-linux-amd64/config/config.production.yaml": "server: {}\n",
                "metrum-ai-router-v1.0.0-linux-amd64/ROUTER_TOKEN.txt": "placeholder\n",
                "metrum-ai-router-v1.0.0-linux-amd64/config/license.json": "{}\n",
                "metrum-ai-router-v1.0.0-linux-amd64/state/usage.sqlite": "not actually sqlite\n",
            }
        )
        write_tar(forbidden_files, bad_files)
        expect_errors(forbidden_files, allowlist, ["forbidden local secret/state file"])

        wrong_arch = root / "metrum-ai-router-v1.0.0-linux-arm64.tar.gz"
        write_tar(wrong_arch, binary_package_files("metrum-ai-router-v1.0.0-linux-arm64"))
        expect_errors(wrong_arch, allowlist, ["expected 183 for linux-arm64"])

        unexpected = root / "unexpected.tar.gz"
        unexpected_files = binary_package_files()
        unexpected_files["metrum-ai-router-v1.0.0-linux-amd64/docs-site/source.md"] = "source\n"
        write_tar(unexpected, unexpected_files)
        expect_errors(unexpected, allowlist, ["unexpected package file included"])

        missing_doc = root / "missing-doc.tar.gz"
        missing_files = binary_package_files()
        del missing_files["metrum-ai-router-v1.0.0-linux-amd64/docs/PACKAGE_VALIDATION.md"]
        write_tar(missing_doc, missing_files)
        expect_errors(missing_doc, allowlist, ["from package docs allowlist is missing"])

    print("package content validation self-test passed")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
