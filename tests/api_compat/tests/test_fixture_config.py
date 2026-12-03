# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

import json

import pytest

from conftest import write_fixture_config
from harness import CALLER_DIGEST, CALLER_ID


def test_invalid_fixture_quota_stops_session(router, tmp_path):
    config = {
        "server": {"identifiers": {"mode": "passthrough"}},
        "providers": {"mock": {"dialect": "openai-chat", "base_url": "http://127.0.0.1:1/v1"}},
        "models": {"chat": {"strategy": "static", "targets": [{"provider": "mock", "model": "chat"}]}},
        "callers": [{
            "id": "synthetic-invalid",
            "allow": ["chat"],
            "token_id": CALLER_ID,
            "token_hash": CALLER_DIGEST,
            "quota": {},
        }],
    }
    with pytest.raises(pytest.exit.Exception, match="no finite or explicitly unlimited quota"):
        write_fixture_config(tmp_path / "config.yaml", json.dumps(config), router["validator"])
