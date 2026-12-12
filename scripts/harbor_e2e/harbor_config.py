# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Router configuration for the Harbor matrix.

Two model groups, one per API style, both translating across dialects so the
same task set can be exercised direct and routed. Prices are list-rate labels
from the operator config; the relay and the router do the metering.
"""
from __future__ import annotations

import base64
import hashlib
import secrets
from pathlib import Path

GPT_MODEL = "gpt-4.1-mini"
CLAUDE_MODEL = "claude-haiku-4-5-20251001"
ROUTER_TOKEN_CONTAINER_PATH = "/run/harbor-e2e/router-token"  # noqa: S105  # nosec B105  # This is a container mount path.


def router_token_bind_mount(source: Path) -> dict[str, str | bool]:
    return {
        "type": "bind",
        "source": str(source),
        "target": ROUTER_TOKEN_CONTAINER_PATH,
        "read_only": True,
    }


def caller_tokens() -> dict[tuple[str, str], str]:
    """Per-lane caller tokens; the adapter writes one into the tmpfs file per job."""
    return {(style, group): f"rtr_harbor_{style}_{group}_secret" for style in ("openai-responses", "anthropic-messages") for group in ("gpt", "claude")}


def make_config(work: Path, router_port: int, relay_port: int, relay_host: str = "172.17.0.1", upstream_base: str | None = None) -> str:
    callers = []
    for (style, group), token in caller_tokens().items():
        token_id = token.rsplit("_", 1)[0]
        salt = secrets.token_bytes(32)
        derived = hashlib.pbkdf2_hmac("sha3_512", token.encode(), salt, 20000, 64)
        encode = lambda value: base64.urlsafe_b64encode(value).decode().rstrip("=")
        verifier = f"pbkdf2-sha3-512:i=20000:{encode(salt)}:{encode(derived)}"
        callers.append(
            f"  - id: {style}-{group}\n"
            f'    token_hash: "{verifier}"\n'
            f'    token_id: "{token_id}"\n'
            "    allow: [gpt, claude]\n"
            "    rate: {rpm: 2400, tpm: 100000000, concurrent: 10}\n"
            "    quota: {day: {requests: 500, tokens: 2000000}, month: {tokens: 4000000}}\n"
            "    key: {lifetime_tokens: 4000000}"
        )
    target_tools = (
        "tool_support: {openai_responses: [function, tool_choice], openai_chat: [tools, tool_choice], "
        "anthropic_messages: [client_tools, tool_choice]}"
    )
    shape = "request_shape_support: {supported_inbound_dialects: [openai-chat, openai-responses, anthropic], validation_status: passed}"
    bridge = "bridges: {chat_to_responses: {enabled: true, text: true, tools: true, tool_choice: true, parallel_tool_calls: true, streaming: true}, responses_to_chat: {enabled: true, text: true, tools: true, tool_choice: true, streaming: true}}"
    openai_base = f"{upstream_base}/openai/v1" if upstream_base else f"http://{relay_host}:{relay_port}/openai/v1"
    anthropic_base = f"{upstream_base}/anthropic" if upstream_base else f"http://{relay_host}:{relay_port}/anthropic"
    return f"""server:
  listen: "0.0.0.0:{router_port}"
  identifiers: {{mode: passthrough}}
  default_model_group: gpt
  cache: {{enabled: false}}
  usage_db: {{enabled: true, driver: sqlite, path: "{work / 'usage.sqlite'}", migration_policy: auto-safe}}
  logging: {{path: "{work / 'router.jsonl'}"}}
state_path: "{work / 'state.json'}"
providers:
  openai_direct: {{base_url: "{openai_base}", dialect: openai-responses, api_key: "synthetic-upstream"}}
  anthropic_direct: {{base_url: "{anthropic_base}", dialect: anthropic, api_key: "synthetic-upstream"}}
models:
  gpt:
    strategy: static
    targets:
      - provider: openai_direct
        model: {GPT_MODEL}
        force_store_false: true
        input_price_per_million_usd: 0.15
        output_price_per_million_usd: 0.6
        {target_tools}
        {shape}
        {bridge}
  claude:
    strategy: static
    targets:
      - provider: anthropic_direct
        model: {CLAUDE_MODEL}
        input_price_per_million_usd: 1.0
        output_price_per_million_usd: 5.0
        {target_tools}
        {shape}
        {bridge}
callers:
""" + "\n".join(callers) + "\n"
