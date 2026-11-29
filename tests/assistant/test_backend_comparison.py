# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
import copy
import hashlib
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

from case_bank import SEALED_IDS, SEALED_COMMIT
from compare_backends import bank, compare


class PairedCertificationTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        scratch = tempfile.TemporaryDirectory()
        cls.addClassCleanup(scratch.cleanup)
        cls.directory = Path(scratch.name) / "cases"
        cls.staging = Path(scratch.name) / "staging"
        cls.directory.mkdir()
        cls.staging.mkdir()
        public_core = [f"fixture-core-{i:02d}" for i in range(30)] + ["remaining-quotas-by-user"]
        for name in [*public_core, "fixture-extended", *SEALED_IDS]:
            tier = "core" if name in public_core else "extended"
            (cls.directory / f"{name}.yaml").write_bytes(json.dumps({"id": name, "tier": tier}).encode())
        sealed_bytes = b"".join((cls.directory / f"{name}.yaml").read_bytes() for name in SEALED_IDS)
        cls.sealed_digest = hashlib.sha256(sealed_bytes).hexdigest()
        with patch("case_bank.SEALED_DIGEST", cls.sealed_digest):
            cls.manifest, cls.digest = bank(cls.directory, cls.staging)
        cls.template = dict(build_commit="a"*40, binary_sha256="b"*64, harness_commit="c"*40,
            model="fixture", mode="real", selection="all", case_manifest=cls.manifest,
            case_sha256=cls.digest, heldout_commit=SEALED_COMMIT, unexpected_router_relay_requests=0,
            passed=True, usd_per_million_tokens={"input":1,"output":2})
        cls.template["trials"] = [dict(case=name,trial=n,passed=True,failures=[],model_requests=1,
            router_relay_requests=1,operator_provider_requests=0) for name in cls.manifest for n in range(1,6)]

    def test_sealed_bytes_checked_before_comparison(self):
        with self.assertRaisesRegex(ValueError, "Held-out case bytes differ"):
            bank(self.directory, self.staging)
        path = self.directory / f"{SEALED_IDS[0]}.yaml"
        original = path.read_bytes()
        self.addCleanup(path.write_bytes, original)
        path.write_bytes(original + b"\n")
        with patch("case_bank.SEALED_DIGEST", self.sealed_digest):
            with self.assertRaisesRegex(ValueError, "Held-out case bytes differ"):
                bank(self.directory, self.staging)

    def reports(self):
        left, right = copy.deepcopy(self.template), copy.deepcopy(self.template)
        left.update(backend="embedded",runtime_mode="embedded-go")
        right.update(backend="external_process",runtime_mode="external-rpc")
        right["operator_auth_check"] = dict(authenticated_requests=1,missing_auth_rejected=True,
            missing_auth_requests=0,router_relay_requests=0)
        for t in right["trials"]:
            t.update(operator_provider_requests=1,router_relay_requests=0)
        return left,right

    def evaluate(self,left,right):
        return compare(left,right,self.manifest,self.digest)

    def test_same_binary_and_sealed_first_attempts(self):
        left,right = self.reports()
        result = self.evaluate(left,right)
        self.assertTrue(result["passed"])
        for col in result["cohorts"]["heldout"].values():
            self.assertEqual((col["cases"],col["trials"]), (20,100))
        self.assertTrue(all(result["cases"][k]["tier"]=="heldout" for k in SEALED_IDS))
        for key in ("binary_sha256","case_manifest","case_sha256","build_commit","harness_commit","heldout_commit","operator_auth_check"):
            with self.subTest(key=key), self.assertRaises(ValueError):
                self.evaluate(left,dict(right,**{key:None}))
        with self.assertRaisesRegex(ValueError, "Agent runtime mismatch"):
            self.evaluate(dict(left,runtime_mode="embedded-rpc"),right)
        right["trials"][1] = right["trials"][0]
        with self.assertRaises(ValueError):
            self.evaluate(left,right)

    def test_external_alone_cannot_certify(self):
        _,right = self.reports()
        with self.assertRaisesRegex(ValueError, "Embedded Go report required"):
            self.evaluate(None,right)

    def test_failed_arm_and_relay_activity_fail_gate(self):
        left,right = self.reports()
        right["unexpected_router_relay_requests"] = 1
        self.assertFalse(self.evaluate(left,right)["passed"])
        right["unexpected_router_relay_requests"] = 0
        for trial in right["trials"]:
            if trial["case"] == SEALED_IDS[0]:
                trial.update(passed=False,failures=["render"])
        right["passed"] = False
        self.assertFalse(self.evaluate(left,right)["passed"])

    def test_preview_requires_original_cohort_added_core_and_full_pair(self):
        from report import preview_gate, summarize

        left,right = self.reports()
        cases = [dict(id=k,tier=v["threshold_tier"]) for k,v in self.manifest.items()]
        original = [c for c in cases if c["tier"] == "core" and c["id"] != "remaining-quotas-by-user"]
        self.assertEqual(len(original),30)
        ids = {c["id"] for c in original}
        trials = [dict(t) for t in left["trials"] if t["case"] in ids and t["trial"]<=3]
        trials[0].update(passed=False,failures=["render"])
        baseline = dict(mode="real",selection="core",cases=summarize(original,trials,"real",3),trials=trials)
        raw = json.dumps(baseline).encode()
        for arm in [left,right]:
            arm.update(cases=summarize(cases,arm["trials"],"real"),baseline_sha256=hashlib.sha256(raw).hexdigest())
        def paired():
            return compare(left,right,self.manifest,self.digest,raw)
        self.assertTrue(paired()["preview_eligible"])
        self.assertFalse(self.evaluate(left,right)["preview_eligible"])
        missing = original[0]["id"]
        partial = dict(left,cases=[c for c in left["cases"] if c["id"] != missing],
                       trials=[t for t in left["trials"] if t["case"] != missing],
                       case_manifest={k:v for k,v in self.manifest.items() if k != missing})
        self.assertFalse(preview_gate(partial,baseline)["eligible"])
        self.assertFalse(preview_gate(dict(left,trials=left["trials"][:-1]),baseline)["eligible"])
        added = next(t for t in right["trials"] if t["case"]=="remaining-quotas-by-user")
        added.update(passed=False,failures=["render"])
        right.update(cases=summarize(cases,right["trials"],"real"),passed=False)
        result = paired()
        self.assertFalse(result["preview_eligible"])
        self.assertEqual(result["core_comparisons"]["external_process"]["added_failed"],[added["case"]])
        right["baseline_sha256"]="0"*64
        with self.assertRaisesRegex(ValueError,"baseline mismatch"):
            paired()

    def test_five_attempts_required_and_late_successes_cannot_rescue_either_arm(self):
        for arm in (0,1):
            reports = self.reports()
            core = next(k for k,v in self.manifest.items() if v["tier"]=="core")
            attempts = [t for t in reports[arm]["trials"] if t["case"]==core]
            attempts[0].update(passed=False,failures=["render"])
            reports[arm]["passed"] = False
            result = self.evaluate(*reports)
            self.assertFalse(result["passed"])
            self.assertFalse(result["preview_eligible"])
            case = result["cases"][core][reports[arm]["backend"]]
            self.assertEqual((case["gate_passes"],sum(case["trials"])),(2,4))
            self.assertGreater(case["wilson95"][1],0.9)
            attempts[0].update(passed=True,failures=[])
            attempts[4].update(passed=False,failures=["render"])
            reports[arm]["passed"] = True
            self.assertTrue(self.evaluate(*reports)["passed"])
            reports[arm]["trials"].remove(attempts[3])
            with self.assertRaisesRegex(ValueError,"trial index"):
                self.evaluate(*reports)

    def test_diagnostic_selection_cannot_certify_either_backend(self):
        from run import read_cases
        with tempfile.TemporaryDirectory() as scratch:
            for selection in ("core","remaining-quotas-by-user"):
                selected = read_cases(selection,Path(scratch))
                self.assertTrue(selected)
                for arm in (0,1):
                    reports = self.reports()
                    reports[arm]["selection"] = selection
                    with self.assertRaisesRegex(ValueError,"full real run"):
                        self.evaluate(*reports)
