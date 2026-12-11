# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

import json

import pytest
import yaml

from conftest import write_fixture_config
from harness import CALLER_DIGEST


def test_invalid_fixture_quota_stops_session(router, tmp_path):
    config = {
        "server": {"identifiers": {"mode": "passthrough"}},
        "providers": {"mock": {"dialect": "openai-chat", "base_url": "http://127.0.0.1:1/v1"}},
        "models": {"chat": {"strategy": "static", "targets": [{"provider": "mock", "model": "chat"}]}},
        "callers": [{
            "id": "synthetic-invalid",
            "allow": ["chat"],
            "token_id": "legacy-fixture-id",
            "token_hash": CALLER_DIGEST,
            "quota": {},
        }],
    }
    path = tmp_path / "config.yaml"
    with pytest.raises(pytest.exit.Exception, match="no finite or explicitly unlimited quota"):
        write_fixture_config(path, json.dumps(config), router["validator"])
    caller = yaml.safe_load(path.read_text())["callers"][0]
    assert {"token_format_version", "token_entropy_bits"}.isdisjoint(caller)
