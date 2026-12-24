# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Offline failure-path tests; no SSH, GPU or provider calls."""
import contextlib,hashlib,io,json,subprocess,tempfile,unittest
from pathlib import Path
from unittest.mock import patch
import retrieve_adapter as retrieve
import finish_run

class RetrievalTests(unittest.TestCase):
    def setUp(self):
        check=patch.object(retrieve.pqc_ssh,'require_openssh');self.version_check=check.start();self.addCleanup(check.stop)

    def test_old_client_is_refused_before_connecting(self):
        self.version_check.side_effect=retrieve.pqc_ssh.SSHPolicyError('OpenSSH 9.9 or later is required');calls=[]
        with tempfile.TemporaryDirectory() as tmp,self.assertRaisesRegex(RuntimeError,'OpenSSH 9.9'):
            retrieve.retrieve('user@127.0.0.1',22,'key','known','/data',Path(tmp)/'out',runner=lambda *a,**k:calls.append(a))
        self.assertEqual(calls,[])

    def test_failed_retrieval_retries_and_never_requests_teardown(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);out=root/'out';calls=[];sleeps=[];errors=io.StringIO();expected=hashlib.sha256(b'weights').hexdigest()
            def runner(argv,**kwargs):
                calls.append(argv)
                if argv[0]=='ssh' and 'sha256sum' in argv[-1]:return subprocess.CompletedProcess(argv,0,(expected+'  /data/adapter/adapter_config.json\n').encode(),b'')
                return subprocess.CompletedProcess(argv,1,b'',b'Permission denied\n')
            with contextlib.redirect_stderr(errors),self.assertRaisesRegex(RuntimeError,'VM remains under watcher'):
                retrieve.retrieve('user@127.0.0.1',22,root/'key',root/'known','/data',out,runner=runner,sleep=sleeps.append)
            self.assertEqual(sum(a[0]=='scp' for a in calls),3);self.assertEqual(sleeps,[2,4]);self.assertIn('Permission denied',errors.getvalue())
            self.assertFalse((root/'done.txt').exists());self.assertFalse((out/'manifest.json').exists())

    def test_fallback_and_sha_verification(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);out=root/'out';payload=b'test-adapter';expected=hashlib.sha256(payload).hexdigest();calls=[]
            def runner(argv,**kwargs):
                calls.append(argv)
                if argv[0]=='ssh' and 'sha256sum' in argv[-1]:return subprocess.CompletedProcess(argv,0,(expected+'  /data/adapter/file\n').encode(),b'')
                if argv[0]=='scp':return subprocess.CompletedProcess(argv,1,b'',b'permission denied')
                kwargs['stdout'].write(payload);return subprocess.CompletedProcess(argv,0,None,b'')
            with contextlib.redirect_stderr(io.StringIO()):manifest=retrieve.retrieve('user@127.0.0.1',22,root/'key',root/'known','/data',out,runner=runner,sleep=lambda _:None)
            self.assertEqual(sum(a[0]=='scp' for a in calls),6)
            self.assertEqual(set(manifest),set(retrieve.FILES))
            for name in retrieve.FILES:self.assertEqual((out/name).read_bytes(),payload);self.assertEqual(manifest[name]['sha256'],expected)
            self.assertTrue((out/'manifest.json').exists())

    def test_successful_copy_with_wrong_hash_is_not_promoted(self):
        with tempfile.TemporaryDirectory() as tmp:
            root=Path(tmp);out=root/'out';calls=[];errors=io.StringIO();expected=hashlib.sha256(b'expected').hexdigest()
            def runner(argv,**kwargs):
                calls.append(argv)
                if argv[0]=='ssh' and 'sha256sum' in argv[-1]:return subprocess.CompletedProcess(argv,0,(expected+'  /data/adapter/file\n').encode(),b'')
                if argv[0]=='scp':Path(argv[-1]).write_bytes(b'wrong')
                else:kwargs['stdout'].write(b'also wrong')
                return subprocess.CompletedProcess(argv,0,b'',b'')
            with contextlib.redirect_stderr(errors),self.assertRaisesRegex(RuntimeError,'hash mismatched'):
                retrieve.retrieve('user@127.0.0.1',22,root/'key',root/'known','/data',out,runner=runner,sleep=lambda _:None)
            self.assertEqual(sum(a[0]=='scp' for a in calls),3);self.assertIn('SHA-256 mismatch',errors.getvalue())
            self.assertFalse((out/'adapter_config.json').exists());self.assertFalse((out/'manifest.json').exists());self.assertFalse((root/'done.txt').exists())

    def test_finish_requires_both_gate_and_verified_adapter(self):
        with tempfile.TemporaryDirectory() as tmp:
            s=Path(tmp);r=s/'gate-results';r.mkdir();a=s/'final-adapter';a.mkdir()
            names=['finalization.json','quality.summary.json','ifeval.summary.json','mmlu-pro.summary.json','sample1.summary.json','sample2.summary.json','sample3.summary.json','outcome.json']
            hashes={}
            for name in names:
                value=b'{"status":"fail"}' if name=='outcome.json' else b'{}';(r/name).write_bytes(value);hashes[name]=hashlib.sha256(value).hexdigest()
            (s/'gate-finalization.json').write_text(json.dumps({'instance_id':'vm','attempted':True,'status':{'gate':'fail','errors':[]},'verified_sha256':hashes}))
            (s/'artifact-receipt.json').write_text(json.dumps({'instance_id':'vm','snapshot':'test'}))
            with self.assertRaises(FileNotFoundError):finish_run.finish(s,'vm')
            self.assertFalse((s/'done.txt').exists())
            manifest={}
            for name in retrieve.FILES:
                data=name.encode();(a/name).write_bytes(data);manifest[name]={'bytes':len(data),'sha256':hashlib.sha256(data).hexdigest()}
            (a/'manifest.json').write_text(json.dumps(manifest))
            (a/'adapter_model.safetensors').write_bytes(b'corrupt')
            with self.assertRaisesRegex(ValueError,'adapter checksum'):finish_run.finish(s,'vm')
            self.assertFalse((s/'done.txt').exists())
            (a/'adapter_model.safetensors').write_bytes(b'adapter_model.safetensors')
            finish_run.finish(s,'vm');self.assertEqual((s/'done.txt').read_text(),'GPU-DONE #425\n')

if __name__=='__main__':unittest.main()
