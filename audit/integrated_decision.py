#!/usr/bin/env python3
"""Offline #1254 decision analysis. Reads original reports without rescoring trials.

From the shared workspace, after the fixed five-attempt run completes:
  python audit/integrated_decision.py --audit-dir audit \
    --embedded audit/matrix-five-719a7e3c-embedded/report.json \
    --external audit/matrix-five-719a7e3c-external_process/report.json \
    --harness 719a7e3c6a0f212948284c3e8683454d72c16978 --output audit/integrated-decision

The run owner supplies the original candidate reports. The analyzer verifies
their numbering and records their hashes; reports alone cannot establish that
an unpublished attempt was never replaced before capture.
"""
import argparse
import hashlib
import json
import math
from pathlib import Path
import re

ARMS = ("embedded", "external_process")
TARGETS = ("hourly-cost", "provider-tokens", "requests-by-model-group", "requests-hourly",
           "spend-by-provider", "viewer-security-denied", "users-keys-quotas")
ADDED = "remaining-quotas-by-user"
TIERS = ("core", "extended", "heldout")
CANDIDATE, IMMEDIATE, BASELINE = "a7039c86", "c3db2f20", "bcf7c757"
SEALED = "cbd211ce393a51992251f812c5dd8b61fea1595d"
# Frozen original report bytes, in ARMS order. An offline regrade is a different experiment.
ORIGINALS = {
    IMMEDIATE: ("51474d8a953da70ca30f26fa8329b0e995c48752c5d26e8bb5b7ef9f696a70d9",
                "c6eadea0480ed90100357c1a3a33b10e91a204f36f2b5cb7c3b0f423a21f4603"),
    BASELINE: ("76aa19d3c66f06015f3ed47fef85f396a965ca7d0cfa319db984ec207860a9c9",
               "9ac7650e3ed4c2d24a4cfe6473d6bb374e64f4581c0ce678ac20a01410db52eb"),
}
# Product, executable, concatenated case bytes, canonical manifest (IDs, tiers, individual hashes).
PINS = {
    CANDIDATE: ("a7039c86a00ce39ca6fc2c613d0cc2f72908c1d0", "288802f8a71212fee49c9fe977d63046ea513761f4dc65f92f8ff0f5d6ce4de4",
                "bf792c8a1efc94feae6570c8eeb5ebf0717f6f8c41926076f07d7929c9f1ce52", "f62e2adeb9890450bf5bc54b79afd8f7086d46c7fa16ecf0d2c073b913e4a9ca"),
    IMMEDIATE: ("c3db2f20756bb51079d9028af6488a7ab35d2655", "850b8157464c727becfd1b5187dc0aff47688a19e9dcd73e0c1ff3f64c71a09b",
                "68424ca836e18b99ec91e737d2f443d3f424e8576c1d2323b0ca464801c8dd23", "9bad8fa5957920c712bd55ba9d776d15acceb93623c4bd0748bced85b443525b"),
    BASELINE: ("bcf7c757015f0ad7f955787ec2093ee515229675", "a63357041b3011a361c29e7ad40656ff02696a59b66c6f8a74849f3eb5bfd8bd",
               "fa59a86d2a4e9b8cb9dcedd783726cbc39c564fb704e02b85c4157feae159ddf", "fb6debe1c5f582ab1307fa3b04aa22d93e361664f9212df605b7b22d8be17ca0"),
}
NOTE = ("Historical reports use their original evaluators and original first attempts. Common IDs do not "
        "imply identical assertions. These are nominal, exploratory trial-level Wilson intervals: repeated "
        "attempts share cases and case difficulties differ. There is no multiplicity adjustment. Overlap "
        "does not establish equivalence, and the comparison cannot attribute a change to a particular fix.")


def require(condition, message):
    if not condition:
        raise ValueError(message)


def digest(data):
    return hashlib.sha256(data).hexdigest()


def manifest_hash(manifest):
    return digest(json.dumps(manifest, sort_keys=True, separators=(",", ":")).encode())


def read_arm(path, tag, backend, harness):
    data = path.read_bytes()
    sha = digest(data)
    if tag in ORIGINALS:
        require(sha == ORIGINALS[tag][ARMS.index(backend)], f"{tag} {backend}: altered original report")
    r = json.loads(data)
    manifest = r["case_manifest"]
    require((r["build_commit"], r["binary_sha256"], r["case_sha256"], manifest_hash(manifest)) == PINS[tag],
            f"{tag} {backend}: unexpected product, binary or case bank")
    require(re.fullmatch("[0-9a-f]{40}", harness) and r["harness_commit"] == harness, "unexpected evaluator")
    require(r["backend"] == backend and r["runtime_mode"] == ("embedded-go" if backend=="embedded" else "external-rpc")
            and r["mode"] == "real" and r["selection"] == "all" and r["model"] == "gpt-6-luna"
            and r["heldout_commit"] == SEALED, "unexpected run configuration")
    require(r["unexpected_router_relay_requests"] == 0, "unexpected relay")
    if backend == "external_process":
        require(r["operator_auth_check"] == {"authenticated_requests":1, "missing_auth_rejected":True,
                "missing_auth_requests":0, "router_relay_requests":0} and r["operator_pi"]=={"version":"1.6.0",
                "lock_sha256":"ecf3132bb5467503c5a5a91323e3a234bbd7559d5e80f4cd290b522ed8a2d0d3"},
                "external authentication or runtime mismatch")
    counts = [sum(v["tier"]==tier for v in manifest.values()) for tier in TIERS]
    require(counts == [30 if tag==BASELINE else 31,11,20] and set(TARGETS)<=manifest.keys(), "cohort mismatch")
    attempts = {k:[] for k in manifest}
    n = 5 if tag==CANDIDATE else 3
    for t in r["trials"]:
        k = t["case"]
        require(k in attempts and type(t["trial"]) is int and t["trial"]==len(attempts[k])+1
                and t["trial"]<=n, "unknown, repeated, reordered or missing attempt")
        require(type(t["failures"]) is list and all(isinstance(f,str) and f for f in t["failures"])
                and t["passed"] is (not t["failures"]), "inconsistent original verdict")
        direct, relay, requests = (t[k] for k in ("operator_provider_requests","router_relay_requests","model_requests"))
        require(all(type(i) is int and i>=0 for i in (direct,relay,requests))
                and (direct,relay)==((requests,0) if backend=="external_process" else (0,requests)), "wrong request route")
        if requests:
            require(set(t["reasoning_efforts"])=={"medium"} and set(t["transports"])=={"responses"}, "model policy mismatch")
        attempts[k].append({"attempt":t["trial"], "passed":t["passed"], "failures":t["failures"]})
    require(any(t["model_requests"] for t in r["trials"]), "no model traffic recorded")
    require(all(len(a)==n for a in attempts.values()), "incomplete matrix")
    info = {k:r[k] for k in ("build_commit","harness_commit","binary_sha256","case_sha256","heldout_commit","model","fixture_note")}
    return {"metadata":dict(info,report_sha256=sha), "manifest":manifest, "attempts":attempts}


def interval(k,n):
    z = 1.95996398454
    p = k/n
    denom = 1+z*z/n
    center = (p+z*z/(2*n))/denom
    half = z*math.sqrt(p*(1-p)/n+z*z/(4*n*n))/denom
    return {"successes":k,"attempts":n,"rate":p,"lower":0 if k==0 else center-half,
            "upper":1 if k==n else center+half}


def bounds(a,b):
    if a["upper"] < b["lower"]:
        return "clear regression"
    if a["lower"] > b["upper"]:
        return "clear improvement"
    return "inconclusive"


def summarize(arm, ids):
    rows = [t for k in ids for t in arm["attempts"][k]]
    return interval(sum(t["passed"] for t in rows),len(rows))


def compare(left,right):
    lm,rm=left["manifest"],right["manifest"]
    common=set(lm)&set(rm)
    require(all(lm[k]["tier"]==rm[k]["tier"] for k in common), "cohort reclassification")
    require(common>=set(TARGETS) and set(lm)^set(rm) in (set(),{ADDED}), "unexpected common IDs")
    groups={tier:{k for k in common if lm[k]["tier"]==tier} for tier in TIERS}
    groups.update(all_common=common,original_core=groups["core"]-{ADDED},targeted=set(TARGETS),remaining=common-set(TARGETS))
    if ADDED in common:
        groups["added_chart"]={ADDED}
    groups.update({k:{k} for k in TARGETS})
    stats={}
    for name,ids in groups.items():
        a,b=summarize(left,ids),summarize(right,ids)
        stats[name]={"ids":sorted(ids),"left":a,"right":b,"delta_pp":100*(a["rate"]-b["rate"]),
                     "interval_result":bounds(a,b)}
    return {"only_left":sorted(set(lm)-common),"only_right":sorted(set(rm)-common),
            "changed_case_hashes":sorted(k for k in common if lm[k]["sha256"]!=rm[k]["sha256"]),
            "clear_regressions":[k for k,v in stats.items() if v["interval_result"]=="clear regression"], "groups":stats}


def gate(arm):
    failures=[]
    later=[]
    core={k for k,v in arm["manifest"].items() if v["tier"]=="core"}
    for k,rows in sorted(arm["attempts"].items()):
        for t in rows:
            if not t["passed"]:
                row=dict(case=k,tier=arm["manifest"][k]["tier"],**t)
                if k in core and t["attempt"]<=3:
                    failures.append(row)
                if t["attempt"]>=4:
                    later.append(row)
    return {"passed":not failures,"core_cases_passed":len(core)-len({f["case"] for f in failures}),
            "core_cases":len(core),"first_three_core_failures":failures,"attempt_four_five_failures":later}


def analyze(runs):
    pairs=[(IMMEDIATE,BASELINE)]
    out={"method":NOTE,"targets":TARGETS,"inputs":runs,"comparisons":{}}
    if CANDIDATE in runs:
        pairs=[(CANDIDATE,BASELINE),(CANDIDATE,IMMEDIATE)]+pairs
        out["candidate_gate"]={b:gate(runs[CANDIDATE][b]) for b in ARMS}
    for tag,arms in runs.items():
        left,right=(arms[b] for b in ARMS)
        for key in ("fixture_note","harness_commit","case_sha256","binary_sha256","model"):
            require(left["metadata"][key]==right["metadata"][key], f"{tag}: backend mismatch {key}")
    for a,b in pairs:
        out["comparisons"][a+" vs "+b]={arm:compare(runs[a][arm],runs[b][arm]) for arm in ARMS}
    if CANDIDATE in runs:
        base=out["comparisons"][CANDIDATE+" vs "+BASELINE]
        clears=all(base[b]["groups"]["heldout"]["interval_result"]=="clear improvement" for b in ARMS)
        out["heldout_clears_baseline_both"]=clears
        out["decision"]="criteria met; review required" if clears and all(g["passed"] for g in out["candidate_gate"].values()) else "hold preview"
    else:
        out["decision"]="historical context only; decision pending"
    return out


def fmt(s):
    return f"{s['successes']}/{s['attempts']} ({100*s['rate']:.1f}%, {100*s['lower']:.1f}–{100*s['upper']:.1f}%)"


def markdown(out):
    lines=["# #1254 integrated decision", "", "**"+out["decision"]+"**", "", NOTE, "",
           "Rates use every original numbered attempt. Intervals are two-sided Wilson 95%. "
           "The held-out decision baseline is bcf7c757; c3db2f20 is the immediate comparator. "
           "Each contrast uses that pair’s common IDs. The added chart is reported separately where available."]
    for b,g in out.get("candidate_gate",{}).items():
        lines+=["",f"## {b} core gate", "", f"{g['core_cases_passed']}/{g['core_cases']} core cases passed attempts 1–3."]
        for label,key in (("Failed first-three core attempts","first_three_core_failures"),
                          ("Failures on attempts 4 and 5, all cohorts","attempt_four_five_failures")):
            lines+=["","### "+label,""]
            lines += [f"- {f['case']} ({f['tier']}), attempt {f['attempt']}: "+", ".join(f["failures"])
                      for f in g[key]] or ["None."]
    for comparison,arms in out["comparisons"].items():
        lines+=["","## "+comparison]
        for arm,row in arms.items():
            lines+=["","### "+arm,"","Clear regressions (upper below comparator lower): "+(", ".join(row["clear_regressions"]) or "none")+".","",
                    "| Common IDs | Left successes / attempts (rate, CI) | Right successes / attempts (rate, CI) | Δ pp | Interval finding |",
                    "|---|---:|---:|---:|---|"]
            for name,v in row["groups"].items():
                lines.append(f"| {name} ({len(v['ids'])}) | {fmt(v['left'])} | {fmt(v['right'])} | {v['delta_pp']:+.2f} | {v['interval_result']} |")
            lines+=["",f"Only left: {', '.join(row['only_left']) or 'none'}. Only right: {', '.join(row['only_right']) or 'none'}. "
                    f"Changed case hashes on common IDs: {len(row['changed_case_hashes'])}. See JSON for IDs."]
    lines+=["","## Original inputs","","| Build | Backend | Harness | Report SHA-256 |","|---|---|---|---|"]
    for tag,arms in out["inputs"].items():
        for arm,r in arms.items():
            m=r["metadata"]
            lines.append(f"| {tag} | {arm} | `{m['harness_commit']}` | `{m['report_sha256']}` |")
    return "\n".join(lines)+"\n"


def main():
    p=argparse.ArgumentParser(description=__doc__)
    p.add_argument("--audit-dir",type=Path,required=True,help="Directory with original matrix-<commit>-<backend>/report.json files")
    p.add_argument("--embedded",type=Path,help="Complete original candidate embedded report.json")
    p.add_argument("--external",type=Path,help="Complete original candidate external Pi report.json")
    p.add_argument("--harness",help="Expected candidate harness full Git SHA")
    p.add_argument("--historical-only",action="store_true",help="Produce historical comparison only; never decide")
    p.add_argument("--output",type=Path,required=True,help="New directory for decision.json and decision.md")
    args=p.parse_args()
    if args.historical_only:
        if any((args.embedded,args.external,args.harness)):
            p.error("historical-only cannot consume candidate inputs")
    elif not all((args.embedded,args.external,args.harness)):
        p.error("both complete candidate arms and expected harness SHA are required")
    runs={}
    for tag in (BASELINE,IMMEDIATE):
        runs[tag]={b:read_arm(args.audit_dir/f"matrix-{tag}-{b}"/"report.json",tag,b,PINS[tag][0]) for b in ARMS}
    if not args.historical_only:
        runs[CANDIDATE]={b:read_arm(path,CANDIDATE,b,args.harness) for b,path in zip(ARMS,(args.embedded,args.external))}
    result=analyze(runs)
    args.output.mkdir(parents=True,exist_ok=False)
    (args.output/"decision.json").write_text(json.dumps(result,indent=2,allow_nan=False)+"\n")
    (args.output/"decision.md").write_text(markdown(result))


if __name__=="__main__":
    main()
