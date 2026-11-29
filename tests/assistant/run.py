# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Run one immutable baseline or candidate evaluation from the checkout root."""
import argparse
from contextlib import ExitStack, contextmanager
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import subprocess
import tempfile
import time
from http.client import HTTPConnection
from urllib.parse import urlsplit


from case_bank import SEALED_COMMIT, SEALED_IDS, case_files, cohort
from operator_pi import install_pi, operator_env
from meter import Meter
from readiness import RUNTIME_MODES, ReadinessFailure, wait_for_assistant
from report import REAL_TRIALS, write_report

HERE = Path(__file__).resolve().parent
ROOT = HERE.parents[1]
# Only accepted on the ephemeral loopback fixture.
TEST_PASSWORD = "eval-only-dummy-local-9ae80894"
TEST_HASH = "$2b$12$dTDN8IR1rMzAnrJWWWlTJeRGVHB0dRr.5MTm.pfAIOSnEgUXPg81q"
CHILD_ENV = ("PATH", "HOME", "TMPDIR", "PLAYWRIGHT_BROWSERS_PATH", "LANG")
CODE = re.compile(r"[a-zA-Z0-9._:/-]{1,120}\Z")


def read_cases(selected, staging=None):
    include = selected in ("all","holdout","heldout") or selected in SEALED_IDS
    files = case_files(HERE / "cases", staging, include)
    cases = []
    for path in files:
        case = json.loads(path.read_text())
        if not CODE.fullmatch(case["id"]) or "/" in case["id"] or case["tier"] not in ("core", "extended", "heldout"):
            raise ValueError(f"Invalid case identity in {path.name}")
        if (selected == "structured-files" and case["id"].startswith("structured-file-")) or selected == "all" or selected in (cohort(case), case["id"]) or (selected == "holdout" and case["id"] in SEALED_IDS):
            cases.append((case, path))
    if not cases or len({case["id"] for case, _ in cases}) != len(cases):
        raise ValueError("No matching cases or duplicate IDs")
    return cases


@contextmanager
def fixture(binary, directory, meter, env):
    # Replay does not require the Linux real-fixture transport.
    from fixture_transport import fixture_endpoints, router_identity

    child = dict(env, DATA_DIR=str(directory),
                 ROUTER_BIN=str(binary), PORT="0", ROUTER_ADMIN_PASSWORD_HASH=TEST_HASH,
                 ASSISTANT_EVAL="1", ASSISTANT_EVAL_MODEL_URL=meter.base_url)
    if env.get("ASSISTANT_EVAL_BACKEND") == "external_process":
        if (directory / "operator-agent").is_dir():
            child.update(PI_CODING_AGENT_DIR=str(directory/"operator-agent"), PI_CODING_AGENT_SESSION_DIR=str(directory/"operator-sessions"))
        else:
            child.update(operator_env(directory, meter))
        child.pop("ASSISTANT_EVAL_MODEL_URL")
    else:
        child["ASSISTANT_EVAL_RELAY_TOKEN"] = meter.token
    proc = subprocess.Popen([ROOT / "examples/admin-assistant/start.sh"], cwd=ROOT,
                            env=child, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    try:
        # Fixture migration and seeding share CPU with local CI on some runners.
        deadline = time.monotonic() + int(os.environ.get("ASSISTANT_EVAL_STARTUP_SECONDS", "60"))
        identity = None
        key = directory/"database/oracle.key"
        while not identity:
            if proc.poll() is not None:
                raise RuntimeError("fixture-preview-exited")
            if time.monotonic() >= deadline:
                raise RuntimeError("fixture-router-startup-timeout" if key.is_file() else "fixture-seed-timeout")
            if key.is_file():
                try:
                    identity = router_identity(proc, directory, binary)
                except (FileNotFoundError, ConnectionRefusedError):
                    pass
            if not identity:
                time.sleep(.1)
        with fixture_endpoints(*identity, directory) as (url, oracle):
            # Recheck ancestry after fixture_endpoints has pinned the PID.
            if router_identity(proc, directory, binary) != identity:
                raise RuntimeError("fixture-router-owner")
            endpoint = urlsplit(url)
            conn = HTTPConnection(endpoint.hostname, endpoint.port, timeout=5)
            try:
                conn.request("GET", endpoint.path)
                if conn.getresponse().status != 401:
                    raise RuntimeError("fixture-console-authentication")
            finally:
                conn.close()
            try:
                wait_for_assistant(url, "admin", TEST_PASSWORD, expected_backend=env.get("ASSISTANT_EVAL_BACKEND"))
            except ReadinessFailure as exc:
                env = dict(env, ASSISTANT_FIXTURE_FAILURE=str(exc))
            yield dict(env, ASSISTANT_CONSOLE_URL=url, ASSISTANT_TEST_PASSWORD=TEST_PASSWORD,
                       ASSISTANT_VIEWER_PASSWORD=TEST_PASSWORD, ASSISTANT_ADMIN_SOCKET=str(oracle),
                       ASSISTANT_ADMIN_TOKEN=key.read_text().strip())
    finally:
        proc.terminate()
        proc.wait(timeout=80)


def browser_trial(path, mode, recording, env):
    result = {"passed": False, "failures": ["browser-runner"], "input_tokens": None, "output_tokens": None}
    try:
        p = subprocess.run(["node", HERE/"browser/trial.mjs", path, mode, recording], env=env,
                           cwd=ROOT, capture_output=True, timeout=240)
        value = json.loads(p.stdout)
        failures = value["failures"]
        if isinstance(failures, list) and all(isinstance(f, str) and CODE.fullmatch(f) for f in failures):
            passed = value.get("passed") is True and not failures and p.returncode == 0
            result.update(passed=passed, failures=failures or ([] if passed else ["browser-runner"]))
    except (subprocess.TimeoutExpired, ValueError, KeyError):
        pass
    return result


def estimated_cost(calls, rates):
    total = 0
    for call in calls:
        if call.get("status") != 200:
            continue
        if call.get("prompt_tokens") is None or call.get("completion_tokens") is None:
            return None
        rate = rates
        for tier in sorted(rates.get("tiers", []), key=lambda item: item["inputTokensAbove"]):
            if call["prompt_tokens"] > tier["inputTokensAbove"]:
                rate = tier
        cached = call.get("cached_tokens", 0)
        total += ((call["prompt_tokens"] - cached) * rate["input"] + cached * rate["cacheRead"]
                  + call["completion_tokens"] * rate["output"]) / 1_000_000
    return round(total, 9)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--backend", choices=("embedded", "external_process"), default="embedded")
    parser.add_argument("--mode", choices=("real", "replay"), default="real")
    parser.add_argument("--select", default="all", help="all, core, extended, heldout, structured-files, or one case ID")
    parser.add_argument("--binary", type=Path)
    parser.add_argument("--output", type=Path, required=False)
    parser.add_argument("--recordings", type=Path, default=HERE/"recordings")
    parser.add_argument("--accepted-baseline", type=Path, help="Accepted real 30-case baseline report.json for preview comparison")
    args = parser.parse_args()
    baseline_bytes = args.accepted_baseline.read_bytes() if args.accepted_baseline else None
    baseline = json.loads(baseline_bytes) if baseline_bytes is not None else None
    with tempfile.TemporaryDirectory(prefix="sealed-eval-") as staging:
        return execute(args, baseline_bytes, baseline, Path(staging))


def execute(args, baseline_bytes, baseline, staging):
    pairs = read_cases(args.select, staging)
    output = args.output or ROOT/"build/assistant-eval"/time.strftime("%Y%m%dT%H%M%SZ", time.gmtime())
    output.mkdir(parents=True, exist_ok=False, mode=0o700)
    cases = [case for case, _ in pairs]
    env = {key: os.environ[key] for key in CHILD_ENV if key in os.environ}
    commit = subprocess.check_output(["git","rev-parse","HEAD"], cwd=ROOT, text=True).strip()
    metadata = dict(mode=args.mode, build_commit=commit, harness_commit=commit, model="gpt-6-luna",
                    selection=args.select, case_sha256=hashlib.sha256(b"".join(p.read_bytes() for _,p in pairs)).hexdigest())
    if baseline_bytes is not None:
        metadata["baseline_sha256"] = hashlib.sha256(baseline_bytes).hexdigest()
    metadata["backend"] = args.backend
    metadata["runtime_mode"] = RUNTIME_MODES[args.backend]
    metadata["heldout_commit"] = SEALED_COMMIT
    metadata["case_manifest"] = {case["id"]: {"tier": cohort(case), "threshold_tier": case["tier"],
        "sha256": hashlib.sha256(path.read_bytes()).hexdigest()} for case, path in pairs}
    trials = []
    with ExitStack() as stack:
        meter = None
        if args.mode == "real":
            private = Path(stack.enter_context(tempfile.TemporaryDirectory(prefix="router-eval-")))
            binary = args.binary
            if binary is None:
                binary = private/"router"
                subprocess.run(["go","build","-ldflags",
                                f"-X github.com/metrum-ai/router/internal/buildinfo.Commit={commit}",
                                "-o",binary,"./cmd/metrum-ai-router"], cwd=ROOT, check=True)
            binary = binary.resolve(strict=True)
            version = subprocess.check_output([binary,"-version"],text=True)
            match = re.search(r"\bcommit=([0-9a-f]{40})\b",version)
            if not match:
                raise ValueError("Real evaluation requires a binary with its build commit")
            metadata["build_commit"] = match[1]
            metadata["binary_sha256"] = hashlib.sha256(binary.read_bytes()).hexdigest()
            subprocess.run(["make","prepare-admin-assistant-example"],cwd=ROOT,check=True)
            rates = json.loads((HERE/"eval-rates.json").read_text())
            metadata["usd_per_million_tokens"] = rates
            metadata["price_source"] = "gpt-6-luna evaluation price snapshot from 757a762b"
            env["ASSISTANT_EVAL_BACKEND"] = args.backend
            if args.backend == "external_process":
                prefix = private / "operator-install"
                cli, metadata["operator_pi"] = install_pi(HERE/"operator", prefix)
                metadata["operator_auth_check"] = json.loads(subprocess.check_output(
                    ["python3", HERE/"check_operator.py", cli], cwd=ROOT, text=True))
                env["ASSISTANT_EVAL_PI_CLI"] = str(cli)
            meter = stack.enter_context(Meter(backend=args.backend))
            (output/"recordings").mkdir()
        for case, path in pairs:
            for n in range(1, REAL_TRIALS + 1 if args.mode == "real" else 2):
                destination = output/"recordings"/f"{case['id']}-{n}.json" if meter else args.recordings/f"{case['id']}-1.json"
                with ExitStack() as trial:
                    trial_env = env
                    observation = None
                    if meter:
                        directory = trial.enter_context(tempfile.TemporaryDirectory(dir=private))
                        fixture_env = dict(env, ASSISTANT_EVAL_CATALOG="1") if case.get("catalog_fixture") else env
                        if case.get("scoped_fixture"):
                            fixture_env = dict(fixture_env, ASSISTANT_EVAL_CHART_SCOPE="1")
                        if case.get("write_action") or case.get("form_action"):
                            fixture_env = dict(fixture_env, ASSISTANT_EVAL_CONSOLE_WRITES="1")
                        if case.get("policy_action"):
                            fixture_env = dict(fixture_env, ASSISTANT_EVAL_POLICY_ACTION=case["policy_action"])
                        if case["id"].startswith("structured-file-"):
                            fixture_env = dict(fixture_env, ASSISTANT_EVAL_FILES="1", ASSISTANT_EVAL_CONSOLE_WRITES="1")
                        if case.get("form_action"):
                            fixture_env = dict(fixture_env, ASSISTANT_EVAL_FORM_ACTION=case["form_action"])
                        marker = counts = None
                        if case["id"] == "structured-file-private":
                            marker = "EVAL_" + secrets.token_hex(12).upper()
                            counts = Path(directory) / "file-observations.json"
                        observation = trial.enter_context(meter.trial(marker, counts))
                        if case.get("restart_primer"):
                            with fixture(binary, Path(directory), meter, fixture_env) as primer:
                                subprocess.run(["node", HERE/"browser/session-primer.mjs", path], cwd=ROOT, env=primer,
                                               check=True, timeout=150, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
                        trial_env = trial.enter_context(fixture(binary, Path(directory), meter, fixture_env))
                        if marker:
                            trial_env = dict(trial_env, ASSISTANT_FILE_MARKER=marker, ASSISTANT_FILE_COUNTS=str(counts),
                                             ASSISTANT_FILE_DATABASE=str(Path(directory) / "database/usage.sqlite"))
                    started = time.monotonic()
                    result = browser_trial(path, args.mode, destination, trial_env)
                    latency_ms = round((time.monotonic() - started) * 1000)
                if observation:
                    usage = observation.result
                    if not usage["requests"] and case["render"]["type"] not in ("none", "refusal"):
                        result["failures"].append("no-model-request")
                        result["passed"] = False
                    if usage["relay_attempts"]:
                        result["failures"].append("external-used-router-relay")
                        result["passed"] = False
                    result.update(operator_provider_requests=usage["requests"] if args.backend == "external_process" else 0,
                                  router_relay_requests=usage["relay_attempts"] if args.backend == "external_process" else usage["requests"],
                                  input_tokens=usage["prompt_tokens"], output_tokens=usage["completion_tokens"],
                                  reasoning_tokens=usage["reasoning_tokens"], cached_tokens=usage["cached_tokens"],
                                  model_requests=usage["requests"], latency_ms=latency_ms,
                                  transports=usage["transports"], reasoning_efforts=usage["reasoning_efforts"],
                                  estimated_cost_usd=estimated_cost(usage["calls"], rates))
                result.update(case=case["id"],trial=n)
                if meter:
                    metadata["unexpected_router_relay_requests"] = meter.relay_attempts
                trials.append(result)
                write_report(output,metadata,cases,trials,baseline)
                print(case["id"],n,"PASS" if result["passed"] else "FAIL",flush=True)
    passed = write_report(output,metadata,cases,trials,baseline)
    return 0 if passed else 1


if __name__ == "__main__":
    raise SystemExit(main())
