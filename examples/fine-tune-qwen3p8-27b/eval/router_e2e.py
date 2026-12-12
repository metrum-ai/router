#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Local worktree-router tool continuation with two synthetic FT upstreams.

This proves plumbing, NOT trained-model quality. All processes are torn down.
"""
import argparse
import json
import subprocess
import tempfile
import threading
import time
import urllib.request
import urllib.error
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
import yaml
import sys
sys.path.insert(0,str(Path(__file__).resolve().parents[1]))
from preflight import preflight

ROOT = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(ROOT/'examples'))
import router_readiness as readiness  # noqa: E402


# This evaluation harness has always allowed 60 s for startup; the shared
# budget may be lower after measurement, but this harness never lowers its own.
FT_READY_TIMEOUT_FLOOR_S = 60.0


def ready_budget(timeout=None):
    """Return the readiness budget: explicit, else the shared budget with a 60 s floor."""
    if timeout is not None:
        return timeout
    return max(FT_READY_TIMEOUT_FLOOR_S, readiness.ready_timeout_s())


def wait_ready(process, url, timeout=None, opener=None, log_path=None):
    """Bounded startup gate; never send test traffic after readiness exhaustion.

    The budget comes from the shared example-harness readiness module (#787):
    METRUM_ROUTER_READY_TIMEOUT_S when set, otherwise its data-derived default.
    """
    budget = ready_budget(timeout)
    opener = opener or urllib.request.build_opener(urllib.request.ProxyHandler({}))
    started = time.monotonic()
    while time.monotonic() - started < budget:
        code = process.poll()
        if code is not None:
            raise RuntimeError(f'router exited before readiness (exit={code})')
        try:
            with opener.open(url, timeout=1) as response:
                if response.status == 200:
                    elapsed = time.monotonic() - started
                    print(f'router ready in {elapsed:.2f}s ({url})', file=sys.stderr)
                    return elapsed
        except (urllib.error.URLError, TimeoutError, OSError):
            pass
        time.sleep(.1)
    elapsed = time.monotonic() - started
    print(f'router readiness timed out after {elapsed:.2f}s (budget {budget}s) at {url}', file=sys.stderr)
    raise RuntimeError(
        f'router readiness timed out after {elapsed:.2f}s (budget {budget}s) at {url}; no test traffic sent\n'
        f'router log tail:\n{readiness._log_tail(log_path)}'
    )


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--router-bin', type=Path, required=True)
    p.add_argument('--test-rate-limiting', action='store_true', help='EXPLICIT quota test:45 requests then intentional denial; not an eval setting')
    a = p.parse_args()
    seen = {'fireworks_ft': 0, 'vllm_b200_ft': 0}
    seen_models = {'mock-adapter':0,'mock-base':0}
    servers = []
    for provider, port in [('fireworks_ft', 18531), ('vllm_b200_ft', 18532)]:
        def handler(name):
            class Handler(BaseHTTPRequestHandler):
                def log_message(self, *args):
                    pass
                def do_POST(self):
                    body = json.loads(self.rfile.read(int(self.headers['Content-Length'])))
                    seen[name] += 1
                    seen_models[body['model']] += 1
                    messages = body['messages']
                    if messages[-1]['role'] == 'tool':
                        assert messages[-1]['tool_call_id'] == 'call_ft_0'
                        message = {'role': 'assistant', 'content': 'created; continuation complete'}
                        finish = 'stop'
                    else:
                        message = {'role': 'assistant', 'content': None, 'tool_calls': [{'id': 'call_ft_0', 'type': 'function',
                            'function': {'name': 'create_file', 'arguments': '{"name":"proof.txt","content":"synthetic"}'}}]}
                        finish = 'tool_calls'
                    result = {'id': 'chatcmpl-ft-mock', 'object': 'chat.completion', 'created': 1,
                        'model': body['model'], 'choices': [{'index': 0, 'message': message, 'finish_reason': finish}],
                        'usage': {'prompt_tokens': 20, 'completion_tokens': 10, 'total_tokens': 30}}
                    raw = json.dumps(result).encode()
                    self.send_response(200); self.send_header('Content-Type', 'application/json')
                    self.send_header('Content-Length', str(len(raw))); self.end_headers(); self.wfile.write(raw)
            return Handler
        server = ThreadingHTTPServer(('127.0.0.1', port), handler(provider))
        servers.append(server)
        threading.Thread(target=server.serve_forever, daemon=True).start()
    policy_calls = []
    class Policy(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass
        def do_POST(self):
            raw = self.rfile.read(int(self.headers['Content-Length']))
            assert b'FT_PRIVATE_PROMPT_MUST_NOT_BE_LOGGED_326' not in raw
            policy_calls.append(True)
            data = json.dumps({'targetIndex': 1, 'classLabel': 'ft-shadow-alternate'}).encode()
            self.send_response(200);self.send_header('Content-Type','application/json')
            self.send_header('Content-Length',str(len(data)));self.end_headers();self.wfile.write(data)
    policy = ThreadingHTTPServer(('127.0.0.1',18533), Policy)
    servers.append(policy)
    threading.Thread(target=policy.serve_forever, daemon=True).start()
    process = None
    try:
        with tempfile.TemporaryDirectory(prefix='ft-router-') as directory:
            run = Path(directory)
            subprocess.run(['python3', str(ROOT / 'scripts/local_dev_bootstrap.py'), '--out-dir', directory,
                '--force', '--allow', 'local'], cwd=ROOT, check=True, stdout=subprocess.DEVNULL)
            # Use JSON roundtrip through YAML BaseLoader to avoid changing RFC3339 timestamps.
            config_text = (run / 'config.yaml').read_text()
            # PyYAML SafeLoader coerces dates; preserve them as strings instead.
            class Loader(yaml.SafeLoader):
                pass
            Loader.yaml_implicit_resolvers = {k: [(tag, regex) for tag, regex in v if tag != 'tag:yaml.org,2002:timestamp']
                for k, v in Loader.yaml_implicit_resolvers.items()}
            # Loader inherits SafeLoader and only removes implicit timestamp conversion.
            x = yaml.load(config_text, Loader=Loader)  # noqa: S506  # nosec B506
            x['server']['listen'] = '127.0.0.1:18530'
            x['server']['default_model_group'] = 'qwen3p8-27b-ft'
            x['server']['decision_telemetry'] = {'enabled':True}
            x['providers'] = {}
            for provider, port in [('fireworks_ft',18531),('vllm_b200_ft',18532)]:
                x['providers'][provider] = {'dialect': 'openai-chat', 'base_url': f'http://127.0.0.1:{port}/v1',
                    'models': {'adapter': {'model': 'mock-adapter', 'input_price_per_million_usd': 1,
                    'output_price_per_million_usd': 1, 'tool_support': {'openai_chat': ['tools','tool_choice']}}}}
            x['providers']['vllm_b200_ft']['models']['base'] = {
                **x['providers']['vllm_b200_ft']['models']['adapter'],'model':'mock-base'}
            x['models'] = {'qwen3p8-27b-ft': {'strategy': 'weighted', 'targets': [
                {'provider': n, 'model_ref': 'adapter', 'weight': 50} for n in seen]}}
            x['models']['qwen3p8-27b-ft-shadow'] = {'strategy':'external',
                'external_policy': {'url':'http://127.0.0.1:18533/route','mode':'shadow',
                    'allow_hosts':['127.0.0.1'],'include_request':False,'on_error':'fail_closed'},
                'targets':[{'provider':'vllm_b200_ft','model_ref':'base'},
                           {'provider':'vllm_b200_ft','model_ref':'adapter'}]}
            assert all(c['rate']['concurrent'] >= 256 and c['rate']['rpm'] >= 100000
                       and c['quota']['month']['tokens'] >= 20000000000 for c in x['callers']), 'bootstrap must emit high test limits'
            aliases={'qwen3p8-27b-ft-onprem':('vllm_b200_ft','adapter'),
                     'qwen3p8-27b-ft-fireworks':('fireworks_ft','adapter'),
                     'qwen3p8-27b-base':('vllm_b200_ft','base')}
            for alias,(provider,ref) in aliases.items():
                x['models'][alias]={'strategy':'static','targets':[{'provider':provider,'model_ref':ref}]}
            x['callers'][0]['allow'] = ['qwen3p8-27b-ft','qwen3p8-27b-ft-shadow',*aliases]
            for caller in x['callers']:
                caller['rate'] = {'rpm':100000,'tpm':100000000,'concurrent':256}
                caller['quota'] = {'day':{'requests':10000000,'tokens':2000000000},
                                   'month':{'requests':100000000,'tokens':20000000000}}
            # EXPLICIT RATE-LIMITING TEST ONLY, isolated from ordinary smoke/eval.
            if a.test_rate_limiting:
                x['callers'][0]['quota']['day']['requests'] = 45
            (run / 'config.yaml').write_text(yaml.safe_dump(x))
            log = (run / 'process.log').open('w')
            process = subprocess.Popen([str(a.router_bin.resolve()), '--config', str(run/'config.yaml')], cwd=ROOT, stdout=log, stderr=log)
            opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
            wait_ready(process, 'http://127.0.0.1:18530/readyz', opener=opener, log_path=run/'process.log')
            token = (run / 'router.token').read_text().strip()
            admission=[]
            if not a.test_rate_limiting:
                admission=preflight('http://127.0.0.1:18530/v1',token,['qwen3p8-27b-ft','qwen3p8-27b-ft-shadow'])
                # Preflight is a separate synthetic phase, not measured traffic.
                for key in seen:seen[key]=0
                for key in seen_models:seen_models[key]=0
                policy_calls.clear()
            marker = 'FT_PRIVATE_PROMPT_MUST_NOT_BE_LOGGED_326'
            tool = {'type':'function','function':{'name':'create_file','parameters':{'type':'object','properties':{'name':{'type':'string'},'content':{'type':'string'}},'required':['name','content']}}}
            def chat(messages, model='qwen3p8-27b-ft'):
                body = {'model':model,'messages':messages,'tools':[tool],'max_tokens':128}
                req = urllib.request.Request('http://127.0.0.1:18530/v1/chat/completions', data=json.dumps(body).encode(),
                    headers={'Authorization':'Bearer '+token,'Content-Type':'application/json'})
                with opener.open(req, timeout=10) as response:return json.load(response)
            messages = [{'role':'user','content':marker}]
            result = chat(messages)
            assistant = result['choices'][0]['message'];call = assistant['tool_calls'][0]
            args = json.loads(call['function']['arguments'])
            (run / args['name']).write_text(args['content'])
            result = chat(messages + [assistant, {'role':'tool','tool_call_id':call['id'],'content':'file created'}])
            assert result['choices'][0]['message']['content'].endswith('continuation complete')
            assert (run/'proof.txt').read_text() == 'synthetic'
            for _ in range(42):chat(messages)
            before = dict(seen)
            chat(messages, 'qwen3p8-27b-ft-shadow')
            assert policy_calls == [True]
            assert seen['fireworks_ft'] == before['fireworks_ft']
            assert seen['vllm_b200_ft'] == before['vllm_b200_ft'] + 1
            assert seen_models == {'mock-adapter':44,'mock-base':1}
            if a.test_rate_limiting:
                try:
                    chat(messages)
                    raise AssertionError('request budget not enforced')
                except urllib.error.HTTPError as exc:
                    assert exc.code in (402,403,429), exc.code
            assert all(v > 0 for v in seen.values()), seen
            process.terminate();process.wait(timeout=20);process=None;log.close()
            shadow_recorded = False
            for path in run.iterdir():
                if path.name.startswith(('usage.sqlite','requests.jsonl','process.log')):
                    content = path.read_bytes()
                    assert marker.encode() not in content, 'prompt leaked: '+path.name
                    shadow_recorded |= b'shadow_recommended_candidate' in content
            assert shadow_recorded, 'shadow recommendation not recorded'
            print(json.dumps({'tool_continuation':'pass','created_file':True,'weighted_targets':seen,
                'preflight_requests':len(admission),'purpose':'rate-limiting-test' if a.test_rate_limiting else 'tool-continuation-routing',
                'request_budget':'pass' if a.test_rate_limiting else 'not-tested-high-limits','prompt_content_absent':'pass','shadow_recommendation':'pass','synthetic_only':True}))
    finally:
        if process is not None:
            process.terminate();process.wait(timeout=20)
        for server in servers:server.shutdown();server.server_close()

if __name__ == '__main__':
    main()
