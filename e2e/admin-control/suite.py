# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Exercise the shipped admin CLI against a fresh local server."""
import argparse
import collections
import datetime
import json
import hmac
import secrets
import re
import sqlite3
import time
import urllib.request
import urllib.error
import subprocess
from pathlib import Path

from server import instance, migrate


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--bindir", required=True, type=Path)
    parser.add_argument("--full", action="store_true")
    args = parser.parse_args()
    bindir = args.bindir.resolve()
    operations = {op["ID"]: op for op in json.loads((bindir / "inventory.json").read_text())}
    results = {}
    with instance(bindir, args.full) as (root, serving, url, key, env, router):
        flags = ["--router-url", url, "--admin-key-file", key]
        def command(case, argv, known=None, expected_error=None, accepted=(0,), run_env=None):
            result = subprocess.run([bindir / "metrum-ai-routerctl", *argv], cwd=root,
                                    capture_output=True, env=env if run_env is None else run_env, timeout=30)
            if expected_error:
                status = "PASS" if result.returncode and expected_error.encode() in result.stderr else "FAIL"
                print(status, case)
                results[case] = status
                return b""
            if known:
                item, symptom = known
                if result.returncode == 0:
                    status = "XPASS"
                elif symptom.encode() in result.stderr:
                    status = "XFAIL"
                else:
                    status = "FAIL"
                print(f"{status} {case} (#1404 item {item})")
            else:
                status = "PASS" if result.returncode in accepted else "FAIL"
                print(status, case, " ".join(re.findall(r"HTTP [0-9]{3}|admin API [0-9]{3}", result.stderr.decode(errors="replace"))))
            if results.get(case) not in ("FAIL", "XPASS"):
                results[case] = status
            return result.stdout if result.returncode in accepted else b""

        def check_named(case, argv, check, run_env=None):
            output = command(case, argv, run_env=run_env)
            try:
                valid = check(json.loads(output))
            except (ValueError, KeyError, TypeError):
                valid = False
            if not valid:
                results[case] = "FAIL"
                print("FAIL", case, "unexpected named command output")

        def resource(case, body=None, known=None, query=None, revision=None, **params):
            op = operations[case]
            path = op["Path"].format(**params)
            argv = ["admin-resource", op["Method"], "--path", path, *flags]
            if body is not None:
                argv.extend(["--body", json.dumps(body)])
            if revision is not None:
                argv.extend(["--if-match", f'"rev-{revision}"'])
            if query:
                argv.extend(["--query", query])
            return command(case, argv, known)

        def wait_for_lookup_reports(request_id):
            deadline = time.monotonic() + 12

            def probe(path, query=None, allow_missing=False):
                args = [bindir / "metrum-ai-routerctl", "admin-resource", "GET", "--path", path, *flags]
                if query:
                    args.extend(["--query", query])
                remaining = deadline - time.monotonic()
                if remaining <= 0:
                    raise AssertionError("lookup report readiness exceeded 12 seconds")
                response = subprocess.run(args, cwd=root, env=env, capture_output=True, timeout=remaining)
                if allow_missing and response.returncode and b"admin API 404 " in response.stderr:
                    return None
                response.check_returncode()
                return json.loads(response.stdout)

            detail_path = operations["getAdminReportRequest"]["Path"].format(request_id=request_id)
            events_path = operations["listAdminSecurityEvents"]["Path"]
            with sqlite3.connect(root/"usage.sqlite", timeout=0) as db:
                while time.monotonic() < deadline:
                    detail = probe(detail_path, allow_missing=True)
                    events = probe(events_path, query="request_id="+request_id)
                    captured = db.execute(
                        "SELECT 1 FROM request_content_captures WHERE request_id = ? AND scope = 'request' LIMIT 1",
                        (request_id,),
                    ).fetchone()
                    if detail is not None and captured and any(row["requestId"] == request_id for row in events["rows"]):
                        return
                    time.sleep(min(0.05, max(0, deadline - time.monotonic())))
            raise AssertionError("lookup request detail, capture and security event were not visible within 12 seconds")

        def verify(case, read_back):
            if results.get(case) != "PASS":
                return
            try:
                matches = read_back()
            except (ValueError, KeyError, TypeError, StopIteration):
                matches = False
            if not matches:
                results[case] = "FAIL"
                print("FAIL", case, "API read-back mismatch")

        def read(case, **params):
            return json.loads(resource(case, **params))

        def caller_state():
            return next(row for row in read("listCallers")["callers"] if row["id"] == cid)

        # Explicit case registration makes new registry entries fail coverage.
        reads = """
listAdminKeys listCallers listAdminClients getAdminClientAccessReview listConfigGroups
listConfigSets getConfigStatus getAdminMetrics listModelCatalog listPolicySets listProjects listProviders
getCFOReport exportCFOReportCSV exportCFOReportMarkdown errorsFallbacks exportAdminReportMarkdown
latencyThroughput getAdminMigrationStatus modelGroupsByUser getAdminReportOverview getAdminProviderCatalogStatus
providerModelMix getAdminQuotaStatus requestedModels listAdminReportRequests getAdminRetentionStatus
getAdminReportSavings savingsByGroup savingsByKey savingsByProject savingsByProviderModel savingsByUser
listAdminSecurityEvents exportAdminSecurityCSV getAdminSecurityOverview getAdminReportSummary
upstreamFailures requestShapeFailures requestShapeMismatches fallbackHealth userClientImpact clientImpact cache quotasBudgets troubleshootingBuckets routingDecisions dynamicSignals dynamicScoreBuckets dynamicThresholds maxTokenBuckets inputTokenBuckets admissionReasons contractBuckets contractWorkloads targetValidation expensiveRequests clientBreakdown projectChargeback capabilityUsage anomalies trafficShapingOverview trafficShapingByUser trafficShapingByKey trafficShapingByClient trafficShapingByGroup providerCapacityShaping adaptiveUpstreamBackoff trafficTuningAdvisor
usageByCaller usageByKey getAdminReportVersion exportAdminAudit
""".split()
        for case in reads:
            resource(case)
        for case in ["getConfigGroup", "listConfigGroupHistory"]:
            resource(case, group="local")
        resource("getProject", project="demo")
        resource("getProvider", provider="mock")
        resource("listProjectEnvironmentMemberships", project="demo", environment="dev")
        try:
            with urllib.request.urlopen(url+"/admin/v1/callers", timeout=5):
                results["unauthenticated"] = "FAIL"
        except urllib.error.HTTPError as exc:
            results["unauthenticated"] = "PASS" if exc.code == 401 else "FAIL"
        print(results["unauthenticated"], "unauthenticated")
        denied = ["createAdminClient", "issueAdminKey", "putProject", "putProvider", "putRetentionPolicy",
                  "containCaller", "createPolicySet", "importConfigSet", "startControlPlaneBackup",
                  "purgeExpiredContentCaptures", "saveAdminSecurityPostureReport", "exportTrainingData"]
        for operation in denied:
            op = operations[operation]
            path = op["Path"].format(project="demo", provider="mock")
            command("reader denied "+operation, ["admin-resource", op["Method"], "--path", path, "--body", "{}",
                "--admin-key-file", root/"reader.key", "--router-url", url], expected_error="admin API 403")
        command("stale config precondition", ["admin-resource", "PUT", "--path", "/admin/v1/projects/demo",
                "--body", '{"name":"Demo"}', "--if-match", '"rev-99999"', *flags], expected_error="admin API 412")
        caller = resource("issueCaller", {"owner_user": "tester", "project": "demo", "environment": "dev",
                                          "key_slug": "test", "allow": ["local"]})
        if caller:
            receipt = json.loads(caller)
            cid = receipt["caller"]["id"]
            check_named("online caller list", ["callers", "list", *flags],
                        lambda doc: doc["schema"].endswith("/v2") and doc["source"] == "admin-api"
                        and cid in [row["id"] for row in doc["data"]])
            for tool in ["lookup", "summarize"]:
                payload = {"model": "local", "messages": [{"role": "user", "content": "local fixture"}],
                           "tools": [{"type": "function", "function": {"name": tool, "parameters": {"type": "object"}}}]}
                req = urllib.request.Request(serving+"/v1/chat/completions", data=json.dumps(payload).encode(),
                    headers={"Content-Type": "application/json", "Authorization": "Bearer "+receipt["token"]})
                try:
                    with urllib.request.urlopen(req, timeout=10) as response:
                        answer = response.read()
                        request_id = response.headers["X-Request-Id"]
                except urllib.error.HTTPError as exc:
                    print("Fixture request returned HTTP", exc.code)
                    break
                if tool == "lookup":
                    wait_for_lookup_reports(request_id)
                    resource("getAdminReportRequest", request_id=request_id)
                    for case in ["getAdminReportRequestEvidence", "exportAdminSecurityIncidentJSON",
                                 "exportAdminSecurityIncidentMarkdown"]:
                        resource(case, query="request_id="+request_id)
                    resource("labelTrainingOutcome", {"version": "router-outcome-v1", "task_hash": "0"*64,
                             "quality": 1, "backend": "acme-support-v1"}, request_id=request_id)
                    resource("deleteContentCapture", request_id=request_id)
                else:
                    approval = re.search(rb"approval_[0-9a-f]{32}", answer)
                    if approval:
                        resource("resolveToolApproval", {"decision": "deny"}, approval_id=approval.group().decode())

            patch = root / "patch.json"
            patch.write_text('{"rate":{"rpm":120}}')
            resource("getCallerQuota", id=cid)
            command("updateCaller", ["callers", "update", *flags, "--file", patch, cid])
            verify("updateCaller", lambda: caller_state()["rate"]["rpm"] == 120)
            resource("updateCallerQuota", {"quota": {"day": {"requests": 10}}}, id=cid)
            verify("updateCallerQuota", lambda: read("getCallerQuota", id=cid)["quota"]["day"]["requests"] == 10)
            command("generic PATCH", ["admin-resource", "PATCH", *flags, "--path", "/admin/v1/callers/"+cid,
                                      "--body", patch.read_text()])
            webhook_path = operations["containCallerWebhook"]["Path"]
            body = json.dumps({"caller_id": cid, "action": "suspend", "reason": "local-test"})
            command("unsigned webhook rejected", ["admin-resource", "POST", "--path", webhook_path,
                    "--body", body, *flags], expected_error="admin API 401")
            verify("unsigned webhook rejected", lambda: caller_state()["status"] == "active")
            timestamp, nonce = str(int(time.time())), secrets.token_hex(16)
            signature = hmac.digest(env["ADMIN_TEST_WEBHOOK"].encode(),
                                    (timestamp+"\n"+nonce+"\n"+body).encode(), "sha256").hex()
            req = urllib.request.Request(url+webhook_path, data=body.encode(), headers={
                "Content-Type": "application/json", "Authorization": "Bearer "+key.read_text().strip(),
                "X-Containment-Timestamp": timestamp, "X-Containment-Nonce": nonce,
                "X-Containment-Signature": "sha256="+signature})
            try:
                with urllib.request.urlopen(req, timeout=10) as response:
                    results["containCallerWebhook"] = "PASS" if response.status == 200 else "FAIL"
            except urllib.error.HTTPError:
                results["containCallerWebhook"] = "FAIL"
            verify("containCallerWebhook", lambda: caller_state()["status"] == "suspended")
            print(results["containCallerWebhook"], "containCallerWebhook")
            contained = json.loads(resource("getAdminContainmentStatus", query="caller_id="+cid))
            assert contained["can_contain"] and contained["contained"]
            resource("containCaller", {"caller_id": cid, "action": "resume", "reason": "local-test"})
            command("CLI signed webhook", ["admin-resource", "POST", "--path", webhook_path,
                    "--body", body, *flags, "--webhook-secret-file", root/"webhook.key"])
            verify("CLI signed webhook", lambda: caller_state()["status"] == "suspended")
            for action in ["resume", "suspend", "resume"]:
                resource("containCaller", {"caller_id": cid, "action": action, "reason": "local-test"})
                verify("containCaller", lambda: caller_state()["status"] == ("active" if action == "resume" else "suspended"))
            resumed = json.loads(resource("getAdminContainmentStatus", query="caller_id="+cid))
            assert resumed["can_contain"] and not resumed["contained"]
            resource("rotateCaller", {}, id=cid)
            resource("revokeCaller", {}, id=cid)
            resource("deleteCaller", id=cid)
        expiry = (datetime.datetime.now(datetime.UTC) + datetime.timedelta(days=1)).isoformat()
        keys = json.loads(resource("listAdminKeys"))
        issued = resource("issueAdminKey", {"expires_at": expiry}, revision=keys["revision"])
        if issued:
            record = json.loads(issued)
            resource("getAdminKey", id=record["id"])
            rotated = resource("rotateAdminKey", {"overlap": "0s"}, id=record["id"], revision=record["revision"])
            if rotated:
                resource("revokeAdminKey", {}, id=record["id"], revision=json.loads(resource("getConfigStatus"))["revision"])
        seed = json.loads(resource("listConfigSets"))
        # Lookup by the ID returned by the active fixture.
        config_id = seed["sets"][0]["set_id"]
        resource("getConfigSet", set_id=config_id)
        command("diffConfig", ["config", "diff", "--api", *flags, "--from", config_id, "--to", config_id])
        resource("purgeExpiredContentCaptures", {})
        backup = json.loads(resource("startControlPlaneBackup", {}))["operation"]["id"]
        for _ in range(40):
            state = json.loads(resource("getAdminOperation", operation_id=backup))["status"]
            if state in ("failed", "succeeded"):
                break
            time.sleep(0.1)
        bundle = json.loads(resource("getControlPlaneBackup", operation_id=backup))["bundle"]
        backup_file = root / "legacy.json"
        with backup_file.open("xb") as f:
            f.write(json.dumps(bundle).encode())
        backup_file.chmod(0o600)

        draft = {"rules": [{"subject_or_role": "adminkey:operator", "domain": "*",
                            "object": "admin:policy", "action": "read|write|activate|rollback"}],
                 "role_memberships": [{"subject": "adminkey:operator", "role": "security-admin", "domain": "*"}]}
        doc = root / "draft.json"
        doc.write_text(json.dumps(dict(id="draft", name="draft", version=1, **draft)))
        created = command("createPolicySet", ["policies", "draft", "--file", doc, *flags])
        if created:
            for case in ["getPolicySet", "listPolicyRules", "listPolicyRoleMemberships"]:
                resource(case, set_id="draft")
            doc.write_text(json.dumps(draft))
            command("replacePolicySet", ["policies", "replace", "--set-id", "draft", "--file", doc, *flags])
            command("validatePolicySet", ["policies", "validate", "--set-id", "draft", *flags])
            resource("simulatePolicySet", {"object": "admin:policy", "action": "read"}, set_id="draft")
            command("diffPolicySet", ["policies", "diff", "--set-id", "draft", "--against", "draft", *flags])
            for kind, value in [("Rule", {"subject_or_role": "tester", "domain": "demo/dev",
                                            "object": "admin:reports", "action": "read"}),
                                ("RoleMembership", {"subject": "tester", "domain": "demo/dev", "role": "reader"})]:
                policy = json.loads(resource("getPolicySet", set_id="draft"))
                record_bytes = resource("createPolicy"+kind, value, revision=policy["revision"], set_id="draft")
                if record_bytes:
                    entry = json.loads(record_bytes)
                    params = {"set_id": "draft", "record_id": entry["record_id"]}
                    resource("getPolicy"+kind, **params)
                    replacement = resource("replacePolicy"+kind, value, revision=entry["revision"], **params)
                    if replacement:
                        resource("deletePolicy"+kind, revision=json.loads(replacement)["revision"], **params)
            for name in ["first", "second"]:
                doc.write_text(json.dumps(dict(id=name, name=name, version=1, **draft)))
                command("draft "+name, ["policies", "draft", "--file", doc, *flags])
                command("activatePolicySet", ["policies", "activate", "--set-id", name, *flags])
                verify("activatePolicySet", lambda: read("getPolicySet", set_id=name)["status"] == "active")
            command("rollbackPolicySet", ["policies", "rollback", "--set-id", "first", *flags])
            verify("rollbackPolicySet", lambda: [(item["name"], item["version"]) for item in
                   read("listPolicySets")["items"] if item["status"] == "active"] == [("first", 2)])
            command("deletePolicySet", ["policies", "delete", "--set-id", "draft", *flags])
        client = {"client": "disposable"}
        resource("createAdminClient", {"id": "disposable", "name": "Disposable"})
        resource("getAdminClient", **client)
        resource("updateAdminClient", {"name": "Renamed"}, **client)
        verify("updateAdminClient", lambda: read("getAdminClient", **client)["client"]["name"] == "Renamed")
        descriptor = {"id": "reader", "kind": "adminkey", "identity": "reader",
                      "subject": "adminkey:reader", "expires_at": expiry}
        resource("registerAdminClientCredential", descriptor, **client)
        resource("revokeAdminClientCredential", credential="reader", **client)
        for case in ["disableAdminClient", "enableAdminClient", "disableAdminClient"]:
            resource(case, {}, **client)
            verify(case, lambda: read("getAdminClient", **client)["client"]["status"] == ("active" if case == "enableAdminClient" else "disabled"))
        resource("deleteAdminClient", **client)
        project = {"project": "disposable"}
        environment = {"project": "retiring", "environment": "dev"}
        resource("putProject", {"name": "Disposable", "environments": [{"id": "dev", "status": "active"}, {"id": "prod", "status": "active"}]}, **project)
        verify("putProject", lambda: read("getProject", **project)["project"]["name"] == "Disposable")
        resource("putProjectEnvironmentMembership", {"user_id": "tester", "role": "developer"}, **environment)
        resource("deleteProjectEnvironmentMembership", user_id="tester", **environment)
        resource("deleteProjectEnvironment", **environment)
        resource("deleteProject", project="retiring")
        verify("deleteProject", lambda: "retiring" not in {p["id"] for p in read("listProjects")["projects"]})
        mock = json.loads((root/"config.yaml").read_text())["providers"]["mock"]
        resource("validateProvider", mock, provider="disposable")
        resource("putProvider", mock, provider="disposable")
        verify("putProvider", lambda: read("getProvider", provider="disposable")["provider"]["base_url"] == mock["base_url"])
        resource("disableProvider", provider="retiring")
        verify("disableProvider", lambda: "retiring" not in {p["id"] for p in read("listProviders")["providers"]})
        resource("putRetentionPolicy", {"retention": {"enabled": False}})
        revision = json.loads(resource("getConfigStatus"))["revision"]
        for case, extra in [("planQuotaDefaultsMigration", ["--dry-run"]),
                            ("applyQuotaDefaultsMigration", ["--write", "--if-match", f'"rev-{revision}"'])]:
            command(case, ["config", "migrate", "--quota-defaults", "--day-requests", "1000", "--day-tokens", "4000000", "--month-requests", "31000", "--month-tokens", "80000000", "--lifetime-tokens", "400000000", "--soft-pct", "80", "--key-soft-pct", "90", "--api", *flags, *extra])
        group = {"group": "local"}
        first = {"provider": "mock", "model_ref": "local"}
        second = {"provider": "mock", "model_ref": "second"}
        resource("validateConfigGroupTargets", {"targets": [first]}, **group)
        def target_refs():
            return [(t["provider"], t["model_ref"]) for t in read("getConfigGroup", **group)["targets"]]

        original = [("mock", "local")]
        alternate = [("mock", "second")]
        resource("replaceConfigGroupTargets", {"targets": [second], "reason": "local test"}, **group)
        verify("replaceConfigGroupTargets", lambda: target_refs() == alternate)
        resource("addConfigGroupTarget", {"target": first}, **group)
        verify("addConfigGroupTarget", lambda: sorted(target_refs()) == sorted(original+alternate))
        command("removeConfigGroupTarget", ["groups", "remove-target", "--target", "mock/local", *flags, "local"])
        verify("removeConfigGroupTarget", lambda: target_refs() == alternate)
        resource("bulkConfigGroupTargets", {"changes": [{"action": "add", "target": first}]}, **group)
        verify("bulkConfigGroupTargets", lambda: sorted(target_refs()) == sorted(original+alternate))
        resource("rollbackConfigGroup", {"set_id": config_id, "reason": "local test"}, **group)
        verify("rollbackConfigGroup", lambda: target_refs() == original)
        shadow = {**second, "sample_rate": 0.1, "max_requests": 10, "duration_seconds": 60,
                  "cost_cap_usd": 1, "reason": "local test"}
        resource("startConfigGroupShadow", shadow, **group)
        resource("getConfigGroupShadow", **group)
        resource("stopConfigGroupShadow", **group)
        resource("startConfigGroupShadow", shadow, **group)
        resource("promoteConfigGroupShadow", {"reason": "local test"}, **group)
        modified = json.loads((root/"config.yaml").read_text())
        modified["providers"]["online-only"] = modified["providers"]["mock"].copy()
        modified["models"]["online-only"] = modified["models"]["local"].copy()
        changed = root/"changed.yaml"
        changed.write_text(json.dumps(modified))
        seed = command("importConfigSet", ["config", "import", "--api", "--yaml", changed,
                       "--name", "replacement", *flags])
        if seed:
            replacement = json.loads(seed)["set_id"]
            resource("activateConfigSet", {}, set_id=replacement)
            for name, field in [("providers", "id"), ("models", "name")]:
                check_named("online "+name, [name, "list", *flags],
                            lambda doc: doc["schema"].endswith("/v2") and doc["source"] == "admin-api"
                            and "online-only" in [row[field] for row in doc["data"]])
            check_named("online status", ["status", *flags],
                        lambda doc: doc["authority"] == "active-admin-api" and doc["config"]["active_set_id"] == replacement)
            local_models = lambda doc: doc["schema"].endswith("/v1") and doc["source"] == "local-file" and "online-only" not in [row["name"] for row in doc["data"]]
            check_named("offline models", ["models", "list", "--offline", "--config", root/"config.yaml"], local_models)
            check_named("no-env local fallback", ["models", "list"], local_models,
                        run_env={**env, "ROUTER_CONFIG": str(root/"config.yaml")})
            bad = root/"invalid.key"
            bad.touch(mode=0o600)
            bad.write_text("invalid-test-credential")
            command("online error stays online", ["models", "list", "--router-url", url, "--admin-key-file", bad],
                    expected_error="admin API 401")
            resource("rollbackConfigSet", {"set_id": config_id})
        resource("exportTrainingData", {"from": "2020-01-01T00:00:00Z", "validation_from": "2021-01-01T00:00:00Z",
                 "test_from": "2022-01-01T00:00:00Z", "to": "2023-01-01T00:00:00Z",
                 "teacher_terms_decision": {"decision":"local fixture","training_outputs_allowed":"true"},
                 "task_source": {"license":"synthetic"}})
        reference = json.loads(resource("getConfigStatus"))
        command("CLI backup", ["control-plane", "backup", *flags, "--out", root / "backup.json"])
        command("saveAdminSecurityPostureReport", ["doctor", "--security", "--config", root/"config.yaml",
                "--target", serving, "--report-latest", *flags], accepted=(0, 1))
        try:
            latest = json.loads(resource("getAdminSecurityPostureReport"))
            findings = latest["findings"]
            valid = any(f["status"] == "not checked" for f in findings) and all(
                set(f) == {"check", "severity", "status"} for f in findings)
        except (ValueError, TypeError, KeyError):
            valid = False
        if not valid:
            results["getAdminSecurityPostureReport"] = "FAIL"
            print("FAIL getAdminSecurityPostureReport unexpected findings")
        command("issuePreparedHoneytoken", ["honeytoken", "issue", "--label", "local-test", "--owner-user",
                "tester", "--project", "demo", "--env", "canary", "--token-out", root/"honey.key", *flags])
        exported = json.loads(resource("exportAdminAudit"))
        page_args = ["admin-resource", "GET", "--path", "/admin/v1/audit-events/export", *flags, "--query", "limit=3"]
        first_page = json.loads(command("audit cursor", [*page_args, "--page-info"]))
        pages = command("paged audit export", [*page_args, "--all"])
        documents = [json.loads(line) for line in pages.splitlines()]
        if not first_page.get("next_cursor") or len(documents) < 2 or documents[-1].get("has_more"):
            results["paged audit export"] = "FAIL"
        oldest = next((row for row in exported["items"] if row["source"] == "usage"), None)
        if oldest:
            resource("deleteAdminAuditEvent", event_id=oldest["event_id"])
        command("startControlPlaneRestore", ["control-plane", "restore", "--in", backup_file, *flags],
                expected_error="operation_failed")
        with sqlite3.connect(root/"usage.sqlite") as db:
            reasons = db.execute("SELECT reason_code, count(*) FROM router_admin_audit_events WHERE object='admin:restore' GROUP BY reason_code")
            if dict(reasons).get("restore_target_not_clean") != 1:
                results["startControlPlaneRestore"] = "FAIL"
                print("FAIL expected a durable restore_target_not_clean receipt")
        with sqlite3.connect(root/"config.sqlite") as db:
            receipts = {row[0] for row in db.execute(
                "SELECT DISTINCT operation_id FROM router_admin_operation_receipts "
                "WHERE outcome='success' AND subject<>'' AND domain<>'' AND length(resource_id)=64 AND at IS NOT NULL")}
        expected = {op for op in operations if results.get(op) == "PASS"}
        missing = expected - receipts
        results["durable operation receipts"] = "FAIL" if missing else "PASS"
        print(results["durable operation receipts"], "durable operation receipts", " ".join(sorted(missing)))
        backup = root/"backup.json"
        tampered = root/"tampered.json"
        modified = json.loads(backup.read_bytes())
        modified["created_at"] = "2000-01-01T00:00:00Z"
        tampered.touch(mode=0o600)
        tampered.write_text(json.dumps(modified))
        offline = ["control-plane", "restore", "--offline", "--config", root/"bootstrap.yaml", "--reason", "drill"]
        command("tamper rejected", [*offline, "--in", tampered], expected_error="integrity check failed")
        command("live instance refused", [*offline, "--in", backup], expected_error="exclusive access")
        router.terminate()
        router.wait(timeout=10)
        command("populated instance refused", [*offline, "--in", backup], expected_error="restore target must be clean")
        for scope, name in [("router-config", "config.sqlite"), ("usage", "usage.sqlite")]:
            path = root/name
            for existing in root.glob(name+"*"):
                existing.rename(root/("source-"+existing.name))
            migrate(bindir, root, env, scope, path)
        command("offline restore", [*offline, "--in", backup])
        if results["offline restore"] == "PASS":
            with sqlite3.connect(root/"usage.sqlite") as db:
                receipt = db.execute("SELECT COUNT(*) FROM router_admin_audit_events WHERE operation_id=? AND reason_code=? AND outcome=?",
                                     ("restoreControlPlaneOffline", "drill", "committed")).fetchone()
                results["offline restore receipt"] = "PASS" if receipt == (1,) else "FAIL"
            process = subprocess.Popen([bindir/"metrum-ai-router", "--config", root/"bootstrap.yaml"], env=env,
                                       cwd=root, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            try:
                for _ in range(100):
                    check = subprocess.run([bindir/"metrum-ai-routerctl", "admin-resource", "GET",
                                            "--path", "/admin/v1/config/status", *flags],
                                           env=env, cwd=root, capture_output=True)
                    if not check.returncode or process.poll() is not None:
                        break
                    time.sleep(0.1)
                match = not check.returncode and all(json.loads(check.stdout)[field] == reference[field]
                                                     for field in ("revision", "active_set_id"))
                results["restored server"] = "PASS" if match else "FAIL"
                print(results["restored server"], "restored server")
            finally:
                process.terminate()
                process.wait(timeout=10)
    for case in sorted(operations.keys() - results.keys()):
        results[case] = "MISSING"
        print("MISSING", case)
    counts = collections.Counter(results.values())
    print(" ".join(f"{key}={counts[key]}" for key in ("PASS", "FAIL", "XFAIL", "XPASS", "MISSING")))
    return int(bool(counts["FAIL"] or counts["XPASS"] or counts["MISSING"]))


if __name__ == "__main__":
    raise SystemExit(main())
