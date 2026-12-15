# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Launch a worktree router and run a bounded real-teacher collection.
uv run --with bcrypt --with jsonschema python local.py --binary /path/router --tasks ... --out ...
All generated state, credentials and traces stay outside Git. Stops its router.
"""
import argparse
import base64
import hashlib
import json
import os
from pathlib import Path
import secrets
import subprocess
import sys
import time
import urllib.request
import urllib.error
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import sqlite3
import bcrypt
import collect
from canary_policy import PolicyHandler


# Local/evaluation capacity, NOT production defaults or a spend authorization.
# Keep headroom above collection8, governance16 and load-test workers.
TEST_RATE = {'rpm': 100000, 'tpm': 100000000, 'concurrent': 256}
TEST_QUOTA = {'day': {'requests': 10000000, 'tokens': 2000000000},
              'month': {'requests': 100000000, 'tokens': 20000000000}}


def config(out, env):
    callers, users, projects, memberships = [], [], [], []
    for team, variable in [('support', 'TRACE_SUPPORT_KEY'), ('it', 'TRACE_IT_KEY')]:
        project = 'acme-' + team
        token_id = 'rtr_' + project
        env[variable] = token_id + '_' + secrets.token_urlsafe(32)
        salt = secrets.token_bytes(32)
        derived = hashlib.pbkdf2_hmac('sha3_512', env[variable].encode(), salt, 20000, 64)
        encode = lambda value: base64.urlsafe_b64encode(value).decode().rstrip('=')
        token_hash = f"pbkdf2-sha3-512:i=20000:{encode(salt)}:{encode(derived)}"
        users.append({'id': project, 'type': 'service_account', 'status': 'active'})  # Router user type enum.  # nosemgrep: generic.secrets.security.detected-google-gcm-service-account.detected-google-gcm-service-account
        projects.append({'id': project, 'status': 'active'})
        memberships.append({'user_id': project, 'project': project, 'role': 'developer', 'status': 'active'})
        caller = {'id': project + '-prod', 'owner_user': project, 'project': project, 'environment': 'test',
                  'token_id': token_id, 'token_hash': token_hash,
                  'allow': ['support-agent'], 'rate': dict(TEST_RATE),
                  'quota': json.loads(json.dumps(TEST_QUOTA))}
        if team == 'support':
            caller['content_capture'] = {'enabled': True, 'retention_days': 7, 'capture_request': True,
                                         'capture_response': True, 'capture_tool_calls': True,
                                         'redact_before_storage': True, 'max_capture_bytes': 1048576,
                                         'encryption': {'enabled': True, 'local_key_id': 'trace-test-key'}}
        callers.append(caller)
    env['CONTENT_CAPTURE_LOCAL_KEY'] = secrets.token_hex(32)
    env['TRACE_ADMIN_USER'] = 'trace-admin'
    env['TRACE_ADMIN_PASSWORD'] = secrets.token_urlsafe(32)
    env['TRACE_ADMIN_HASH'] = bcrypt.hashpw(env['TRACE_ADMIN_PASSWORD'].encode(), bcrypt.gensalt()).decode()
    env['TRACE_ADMIN_KEY'] = 'rtr_admin_trace-test_' + secrets.token_urlsafe(32)
    salt = secrets.token_bytes(32)
    derived = hashlib.pbkdf2_hmac('sha3_512', env['TRACE_ADMIN_KEY'].encode(), salt, 20000, dklen=64)
    verifier = 'pbkdf2-sha3-512:i=20000:' + base64.urlsafe_b64encode(salt).rstrip(b'=').decode() + ':' + base64.urlsafe_b64encode(derived).rstrip(b'=').decode()
    env['TRACE_ADMIN_KEY_HASH'] = verifier
    return {'admin': {'enabled': True, 'listen': '127.0.0.1:18412'},
        'server': {'listen': '127.0.0.1:18410', 'default_model_group': 'support-agent',
        'identifiers': {'mode': 'passthrough'}, 'cache': {'enabled': False},
        'logging': {'path': str(out / 'requests.jsonl')},
        'usage_db': {'enabled': True, 'driver': 'sqlite', 'path': str(out / 'usage.sqlite'), 'migration_policy': 'auto-safe'},
        'admin_api': {'rate_limit': {'read_rps': 100, 'read_burst': 1000, 'write_rps': 100,
                                     'write_burst': 1000, 'max_identities': 32}},
        'admin_reports': {'enabled': True, 'security': {'enabled': True, 'retention_days': 7}},
        'admin_auth': {'basic': {'enabled': True, 'allow_insecure_http': True,
             'users': [{'username': 'trace-admin', 'password_hash_env': 'TRACE_ADMIN_HASH', 'subject': 'basic:trace-admin', 'domain': '*'}]},
             'api_keys': [{'key_id': 'trace-test', 'key_hash_env': 'TRACE_ADMIN_KEY_HASH', 'domain': '*',
                           'permissions': ['admin:training:export', 'admin:training:label']}],
             'authorization': {'enabled': True, 'policy': ['p, basic:trace-admin, *, content:training, export|label',
                                                           'p, adminkey:trace-test, *, content:training, export|label']}}},
        'state_path': str(out / 'state.json'),
        'providers': {'teacher': {'dialect': 'openai-chat', 'base_url': 'https://api.fireworks.ai/inference/v1',
                                 'api_key': '${FIREWORKS_API_KEY}', 'api_key_env': 'FIREWORKS_API_KEY'}},
        'models': {'support-agent': {'strategy': 'static', 'targets': [{'provider': 'teacher',
            'model': collect.DECISION['teacher'], 'context_tokens': 131072,
            'tool_support': {'openai_chat': ['tools', 'tool_choice']}}]}},
        'users': users, 'projects': projects, 'project_memberships': memberships, 'callers': callers}


def demonstrate_canary(binary, out, cfg, env, test_rate_limiting=False):
    """Routing-control proof with a synthetic stand-in, NOT a trained model."""
    class Mock(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass
        def do_POST(self):
            self.rfile.read(int(self.headers.get('Content-Length', 0)))
            body = json.dumps({'id': 'canary-probe', 'object': 'chat.completion', 'model': 'synthetic-ft-standin',
                'choices': [{'index': 0, 'message': {'role': 'assistant', 'content': 'CANARY_STANDIN'}, 'finish_reason': 'stop'}],
                'usage': {'prompt_tokens': 1, 'completion_tokens': 1, 'total_tokens': 2}}).encode()
            self.send_response(200); self.send_header('Content-Type', 'application/json'); self.end_headers(); self.wfile.write(body)
    mock = ThreadingHTTPServer(('127.0.0.1', 18411), Mock)
    thread = threading.Thread(target=mock.serve_forever, daemon=True); thread.start()
    policy = ThreadingHTTPServer(('127.0.0.1', 0), PolicyHandler)
    policy_thread = threading.Thread(target=policy.serve_forever, daemon=True); policy_thread.start()
    env['TRACE_MOCK_KEY'] = secrets.token_urlsafe(24)
    cfg['providers']['ft-canary'] = {'dialect': 'openai-chat', 'base_url': 'http://127.0.0.1:18411/v1', 'api_key_env': 'TRACE_MOCK_KEY', 'api_key': '${TRACE_MOCK_KEY}'}
    cfg['state_path'] = str(out / 'canary-state.json')
    # EXPLICIT RATE-LIMITING TEST ONLY: never constrain normal canary traffic.
    if test_rate_limiting:
        cfg['callers'][0]['quota']['day']['requests'] = 1
    group = cfg['models']['support-agent']
    group['strategy'] = 'external'
    group['external_policy'] = {'url': f'http://127.0.0.1:{policy.server_port}/route',
        'allow_hosts': ['127.0.0.1'], 'timeout_ms': 1000, 'max_response_bytes': 4096,
        'on_error': 'fail_closed'}
    group['targets'].append({'provider': 'ft-canary', 'model': 'synthetic-ft-standin', 'context_tokens': 131072})
    path = out / 'canary-config.json'; path.write_text(json.dumps(cfg)); path.chmod(0o600)
    evidence = []
    router = None
    try:
        with (out / 'canary-router.log').open('w') as log:
            router = subprocess.Popen([str(binary.resolve()), '-config', str(path)], env=env, stdout=log, stderr=log)
            for _ in range(120):
                if router.poll() is not None:
                    raise RuntimeError('canary router startup failed')
                try:
                    urllib.request.urlopen('http://127.0.0.1:18410/healthz', timeout=1).close(); break
                except Exception:
                    time.sleep(.25)
            if not test_rate_limiting:
                admission=[]
                for variable in ('TRACE_SUPPORT_KEY','TRACE_IT_KEY'):
                    key=env[variable]
                    admission.extend(collect.preflight('http://127.0.0.1:18410/v1',key,['support-agent'],caller=variable,
                        request=lambda payload,key=key:collect.request('http://127.0.0.1:18410','/v1/chat/completions',payload,key)))
                (out/'canary-preflight.json').write_text(json.dumps(admission,indent=2))
            for variable in ('TRACE_SUPPORT_KEY', 'TRACE_IT_KEY'):
                _, headers, raw = collect.request('http://127.0.0.1:18410', '/v1/chat/completions', {
                    'model': 'support-agent', 'messages': [{'role': 'user', 'content': 'Reply only ROUTE_PROBE.'}], 'max_tokens': 64}, env[variable])
                answer = json.loads(raw)['choices'][0]['message'].get('content')
                assert (answer == 'CANARY_STANDIN') == (variable == 'TRACE_SUPPORT_KEY')
                evidence.append({'caller': variable, 'request_id': headers['X-Request-Id']})
            budget_status = None
            if test_rate_limiting:
                try:
                    collect.request('http://127.0.0.1:18410', '/v1/chat/completions', {
                        'model': 'support-agent', 'messages': [{'role': 'user', 'content': 'RATE-LIMITING TEST: reject second request.'}]}, env['TRACE_SUPPORT_KEY'])
                    raise AssertionError('canary bypassed caller request budget')
                except urllib.error.HTTPError as error:
                    assert error.code == 429
                    budget_status = error.code
    finally:
        if router is not None:
            router.terminate()
            try: router.wait(timeout=15)
            except subprocess.TimeoutExpired: router.kill(); router.wait()
        mock.shutdown(); mock.server_close(); thread.join()
        policy.shutdown(); policy.server_close(); policy_thread.join()
    with sqlite3.connect(out / 'usage.sqlite') as db:
        for result in evidence:
            provider, model = db.execute('SELECT target_provider,target_model FROM request_usage WHERE request_id=?', (result['request_id'],)).fetchone()
            assert provider == ('ft-canary' if result['caller'] == 'TRACE_SUPPORT_KEY' else 'teacher')
            result.update(provider=provider, model=model)
    (out / 'canary-evidence.json').write_text(json.dumps({'purpose': 'rate-limiting-test' if test_rate_limiting else 'caller-scoped-routing', 'synthetic_standin_not_trained': True, 'same_group': 'support-agent', 'caller_budget_rejection': budget_status, 'results': evidence}, indent=2))


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--binary', type=Path, required=True)
    p.add_argument('--tasks', type=Path, required=True)
    p.add_argument('--out', type=Path, required=True)
    p.add_argument('--per-split', type=int, default=2)
    p.add_argument('--include-text', action='store_true')
    p.add_argument('--task-source-json', type=Path)
    p.add_argument('--test-rate-limiting', action='store_true', help='EXPLICIT rate-limiting test: canary quota1 and intentional429; never use for evaluation')
    a = p.parse_args()
    if not os.environ.get('FIREWORKS_API_KEY'):
        p.error('FIREWORKS_API_KEY required in environment')
    a.out = a.out.resolve(); a.out.mkdir(parents=True, exist_ok=True)
    env = dict(os.environ)
    cfg = config(a.out, env)
    path = a.out / 'config.json'
    path.write_text(json.dumps(cfg, indent=2)); path.chmod(0o600)
    with (a.out / 'router.log').open('w') as log:
        router = subprocess.Popen([str(a.binary.resolve()), '-config', str(path)], env=env, stdout=log, stderr=log)
        try:
            for _ in range(120):
                if router.poll() is not None:
                    raise RuntimeError('router startup failed; inspect operator-owned router.log')
                try:
                    urllib.request.urlopen('http://127.0.0.1:18410/healthz', timeout=1).close()
                    break
                except Exception:
                    time.sleep(.25)
            command = [sys.executable, str(Path(__file__).with_name('collect.py')), '--tasks', str(a.tasks.resolve()),
                       '--out', str(a.out / 'dataset'), '--per-split', str(a.per_split)]
            if a.include_text:
                command.append('--include-text')
            if a.task_source_json:
                command.extend(['--task-source-json', str(a.task_source_json.resolve())])
            subprocess.run(command, env=env, check=True)
        finally:
            router.terminate()
            try:
                router.wait(timeout=15)
            except subprocess.TimeoutExpired:
                router.kill(); router.wait()
    demonstrate_canary(a.binary, a.out, cfg, env, a.test_rate_limiting)

if __name__ == '__main__':
    main()
