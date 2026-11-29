# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Loopback model-usage meter for isolated assistant eval routers.

Use one Meter context per router. Give the router only base_url and token.
Wrap all turns of one trial in meter.trial() and collect observation.result
after the context exits. Finish or cancel the router run before the next trial.
The official API key is read from OPENAI_API_KEY in the meter process.
"""

from contextlib import contextmanager
import hmac
import http.client
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import math
import os
import secrets
import threading


TOKEN_FIELDS = ("prompt_tokens", "completion_tokens", "total_tokens")
CHAT_PATH = "/v1/chat/completions"
RESPONSES_PATH = "/v1/responses"
MAX_LINE = 1024 * 1024


def _usage(line, path):
    if not line.startswith(b"data:"):
        return None
    try:
        event = json.loads(line[5:])
    except (ValueError, UnicodeError, RecursionError):
        return None
    if not isinstance(event, dict):
        return None
    if path == RESPONSES_PATH:
        if event.get("type") not in ("response.completed", "response.incomplete", "response.failed"):
            return None
        event = event.get("response")
        if not isinstance(event, dict):
            return None
    usage = event.get("usage")
    if not isinstance(usage, dict):
        return None
    if path == RESPONSES_PATH:
        usage = {**usage, "prompt_tokens": usage.get("input_tokens"),
                 "completion_tokens": usage.get("output_tokens"),
                 "prompt_tokens_details": usage.get("input_tokens_details"),
                 "completion_tokens_details": usage.get("output_tokens_details")}
    result = {key: usage[key] for key in TOKEN_FIELDS
              if type(usage.get(key)) is int and usage[key] >= 0}
    for details, key in (("prompt_tokens_details", "cached_tokens"),
                         ("completion_tokens_details", "reasoning_tokens")):
        detail = usage.get(details)
        if isinstance(detail, dict) and type(detail.get(key)) is int and detail[key] >= 0:
            result[key] = detail[key]
    cost = usage.get("cost")
    if type(cost) in (int, float) and 0 <= cost < math.inf:
        result["cost"] = cost
        currency = usage.get("cost_currency")
        if currency in ("USD", "EUR", "GBP"):
            result["cost_currency"] = currency
    return result


class Observation:
    def __init__(self):
        self.relay_attempts = 0
        self._calls = []
        self.result = None

    def _finish(self):
        calls = self._calls
        self.result = {"requests": len(calls), "calls": calls, "relay_attempts": self.relay_attempts,
                       "transports": sorted({c.get("transport", "chat-completions") for c in calls}),
                       "reasoning_efforts": sorted({c["effort"] for c in calls if "effort" in c})}
        for key in (*TOKEN_FIELDS, "cached_tokens", "reasoning_tokens"):
            self.result[key] = (sum(call[key] for call in calls)
                                if all(key in call for call in calls) else None)
        self.result["cost"] = None
        currencies = {call.get("cost_currency") for call in calls}
        if calls and len(currencies) == 1 and all("cost" in call for call in calls):
            self.result["cost"] = sum(call["cost"] for call in calls)
            currency = currencies.pop()
            if currency:
                self.result["cost_currency"] = currency


class _Server(ThreadingHTTPServer):
    def handle_error(self, request, client_address):
        # Tracebacks from request handlers can contain client-controlled data.
        pass


class _Handler(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        meter = self.server.meter
        operator = self.headers.get_all("X-Eval-Operator-Route", [])
        if meter.backend == "external_process" and self.path in (CHAT_PATH, RESPONSES_PATH) and operator != ["operator-provider"]:
            with meter._condition:
                meter.relay_attempts += 1
                if meter._active is not None:
                    meter._active.relay_attempts += 1
            self.send_error(403)
            return
        if self.path not in (CHAT_PATH, RESPONSES_PATH):
            self.send_error(404)
            return
        if not hmac.compare_digest(self.headers.get("Authorization", "").encode(),
                                   ("Bearer " + meter.token).encode()):
            self.send_error(403)
            return
        expected = ["operator-provider"] if meter.backend == "external_process" else []
        if operator != expected:
            self.send_error(403)
            return
        lengths = self.headers.get_all("Content-Length", [])
        if (self.headers.get("Transfer-Encoding") or len(lengths) != 1
                or not lengths[0].isascii() or not lengths[0].isdigit()
                or len(lengths[0]) > 8 or int(lengths[0]) > 16 * 1024 * 1024):
            self.send_error(400)
            return
        with meter._condition:
            observation = meter._active
            if observation is None:
                self.send_error(409)
                return
            meter._pending += 1
        record = {}
        connection = None
        started = False
        try:
            self.connection.settimeout(120)
            size = int(lengths[0])
            body = self.rfile.read(size)
            if len(body) != size:
                self.send_error(400)
                return
            if getattr(observation, "file_check", None):
                marker, path = observation.file_check
                with meter._condition:
                    observation.file_counts[0] += 1
                    observation.file_counts[1] += int(marker in body)
                    pending = path.with_suffix(".pending")
                    pending.write_text(json.dumps(observation.file_counts))
                    pending.replace(path)
                if marker in body:
                    self.send_error(422)
                    return
            # Direct TLS with system certificate verification. No environment
            # proxies, user-supplied destinations, redirects, or copied headers.
            if self.path == RESPONSES_PATH:
                record["transport"] = "responses"
                try:
                    request = json.loads(body)
                    reasoning = request.get("reasoning") if isinstance(request, dict) else None
                    effort = reasoning.get("effort") if isinstance(reasoning, dict) else None
                    if effort in ("none", "minimal", "low", "medium", "high", "xhigh"):
                        record["effort"] = effort
                    del request
                except (ValueError, UnicodeError, RecursionError):
                    pass
            connection = http.client.HTTPSConnection("api.openai.com", timeout=120)
            connection.request("POST", self.path, body, {
                "Authorization": "Bearer " + meter._key,
                "Content-Type": "application/json",
                "Accept-Encoding": "identity",
            })
            del body
            response = connection.getresponse()
            record["status"] = response.status
            if 300 <= response.status < 400:
                self.send_error(502)
                return
            self.send_response(response.status)
            self.send_header("Content-Type", response.getheader("Content-Type", "application/octet-stream"))
            self.end_headers()
            started = True
            # readline keeps SSE latency low. Oversize lines pass through in
            # fragments and are excluded from parsing, including their tails.
            at_start = True
            while line := response.readline(MAX_LINE):
                if response.status == 200 and at_start and line.endswith(b"\n"):
                    usage = _usage(line, self.path)
                    if usage is not None:
                        for key in (*TOKEN_FIELDS, "cached_tokens", "reasoning_tokens", "cost", "cost_currency"):
                            record.pop(key, None)
                        record.update(usage)
                at_start = line.endswith(b"\n")
                self.wfile.write(line)
        except (OSError, http.client.HTTPException):
            if not started:
                self.send_error(502)
        finally:
            if connection is not None:
                connection.close()
            with meter._condition:
                observation._calls.append(record)
                meter._pending -= 1
                meter._condition.notify_all()


class Meter:
    def __init__(self, backend="embedded"):
        self.backend = backend
        self.relay_attempts = 0
        self.token = secrets.token_urlsafe(32)
        self._condition = threading.Condition()
        self._active = None
        self._pending = 0
        self._ending = False

    def __enter__(self):
        self._key = os.environ["OPENAI_API_KEY"]
        self._server = _Server(("127.0.0.1", 0), _Handler)
        self._server.meter = self
        self.base_url = f"http://127.0.0.1:{self._server.server_port}/v1"
        self._thread = threading.Thread(target=self._server.serve_forever, daemon=True)
        self._thread.start()
        return self

    def __exit__(self, *args):
        self._server.shutdown()
        self._thread.join()
        self._server.server_close()
        self._key = None

    @contextmanager
    def trial(self, file_marker=None, counts_path=None):
        observation = Observation()
        observation.file_check = (file_marker.encode(), counts_path) if file_marker is not None else None
        observation.file_counts = [0, 0]
        with self._condition:
            if self._active is not None or self._ending:
                raise RuntimeError("A trial is already active on this meter")
            self._active = observation
        try:
            yield observation
        finally:
            with self._condition:
                self._active = None
                self._ending = True
                self._condition.wait_for(lambda: self._pending == 0)
                observation._finish()
                self._ending = False
