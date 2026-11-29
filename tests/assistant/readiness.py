# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Authenticated readiness of the fresh loopback example before trial admission."""
import base64
import http.client
import json
import time
from urllib.parse import urlsplit


RUNTIME_MODES = {"embedded":"embedded-go", "external_process":"external-rpc"}


class ReadinessFailure(Exception):
    """Only bounded diagnostic codes cross into trial recordings."""


def wait_for_assistant(root, username, password, timeout=60, expected_backend=None):
    url = urlsplit(root)
    if url.scheme != "http" or url.hostname != "127.0.0.1" or url.username or url.password:
        raise ValueError("Readiness requires the loopback fixture")
    auth = base64.b64encode(f"{username}:{password}".encode()).decode("ascii")
    headers = {"Authorization": "Basic " + auth, "Cache-Control": "no-store"}
    deadline = time.monotonic() + timeout

    def get(path):
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise ReadinessFailure("browser-readiness-timeout")
        connection = http.client.HTTPConnection(url.hostname, url.port, timeout=min(5, remaining))
        try:
            connection.request("GET", path, headers=headers)
            response = connection.getresponse()
            data = response.read(65537)
            if len(data) > 65536:
                raise ReadinessFailure("browser-readiness-response")
            return response.status, data
        except TimeoutError:
            raise ReadinessFailure("browser-readiness-timeout") from None
        except (OSError, http.client.HTTPException):
            raise ReadinessFailure("browser-readiness-transport") from None
        finally:
            connection.close()

    def object_body(body):
        try:
            value = json.loads(body)
        except (ValueError, UnicodeError):
            value = None
        if not isinstance(value, dict):
            raise ReadinessFailure("browser-readiness-response")
        return value

    delay = 1
    while True:
        status, body = get(url.path.rstrip("/") + "/api/assistant/info")
        if status == 200:
            info = object_body(body)
            runtime = info.get("runtime", {})
            if not isinstance(runtime, dict) or ("state" in runtime and runtime["state"] != "ready"):
                raise ReadinessFailure("browser-readiness-state")
            if expected_backend and runtime.get("mode") != RUNTIME_MODES[expected_backend]:
                raise ReadinessFailure("browser-readiness-state")
            agents = info.get("agents")
            if not isinstance(agents, dict) or not isinstance(agents.get("default"), dict):
                raise ReadinessFailure("browser-readiness-agent")
            break
        runtime = object_body(body).get("runtime") if status == 202 else None
        if not isinstance(runtime, dict) or runtime.get("state") != "starting":
            raise ReadinessFailure("browser-readiness-discovery")
        time.sleep(max(0, min(delay, deadline - time.monotonic())))
        delay = min(delay * 2, 4)

    status, body = get("/admin/auth/me")
    identity = object_body(body) if status == 200 else {}
    if (identity.get("ok") is not True or identity.get("source") not in ("basic", "oidc_session")
            or not isinstance(identity.get("subject"), str) or not identity["subject"].strip()):
        raise ReadinessFailure("browser-readiness-identity")
