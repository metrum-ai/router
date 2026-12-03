# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

import json
import os
import socket
import subprocess
import time
from pathlib import Path
from urllib.error import HTTPError
from urllib.request import Request, urlopen

import pytest
import yaml

from harness import (
    CALLER,
    CALLER_ID,
    CALLER_DIGEST,
    DENIED_CALLER,
    DENIED_CALLER_ID,
    DENIED_CALLER_DIGEST,
    FORBIDDEN_ARTIFACT_VALUES,
    PROMPT_CANARY,
    TOOL_CANARY,
)
from harness.constants import GENERATED_TOKEN_IDS
from harness.scripted_upstream import FakeUpstream, start_fake_upstream

__all__ = [
    "CALLER",
    "CALLER_ID",
    "DENIED_CALLER",
    "DENIED_CALLER_ID",
    "CALLER_DIGEST",
    "DENIED_CALLER_DIGEST",
    "PROMPT_CANARY",
    "TOOL_CANARY",
    "FORBIDDEN_ARTIFACT_VALUES",
    "assert_generated_artifacts_redacted",
    "request",
    "spawn_router",
    "stop_router",
    "unused_port",
]


def unused_port():
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def request(base, path, payload=None, token=CALLER):
    headers = {}
    if token is not None:
        headers["Authorization"] = f"Bearer {token}"
    data = None if payload is None else json.dumps(payload).encode()
    if data:
        headers["Content-Type"] = "application/json"
    try:
        with urlopen(Request(base + path, data=data, headers=headers), timeout=5) as response:
            return response.status, response.headers, response.read()
    except HTTPError as error:
        return error.code, error.headers, error.read()


def write_fixture_config(path, config_text, validator, env=None):
    config = yaml.safe_load(config_text)
    for caller in config["callers"]:
        caller.setdefault("quota", {"unlimited": True})
        if caller.get("token_id") in GENERATED_TOKEN_IDS:
            caller["token_format_version"] = 2
            caller["token_entropy_bits"] = 256
    path.write_text(yaml.safe_dump(config))
    result = subprocess.run(
        [validator, "config", "validate", "--config", path],
        cwd=path.parent, env=env, stdout=subprocess.DEVNULL, stderr=subprocess.PIPE, text=True,
    )
    if result.returncode:
        reason = result.stderr.strip().splitlines()
        pytest.exit(
            f"Invalid API compatibility fixture {path.parent.name}: "
            + (reason[-1] if reason else "routerctl config validate failed"),
            returncode=1,
        )


def _start_router(tmp_path_factory, server_extra=""):
    """Build and start a router against the fake upstream; yields the handle."""
    work = tmp_path_factory.mktemp("api-compat")
    FakeUpstream.reset_state()
    upstream, thread, upstream_url = start_fake_upstream(FakeUpstream)
    port = unused_port()
    config = f'''server:
  listen: "127.0.0.1:{port}"
  identifiers: {{mode: passthrough}}
  default_model_group: chat
  cache: {{enabled: false}}
  usage_db: {{enabled: false}}
  logging: {{path: "{work / 'router.jsonl'}"}}
{server_extra}admin:
  enabled: false
state_path: "{work / 'state.json'}"
providers:
  chat: {{base_url: "{upstream_url}/v1", dialect: openai-chat}}
  responses: {{base_url: "{upstream_url}/v1", dialect: openai-responses}}
  messages: {{base_url: "{upstream_url}/anthropic", dialect: anthropic}}
models:
  chat: {{strategy: static, targets: [{{provider: chat, model: synthetic-chat, tool_support: {{openai_chat: [tools, tool_choice]}}}}]}}
  responses: {{strategy: static, targets: [{{provider: responses, model: synthetic-responses, tool_support: {{openai_responses: [function, tool_choice]}}}}]}}
  messages: {{strategy: static, targets: [{{provider: messages, model: synthetic-messages, tool_support: {{anthropic_messages: [client_tools]}}, request_shape_support: {{supported_inbound_dialects: [anthropic], validation_status: passed}}}}]}}
  responses-to-chat: {{strategy: static, targets: [{{provider: chat, model: synthetic-bridge-chat, tool_support: {{openai_chat: [tools, tool_choice]}}, responses_to_chat: {{enabled: true, text: true, function_tools: true, tool_choice: true, validation_status: passed}}}}]}}
  chat-to-responses: {{strategy: static, targets: [{{provider: responses, model: synthetic-bridge-responses, tool_support: {{openai_responses: [function, tool_choice]}}, bridges: {{chat_to_responses: {{enabled: true, text: true, tools: true, tool_choice: true}}}}}}]}}
callers:
  - id: synthetic-allowed
    token_hash: {CALLER_DIGEST}
    token_id: {CALLER_ID}
    allow: [chat, responses, messages, responses-to-chat, chat-to-responses]
    # Infrastructure-only local capacity, not production budget guidance.
    # CHAT-09 intentionally reserves a 10M output cap; allow the whole suite.
    rate: &local_rate {{rpm: 2400, tpm: 100000000, concurrent: 160}}
    quota: &local_quota {{day: {{requests: 100000, tokens: 400000000}}, month: {{tokens: 8000000000}}}}
    key: &local_key {{lifetime_tokens: 40000000000}}
  - id: synthetic-denied
    token_hash: {DENIED_CALLER_DIGEST}
    token_id: {DENIED_CALLER_ID}
    allow: [chat]
    rate: *local_rate
    quota: *local_quota
    key: *local_key
'''
    config_path = work / "config.yaml"
    # GOTOOLCHAIN=local avoids re-verifying a downloaded toolchain when GOSUMDB=off.
    build_env = os.environ | {"GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local"}
    router_binary = work / "router"
    subprocess.run(
        ["go", "build", "-tags", "dev_no_license", "-o", str(router_binary), "./cmd/metrum-ai-router"],
        cwd=Path(__file__).parents[3],
        env=build_env,
        check=True,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    validator = work / "routerctl"
    subprocess.run(
        ["go", "build", "-tags", "dev_no_license", "-o", validator, "./cmd/metrum-ai-routerctl"],
        cwd=Path(__file__).parents[3], env=build_env, check=True,
    )
    write_fixture_config(config_path, config, validator, build_env)
    process = subprocess.Popen(
        [str(router_binary), "-config", "config.yaml"],
        cwd=work,
        env=build_env,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    base = f"http://127.0.0.1:{port}"
    for _ in range(100):
        try:
            if request(base, "/readyz", token=CALLER)[0] == 200:
                break
        except OSError:
            time.sleep(0.05)
    else:
        process.terminate()
        raise RuntimeError(process.stderr.read())
    config_path.unlink()
    yield {"base": base, "work": work, "validator": validator, "upstream": FakeUpstream, "server": upstream}
    process.terminate()
    process.wait(timeout=5)
    upstream.shutdown()
    thread.join(timeout=5)


@pytest.fixture(scope="session")
def router(tmp_path_factory):
    yield from _start_router(tmp_path_factory)


@pytest.fixture(scope="session")
def router_group(tmp_path_factory):
    """Same catalog with server.responses.model_identity: requested_group.

    Group names (chat, responses, messages, ...) differ from the upstream
    models (synthetic-*), so caller-facing model fields are distinguishable.
    """
    yield from _start_router(
        tmp_path_factory, "  responses: {model_identity: requested_group}\n"
    )


def spawn_router(router, work, config_text, *, ready_timeout_s=90.0, env=None):
    """Start an extra router from the session-built binary with a module-specific config.

    Reuses the binary built by the ``router`` fixture so profile-specific modules
    (usage DB, retries, limits, alternate upstreams) do not rebuild it. Returns a
    dict with ``base``, ``work``, ``port`` and ``process``; call ``stop_router``
    when done. The config file is removed once the router is ready. Metrum AI.
    """
    work = Path(work)
    work.mkdir(parents=True, exist_ok=True)
    port = unused_port()
    config_path = work / "config.yaml"
    config = config_text.replace("{port}", str(port)).rstrip()
    # API compatibility routers exercise serving APIs only. Disable the admin
    # listener so parallel instances never contend for its shared default port.
    if "\nadmin:" in "\n" + config:
        raise ValueError("api_compat spawn_router configs must not declare an admin section")
    run_env = os.environ | {"GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local"}
    if env:
        run_env |= env
    write_fixture_config(config_path, config + "\nadmin:\n  enabled: false\n", router["validator"], run_env)
    stderr_path = work / "router.stderr"
    stderr_file = stderr_path.open("w", encoding="utf-8")
    process = subprocess.Popen(
        [str(Path(router["work"]) / "router"), "-config", "config.yaml"],
        cwd=work,
        env=run_env,
        stdout=subprocess.DEVNULL,
        stderr=stderr_file,
        text=True,
    )
    base = f"http://127.0.0.1:{port}"
    deadline = time.monotonic() + ready_timeout_s
    while time.monotonic() < deadline:
        if process.poll() is not None:
            stderr_file.close()
            raise RuntimeError(stderr_path.read_text()[-4000:])
        try:
            if request(base, "/readyz", token=CALLER)[0] == 200:
                break
        except OSError:
            pass
        time.sleep(0.05)
    else:
        process.terminate()
        stderr_file.close()
        raise RuntimeError(stderr_path.read_text()[-4000:] or "router failed to become ready")
    config_path.unlink(missing_ok=True)
    return {"base": base, "work": work, "port": port, "process": process, "_stderr": stderr_file}


def stop_router(handle):
    process = handle["process"]
    if process.poll() is None:
        process.terminate()
        try:
            process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            process.kill()
            process.wait(timeout=5)
    handle["_stderr"].close()


@pytest.fixture(autouse=True)
def clear_calls(router):
    FakeUpstream.reset_state()
    yield
    assert_generated_artifacts_redacted(router)


def assert_generated_artifacts_redacted(router):
    work = Path(router["work"])
    router_binary = work / "router"
    for path in work.rglob("*"):
        if not path.is_file() or path == router_binary:
            continue
        contents = path.read_bytes()
        assert not any(value.encode() in contents for value in FORBIDDEN_ARTIFACT_VALUES)


@pytest.fixture
def api(router):
    return lambda path, payload=None, token=CALLER: request(router["base"], path, payload, token)
