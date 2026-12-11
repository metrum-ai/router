# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

import base64
import hashlib
import secrets
import zlib

GENERATED_TOKEN_IDS: set[str] = set()


def generate_caller(key):
    token_id = f"rtr_metrum_api_compat_local_{key}"
    body = f"{token_id}_{secrets.token_urlsafe(32)}"
    token = f"{body}_v2_{zlib.crc32(body.encode()):08x}"
    salt = secrets.token_bytes(16)
    derived = hashlib.pbkdf2_hmac("sha3_512", token.encode(), salt, 10000)

    def encode(value):
        return base64.urlsafe_b64encode(value).decode().rstrip("=")

    digest = f"pbkdf2-sha3-512:i=10000:{encode(salt)}:{encode(derived)}"
    GENERATED_TOKEN_IDS.add(token_id)
    return token_id, token, digest


CALLER_ID, CALLER, CALLER_DIGEST = generate_caller("allowed")
DENIED_CALLER_ID, DENIED_CALLER, DENIED_CALLER_DIGEST = generate_caller("denied")
PROMPT_CANARY = "api-compat-prompt-canary"
TOOL_CANARY = "api-compat-tool-canary"
# token_id is a public correlation identifier intentionally included in usage logs;
# keep the credential itself and its verifier forbidden.
FORBIDDEN_ARTIFACT_VALUES = {
    CALLER,
    DENIED_CALLER,
    CALLER_DIGEST,
    DENIED_CALLER_DIGEST,
    "Authorization:",
    PROMPT_CANARY,
    TOOL_CANARY,
}

DISPOSITIONS = frozenset(
    {
        "native_supported",
        "supported_translation",
        "documented_normalization",
        "policy_rejection",
        "unsupported",
        "blocked",
    }
)
