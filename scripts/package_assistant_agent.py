#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Build the offline Pi payload from a fresh integrity-checked npm ci installation."""

import argparse
import base64
import gzip
import hashlib
import io
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[1]
AGENT = ROOT / "agent"
OUTPUT = ROOT / "internal/router/assistantassets/pi-agent.tar.gz"
LICENSES = {"MIT", "ISC", "BSD-3-Clause", "Apache-2.0", "BlueOak-1.0.0", "0BSD", "Unlicense"}
RUNTIME = {".js", ".cjs", ".mjs", ".json", ".wasm", ".proto", ".so"}
SKIP = {"node_modules", "examples", "docs", "test", "tests", "__tests__", "system-test", ".github"}


def notice(name):
    return name.lower().startswith(("license", "licence", "notice", "copying", "copyright", "third-party", "third_party"))


def add(archive, name, data):
    info = tarfile.TarInfo(name)
    info.mode = 0o600
    info.size = len(data)
    archive.addfile(info, io.BytesIO(data))


def package_files(folder, name):
    for base, dirs, names in os.walk(folder):
        dirs[:] = sorted(d for d in dirs if d != "node_modules")
        if name == "@earendil-works/pi-coding-agent" and Path(base) == folder / "dist":
            # The pinned Node CLI loads dist/bundle and its adjacent chunks.
            dirs[:] = [d for d in dirs if d != "bun"]
        for filename in sorted(names):
            path = Path(base) / filename
            rel = path.relative_to(folder)
            if not notice(filename) and (SKIP.intersection(rel.parts) or path.suffix not in RUNTIME):
                continue
            if path.is_symlink() or not path.is_file():
                raise ValueError(f"unexpected runtime file {rel}")
            if path.suffix == ".so" and path.read_bytes()[:4] != b"\x00asm":
                raise ValueError(f"platform-dependent library {rel}")
            yield rel


def licenses(folder, name):
    texts = [p for p in sorted(folder.iterdir()) if p.is_file() and notice(p.name)]
    if texts:
        return texts
    if name.startswith("@earendil-works/pi-"):
        return [AGENT / "licenses/pi-LICENSE"]
    if name in {"@aws-sdk/credential-provider-http", "@aws-sdk/credential-provider-login", "@aws-sdk/nested-clients"}:
        return [folder.parent / "core/LICENSE"]
    if name == "data-uri-to-buffer":
        return [folder / "README.md"]  # Includes the full MIT license and notice.
    if name == "standardwebhooks":
        return [AGENT / "licenses/standardwebhooks-LICENSE"]
    if name == "proxy-agent-negotiate":
        return [AGENT / "licenses/proxy-agents-LICENSE"]
    raise ValueError(f"no license text for {name}")


def build(work, target):
    lock = json.loads((work / "package-lock.json").read_bytes())
    sdk = lock["packages"]["node_modules/@earendil-works/pi-coding-agent"]
    if sdk["version"] != "1.6.0":
        raise ValueError("review SDK version and notices before upgrading")
    manifest = json.loads((work / "node_modules/@earendil-works/pi-coding-agent/package.json").read_bytes())
    if manifest["bin"]["pi"] != "dist/bundle/cli.js":
        raise ValueError("review changed Pi CLI entry point")
    packages = []
    notices = []
    with target.open("wb") as out, gzip.GzipFile(filename="", mode="wb", fileobj=out, mtime=0) as gz:
        with tarfile.open(mode="w|", fileobj=gz, format=tarfile.GNU_FORMAT) as archive:
            for name in ("router-extension.mjs", "package.json"):
                add(archive, name, (AGENT / name).read_bytes())
            for skill in sorted((AGENT / "skills").glob("*/SKILL.md")):
                add(archive, skill.relative_to(AGENT).as_posix(), skill.read_bytes())
            for path, pin in sorted(lock["packages"].items()):
                if not path:
                    continue
                folder = work / path
                manifest = json.loads((folder / "package.json").read_bytes())
                name = manifest["name"]
                license_id = manifest["license"]
                if license_id not in LICENSES or pin["license"] != license_id or manifest["version"] != pin["version"]:
                    raise ValueError(f"unreviewed license or package mismatch: {path}")
                integrity = pin["integrity"].removeprefix("sha512-")
                digest = base64.b64decode(integrity, validate=True)
                if len(digest) != 64 or not pin["resolved"].startswith("https://registry.npmjs.org/"):
                    raise ValueError(f"unexpected lock entry: {path}")
                if name.startswith("@types/"):
                    continue
                text = "\n".join(p.read_text(encoding="utf-8") for p in licenses(folder, name))
                notices.append(f"{name}@{pin['version']} ({license_id})\n{text}\n")
                packages.append({
                    "SPDXID": f"SPDXRef-Package-{len(packages)}", "name": name, "versionInfo": pin["version"],
                    "downloadLocation": pin["resolved"], "checksums": [{"algorithm": "SHA512", "checksumValue": digest.hex()}],
                    "filesAnalyzed": False, "licenseDeclared": license_id, "licenseConcluded": "NOASSERTION",
                    "copyrightText": "NOASSERTION",
                })
                for rel in package_files(folder, name):
                    add(archive, f"{path}/{rel.as_posix()}", (folder / rel).read_bytes())
            add(archive, "THIRD_PARTY_NOTICES.txt", "\n".join(notices).encode())
            lock_hash = hashlib.sha256((work / "package-lock.json").read_bytes()).hexdigest()
            sbom = {
                "spdxVersion": "SPDX-2.3", "SPDXID": "SPDXRef-DOCUMENT", "dataLicense": "CC0-1.0",
                "name": "router-pi-runtime-dependencies", "documentNamespace": f"https://github.com/metrum-ai/router/spdx/{lock_hash}",
                "creationInfo": {"created": "1970-01-01T00:00:00Z", "creators": ["Tool: router-package-assistant-agent"]},
                "documentDescribes": [p["SPDXID"] for p in packages], "packages": packages,
            }
            add(archive, "sbom.spdx.json", json.dumps(sbom, indent=2).encode())
    if target.stat().st_size >= 50 * 1024 * 1024:
        raise ValueError("payload exceeds 50 MiB repository budget")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--offline", action="store_true", help="use only locally cached npm tarballs")
    args = parser.parse_args()
    OUTPUT.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory() as tmp, tempfile.TemporaryDirectory(dir=OUTPUT.parent) as staging:
        work = Path(tmp)
        for name in ("package.json", "package-lock.json"):
            shutil.copyfile(AGENT / name, work / name)
        cmd = ["npm", "ci", "--ignore-scripts", "--omit=dev", "--no-audit", "--no-fund"]
        subprocess.run(cmd + (["--offline"] if args.offline else []), cwd=work, check=True)
        asset = Path(staging) / OUTPUT.name
        build(work, asset)
        print(f"{asset.stat().st_size} compressed bytes; sha256 {hashlib.sha256(asset.read_bytes()).hexdigest()}")
        os.replace(asset, OUTPUT)


if __name__ == "__main__":
    main()
