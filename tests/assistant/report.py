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


def write_report(folder, metadata, cases, trials):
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
    preview_eligible = (ok and metadata["mode"] == "real" and metadata["selection"] == "all"
                        and counts["core"]["total"] >= 30)
    document = {**metadata, "passed": ok, "preview_eligible": preview_eligible, "counts": counts, "usage": usage,
                "cases": results, "trials": trials}
    def write(name, data):
        temp = Path(folder, name + ".tmp")
        temp.write_text(data)
        temp.replace(Path(folder, name))
    write("report.json", json.dumps(document, indent=2, allow_nan=False) + "\n")
    md = ["# Assistant evaluation", "", f"Build `{metadata['build_commit']}` · {metadata['mode']} · {metadata['model']}", "",
          " | ".join(f"{tier} {n['passed']}/{n['total']}" for tier, n in counts.items()), "",
          f"Preview gate: {'PASS' if preview_eligible else 'NOT QUALIFIED'}", "",
          "| Case | Tier | Successful trials | Outcome | Failed assertions |",
          "|---|---|---:|---|---|"]
    for c in results:
        failed = ", ".join(f"{f} ({n})" for f, n in sorted(c["failures"].items()))
        outcome = "PASS" if c["passed"] else "FAIL"
        md.append(f"| {c['id']} | {c['tier']} | {c['passes']}/{c['trials']} | {outcome} | {failed} |")
    md.extend(["", "## Model usage", ""])
    for k,v in usage.items():
        md.append(f"- {k}: {v if v is not None else 'unavailable'}")
    write("report.md", "\n".join(md) + "\n")
    return ok
