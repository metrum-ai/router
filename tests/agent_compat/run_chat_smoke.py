#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

"""Run pinned agent clients through a local router and scripted Chat upstream.

No provider calls or credentials: the only generated tool operation writes a
fixed file in a disposable working directory. Unimplemented matrix cells must
not be inferred from this smoke.
"""
from __future__ import annotations

import base64
import hashlib
import json
import os
import signal
import subprocess
import sys
import tempfile
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
PI = ROOT / "tests/agent_compat/node_modules/.bin/pi"
TOKEN_ID = "rtr_agent_compat_local_test"  # noqa: S105  # nosec B105  # Public caller lookup ID; authentication uses the separate token verifier.
TOKEN = TOKEN_ID + "_secret"
_SALT = b"agent-compat-test-salt16"
_KEY = hashlib.pbkdf2_hmac("sha3_512", TOKEN.encode(), _SALT, 10000, 64)
_b64 = lambda value: base64.urlsafe_b64encode(value).decode().rstrip("=")
DIGEST = f"pbkdf2-sha3-512:i=10000:{_b64(_SALT)}:{_b64(_KEY)}"


def has_strict_json_schema(body: dict) -> bool:
    """Check the bounded fixture's response format, not unrelated metadata."""
    output = body.get("response_format")
    if not isinstance(output, dict) or not isinstance(output.get("json_schema"), dict):
        return False
    spec = output["json_schema"]
    schema = spec.get("schema")
    if not isinstance(schema, dict) or not isinstance(schema.get("properties"), dict):
        return False
    fields = schema["properties"]
    if not all(isinstance(fields.get(name), dict) for name in ("status", "count")):
        return False
    required = schema.get("required")
    if not isinstance(required, list) or not all(isinstance(item, str) for item in required):
        return False
    return (output.get("type") == "json_schema" and spec.get("strict") is True
            and schema.get("type") == "object" and schema.get("additionalProperties") is False
            and set(required) == {"status", "count"}
            and set(fields) == {"status", "count"}
            and fields.get("status", {}).get("type") == "string"
            and fields.get("count", {}).get("type") == "integer")


class Mock(BaseHTTPRequestHandler):
    calls: list[dict] = []
    errors: list[str] = []
    parallel = False
    strict_json = False

    def log_message(self, *_args):
        pass

    def do_POST(self):
        if self.path != "/v1/chat/completions":
            self.send_error(404)
            return
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        Mock.calls.append(body)
        index = len(Mock.calls)
        if not body.get("stream") or index > 2:
            Mock.errors.append("unexpected stream flag or extra request")
            self.send_error(400)
            return
        if Mock.strict_json and not has_strict_json_schema(body):
            Mock.errors.append("strict JSON response schema was not preserved")
            self.send_error(400)
            return
        if index == 1:
            tool_names = {tool.get("function", {}).get("name") for tool in body.get("tools", [])}
            if "write" not in tool_names:
                Mock.errors.append("client did not declare write tool")
                self.send_error(400)
                return
            specs = [("call_write", "result.txt", "tool-result-42\n")]
            if Mock.parallel:
                specs.append(("call_write_2", "result2.txt", "tool-result-43\n"))
            arguments = [json.dumps({"path": path, "content": content}, separators=(",", ":")) for _, path, content in specs]
            splits = [len(arg) // 2 for arg in arguments]
            frames = [
                {"role": "assistant", "tool_calls": [{"index": n, "id": call_id, "type": "function", "function": {"name": "write", "arguments": arguments[n][:splits[n]]}} for n, (call_id, _, _) in enumerate(specs)]},
                {"tool_calls": [{"index": n, "function": {"arguments": arguments[n][splits[n]:]}} for n in range(len(specs))]},
            ]
            finish = "tool_calls"
        else:
            expected_ids = {"call_write", "call_write_2"} if Mock.parallel else {"call_write"}
            results = [m for m in body.get("messages", []) if m.get("role") == "tool" and m.get("tool_call_id") in expected_ids]
            if len(results) != len(expected_ids) or {m.get("tool_call_id") for m in results} != expected_ids or any(not m.get("content") for m in results):
                Mock.errors.append("tool-result continuations not forwarded")
                self.send_error(400)
                return
            if Mock.strict_json:
                frames = [{"role": "assistant", "content": '{"status":"comp'},
                          {"content": 'leted","count":42}'}]
            else:
                frames = [{"role": "assistant", "content": "Completed."}]
            finish = "stop"
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream")
        self.end_headers()
        for delta in frames:
            chunk = {"id": "chatcmpl_mock", "object": "chat.completion.chunk", "created": 1, "model": "synthetic-chat", "choices": [{"index": 0, "delta": delta, "finish_reason": None}]}
            self.wfile.write(("data: " + json.dumps(chunk) + "\n\n").encode())
            self.wfile.flush()
        chunk = {"id": "chatcmpl_mock", "object": "chat.completion.chunk", "created": 1, "model": "synthetic-chat", "choices": [{"index": 0, "delta": {}, "finish_reason": finish}]}
        self.wfile.write(("data: " + json.dumps(chunk) + "\n\ndata: [DONE]\n\n").encode())
        self.wfile.flush()


def free_port():
    import socket
    with socket.socket() as sock:
        sock.bind(("127.0.0.1", 0))
        return sock.getsockname()[1]


def runtime_environment():
    env = {"PATH": os.environ["PATH"], "HOME": os.environ["HOME"], "GOPROXY": "off", "GOSUMDB": "off", "GOTOOLCHAIN": "local"}
    # setup-python on CI may need this to load its shared libpython.
    if "LD_LIBRARY_PATH" in os.environ:
        env["LD_LIBRARY_PATH"] = os.environ["LD_LIBRARY_PATH"]
    return env


def main():
    # Let cancellation unwind subprocess and router cleanup.
    def interrupted(_signum, _frame):
        raise KeyboardInterrupt

    signal.signal(signal.SIGTERM, interrupted)
    client = sys.argv[1] if len(sys.argv) > 1 else "pi"
    depth = int(sys.argv[2]) if len(sys.argv) > 2 else 1
    scenario = sys.argv[3] if len(sys.argv) > 3 else "single"
    if scenario not in {"single", "parallel", "strict-json"}:
        raise SystemExit("scenario must be single, parallel, or strict-json")
    if scenario == "strict-json" and client != "openai-agents":
        raise SystemExit("strict-json currently supports openai-agents only")
    Mock.parallel = scenario == "parallel"
    Mock.strict_json = scenario == "strict-json"
    if depth < 0 or depth > 8:
        raise SystemExit("depth must be between 0 and 8")
    if client not in {"pi", "langgraph", "openai-agents"}:
        raise SystemExit("client must be pi, langgraph, or openai-agents")
    if client == "pi" and not PI.is_file():
        raise SystemExit("install pinned client with npm ci --ignore-scripts --prefix tests/agent_compat")
    Mock.calls.clear()
    Mock.errors.clear()
    upstream = ThreadingHTTPServer(("127.0.0.1", 0), Mock)
    thread = threading.Thread(target=upstream.serve_forever, daemon=True)
    thread.start()
    try:
        with tempfile.TemporaryDirectory(prefix="router-agent-compat-") as tmp:
            work = Path(tmp)
            env = runtime_environment()
            binary = work / "router"
            subprocess.run(["go", "build", "-o", str(binary), "./cmd/metrum-ai-router"], cwd=ROOT, env=env, check=True)
            ports = []
            while len(ports) < depth:
                candidate = free_port()
                if candidate != upstream.server_port and candidate not in ports:
                    ports.append(candidate)
            port = ports[-1] if ports else upstream.server_port
            env["AGENT_COMPAT_NEXT_TOKEN"] = TOKEN
            for index, hop_port in enumerate(ports):
                upstream_port = upstream.server_port if index == 0 else ports[index - 1]
                target_model = "synthetic-chat" if index == 0 else "chat"
                config = f'''server:
  listen: "127.0.0.1:{hop_port}"
  identifiers: {{mode: passthrough}}
  default_model_group: chat
  cache: {{enabled: false}}
  usage_db: {{enabled: false}}
  logging: {{path: "{work / f'router-{index}.jsonl'}"}}
admin: {{enabled: false}}
state_path: "{work / f'state-{index}.json'}"
providers:
  mock: {{base_url: "http://127.0.0.1:{upstream_port}/v1", dialect: openai-chat, api_key: "${{AGENT_COMPAT_NEXT_TOKEN}}", api_key_env: AGENT_COMPAT_NEXT_TOKEN}}
models:
  chat: {{strategy: static, targets: [{{provider: mock, model: {target_model}, tool_support: {{openai_chat: [tools, tool_choice, structured_outputs]}}}}]}}
callers:
  - id: agent-compat
    token_hash: "{DIGEST}"
    token_id: "{TOKEN_ID}"
    allow: [chat]
    rate: {{rpm: 2400, tpm: 100000000, concurrent: 160}}
    quota: {{day: {{requests: 100000, tokens: 400000000}}, month: {{tokens: 8000000000}}}}
    key: {{lifetime_tokens: 40000000000}}
'''
                (work / f"config-{index}.yaml").write_text(config, encoding="utf-8")
            agent_dir = work / "agent"
            agent_dir.mkdir()
            models = {"providers": {"router-compat": {"baseUrl": f"http://127.0.0.1:{port}/v1", "api": "openai-completions", "apiKey": TOKEN, "models": [{"id": "chat", "name": "Synthetic", "reasoning": False, "input": ["text"], "contextWindow": 16384, "maxTokens": 512, "cost": {"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0}}]}}}
            (agent_dir / "models.json").write_text(json.dumps(models), encoding="utf-8")
            stderr_path = work / "router.stderr"
            with stderr_path.open("w", encoding="utf-8") as stderr:
                routers = []
                try:
                    from urllib.request import urlopen
                    import time
                    for index, hop_port in enumerate(ports):
                        router = subprocess.Popen([str(binary), "-config", f"config-{index}.yaml"], cwd=work, env=env, stdout=stderr, stderr=stderr)
                        routers.append(router)
                        deadline = time.monotonic() + 60
                        while time.monotonic() < deadline:
                            if router.poll() is not None:
                                raise RuntimeError(f"router {index} exited before readiness")
                            try:
                                if urlopen(f"http://127.0.0.1:{hop_port}/readyz", timeout=1).status == 200:
                                    break
                            except OSError:
                                time.sleep(0.05)
                        else:
                            raise RuntimeError(f"router {index} did not become ready")
                    child_env = env | {"HOME": str(work), "PI_CODING_AGENT_DIR": str(agent_dir), "ROUTER_BASE_URL": f"http://127.0.0.1:{port}/v1", "ROUTER_CALLER_TOKEN": TOKEN, "AGENT_COMPAT_SCENARIO": scenario}
                    if client == "pi":
                        command = [str(PI), "--provider", "router-compat", "--model", "chat", "--mode", "json", "--tools", "write", "--no-extensions", "--no-mcp", "--no-context-files", "--no-skills", "--no-prompt-templates", "--no-themes", "--no-session", "--no-approve", "--offline", "Write the requested file and finish."]
                    else:
                        command = [sys.executable, str(ROOT / "tests/agent_compat/sdk_client.py"), client]
                    run = subprocess.run(command, cwd=work, env=child_env, capture_output=True, text=True, timeout=90)
                    if run.returncode:
                        raise RuntimeError(f"{client} failed ({run.returncode}): {run.stderr[-1500:]}\n{run.stdout[-1500:]}")
                    if client == "pi":
                        events = [json.loads(line) for line in run.stdout.splitlines() if line.strip()]
                        completed = [e for e in events if e.get("type") == "tool_execution_end" and e.get("toolName") == "write" and not e.get("isError")]
                        if len(completed) != (2 if Mock.parallel else 1):
                            raise RuntimeError(f"pi did not report all successful write tool executions; events={run.stdout[-4000:]}; mock errors={Mock.errors}; mock calls={len(Mock.calls)}")
                    elif "agent tool loop complete" not in run.stdout:
                        raise RuntimeError(f"{client} did not report successful tool execution")
                    if (work / "result.txt").read_text(encoding="utf-8") != "tool-result-42\n":
                        raise RuntimeError("generated file content did not match")
                    if Mock.parallel and (work / "result2.txt").read_text(encoding="utf-8") != "tool-result-43\n":
                        raise RuntimeError("second generated file content did not match")
                    if Mock.errors or len(Mock.calls) != 2:
                        raise RuntimeError(f"mock errors={Mock.errors}, calls={len(Mock.calls)}")
                    print(f"PASS: {client} / OpenAI Chat / same dialect / depth {depth} / {scenario}: streamed tool call and tool-result continuation")
                finally:
                    for router in reversed(routers):
                        if router.poll() is None:
                            router.terminate()
                    for router in reversed(routers):
                        try:
                            router.wait(timeout=5)
                        except subprocess.TimeoutExpired:
                            router.kill()
                            router.wait(timeout=5)
    finally:
        upstream.shutdown()
        upstream.server_close()
        thread.join(timeout=5)


if __name__ == "__main__":
    main()
