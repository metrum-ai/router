# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Exercise real operator Pi credential loading against a meter with a canned upstream."""
import io
import json
import os
from pathlib import Path
import subprocess
import sys
import tempfile
from unittest.mock import patch

from meter import Meter
from operator_pi import operator_env


def reply():
    output = {"type":"output_text", "text":"OK", "annotations":[]}
    item = {"id":"m1", "type":"message", "role":"assistant", "status":"completed", "content":[output]}
    usage = {"input_tokens":4, "output_tokens":2, "total_tokens":6}
    events = [
        {"type":"response.created", "response":{"id":"r", "status":"in_progress"}},
        {"type":"response.output_item.added", "output_index":0, "item":dict(item,content=[])},
        {"type":"response.content_part.added", "output_index":0, "content_index":0, "part":dict(output,text="")},
        {"type":"response.output_text.delta", "output_index":0, "content_index":0, "delta":"OK"},
        {"type":"response.output_item.done", "output_index":0, "item":item},
        {"type":"response.completed", "response":{"id":"r","status":"completed","output":[item],"usage":usage}},
    ]
    body = io.BytesIO(b"".join(b"data: "+json.dumps(event).encode()+b"\n\n" for event in events))
    body.status = 200
    body.getheader = lambda *args: "text/event-stream"
    return body


def check_operator(cli):
    with tempfile.TemporaryDirectory(prefix="operator-auth-") as name, \
            patch.dict(os.environ, {"OPENAI_API_KEY":"mock-upstream"}), \
            patch("meter.http.client.HTTPSConnection") as upstream, Meter("external_process") as meter:
        upstream.return_value.getresponse.side_effect = reply
        root = Path(name)
        env = {"HOME":name, "PI_OFFLINE":"1", **operator_env(root,meter)}
        cmd = [cli,"--provider","openai","--model","gpt-6-luna","--no-tools","--no-extensions",
               "--no-mcp","--no-context-files","--no-skills","--no-session","--offline","-p","Reply OK"]
        with meter.trial() as positive:
            first = subprocess.run(cmd, env=env, cwd=root, capture_output=True, timeout=45)
        (root/"operator-agent/auth.json").unlink()
        with meter.trial() as negative:
            second = subprocess.run(cmd, env=env, cwd=root, capture_output=True, timeout=45)
        if (first.returncode != 0 or first.stdout.strip() != b"OK" or
            positive.result["requests"] != 1 or positive.result["total_tokens"] != 6 or
            second.returncode == 0 or negative.result["requests"] or meter.relay_attempts):
            raise ValueError("Operator credential or direct-route preflight failed")
        return {"authenticated_requests":1, "missing_auth_rejected":True, "missing_auth_requests":0,
                "router_relay_requests":0}


if __name__ == "__main__":
    print(json.dumps(check_operator(Path(sys.argv[1]).resolve(strict=True))))
