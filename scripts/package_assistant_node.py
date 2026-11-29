#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Verify the Linux amd64 Node payload, optionally rebuilding from the signed release."""

import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile
import urllib.request

ROOT = Path(__file__).resolve().parents[1]
ASSETS = ROOT / "internal/router/assistantassets/node-linux-x64"
TRUST = ROOT / "agent/node-runtime"


def verify(reader, expected):
    digest = hashlib.sha256()
    for block in iter(lambda: reader.read(1 << 20), b""):
        digest.update(block)
    if digest.hexdigest() != expected:
        raise ValueError(f"SHA-256 mismatch, expected {expected}")


def verify_file(path, expected):
    with path.open("rb") as reader:
        verify(reader, expected)


def verify_signature(lock):
    key = TRUST / "release-key.gpg"
    manifest = TRUST / "SHASUMS256.txt"
    verify_file(key, lock["keyring_sha256"])
    verify_file(manifest, lock["manifest_sha256"])
    with tempfile.TemporaryDirectory() as home:
        status = subprocess.check_output([
            "gpgv", "--homedir", home, "--keyring", str(key), "--status-fd", "1",
            str(TRUST / "SHASUMS256.txt.sig"), str(manifest),
        ], text=True)
    valid = [line.split()[2] for line in status.splitlines() if line.startswith("[GNUPG:] VALIDSIG ")]
    if valid != [lock["signer"]]:
        raise ValueError("unexpected release signer")
    if f"{lock['archive_sha256']}  {lock['archive']}" not in manifest.read_text().splitlines():
        raise ValueError("locked archive absent from signed checksums")


def check_assets(path, lock):
    verify_file(path / "LICENSE", lock["license_sha256"])
    verify_file(path / "node.gz", lock["gzip_sha256"])
    with gzip.open(path / "node.gz", "rb") as raw:
        verify(raw, lock["node_sha256"])
        if raw.tell() != lock["node_bytes"]:
            raise ValueError("Node executable size mismatch")


def upstream(archive, stage, lock, rebuild):
    verify_file(archive, lock["archive_sha256"])
    prefix = f"node-v{lock['version']}-linux-x64/"
    with tarfile.open(archive, "r:xz") as dist:
        for path, expected in (("bin/node", lock["node_sha256"]), ("LICENSE", lock["license_sha256"])):
            member = dist.getmember(prefix + path)
            if not member.isfile():
                raise ValueError("unexpected Node release member")
            with dist.extractfile(member) as raw:
                verify(raw, expected)
            if rebuild:
                with dist.extractfile(member) as raw:
                    if path == "bin/node":
                        with (stage / "node.gz").open("wb") as out, gzip.GzipFile(
                            filename="", mode="wb", fileobj=out, compresslevel=9, mtime=0
                        ) as gz:
                            shutil.copyfileobj(raw, gz)
                    else:
                        (stage / path).write_bytes(raw.read())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--archive", type=Path, help="local official .tar.xz for an offline release build")
    parser.add_argument("--verify-upstream", action="store_true", help="compare to official archive at build time")
    parser.add_argument("--rebuild", action="store_true", help="regenerate from the verified release")
    args = parser.parse_args()
    lock = json.loads((ASSETS / "lock.json").read_bytes())
    verify_signature(lock)
    if args.archive or args.verify_upstream or args.rebuild:
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            archive = args.archive
            if archive is None:
                archive = work / lock["archive"]
                url = f"https://nodejs.org/dist/v{lock['version']}/{lock['archive']}"
                with urllib.request.urlopen(url, timeout=60) as response, archive.open("wb") as out:
                    shutil.copyfileobj(response, out)
            if args.rebuild:
                with tempfile.TemporaryDirectory(dir=ASSETS) as tmp_stage:
                    stage = Path(tmp_stage)
                    upstream(archive, stage, lock, True)
                    check_assets(stage, lock)
                    verify_file(ASSETS / "LICENSE", lock["license_sha256"])
                    os.replace(stage / "node.gz", ASSETS / "node.gz")
            else:
                upstream(archive, work, lock, False)
    check_assets(ASSETS, lock)
    print(f"Verified Node {lock['version']} linux-x64 and license ({lock['node_sha256']})")


if __name__ == "__main__":
    main()
