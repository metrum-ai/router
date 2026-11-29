# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Summarize immutable first-attempt outcomes; every selected case counts."""
import json
from collections import Counter
from pathlib import Path


def summarize(cases, trials, mode):
    required = 3 if mode == "real" else 1
    results = []
    for case in cases:
        attempts = [t for t in trials if t["case"] == case["id"]]
        numbers = sorted(t["trial"] for t in attempts)
        complete = numbers == list(range(1, required + 1))
        passed = sum(t["passed"] for t in attempts)
        threshold = 2 if mode == "real" and case["tier"] == "extended" else required
        failures = Counter(f for t in attempts for f in t["failures"])
        if not complete:
            failures["incomplete-trials"] += 1
        results.append(dict(id=case["id"], tier=case["tier"], passed=complete and passed >= threshold,
                            passes=passed, trials=len(attempts), required=threshold, failures=dict(failures)))
    return results


def complete_core(report):
    if report.get("mode") != "real" or report.get("selection") not in ("core", "all"):
        return None
    cases, trials = report.get("cases", []), report.get("trials", [])
    if len(cases) != 30 or len(trials) != 90:
        return None
    passed = set()
    identities = set()
    for case in cases:
        identity = case["id"]
        attempts = [t for t in trials if t["case"] == identity]
        if (identity in identities or case["tier"] != "core"
                or sorted(t["trial"] for t in attempts) != [1, 2, 3]
                or any(type(t["failures"]) is not list or t["passed"] is not (not t["failures"]) for t in attempts)):
            return None
        identities.add(identity)
        success = all(t["passed"] for t in attempts)
        if case["passed"] is not success:
            return None
        if success:
            passed.add(identity)
    return identities, passed


def preview_gate(candidate, baseline):
    if baseline is None:
        return {"eligible": False, "reason": "Accepted baseline report required"}
    before, after = complete_core(baseline), complete_core(candidate)
    if before is None or after is None or before[0] != after[0]:
        return {"eligible": False, "reason": "Both reports must cover the same 30 real core cases with three trials each"}
    lost = sorted(before[1] - after[1])
    eligible = not lost and len(after[1]) > len(before[1])
    return {"eligible": eligible, "reason": "Improved case pass rate with no losses" if eligible else
            "Prior passing cases lost" if lost else "Case pass rate did not improve",
            "baseline_passed": len(before[1]), "candidate_passed": len(after[1]), "lost": lost}


def write_report(folder, metadata, cases, trials, baseline=None):
    results = summarize(cases, trials, metadata["mode"])
    counts = {}
    for tier in ("core", "extended"):
        selected = [c for c in results if c["tier"] == tier]
        counts[tier] = dict(passed=sum(c["passed"] for c in selected), total=len(selected))
    ok = bool(results) and all(c["passed"] for c in results)
    usage = {}
    for key in ("input_tokens", "output_tokens", "estimated_cost_usd"):
        values = [t.get(key) for t in trials]
        usage[key] = sum(values) if values and all(v is not None for v in values) else None
    changes = [{"id": c["id"], "reason": c["change_reason"], "issues": c["bugs"]}
               for c in cases if "change_reason" in c]
    fixture_note = ("Each real attempt uses a newly seeded instance with its own daily budget of 4,000,000 model tokens and 90 requests per minute. "
                    "The #1272 fixture checks key, project/environment and global defaults per dimension. "
                    "Only a whole-policy unlimited declaration is reported as explicitly unlimited. "
                    "Reports produced before this fixture change retain their original quota semantics. "
                    "Earlier HTTP 429 daily-budget failures retain their recorded verdicts. "
                    "All real cases check authenticated assistant discovery once per fixture before trials. "
                    "Only HTTP 202 with runtime.state=starting permits bounded backoff. A terminal preflight "
                    "or post-ready 503 fails the attempt. The security-today cold-start failure on 00297da7 "
                    "remains 2/3 (#1274, https://github.com/metrum-ai/router/issues/1274).")
    document = {**metadata, "passed": ok, "counts": counts, "usage": usage,
                "case_changes": changes, "fixture_note": fixture_note, "cases": results, "trials": trials}
    if metadata["mode"] == "real":
        document["readiness_cases"] = {
            "ids": [c["id"] for c in cases],
            "reason": "Authenticate and wait for explicit startup before the first attempt on each fresh fixture.",
            "issue": "https://github.com/metrum-ai/router/issues/1274",
        }
    gate = preview_gate(document, baseline)
    document.update(preview_eligible=gate["eligible"], preview_gate=gate)
    def write(name, data):
        temp = Path(folder, name + ".tmp")
        temp.write_text(data)
        temp.replace(Path(folder, name))
    write("report.json", json.dumps(document, indent=2, allow_nan=False) + "\n")
    md = ["# Assistant evaluation", "", f"Build `{metadata['build_commit']}` · {metadata['mode']} · {metadata['model']}", "",
          " | ".join(f"{tier} {n['passed']}/{n['total']}" for tier, n in counts.items()), "",
          f"Strict result: {'PASS' if ok else 'FAIL'}",
          f"Preview gate: {'ELIGIBLE' if gate['eligible'] else 'INELIGIBLE'} — {gate['reason']}",
          f"Passing core cases (baseline → candidate): {gate.get('baseline_passed', 'unavailable')} → {gate.get('candidate_passed', 'unavailable')}",
          f"Accepted baseline SHA-256: {metadata.get('baseline_sha256', 'absent')}",
          f"Prior passing cases lost: {', '.join(gate.get('lost', [])) or 'none identified'}", fixture_note, "",
          "| Case | Tier | Successful trials | Outcome | Failed assertions |",
          "|---|---|---:|---|---|"]
    for c in results:
        failed = ", ".join(f"{f} ({n})" for f, n in sorted(c["failures"].items()))
        outcome = "PASS" if c["passed"] else "FAIL"
        md.append(f"| {c['id']} | {c['tier']} | {c['passes']}/{c['trials']} | {outcome} | {failed} |")
    if "readiness_cases" in document:
        policy = document["readiness_cases"]
        md.extend(["", "## Fixture readiness", "", policy["reason"] + " " + policy["issue"],
                   "", "Affected cases: " + ", ".join(policy["ids"])])
    md.extend(["", "## Case changes", ""])
    for change in changes:
        md.append(f"- {change['id']}: {change['reason']} " + " ".join(change["issues"]))
    md.extend(["", "## Model usage", ""])
    for k,v in usage.items():
        md.append(f"- {k}: {v if v is not None else 'unavailable'}")
    write("report.md", "\n".join(md) + "\n")
    return ok
