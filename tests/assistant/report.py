# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Summarize immutable first-attempt outcomes; every selected case counts."""
from case_bank import cohort, SEALED_IDS
import json
from collections import Counter
from pathlib import Path


REAL_TRIALS = 5
GATE_TRIALS = 3


def wilson95(passes, n):
    """Two-sided 95% Wilson score interval for the observed trial pass proportion."""
    if not n:
        return None
    z = 1.959963984540054
    p = passes / n
    scale = 1 + z*z/n
    center = (p + z*z/(2*n)) / scale
    margin = z * ((p*(1-p) + z*z/(4*n))/n)**0.5 / scale
    return [max(0.0, center-margin), min(1.0, center+margin)]


def summarize(cases, trials, mode, real_trials=REAL_TRIALS):
    required = real_trials if mode == "real" else 1
    results = []
    for case in cases:
        attempts = [t for t in trials if t["case"] == case["id"]]
        numbers = sorted(t["trial"] for t in attempts)
        complete = numbers == list(range(1, required + 1))
        passed = sum(t["passed"] for t in attempts)
        gate_passes = sum(t["passed"] for t in attempts if 1 <= t["trial"] <= GATE_TRIALS)
        threshold = (2 if case["tier"] == "extended" else GATE_TRIALS) if mode == "real" else 1
        failures = Counter(f for t in attempts for f in t["failures"])
        if not complete:
            failures["incomplete-trials"] += 1
        results.append(dict(id=case["id"], tier=case["tier"], passed=complete and gate_passes >= threshold,
                            gate_passes=gate_passes, wilson95=wilson95(passed,len(attempts)),
                            passes=passed, trials=len(attempts), required=threshold, failures=dict(failures)))
    return results


def complete_core(report, real_trials=REAL_TRIALS):
    if report.get("mode") != "real" or report.get("selection") not in ("core", "all"):
        return None
    cases, trials = report.get("cases", []), report.get("trials", [])
    tiers = {c["id"]: c["tier"] for c in cases}
    manifest = report.get("case_manifest")
    if not tiers or len(tiers) != len(cases):
        return None
    if manifest is not None and tiers != {k:v["threshold_tier"] for k,v in manifest.items()}:
        return None
    if report["selection"] == "all" and not manifest:
        return None
    if report["selection"] == "core" and set(tiers.values()) != {"core"}:
        return None
    expected = {(identity,n) for identity in tiers for n in range(1,real_trials+1)}
    if len(trials) != len(expected) or {(t["case"],t["trial"]) for t in trials} != expected:
        return None
    if any(type(t["trial"]) is not int or type(t["failures"]) is not list or
           t["passed"] is not (not t["failures"]) for t in trials):
        return None
    verdicts = summarize(cases,trials,"real",real_trials)
    if any(actual["passed"] is not derived["passed"] for actual,derived in zip(cases,verdicts)):
        return None
    core = {identity for identity,tier in tiers.items() if tier == "core"}
    return core, {c["id"] for c in verdicts if c["id"] in core and c["passed"]}


def preview_gate(candidate, baseline):
    if baseline is None:
        return {"eligible": False, "reason": "Accepted baseline report required"}
    before, after = complete_core(baseline,GATE_TRIALS), complete_core(candidate)
    if before is None or after is None or len(before[0]) != 30 or not before[0] <= after[0]:
        return {"eligible": False, "reason": "Complete real trials covering all 30 original core IDs required"}
    original, prior = before
    current = original & after[1]
    lost = sorted(prior - current)
    added_failed = sorted(after[0] - original - after[1])
    eligible = not lost and not added_failed and len(current) > len(prior)
    return {"eligible": eligible, "reason": "Original cohort improved and added core cases passed" if eligible else
            "Prior passing cases lost" if lost else "Added core cases failed" if added_failed else "Original cohort did not improve",
            "baseline_passed": len(prior), "candidate_passed": len(current), "lost": lost, "added_failed": added_failed}


def paired_metrics(candidate, baseline):
    """Compare identical real case IDs and trial numbers, retaining missing measurements."""
    def index(report):
        return {(t["case"], t["trial"]): t for t in report["trials"]}
    left, right = index(baseline), index(candidate)
    keys = sorted(left.keys() & right.keys())
    def metrics(rows):
        def total(key):
            values = [r.get(key) for r in rows]
            return sum(values) if values and None not in values else None
        elapsed = total("latency_ms")
        return dict(trials=len(rows), passed=sum(r["passed"] for r in rows),
                    mean_latency_ms=elapsed / len(rows) if elapsed is not None else None,
                    **{key: total(key) for key in ("input_tokens", "output_tokens",
                       "reasoning_tokens", "estimated_cost_usd")})
    return {"baseline": metrics([left[k] for k in keys]),
            "candidate": metrics([right[k] for k in keys]),
            "unmatched_candidate_trials": len(right.keys() - left.keys())}


def write_report(folder, metadata, cases, trials, baseline=None):
    results = summarize(cases, trials, metadata["mode"])
    counts = {}
    for tier in ("core", "extended", "heldout"):
        selected = [c for c in results if cohort(c) == tier]
        counts[tier] = dict(passed=sum(c["passed"] for c in selected), total=len(selected))
    ok = bool(results) and all(c["passed"] for c in results)
    usage = {}
    for key in ("input_tokens", "output_tokens", "reasoning_tokens", "cached_tokens", "model_requests", "estimated_cost_usd"):
        values = [t.get(key) for t in trials]
        usage[key] = sum(values) if values and all(v is not None for v in values) else None
    if metadata["mode"] == "real":
        for item in results:
            measured = [t.get("latency_ms") for t in trials if t["case"] == item["id"]]
            item["mean_latency_ms"] = sum(measured) / len(measured) if measured and None not in measured else None
    changes = [{"id": c["id"], "reason": c["change_reason"], "issues": c.get("bugs", [])}
               for c in cases if "change_reason" in c and c["id"] not in SEALED_IDS]
    fixture_note = ("Each real attempt uses a newly seeded instance with its own daily budget of 4,000,000 model tokens and 90 requests per minute. "
                    "The #1272 fixture checks key, project/environment and global defaults per dimension. "
                    "Only a whole-policy unlimited declaration is reported as explicitly unlimited. "
                    "Reports produced before this fixture change retain their original quota semantics. "
                    "Earlier HTTP 429 daily-budget failures retain their recorded verdicts. "
                    "All real cases check authenticated assistant discovery once per fixture before trials. "
                    "Only HTTP 202 with runtime.state=starting permits bounded backoff. A terminal preflight "
                    "or post-ready 503 fails the attempt. The security-today cold-start failure on 00297da7 "
                    "remains 2/3 (#1274, https://github.com/metrum-ai/router/issues/1274). "
                    "Scoped catalog assertions distinguish explicitly identified other groups and policy domains. "
                    "Earlier reports retain their recorded verdicts, including analysis-group-weights on f99783fe.")
    document = {"decision_trial_indices": [1,2,3] if metadata["mode"]=="real" else [1], **metadata, "passed": ok, "counts": counts, "usage": usage,
                "case_changes": changes, "fixture_note": fixture_note, "cases": results, "trials": trials}
    if metadata["mode"] == "real":
        document["readiness_cases"] = {
            "ids": [c["id"] for c in cases],
            "reason": "Authenticate and wait for explicit startup before the first attempt on each fresh fixture.",
            "issue": "https://github.com/metrum-ai/router/issues/1274",
        }
    if baseline and baseline.get("mode") == metadata["mode"] == "real":
        document["paired_metrics"] = paired_metrics(document, baseline)
    gate = preview_gate(document, baseline)
    document.update(preview_eligible=False, core_comparison=gate, preview_gate={"eligible":False,"reason":"Full passing paired matrix required"})
    def write(name, data):
        temp = Path(folder, name + ".tmp")
        temp.write_text(data)
        temp.replace(Path(folder, name))
    write("report.json", json.dumps(document, indent=2, allow_nan=False) + "\n")
    md = ["# Assistant evaluation", "", f"Build `{metadata['build_commit']}` · {metadata['mode']} · {metadata['model']}", "",
          " | ".join(f"{tier} {n['passed']}/{n['total']}" for tier, n in counts.items()), "",
          f"Strict result: {'PASS' if ok else 'FAIL'}",
          "Preview eligibility requires the full paired matrix.",
          f"Historical core comparison: {'ELIGIBLE' if gate['eligible'] else 'INELIGIBLE'} — {gate['reason']}",
          f"Passing core cases (baseline → candidate): {gate.get('baseline_passed', 'unavailable')} → {gate.get('candidate_passed', 'unavailable')}",
          f"Accepted baseline SHA-256: {metadata.get('baseline_sha256', 'absent')}",
          f"Prior passing cases lost: {', '.join(gate.get('lost', [])) or 'none identified'}", fixture_note, "",
          "| Case | Tier | All trial passes | First-three passes | Wilson 95% | Outcome | Failed assertions |",
          "|---|---|---:|---:|---|---|---|"]
    for c in results:
        failed = ", ".join(f"{f} ({n})" for f, n in sorted(c["failures"].items()))
        outcome = "PASS" if c["passed"] else "FAIL"
        interval = c["wilson95"]
        bounds = f"{interval[0]:.1%}–{interval[1]:.1%}" if interval else "unavailable"
        md.append(f"| {c['id']} | {c['tier']} | {c['passes']}/{c['trials']} | {c['gate_passes']} | {bounds} | {outcome} | {failed} |")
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
    if "paired_metrics" in document:
        pairs = document["paired_metrics"]
        md.extend(["", "## Matched real trials", "",
                   "| Measure | Baseline | Candidate |", "|---|---:|---:|"])
        for key, value in pairs["baseline"].items():
            right = pairs["candidate"][key]
            md.append(f"| {key} | {value if value is not None else 'unavailable'} | {right if right is not None else 'unavailable'} |")
        md.append(f"Unmatched candidate trials: {pairs['unmatched_candidate_trials']}")
    write("report.md", "\n".join(md) + "\n")
    return ok
