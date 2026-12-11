#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Emit a salted caller verifier for a structured token read from stdin."""
import base64
import hashlib
import json
import secrets
import sys
import zlib


def generate_token(token_id: str) -> str:
    """Mint a disposable caller using the router's 256-bit v2 format."""
    body = f"{token_id}_{secrets.token_urlsafe(32)}"
    return f"{body}_v2_{zlib.crc32(body.encode()):08x}"


def verifier(token: str) -> tuple[str, str]:
    parts = token.split("_", 6)
    if len(parts) != 7 or parts[:2] != ["rtr", "metrum"] or not all(parts):
        raise ValueError("token must use rtr_metrum_<user>_<project>_<env>_<key>_<secret>")
    token_id = "_".join(parts[:6])
    # Match hasCallerTokenChecksumShape and validCallerTokenChecksum in internal/router/token.go.
    fields = token.split("_")
    checksum_shape = len(fields) >= 8 and any(len(part) == 43 for part in fields[-3:-1])
    if token[-12:-8] == "_v2_" or checksum_shape:
        body, marker, checksum = token.rpartition("_v2_")
        if (not marker or len(body) != len(token_id) + 1 + 43
                or checksum != f"{zlib.crc32(body.encode()):08x}"):
            raise ValueError("invalid caller token checksum")
    salt = secrets.token_bytes(16)
    key = hashlib.pbkdf2_hmac("sha3_512", token.encode(), salt, 20000, 64)
    enc = lambda value: base64.urlsafe_b64encode(value).decode().rstrip("=")
    return f"pbkdf2-sha3-512:i=20000:{enc(salt)}:{enc(key)}", token_id


if __name__ == "__main__":
    try:
        hashed, token_id = verifier(sys.stdin.read().strip())
    except ValueError as error:
        print(str(error), file=sys.stderr)
        raise SystemExit(2)
    print(json.dumps({"token_hash": hashed, "token_id": token_id}))
