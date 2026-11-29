# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Configure a private operator Pi instance for one metered evaluation."""
import json
import os


def operator_env(directory, meter):
    agent = directory / "operator-agent"
    sessions = directory / "operator-sessions"
    agent.mkdir(mode=0o700)
    sessions.mkdir(mode=0o700)
    provider = {"baseUrl": meter.base_url,
                "headers": {"X-Eval-Operator-Route": "operator-provider"}}
    with (agent / "models.json").open("x") as f:
        json.dump({"providers": {"openai": provider}}, f)
    # The upstream API key belongs only to the meter. Pi reads its private,
    # short-lived loopback credential using the normal operator auth store.
    with os.fdopen(os.open(agent / "auth.json", os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "w") as f:
        json.dump({"openai": {"type": "api_key", "key": meter.token}}, f)
    return {"PI_CODING_AGENT_DIR": str(agent), "PI_CODING_AGENT_SESSION_DIR": str(sessions)}
