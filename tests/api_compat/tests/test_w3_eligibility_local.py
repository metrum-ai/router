# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

"""Exercise eligibility defaults, explicit opt-out, and routerctl migration."""

import json
import subprocess
from http.server import BaseHTTPRequestHandler
from urllib.error import HTTPError
from urllib.request import Request, urlopen

import pytest

from conftest import CALLER, CALLER_DIGEST, CALLER_ID, spawn_router, stop_router, write_fixture_config
from harness.scripted_upstream import start_fake_upstream


@pytest.fixture
def anthropic_upstream():
    calls = []

    class Upstream(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_POST(self):
            body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
            calls.append((dict(self.headers), body))
            content = [{'type': 'text', 'text': 'continued'}]
            if body.get('tools') and len(body['messages']) == 1:
                content = [{'type': 'tool_use', 'id': 'toolu_local', 'name': 'write_file',
                            'input': {'path': 'proof.txt', 'content': 'W3 tool continuation'}}]
            raw = json.dumps({'id': 'msg_local', 'type': 'message', 'role': 'assistant',
                              'model': body['model'], 'content': content,
                              'stop_reason': 'tool_use' if content[0]['type'] == 'tool_use' else 'end_turn',
                              'usage': {'input_tokens': 5, 'output_tokens': 5}}).encode()
            self.send_response(200)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(raw)))
            self.end_headers()
            self.wfile.write(raw)

    server, thread, url = start_fake_upstream(Upstream)
    try:
        yield url, calls
    finally:
        server.shutdown()
        server.server_close()
        thread.join()


def test_w3_eligibility(router, tmp_path, anthropic_upstream):
    upstream_url, calls = anthropic_upstream
    work = tmp_path
    ctl = router['validator']
    config = f'''server:
  listen: "127.0.0.1:{{port}}"
  identifiers: {{mode: passthrough}}
  cache: {{enabled: false}}
  usage_db: {{enabled: false}}
  logging: {{path: "{work}/requests.jsonl"}}
state_path: "{work}/state.json"
providers:
  anth: {{dialect: anthropic, base_url: "{upstream_url}/anthropic"}}
models:
  plain:
    strategy: static
    targets:
      - {{provider: anth, model: plain, tool_support: {{anthropic_messages: [client_tools]}}, allowed_betas: [context-management-2025-06-27]}}
  think:
    strategy: static
    targets:
      - {{provider: anth, model: unsupported}}
      - {{provider: anth, model: reasoning, reasoning: {{supported: true, mode: opt_in, control: token_budget}}}}
callers:
  - id: local
    token_hash: {CALLER_DIGEST}
    token_id: {CALLER_ID}
    rate: {{rpm: 2400, tpm: 100000000, concurrent: 160}}
    quota: {{unlimited: true}}
    allow: [plain, think]
'''

    def post(payload, beta='', chat=False):
        req = Request(handle['base'] + ('/v1/chat/completions' if chat else '/anthropic/v1/messages'),
                      data=json.dumps(payload).encode(), headers={'Authorization': 'Bearer '+CALLER,
                      'Content-Type': 'application/json', 'anthropic-beta': beta})
        try:
            with urlopen(req, timeout=10) as r:
                return r.status, json.loads(r.read())
        except HTTPError as e:
            return e.code, json.loads(e.read())

    handle = spawn_router(router, work / 'default', config)
    try:
        payload = {'model': 'plain', 'max_tokens': 64, 'messages': [{'role': 'user', 'content': 'hi'}]}
        assert post(payload, chat=True)[0] == 200
        assert post(payload, 'blocked')[0] == 200
        assert not any(k.lower() == 'anthropic-beta' for k in calls[-1][0])
        gated = payload | {'context_management': {'edits': []}}
        before = len(calls)
        status, body = post(gated)
        assert status == 400 and 'context_management' in json.dumps(body), body
        assert len(calls) == before
        assert post(gated, 'blocked,context-management-2025-06-27')[0] == 200
        headers = {k.lower(): v for k, v in calls[-1][0].items()}
        assert headers['anthropic-beta'] == 'context-management-2025-06-27'
        status, body = post(payload | {'model': 'think', 'thinking': {'type': 'adaptive'}})
        assert status == 200, body
        assert calls[-1][1]['model'] == 'reasoning'
        # A tool-using client creates a file, then continues with a tool result.
        tool = {'name': 'write_file', 'description': 'write a file', 'input_schema': {'type': 'object'}}
        status, body = post(payload | {'tools': [tool]})
        assert status == 200, body
        use = body['content'][0]
        (work / use['input']['path']).write_text(use['input']['content'])
        continuation = payload | {'tools': [tool], 'messages': payload['messages'] + [
            {'role': 'assistant', 'content': body['content']},
            {'role': 'user', 'content': [{'type': 'tool_result', 'tool_use_id': use['id'], 'content': 'written'}]}]}
        status, body = post(continuation)
        assert status == 200 and body['content'][0]['text'] == 'continued', body
        assert (work / 'proof.txt').read_text() == 'W3 tool continuation'
    finally:
        stop_router(handle)
        warnings = (handle['work'] / 'router.stderr').read_text()
    assert warnings.count('relies on eligibility.implicit_openai_to_anthropic') == 3, warnings
    flag_off = config + '\neligibility: {implicit_openai_to_anthropic: false}\n'
    handle = spawn_router(router, work / 'flag-off', flag_off)
    try:
        status, body = post(payload, chat=True)
        # internal/router/routing_error_cause.go maps unsupported dialects to this error, covered by internal/router/service_test.go.
        assert status == 400, (status, body)
        assert body['error']['type'] == 'invalid_request_error', body
        assert body['error']['code'] == 'unsupported_endpoint_for_model', body
        assert post(payload)[0] == 200
    finally:
        stop_router(handle)
    assert 'relies on eligibility' not in (handle['work'] / 'router.stderr').read_text()
    path = work / 'config.yaml'
    write_fixture_config(path, flag_off.replace('{port}', str(handle['port'])), ctl)
    dry = subprocess.check_output([ctl, 'config', 'patch-eligibility', '--config', str(path), '--dry-run', '--diff'], text=True)
    assert 'supported_inbound_dialects' in dry and '+++ patched' in dry
    patched = work / 'patched.yaml'
    subprocess.run([ctl, 'config', 'patch-eligibility', '--config', str(path), '--output', str(patched)], check=True)
    subprocess.run([ctl, 'config', 'validate', '--config', str(patched)], check=True, stdout=subprocess.DEVNULL)
    patched_config = patched.read_text().replace(handle['base'].removeprefix('http://'), '127.0.0.1:{port}')
    handle = spawn_router(router, work / 'patched', patched_config)
    try:
        assert post(payload, chat=True)[0] == 200
    finally:
        stop_router(handle)
    assert 'relies on eligibility' not in (handle['work'] / 'router.stderr').read_text()
