# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Certify the embedded Go and external Pi runs over the same real trial matrix."""
import argparse
import hashlib
import json
from pathlib import Path
import re

from case_bank import case_files, cohort, SEALED_COMMIT
import tempfile
from readiness import RUNTIME_MODES
from report import REAL_TRIALS, wilson95, preview_gate, summarize


TIERS = ("core", "extended", "heldout")
BACKENDS = ("embedded", "external_process")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def bank(directory, staging):
    files = case_files(directory, staging, True)
    manifest = {}
    digest = hashlib.sha256()
    for file in files:
        data = file.read_bytes()
        c = json.loads(data)
        require(c["id"] == file.stem and c["tier"] in TIERS, "Invalid case identity")
        manifest[c["id"]] = {"tier": cohort(c), "threshold_tier": c["tier"], "sha256": hashlib.sha256(data).hexdigest()}
        digest.update(data)
    return manifest, digest.hexdigest()


def compare(left, right, manifest, digest, baseline_bytes=None):
    require(sum(c["tier"] == "heldout" for c in manifest.values()) == 20, "Expected 20 held-out cases")
    require(all(any(c["tier"] == tier for c in manifest.values()) for tier in TIERS), "Missing cohort")
    require(left is not None, "Embedded Go report required")
    reference = left
    for key, size in [("build_commit", 40), ("binary_sha256", 64), ("harness_commit", 40)]:
        require(re.fullmatch(f"[0-9a-f]{{{size}}}", reference.get(key, "")) and reference[key] == right.get(key),
                f"Candidate or harness mismatch ({key})")
    require(reference.get("model") and reference["model"] == right.get("model"), "Model mismatch")
    require(reference.get("usd_per_million_tokens") == right.get("usd_per_million_tokens"), "Price basis mismatch")
    require(right.get("operator_auth_check") == {"authenticated_requests": 1,
            "missing_auth_rejected": True, "missing_auth_requests": 0, "router_relay_requests": 0},
            "Missing external credential and route check")
    cases = [{"id": name, "tier": c["threshold_tier"]} for name,c in manifest.items()]
    wanted = {(c["id"], n) for c in cases for n in range(1,REAL_TRIALS+1)}
    result = {"build_commit": reference["build_commit"], "binary_sha256": reference["binary_sha256"],
              "harness_commit": reference["harness_commit"], "case_sha256": digest,
              "cohorts": {tier: {} for tier in TIERS}, "cases": {}, "passed": True}
    reports = dict(zip(BACKENDS, [left,right]))
    for backend, report in reports.items():
        require(report.get("backend") == backend and report.get("mode") == "real" and
                report.get("selection") == "all", "Expected one full real run per backend")
        require(report.get("runtime_mode") == RUNTIME_MODES[backend], "Agent runtime mismatch")
        require(report.get("heldout_commit")==SEALED_COMMIT, "Sealed bank mismatch")
        require(report.get("case_manifest") == manifest and report.get("case_sha256") == digest,
                "Case bytes or cohort mismatch")
        trials = report["trials"]
        require(len(trials) == len(wanted) and {(r["case"],r["trial"]) for r in trials} == wanted,
                "Missing, repeated or unexpected trial index")
        for r in trials:
            require(type(r["trial"]) is int and type(r["failures"]) is list and
                    r["passed"] is (not r["failures"]), "Inconsistent trial verdict")
            for key in ("operator_provider_requests","router_relay_requests","model_requests"):
                require(type(r.get(key)) is int and r[key] >= 0, "Missing backend counters")
            require(r["operator_provider_requests" if backend == "external_process" else "router_relay_requests"]
                    == r["model_requests"], "Inconsistent provider request count")
            if r["router_relay_requests" if backend == "external_process" else "operator_provider_requests"]:
                result["passed"] = False
        require(any(r["model_requests"] > 0 for r in trials), "No authenticated provider traffic")
        verdicts = summarize(cases, trials, "real")
        for verdict in verdicts:
            name = verdict["id"]
            result["cases"].setdefault(name, {"tier": manifest[name]["tier"]})[backend] = {
                "passed": verdict["passed"], "gate_passes": verdict["gate_passes"], "wilson95": verdict["wilson95"], "trials": [r["passed"] for r in sorted(
                    (r for r in trials if r["case"] == name), key=lambda r:r["trial"])]}
        for tier in TIERS:
            group = [r for r in trials if manifest[r["case"]]["tier"] == tier]
            vc = [v for v in verdicts if manifest[v["id"]]["tier"] == tier]
            summary = {"cases": len(vc), "cases_passed": sum(v["passed"] for v in vc),
                       "trials": len(group), "trials_passed": sum(r["passed"] for r in group)}
            summary["trial_wilson95"] = wilson95(summary["trials_passed"], len(group))
            for k in ("input_tokens","output_tokens","reasoning_tokens","estimated_cost_usd",
                      "operator_provider_requests","router_relay_requests","latency_ms"):
                values = [r.get(k) for r in group]
                summary[k] = sum(values) if None not in values else None
            elapsed = summary.pop("latency_ms")
            summary["mean_latency_ms"] = elapsed/len(group) if elapsed is not None else None
            result["cohorts"][tier][backend] = summary
        all_passed = all(v["passed"] for v in verdicts)
        require(report.get("passed") is all_passed, "Inconsistent backend verdict")
        result["passed"] &= all_passed and (report.get("unexpected_router_relay_requests") == 0)
    result["preview_eligible"] = False
    if baseline_bytes is not None:
        baseline_digest = hashlib.sha256(baseline_bytes).hexdigest()
        require(all(r.get("baseline_sha256") == baseline_digest for r in reports.values()), "Accepted baseline mismatch")
        baseline = json.loads(baseline_bytes)
        result["core_comparisons"] = {b: preview_gate(r, baseline) for b,r in reports.items()}
        result["preview_eligible"] = result["passed"] and all(g["eligible"] for g in result["core_comparisons"].values())
    return result


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--embedded", type=Path, required=True)
    for name in ("external","output"):
        p.add_argument("--"+name, type=Path, required=True)
    p.add_argument("--accepted-baseline", type=Path)
    args = p.parse_args()
    paths = {"embedded": args.embedded, "external_process": args.external}
    data = {key:path.read_bytes() for key,path in paths.items() if path is not None}
    with tempfile.TemporaryDirectory() as staging:
        result = compare(json.loads(data["embedded"]), json.loads(data["external_process"]), *bank(Path(__file__).parent/"cases",Path(staging)),
                         args.accepted_baseline.read_bytes() if args.accepted_baseline else None)
    result["report_sha256"] = {k:hashlib.sha256(v).hexdigest() for k,v in data.items()}
    args.output.mkdir(parents=True, exist_ok=False, mode=0o700)
    (args.output/"comparison.json").write_text(json.dumps(result,indent=2,allow_nan=False)+"\n")
    lines = ["# Assistant certification", "", f"Candidate `{result['build_commit']}`",
             "", "Certification gate: " + ("PASS" if result["passed"] else "FAIL"),
             "", "PREVIEW eligible: " + str(result["preview_eligible"]), "", "| Cohort | Measure | " + " | ".join(data) + " |", "|---|---|" + "---:|"*len(data)]
    for tier, columns in result["cohorts"].items():
        for key in columns["external_process"]:
            values = [columns[b][key] for b in data]
            lines.append("| " + " | ".join(str(v) if v is not None else "unavailable"
                                         for v in [tier,key,*values]) + " |")
    lines.extend(["", "| Case | Cohort | " + " | ".join(data) + " |","|---|---|" + "---|"*len(data)])
    for name,c in result["cases"].items():
        marks = [" / ".join("pass" if p else "fail" for p in c[b]["trials"]) for b in data]
        lines.append("| " + " | ".join([name,c["tier"],*marks]) + " |")
    (args.output/"comparison.md").write_text("\n".join(lines)+"\n")
    return 0 if (result["preview_eligible"] if args.accepted_baseline else result["passed"]) else 1


if __name__ == "__main__":
    raise SystemExit(main())
