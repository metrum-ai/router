# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Check the example's scoped read surface on a running local external-Pi router."""
import base64
from http.cookiejar import CookieJar
import json
import os
from urllib.request import HTTPCookieProcessor, Request, build_opener


def verify(port, password):
    origin = f"http://127.0.0.1:{int(port)}"
    client = build_opener(HTTPCookieProcessor(CookieJar()))
    headers = {"Origin": origin, "Content-Type": "application/json",
               "Authorization": "Basic " + base64.b64encode(("admin:" + password).encode()).decode()}

    def call(path, body=None):
        data = None if body is None else json.dumps(body).encode()
        request = Request(origin + "/admin/api/assistant/" + path, data=data, headers=headers)
        with client.open(request, timeout=10) as response:
            return json.load(response)

    runtime = call("info")["runtime"]
    assert runtime["mode"] == "external-rpc" and runtime["state"] == "ready", "external Pi readiness"
    headers["X-CSRF-Token"] = call("csrf")["csrf_token"]
    for name, args, value in [
        ("getAdminClientAccessReview", {}, "demo-automation"),
        ("listModelCatalog", {}, "gpt-6-luna"),
        ("getConfigGroup", {"group": "analysis"}, "weighted"),
        ("listPolicySets", {}, "active"),
    ]:
        result = call("sandbox/read", {"name": name, "args": args})
        assert value in json.dumps(result), f"{name} missing fixture evidence"
        print(f"PASS {name}")


if __name__ == "__main__":
    verify(os.environ["PORT"], os.environ["ASSISTANT_TEST_PASSWORD"])
