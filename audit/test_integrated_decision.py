"""Offline fixtures only. No source cases, model access or live run inputs."""
import copy
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

import integrated_decision as d


def dummy(tag,arm):
    manifest={}
    for tier,n in zip(d.TIERS,(30,11,20)):
        names=list(d.TARGETS) if tier=="core" else []
        names += [f"{tier}-{i}" for i in range(n-len(names))]
        if tag!=d.BASELINE and tier=="core":
            names.append(d.ADDED)
        for k in names:
            manifest[k]={"tier":tier,"threshold_tier":tier,"sha256":d.digest(k.encode())}
    report=dict(case_manifest=manifest, backend=arm, runtime_mode="embedded-go" if arm=="embedded" else "external-rpc",
                mode="real", selection="all", model="gpt-6-luna", heldout_commit=d.SEALED, fixture_note="dummy",
                unexpected_router_relay_requests=0,operator_pi={"version":"1.6.0","lock_sha256":"ecf3132bb5467503c5a5a91323e3a234bbd7559d5e80f4cd290b522ed8a2d0d3"},
                operator_auth_check={"authenticated_requests":1,"missing_auth_rejected":True,"missing_auth_requests":0,
                                     "router_relay_requests":0},trials=[])
    report["build_commit"],report["binary_sha256"],report["case_sha256"]=d.PINS[tag][:3]
    report["harness_commit"]=report["build_commit"]
    for k in manifest:
        for n in range(1,6 if tag==d.CANDIDATE else 4):
            passed=(tag==d.CANDIDATE or manifest[k]["tier"]!="heldout")
            report["trials"].append(dict(case=k,trial=n,passed=passed,failures=[] if passed else ["fixture-failure"],
                model_requests=1,router_relay_requests=int(arm=="embedded"),operator_provider_requests=int(arm!="embedded"),
                reasoning_efforts=["medium"],transports=["responses"]))
    return report


class DecisionTest(unittest.TestCase):
    def setUp(self):
        tmp=tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.path=Path(tmp.name)/"report.json"

    def load(self,r,tag=d.CANDIDATE,trust=True):
        arm=r["backend"]
        self.path.write_text(json.dumps(r))
        pins=(*d.PINS[tag][:3],d.manifest_hash(dummy(tag,arm)["case_manifest"]))
        originals=tuple(d.digest(self.path.read_bytes()) if trust else "0"*64 for _ in d.ARMS)
        with patch.dict(d.PINS,{tag:pins}),patch.dict(d.ORIGINALS,{tag:originals} if tag!=d.CANDIDATE else {}):
            return d.read_arm(self.path,tag,arm,d.PINS[tag][0])

    def test_complete_pairs_and_fixed_gate(self):
        runs={tag:{arm:self.load(dummy(tag,arm),tag) for arm in d.ARMS}
              for tag in (d.CANDIDATE,d.IMMEDIATE,d.BASELINE)}
        r=d.analyze(runs)
        self.assertTrue(r["heldout_clears_baseline_both"])
        group=r["comparisons"][d.CANDIDATE+" vs "+d.BASELINE]["embedded"]
        self.assertEqual(group["only_left"],[d.ADDED])
        self.assertEqual(group["groups"]["all_common"]["left"]["attempts"],305)
        self.assertEqual(group["groups"]["targeted"]["left"]["attempts"],35)
        self.assertEqual(group["groups"]["remaining"]["right"]["attempts"],54*3)
        self.assertEqual(group["groups"]["heldout"]["interval_result"],"clear improvement")
        a=runs[d.CANDIDATE]["external_process"]["attempts"][d.TARGETS[0]]
        for i in (0,4):
            a[i].update(passed=False,failures=["bad-cell"])
        r=d.analyze(runs)
        self.assertEqual(r["decision"],"hold preview")
        g=r["candidate_gate"]["external_process"]
        self.assertEqual([f["attempt"] for f in g["first_three_core_failures"]],[1])
        self.assertEqual([f["attempt"] for f in g["attempt_four_five_failures"]],[5])
        self.assertIn("bad-cell",d.markdown(r))
        a[0].update(passed=True,failures=[])
        self.assertTrue(d.gate(runs[d.CANDIDATE]["external_process"])["passed"])

    def test_reject_invalid_reports(self):
        base=dummy(d.CANDIDATE,"embedded")
        bad=[
            lambda r:r["trials"].pop(),lambda r:r["trials"].append(r["trials"][0]),
            lambda r:r["trials"][0].update(trial=2),lambda r:r["trials"][0].update(case="unknown"),
            lambda r:r["trials"][0].update(trial=True),lambda r:r["trials"][0].update(passed=False),
            lambda r:r["trials"][0].update(reasoning_efforts=["high"]),lambda r:r["trials"][0].update(operator_provider_requests=1),
            lambda r:r.update(binary_sha256="0"*64),lambda r:r.update(case_sha256="0"*64),
            lambda r:r.update(mode="replay"),lambda r:r.update(harness_commit="0"*40),
            lambda r:r["case_manifest"][d.TARGETS[0]].update(sha256="0"*64)]
        for mutate in bad:
            r=copy.deepcopy(base)
            mutate(r)
            with self.assertRaises(ValueError):
                self.load(r)
        with self.assertRaisesRegex(ValueError,"altered original"):
            self.load(dummy(d.BASELINE,"embedded"),d.BASELINE,False)

    def test_score_bounds_and_direction(self):
        s=d.interval(5,10)
        self.assertAlmostEqual(s["lower"],.23659309,places=7)
        self.assertAlmostEqual(s["upper"],.76340691,places=7)
        self.assertEqual(d.bounds(s,s),"inconclusive")
        self.assertEqual(d.bounds(d.interval(0,20),d.interval(20,20)),"clear regression")
        self.assertEqual(d.bounds({"lower":0,"upper":.5},{"lower":.5,"upper":1}),"inconclusive")


if __name__=="__main__":
    unittest.main()
