# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

import argparse, hashlib, json, os, pwd, secrets, shutil, sqlite3, subprocess as sp, tempfile, threading, time
from pathlib import Path
from contextlib import contextmanager
from http.server import ThreadingHTTPServer
import local_launch_path_smoke as sm
import release_upgrade_rollback as helper

def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--previous-archive', required=True, type=Path)
    parser.add_argument('--candidate-archive', required=True, type=Path)
    args = parser.parse_args()
    if os.getuid() == 0:
        raise RuntimeError('service user must be unprivileged')
    user = pwd.getpwuid(os.getuid()).pw_name

    def execute(args):
        p = sp.run(args, capture_output=True, timeout=90)
        assert p.returncode == 0, f'{Path(args[0]).name} {args[1]} exit {p.returncode}'
        return p.stdout

    def dbcopy(src, dst):
        with sqlite3.connect(src) as a, sqlite3.connect(dst) as b:
            a.backup(b)

    def digest(p):
        return hashlib.sha256(p.read_bytes()).hexdigest()

    @contextmanager
    def service(binary, config, refusal=False):
        p = sp.Popen([binary, '-config', config], stdout=sp.DEVNULL, stderr=sp.PIPE)
        try:
            if refusal:
                _, err = p.communicate(timeout=12)
                assert p.returncode and b'config migrate --quota-defaults' in err, 'missing expected startup refusal'
            else:
                for i in range(200):
                    if p.poll() is not None:
                        raise RuntimeError('service stopped before readiness')
                    try:
                        if sm.request(url, '/readyz')[0] == 200:
                            break
                    except OSError:
                        pass
                    time.sleep(0.05)
                else:
                    raise RuntimeError('service readiness timed out')
            yield
        finally:
            if p.poll() is None:
                p.terminate()
            p.communicate(timeout=10)
    with tempfile.TemporaryDirectory() as tmp, ThreadingHTTPServer(('127.0.0.1', 0), sm.UpstreamHandler) as upstream:
        old = helper.find_binary(helper.unpack(args.previous_archive, Path(tmp) / 'previous'), 'metrum-ai-router').parent
        new = helper.find_binary(helper.unpack(args.candidate_archive, Path(tmp) / 'candidate'), 'metrum-ai-router').parent
        os.umask(0o077)
        w = Path(tmp)
        port = sm.free_port()
        url = f'http://127.0.0.1:{port}'
        threading.Thread(target=upstream.serve_forever, daemon=True).start()
        cid, _ = sm.token_identity('allowed')
        caller = cid + '_' + secrets.token_hex(16)
        cfg = {'server': {'listen': f'127.0.0.1:{port}', 'identifiers': {'mode': 'passthrough'}, 'default_model_group': 'local-smoke', 'usage_db': {'enabled': True, 'driver': 'sqlite', 'path': str(w / 'usage.sqlite'), 'migration_policy': 'deployment-job'}, 'logging': {'path': str(w / 'requests.jsonl')}}, 'state_path': str(w / 'state.json'), 'providers': {'local': {'base_url': f'http://127.0.0.1:{upstream.server_port}/v1', 'dialect': 'openai', 'api_key': secrets.token_hex(16)}}, 'models': {'local-smoke': {'strategy': 'static', 'targets': [{'provider': 'local', 'model': 'local'}]}}, 'callers': [{'id': 'local-allowed', 'user': 'local-user', 'project': 'local-project', 'environment': 'local', 'status': 'active', 'token_hash': sm.token_hash(caller), 'token_id': cid, 'allow': ['local-smoke']}]}
        conf = w / 'original.yaml'
        conf.write_text(json.dumps(cfg))
        copy = w / 'candidate.yaml'

        def serve(b, c):
            with service(b / 'metrum-ai-router', c):
                st, body, _ = sm.request(url, '/v1/chat/completions', token=caller, payload={'model': 'local-smoke', 'messages': [{'role': 'user', 'content': 'test'}]})
                assert st == 200 and b'LOCAL_SMOKE_OK' in body, 'authenticated request failed'

        def migrate(b):
            helper.run_migration_job_example(b / 'metrum-ai-router-migrate', w / 'usage.sqlite', w / 'config.sqlite', user, 'apply', w / 'job')
        migrate(old)
        execute([old / 'metrum-ai-router-migrate', '--action=resume', '--job=historical-usage-validation-v1', '--checkpoint-ordinal=0', '--driver=sqlite', '--db=' + str(w / 'usage.sqlite')])
        serve(old, conf)
        print('v5.0.0 quota-less authenticated inference HTTP 200', flush=True)
        shutil.copy2(conf, w / 'original.backup')
        for file in ('usage.sqlite', 'config.sqlite'):
            dbcopy(w / file, w / (file + '.backup'))
        migrate(new)
        for action in ('plan', 'status', 'verify', 'apply', 'resume', 'verify-serving'):
            extra = ['--job=historical-usage-validation-v1', '--checkpoint-ordinal=0'] if action == 'resume' else []
            helper.strict_json(new / 'metrum-ai-router-migrate', action, w / 'usage.sqlite', user, *extra)
        with service(new / 'metrum-ai-router', conf, True):
            pass
        print('candidate refused original caller with quota migration diagnostic', flush=True)
        shutil.copy2(conf, copy)
        before = digest(copy)
        args = [new / 'metrum-ai-routerctl', 'config', 'migrate', '--quota-defaults', '--config', copy, '--month-tokens', '2000000']
        execute(args + ['--dry-run'])
        assert digest(copy) == before
        execute(args + ['--write'])
        assert digest(copy) != before and digest(conf) == before
        serve(new, copy)
        print('dry-run unchanged; write updated copy; candidate authenticated inference HTTP 200', flush=True)
        for file in ('usage.sqlite', 'config.sqlite'):
            dbcopy(w / (file + '.backup'), w / file)
        shutil.copy2(w / 'original.backup', conf)
        serve(old, conf)
        print('restored original config and both stores; v5.0.0 authenticated inference HTTP 200; service UID', os.getuid(), flush=True)
        upstream.shutdown()

if __name__ == "__main__":
    main()
