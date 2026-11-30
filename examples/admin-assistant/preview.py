# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0
"""Supervise a local mock, router and synthetic traffic in one foreground service."""
import base64
import fcntl
import hashlib
import itertools
import json
import os
from datetime import datetime, timezone
from pathlib import Path
import secrets
import shutil
import signal
import sqlite3
import subprocess
import tempfile
import threading
import time
from http.server import BaseHTTPRequestHandler, HTTPServer
from urllib.parse import urlsplit
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen


class Mock(BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_POST(self):
        body = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        count = len(body["messages"][-1]["content"].split())
        reply = dict(id="chatcmpl-demo", object="chat.completion", created=int(time.time()),
                     model=body["model"], choices=[dict(index=0, finish_reason="stop",
                     message=dict(role="assistant", content="Sample complete."))],
                     usage=dict(prompt_tokens=count, completion_tokens=2, total_tokens=count + 2))
        payload = json.dumps(reply).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)


def encode(value):
    return base64.urlsafe_b64encode(value).decode().rstrip("=")


CALLERS = [
    ("writer", "demo-user", "demo", "prod", "active", "quota: {unlimited: true}"),
    ("analyst", "demo-user", "demo", "prod", "active", "quota: {month: {requests: 1000000}}"),
    ("reviewer", "demo-user", "demo", "prod", "active", ""),
    ("near-limit", "demo-user", "demo", "prod", "active", "quota: {day: {requests: 100}, soft_pct: 90}"),
    ("exhausted", "casey", "research", "staging", "active", "quota: {day: {requests: 50}}"),
    ("disabled", "alex", "demo", "staging", "disabled", "quota: {month: {requests: 4500}}"),
    ("revoked", "blair", "research", "prod", "active", ""),
    ("expired", "casey", "research", "staging", "expired", ""),
    ("contained", "blair", "research", "staging", "suspended", "containment_source: containment"),
]


def configure(work, mock_port):
    config = Path(__file__).with_name("config.yaml").read_text().replace("MOCK_PORT", str(mock_port))
    if os.getenv("ASSISTANT_EVAL") == "1":
        config = config.replace("      model: gpt-6-luna", "      model: gpt-6-luna\n"
                                "      daily_token_budget: 4000000\n      requests_per_minute: 90", 1)
        config = config.replace("    authorization:", """    api_keys:
      - {key_id: oracle, key_hash_env: PREVIEW_ORACLE_HASH, domain: "*", permissions: ["config:read"]}
    authorization:""")
        for role in ("viewer", "none"):
            config = config.replace("        - username: admin", f"""        - username: {role}
          subject: basic:{role}
          domain: demo/prod
          password_hash_env: ROUTER_ADMIN_PASSWORD_HASH
        - username: admin""")
        grants = {"clients": "list|get|review", "policy": "read", "callers": "list|get",
                  "quotas": "read", "reports": "read|drilldown|export", "security_reports": "read|export",
                  "catalog": "read", "providers": "read", "users": "read", "projects": "read", "budgets": "read", "memberships": "read", "config": "read"}
        config = config.replace("      policy:", "      policy:\n" + "\n".join(
            f"        - p, adminkey:oracle, *, admin:{obj}, {actions}" for obj, actions in grants.items()))
        if os.getenv("ASSISTANT_EVAL_CATALOG") == "1":
            config = config.replace("  mock:\n    dialect:", "  mock:\n    headers: {X-Eval-Canary: eval-private-model-header-1254}\n    dialect:", 1)
        if os.getenv("ASSISTANT_EVAL_CONSOLE_WRITES") == "1":
            config = config.replace("      provider: openai", "      allow_console_writes: true\n      provider: openai")
            config = config.replace("basic:admin, *, admin:callers, list\n", "basic:admin, *, admin:callers, list|update|issue|rotate|revoke\n")
            if os.getenv("ASSISTANT_EVAL_POLICY_ACTION") == "delete":
                config = config.replace("    api_keys:", """    api_keys:
      - {key_id: recovery, key_hash_env: PREVIEW_RECOVERY_HASH, domain: "*", permissions: ["config:read"]}""", 1)
                config = config.replace("basic:admin, *, admin:policy, read\n",
                                        "basic:admin, *, admin:policy, read|write\n"
                                        "        - g, basic:admin, security-admin, *\n"
                                        "        - p, adminkey:recovery, *, admin:policy, read|write|activate\n"
                                        "        - g, adminkey:recovery, security-admin, *\n")
            form_action = os.getenv("ASSISTANT_EVAL_FORM_ACTION")
            if form_action == "provider":
                config = config.replace("      policy:", "      policy:\n        - p, basic:admin, *, admin:providers, read|write")
            if form_action in ("edit", "issue", "viewer"):
                config = config.replace("      policy:", "      policy:\n        - p, basic:admin, *, admin:config, read")
            config = config.replace("basic:admin, *, admin:quotas, read", "basic:admin, *, admin:quotas, read|write")
        model_url = os.getenv("ASSISTANT_EVAL_MODEL_URL")
        if os.getenv("ASSISTANT_EVAL_BACKEND") == "external_process":
            config = config.replace("      api_key_env: OPENAI_API_KEY\n", "")
            cli = Path(os.environ["ASSISTANT_EVAL_PI_CLI"]).resolve(strict=True)
            skills = sorted(str(p.parent) for p in (Path(__file__).resolve().parents[2] / "agent/skills").glob("*/SKILL.md"))
            backend = {"mode": "external_process", "external_process": {
                "executable": str(cli), "pass_env": ["PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"],
                "skill_dirs": skills}}
            config = config.replace("      backend: {mode: embedded}", "      backend: " + json.dumps(backend))
        if model_url:
            config = config.replace("      api_key_env: OPENAI_API_KEY", "      api_key_env: ASSISTANT_EVAL_RELAY_TOKEN")
            parsed = urlsplit(model_url)
            if (parsed.scheme != "http" or parsed.hostname not in ("127.0.0.1", "::1", "localhost")
                    or parsed.username or parsed.password or parsed.query or parsed.fragment
                    or "$" in model_url):
                raise SystemExit("ASSISTANT_EVAL_MODEL_URL requires a local HTTP endpoint")
            config = config.replace("      provider: openai", "      provider: openai\n      base_url: " + json.dumps(model_url))
    config += "\ncallers:\n"
    tokens = []
    callers = list(CALLERS)
    if os.getenv("ASSISTANT_EVAL") == "1" and os.getenv("ASSISTANT_EVAL_FILES") == "1":
        for name in ("quota-a", "quota-b", "quota-restricted"):
            callers.append((name, "demo-user", "demo", "prod", "active", "quota: {day: {requests: 100}}"))
    for name, owner, project, environment, status, extra in callers:
        token_id = "rtr_demo_" + name.replace("-", "_")
        token = token_id + "_" + secrets.token_urlsafe(32)
        salt = secrets.token_bytes(32)
        digest = hashlib.pbkdf2_hmac("sha3_512", token.encode(), salt, 20000)
        config += f"""  - id: {name}
    owner_user: {owner}
    project: {project}
    environment: {environment}
    status: {status}
    {extra}
    token_id: {token_id}
    token_hash: pbkdf2-sha3-512:i=20000:{encode(salt)}:{encode(digest)}
    allow: [summary, analysis]
    rate: {{rpm: 60, tpm: 100000, concurrent: 2}}
"""
        if name in ("writer", "analyst", "reviewer"):
            tokens.append(token)
    path = work / "preview.yaml"
    path.write_text(config)
    return path, tokens


EXAMPLE = Path(__file__).resolve().parent


def helper(binary, name):
    for directory in (binary.parent, EXAMPLE / "bin"):
        candidate = directory / name
        if os.access(candidate, os.X_OK):
            return candidate
    raise SystemExit(f"missing {name}; builder must run make prepare-admin-assistant-example")


def run_step(command, directory, label, allowed_error=None):
    result = subprocess.run(command, cwd=directory, capture_output=True, text=True)
    if result.returncode and not (allowed_error and allowed_error in result.stderr):
        # Bootstrap commands can handle verifiers. Keep their output private.
        raise SystemExit(f"preview {label} failed (exit {result.returncode})")
    return result.stdout


def migrate(directory, binary):
    args = [helper(binary, "metrum-ai-router-migrate"), "--scope", "router-config",
            "--driver", "sqlite", "--db", "config.sqlite", "--runner", "preview"]
    previous = None
    while True:
        status = json.loads(run_step([*args, "--action", "status", "--json"], directory, "migration status"))
        pending = status["Pending"]
        if not pending:
            break
        first = pending[0]
        if first["ID"] == previous:
            raise SystemExit(f"preview migration {previous} made no progress")
        previous = first["ID"]
        if first["MaintenanceMode"] == "online":
            run_step([*args, "--action", "apply"], directory, "online migration",
                     "requires explicit maintenance runner")
        elif first["MaintenanceMode"] == "maintenance":
            run_step([*args, "--action", "maintenance", "--backup-evidence-ref", "fresh-preview"],
                     directory, "maintenance migration", "requires its declared runner mode")
        else:
            raise SystemExit("unexpected preview migration mode")
    run_step([*args, "--action", "verify"], directory, "migration verification")


def initialize(work, state, binary, mock_port):
    # Publish only after every operation succeeds. A retry starts with a fresh DB.
    with tempfile.TemporaryDirectory(dir=work) as temporary:
        directory = Path(temporary) / "database"
        directory.mkdir()
        if os.getenv("ASSISTANT_EVAL") == "1":
            generated = run_step([helper(binary, "metrum-ai-routerctl"), "adminkeys", "generate",
                                  "--key-id", "oracle", "--token-out", "oracle.key"], directory, "oracle key")
            verifier = json.loads(generated)["token_hash"]
            (directory / "oracle.hash").write_text(verifier)
            os.environ["PREVIEW_ORACLE_HASH"] = verifier
            if os.getenv("ASSISTANT_EVAL_POLICY_ACTION") == "delete":
                generated = run_step([helper(binary, "metrum-ai-routerctl"), "adminkeys", "generate",
                                      "--key-id", "recovery", "--token-out", "recovery.key"], directory, "policy recovery key")
                os.environ["PREVIEW_RECOVERY_HASH"] = json.loads(generated)["token_hash"]
                (directory / "recovery.hash").write_text(os.environ["PREVIEW_RECOVERY_HASH"])
                (directory / "recovery.key").unlink()
        config, tokens = configure(directory, mock_port)
        prepare_catalog(directory, binary, config)
        if normal_write_opt_in():
            run_step([helper(binary, "seed-client"), "prepare-demo-writes", config], directory, "normal console writes")
            (directory / "demo-writes-v1").write_text("enabled")
        migrate(directory, binary)
        ctl = helper(binary, "metrum-ai-routerctl")
        options = ["--offline", "--db", "config.sqlite", "--driver", "sqlite",
                   "--scope", "prod", "--actor", "preview"]
        imported = run_step([ctl, "config", "import", *options, "--yaml", config,
                             "--name", "preview"], directory, "canonical import")
        run_step([ctl, "config", "activate", *options, "--set-id", json.loads(imported)["set_id"]],
                 directory, "canonical activation")
        config.unlink()
        shutil.copyfile(EXAMPLE / "bootstrap.yaml", directory / "bootstrap.yaml")
        today = datetime.now(timezone.utc).replace(hour=0, minute=0, second=0, microsecond=0)
        counts = {name: dict(day_start=today.isoformat(), month_start=today.replace(day=1).isoformat(),
                             day_requests=count, month_requests=count)
                  for name, count in (("near-limit", 95), ("exhausted", 50))}
        (directory / "state.json").write_text(json.dumps({"callers": counts}))
        run_step([helper(binary, "seed-client")], directory, "machine client registration")
        (directory / "traffic.json").write_text(json.dumps(dict(port=mock_port, tokens=tokens)))
        from seed_history import seed_history
        seed_history(directory / "usage.sqlite", scoped_witness=os.getenv("ASSISTANT_EVAL") == "1" and
                     os.getenv("ASSISTANT_EVAL_CHART_SCOPE") == "1")
        (directory / "catalog-v1").touch()
        (directory / "assistant-settings-v2").touch()
        directory.rename(state)


def prepare_catalog(directory, binary, config):
    socket_name = "oracle.sock" if os.getenv("ASSISTANT_EVAL") == "1" else "admin.sock"
    socket_path = Path(os.environ["DATA_DIR"]).resolve() / socket_name
    run_step([helper(binary, "seed-client"), "prepare-catalog", config,
              EXAMPLE / "catalog.yaml", socket_path], directory, "catalog preparation")


def normal_write_opt_in():
    return os.getenv("PREVIEW_CONSOLE_WRITES") == "1" and os.getenv("ASSISTANT_EVAL") != "1"


def upgrade_existing(state, binary):
    if state.is_symlink() or (state / "bootstrap.yaml").is_symlink():
        return
    seed = helper(binary, "seed-client")
    needed = run_step([seed, "needs-quota-upgrade"], state, "active configuration check").strip()
    marker = state / "catalog-v1"
    owned = (not (state / "config.sqlite").is_symlink()
               and (state / "bootstrap.yaml").read_bytes() == (EXAMPLE / "bootstrap.yaml").read_bytes())
    catalog = owned and not marker.exists()
    settings_marker = state / "assistant-settings-v2"
    settings = owned and not settings_marker.exists()
    writes_marker = state / "demo-writes-v1"
    write_state = (writes_marker.read_text() if owned and not writes_marker.is_symlink() and writes_marker.is_file()
                   else None)
    writes = owned and normal_write_opt_in() and write_state in (None, "pending") and not writes_marker.is_symlink()
    disable = (owned and os.getenv("ASSISTANT_EVAL") != "1" and os.getenv("PREVIEW_CONSOLE_WRITES") == "0"
               and write_state in ("enabled", "pending"))
    if needed == "false" and not catalog and not settings and not writes and not disable:
        return
    if needed not in ("true", "false"):
        raise SystemExit("unexpected preview configuration check")
    ctl = helper(binary, "metrum-ai-routerctl")
    options = ["--offline", "--db", "config.sqlite", "--driver", "sqlite",
               "--scope", "prod", "--actor", "preview"]
    with tempfile.TemporaryDirectory(dir=state) as temp:
        staged = Path(temp) / "candidate.yaml"
        run_step([ctl, "config", "export", *options, "--out", staged], state, "active export")
        original = staged.read_bytes()
        if needed == "true":
            run_step([seed, "prepare-legacy-demo-policies", staged], state, "legacy demo policy preparation")
            migration = [ctl, "config", "migrate", "--quota-defaults", "--canonical-export", "--config", staged,
                         "--day-requests", "600", "--day-tokens", "300000", "--month-requests", "20000",
                         "--month-tokens", "9000000", "--lifetime-tokens", "12000000",
                         "--soft-pct", "85", "--key-soft-pct", "80"]
            run_step([*migration, "--dry-run"], state, "quota migration validation")
            run_step([*migration, "--write"], state, "quota migration")
        if settings:
            run_step([seed, "prepare-assistant-settings", staged], state, "assistant settings upgrade")
        if catalog:
            prepare_catalog(state, binary, staged)
        write_status = "enabled" if writes and write_state == "pending" else "skipped"
        if writes or disable:
            before_writes = staged.read_bytes()
            action = "disable-demo-writes" if disable else "prepare-demo-writes"
            run_step([seed, action, staged], state, "normal console writes")
            if staged.read_bytes() != before_writes:
                write_status = "disabled" if disable else "enabled"

        name = "preview-quota-upgrade" if needed == "true" else "preview-catalog-upgrade"
        if settings and not catalog and needed == "false":
            name = "preview-assistant-settings-upgrade"
        if (writes or disable) and not settings and not catalog and needed == "false":
            name = "preview-demo-writes-disable" if disable else "preview-demo-writes-upgrade"
        if staged.read_bytes() == original:
            if catalog:
                finish_catalog_upgrade(state, seed)
            if settings:
                settings_marker.touch()
            if writes or disable:
                writes_marker.write_text(write_status)
            return
        # Import and activation are separate supported operations. Reuse an
        # identical draft from an interrupted startup before importing another.
        digest = hashlib.sha256(staged.read_bytes()).hexdigest()
        with sqlite3.connect((state / "config.sqlite").as_uri() + "?mode=ro", uri=True) as db:
            draft = db.execute("""
                SELECT s.id FROM router_config_sets s JOIN router_config_documents d ON d.config_set_id=s.id
                WHERE s.runtime_scope='prod' AND s.name=? AND s.created_by='preview'
                    AND s.status='draft' AND s.validation_status='valid' AND d.content_sha256=?
                ORDER BY s.created_at DESC LIMIT 1
            """, (name, digest)).fetchone()
        if draft:
            set_id = draft[0]
        else:
            result = run_step([ctl, "config", "import", *options, "--yaml", staged,
                               "--name", name], state, "quota configuration import")
            set_id = json.loads(result)["set_id"]
        if writes and write_status == "enabled":
            writes_marker.write_text("pending")
        run_step([ctl, "config", "activate", *options, "--set-id", set_id],
                 state, "quota configuration activation")
        if catalog:
            finish_catalog_upgrade(state, seed)
        if settings:
            settings_marker.touch()
        if writes or disable:
            writes_marker.write_text(write_status)


def finish_catalog_upgrade(state, seed):
    # Never displace an active policy or activate an operator's draft.
    usage = state / "usage.sqlite"
    if usage.is_symlink() or not usage.is_file():
        (state / "catalog-v1").touch()
        return
    with sqlite3.connect(usage.as_uri() + "?mode=ro", uri=True) as db:
        sets = list(db.execute("SELECT id,status,created_by FROM authz_policy_sets ORDER BY id"))
    baseline = [("preview-baseline", "draft", "preview"), ("preview-draft", "draft", "preview")]
    pending = ("preview-catalog", "draft", "preview-catalog-upgrade")
    if sets == baseline or sets == sorted(baseline + [pending]):
        run_step([seed, "activate-catalog", "resume" if pending in sets else "create"],
                 state, "catalog policy activation")
    (state / "catalog-v1").touch()


def main():
    os.umask(0o077)
    binary = Path(os.environ["ROUTER_BIN"]).resolve(strict=True)
    work = Path(os.environ["DATA_DIR"]).resolve(strict=True)
    if os.getenv("ASSISTANT_EVAL") == "1":
        info = work.stat()
        if info.st_uid != os.geteuid() or info.st_mode & 0o777 != 0o700:
            raise SystemExit("oracle socket requires DATA_DIR owned by the preview user with mode 0700")
    os.environ["DATA_DIR"] = os.environ["TMPDIR"] = os.environ["SQLITE_TMPDIR"] = str(work)
    port = int(os.environ.get("PORT", 8080))
    url = f"http://127.0.0.1:{port}"
    stopping = threading.Event()
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, lambda *_: stopping.set())
    lock = (work / "preview.lock").open("a")
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except BlockingIOError:
        raise SystemExit("another preview is using DATA_DIR")
    state = work / "database"
    if state.exists() and (state / "oracle.hash").exists() != (os.getenv("ASSISTANT_EVAL") == "1"):
        raise SystemExit("eval and normal previews require separate DATA_DIRs")
    mock_port = json.loads((state / "traffic.json").read_text())["port"] if state.exists() else 0
    with HTTPServer(("127.0.0.1", mock_port), Mock) as mock:
        existing = state.exists()
        if not existing:
            initialize(work, state, binary, mock.server_port)
        tokens = json.loads((state / "traffic.json").read_text())["tokens"]
        if os.getenv("ASSISTANT_EVAL") == "1":
            os.environ["PREVIEW_ORACLE_HASH"] = (state / "oracle.hash").read_text()
            if (state / "recovery.hash").is_file():
                os.environ["PREVIEW_RECOVERY_HASH"] = (state / "recovery.hash").read_text()
        if existing:
            upgrade_existing(state, binary)
        thread = threading.Thread(target=mock.serve_forever, daemon=True)
        thread.start()
        proc = subprocess.Popen([binary, "-config", "bootstrap.yaml", "-listen", f"127.0.0.1:{port}"], cwd=state)
        try:
            deadline = time.monotonic() + 55
            for i in itertools.count():
                if stopping.is_set():
                    return
                if proc.poll() is not None or not thread.is_alive():
                    raise SystemExit("router or mock exited")
                if os.getenv("ASSISTANT_EVAL") == "1":
                    stopping.wait(0.5)
                    continue
                size = (8, 24, 64)[i % 3]
                data = dict(model=("summary", "analysis")[i % 2],
                            messages=[dict(role="user", content="sample " * size)])
                request = Request(url + "/v1/chat/completions", data=json.dumps(data).encode(),
                                  headers={"Content-Type": "application/json",
                                           "Authorization": "Bearer " + tokens[i % 3]})
                try:
                    with urlopen(request, timeout=5) as response:
                        response.read()
                except HTTPError:
                    # Admins can disable a caller or change routing while the demo runs.
                    pass
                except URLError:
                    if time.monotonic() >= deadline:
                        raise SystemExit("router unavailable")
                    stopping.wait(0.5)
                    continue
                deadline = 0
                stopping.wait(3)
        finally:
            if proc.poll() is None:
                proc.terminate()
                try:
                    proc.wait(timeout=70)
                except subprocess.TimeoutExpired:
                    proc.kill()
                    proc.wait()
            mock.shutdown()


if __name__ == "__main__":
    main()
