# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Seed the example's migrated usage.sqlite, with seven days of hourly usage and measured cache outcomes."""

import sqlite3
from contextlib import closing
from datetime import datetime, timedelta, timezone
from pathlib import Path


def _insert(db, table, fields):
    columns = ", ".join(fields)
    placeholders = ", ".join("?" for _ in fields)
    db.execute(f"INSERT INTO {table} ({columns}) VALUES ({placeholders})", tuple(fields.values()))


def seed_history(path, now=None, *, scoped_witness=False):
    """Refresh only fixture-owned records, atomically. now is an aware reference clock."""
    now = now or datetime.now(timezone.utc)
    if now.utcoffset() is None:
        raise ValueError("history reference time requires a timezone")
    anchor = now.astimezone(timezone.utc).replace(second=0, microsecond=0)
    uri = Path(path).resolve().as_uri() + "?mode=rw"
    with closing(sqlite3.connect(uri, uri=True)) as db, db:
        db.execute("BEGIN IMMEDIATE")
        for hour in range(7 * 24):
            request_id = f"assistant-fixture-history-{hour:03d}"
            sample = anchor - timedelta(hours=hour, minutes=30)
            if hour == 0:
                # Keep a visible event today even when the trial starts just after midnight UTC.
                sample = max(sample, anchor.replace(hour=0, minute=0))
            ts = sample.strftime("%Y-%m-%dT%H:%M:%S.000000000Z")
            scenario = hour % 6
            caller = ("writer", "analyst", "reviewer")[hour % 3]
            group, model = ("summary", "demo-small") if hour % 2 == 0 else ("analysis", "demo-large")
            fallback = scenario == 2
            provider = "mock-backup" if fallback or scenario == 1 else "mock"
            status = {4: 503, 5: 403}.get(scenario, 200)
            error = {503: "upstream_unavailable", 403: "policy-denied"}.get(status, "")
            attempts = 0 if status == 403 else 1 + int(fallback)
            inputs, outputs = (1000, 250) if status == 200 else (0, 0)
            in_rate, out_rate = (1, 4) if group == "summary" else (2, 8)
            in_cost = inputs * in_rate / 1_000_000
            out_cost = outputs * out_rate / 1_000_000
            identity = dict(caller_id=caller, caller_user="demo-user", caller_project="demo",
                            caller_environment="prod", token_id=f"rtr_demo_{caller}")
            if scoped_witness and hour == 4:
                # The scoped viewer must never see this provider or its failed request.
                identity.update(caller_id="exhausted", caller_user="casey", caller_project="research",
                                caller_environment="staging", token_id="rtr_demo_exhausted")
                provider = "fixture-foreign-provider"
            common = dict(request_id=request_id, ts=ts)
            for table in ("request_attempts", "request_usage"):
                db.execute(f"DELETE FROM {table} WHERE request_id=?", (request_id,))
            measured_miss = scenario in (0, 1)
            usage = dict(
                **common, **identity, client="assistant-fixture", inbound_dialect="openai-chat",
                requested_model=group, resolved_group=group, strategy="static",
                target_provider=provider if attempts else "", target_model=model if attempts else "",
                target_dialect="openai-chat" if attempts else "", stream=False, cache="miss" if measured_miss else "bypass",
                status=status, attempts=attempts, fallback_used=fallback, latency_ms=20 * attempts,
                input_tokens=inputs, output_tokens=outputs, total_tokens=inputs + outputs,
                cache_enabled=measured_miss, cache_items=0, cache_bytes=0, cache_max_bytes=0,
                cache_occupancy_pct=0, quota_state="", key_state="active", error=error,
                input_price_per_million_usd=in_rate, output_price_per_million_usd=out_rate,
                input_cost_usd=in_cost, output_cost_usd=out_cost, total_cost_usd=in_cost + out_cost,
                cost_list_usd=in_cost + out_cost, cost_billed_usd=in_cost + out_cost,
                pricing_source="config", usage_source="provider")
            timing = {}
            if status == 200:
                upstream_ms, downstream_ms = (8, 4) if hour % 2 == 0 else (10, 5)
                for side, duration in (("upstream", upstream_ms), ("downstream", downstream_ms)):
                    timing[side+"_duration_ms"] = duration
                    timing[side+"_output_tokens_per_sec"] = outputs * 1000 / duration
                    timing[side+"_total_tokens_per_sec"] = (inputs + outputs) * 1000 / duration
            _insert(db, "request_usage", {**usage, **timing})
            if scenario == 1:
                # A cache-served repeat in the same bucket has no upstream attempt or billed usage.
                hit_id = request_id + "-cache-hit"
                db.execute("DELETE FROM request_usage WHERE request_id=?", (hit_id,))
                _insert(db, "request_usage", dict(usage, request_id=hit_id, cache="hit", attempts=0,
                    latency_ms=1, input_tokens=0, output_tokens=0, total_tokens=0, input_cost_usd=0,
                    output_cost_usd=0, total_cost_usd=0, cost_billed_usd=0, usage_source="cache"))
            for index in range(1, attempts + 1):
                retry = fallback and index == 1
                code = 503 if retry else status
                _insert(db, "request_attempts", dict(
                    **common, attempt_index=index, provider="mock" if retry else provider, model=model,
                    dialect="openai-chat", endpoint_host="localhost", duration_ms=20, status_code=code,
                    error_class="upstream_unavailable" if code == 503 else "", error_message="",
                    retryable=code == 503, timed_out=False, client_canceled=False,
                    selected=code == 200, fallback_reason="upstream_unavailable" if retry else "",
                    request_bytes=100, response_bytes=160, attempt_timeout_ms=5000))
            # Preserve the event ID across refreshes (used by security report drill-down).
            event = db.execute("SELECT id FROM security_access_events WHERE request_id=?",
                               (request_id,)).fetchone()
            if event:
                db.execute("UPDATE security_access_events SET ts=?, ip_version=4 WHERE id=?", (ts, event[0]))
            else:
                _insert(db, "security_access_events", dict(
                    **common, **identity, event_type="api_authz_failed" if status == 403 else "api_request",
                    surface="v1_chat_completions", http_method="POST", path_template="/v1/chat/completions",
                    status_code=status, outcome={200: "allowed", 403: "forbidden", 503: "error"}[status],
                    reason_code=error, auth_subject=f"caller:{caller}", auth_source="caller_token",
                    admin_subject="", admin_domain="", client="assistant-fixture", user_agent_family="",
                    ip_address="192.0.2.10", ip_version=4, ip_source="remote_addr",
                    trusted_proxy_applied=False, request_is_private=False, request_is_loopback=False,
                    request_is_reserved=True, model_group=group, requested_model=group, resolved_group=group,
                    input_tokens=inputs, output_tokens=outputs, total_tokens=inputs + outputs))
