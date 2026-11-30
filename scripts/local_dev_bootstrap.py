#!/usr/bin/env python3
# Copyright 2026 Metrum AI
# SPDX-License-Identifier: Apache-2.0

"""Prepare a local/dev router directory: env template and one caller.

This script composes existing CLIs. It does not add signing authority
to metrum-ai-routerctl. Do not commit the output directory.

Runtime licensing was removed in 3.0.0. Generated config omits server.license.
"""

from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import subprocess
import sys
from pathlib import Path
from urllib.parse import urlsplit

ROOT = Path(__file__).resolve().parents[1]
DEFAULT_CONFIG = ROOT / "config.minimal.example.yaml"
DEFAULT_ENV = ROOT / "env.minimal.example.json"

SECRET_BASENAMES = frozenset(
    {
        "env.json",
        "router.token",
    }
)

_LICENSE_BLOCK = re.compile(
    r"(?m)^[ \t]*#.*license\.json.*\n"  # optional preceding comment
    r"^[ \t]*license:\n"
    r"(?:^[ \t]+.*\n|^[ \t]*\n)*",
)


def die(message: str, code: int = 2) -> None:
    print(message, file=sys.stderr)
    raise SystemExit(code)


def run(cmd: list[str], cwd: Path | None = None) -> str:
    env = os.environ.copy()
    env.pop("OPENAI_API_KEY", None)
    result = subprocess.run(cmd, cwd=cwd, env=env, capture_output=True, text=True)
    if result.returncode != 0:
        detail = (result.stderr or result.stdout or "").strip()
        die(f"command failed ({result.returncode}): {' '.join(cmd)}\n{detail}")
    return result.stdout


def omit_server_license(config_text: str) -> str:
    """Drop server.license (and its preceding comment) from generated YAML."""
    if "\n  license:\n" not in config_text and not config_text.startswith("  license:\n"):
        # Tolerate templates that already omit the block.
        return config_text
    stripped, count = _LICENSE_BLOCK.subn("", config_text, count=1)
    if count != 1:
        die("minimal config is missing an expected server.license block to omit")
    return stripped


def rewrite_local_paths(config_text: str, out_dir: Path) -> str:
    replacements = {
        "path: usage.sqlite": f"path: {out_dir / 'usage.sqlite'}",
        "path: requests.jsonl": f"path: {out_dir / 'requests.jsonl'}",
        "state_path: router-state.json": f"state_path: {out_dir / 'router-state.json'}",
    }
    for old, new in replacements.items():
        if old not in config_text:
            die(f"minimal config is missing expected line {old!r}")
        config_text = config_text.replace(old, new, 1)
    return config_text


def parse_args() -> argparse.Namespace:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--out-dir", type=Path, required=True, help="gitignored output directory")
    parser.add_argument("--force", action="store_true", help="replace an existing out-dir")
    parser.add_argument("--repo-root", type=Path, default=ROOT)
    parser.add_argument("--smartrouterctl", default="", help="path to metrum-ai-routerctl")
    parser.add_argument("--owner-user", default="local-dev")
    parser.add_argument("--project", default="example-project")
    parser.add_argument("--allow", default="local")
    parser.add_argument("--upstream-base-url", default="", help="override both OpenAI upstream base URLs (for example a local mock)")
    return parser.parse_args()


def resolve_cli(explicit: str, names: tuple[str, ...], repo_root: Path) -> str:
    if explicit:
        return explicit
    for name in names:
        found = shutil.which(name)
        if found:
            return found
    go_bin = shutil.which("go")
    if not go_bin:
        die(f"missing {' or '.join(names)}; install Go or pass --smartrouterctl")
    return go_bin


def ctl_argv(cli: str, repo_root: Path) -> list[str]:
    if cli.endswith("go") or Path(cli).name == "go":
        return [cli, "run", str(repo_root / "cmd" / "metrum-ai-routerctl")]
    return [cli]


def high_local_test_limits(text: str) -> str:
    """Adjust only rate/quota scalars in the CLI-emitted callers YAML block.

    Keep this bootstrap stdlib-only. Input is canonical Go YAML, not arbitrary
    user YAML. Production callers generate defaults are deliberately unchanged.
    """
    lines = text.splitlines(keepends=True)
    in_callers = False
    section = period = ''
    section_indent = -1
    for index, line in enumerate(lines):
        stripped = line.lstrip()
        indent = len(line) - len(stripped)
        if line.startswith('callers:'):
            in_callers = True
            continue
        if not in_callers:
            continue
        if indent == 0 and stripped.strip():
            in_callers = False
            continue
        if stripped.startswith('- id:'):
            # Newly issued callers inherit defaults and omit their quota and key.
            # This isolated local fixture requires explicit high-capacity budgets.
            fields = set()
            for child in lines[index + 1:]:
                if not child.strip():
                    continue
                depth = len(child) - len(child.lstrip())
                if depth <= indent:
                    break
                if depth == indent + 2:
                    fields.add(child.strip().partition(':')[0])
            prefix = ' ' * (indent + 2)
            if 'quota' not in fields:
                lines[index] += (f'{prefix}quota:\n'
                                 f'{prefix}  day:\n{prefix}    requests: 10000000\n{prefix}    tokens: 2000000000\n'
                                 f'{prefix}  month:\n{prefix}    requests: 100000000\n{prefix}    tokens: 20000000000\n')
            if 'key' not in fields:
                lines[index] += f'{prefix}key:\n{prefix}  lifetime_tokens: 40000000000\n'
        if section and indent <= section_indent:
            section = period = ''
        if stripped.strip() in ('rate:', 'quota:', 'key:'):
            section = stripped.strip()[:-1]
            section_indent = indent
            continue
        if section == 'quota' and stripped.strip() in ('day:', 'month:'):
            period = stripped.strip()[:-1]
        key = stripped.partition(':')[0]
        values = {'rpm': 100000, 'tpm': 100000000, 'concurrent': 256} if section == 'rate' else (
            {'requests': 10000000, 'tokens': 2000000000} if section == 'quota' and period == 'day' else
            {'requests': 100000000, 'tokens': 20000000000} if section == 'quota' and period == 'month' else
            {'lifetime_tokens': 40000000000} if section == 'key' else {})
        if key in values:
            lines[index] = ' ' * indent + key + ': ' + str(values[key]) + '\n'
    return ''.join(lines)


def main() -> None:
    args = parse_args()
    repo_root = args.repo_root.resolve()
    out_dir = args.out_dir.expanduser().resolve()
    if out_dir.exists():
        if not args.force:
            die(f"{out_dir} already exists; pass --force to replace it")
        shutil.rmtree(out_dir)
    out_dir.mkdir(parents=True, mode=0o700)

    config_src = repo_root / "config.minimal.example.yaml"
    env_src = repo_root / "env.minimal.example.json"
    for path in (config_src, env_src):
        if not path.is_file():
            die(f"missing template {path}")

    config_path = out_dir / "config.yaml"
    env_path = out_dir / "env.json"
    token_path = out_dir / "router.token"

    generated = omit_server_license(config_src.read_text(encoding="utf-8"))
    generated = rewrite_local_paths(generated, out_dir)
    if args.upstream_base_url:
        url = urlsplit(args.upstream_base_url)
        if url.scheme not in ("http", "https") or not url.hostname or url.username or url.password or url.query or url.fragment:
            die("--upstream-base-url must be an HTTP(S) URL without credentials, query, or fragment")
        original = "base_url: https://api.openai.com/v1"
        if generated.count(original) != 2:
            die("minimal config must contain two OpenAI base URLs")
        generated = generated.replace(original, "base_url: " + json.dumps(args.upstream_base_url))
    if re.search(r"(?m)^[ \t]*license:", generated):
        die("generated config still contains a license key")
    config_path.write_text(generated, encoding="utf-8")
    shutil.copyfile(env_src, env_path)
    os.chmod(env_path, 0o600)

    ctl = resolve_cli(args.smartrouterctl, ("metrum-ai-routerctl", "smartrouterctl"), repo_root)

    grant = run(
        ctl_argv(ctl, repo_root)
        + [
            "callers",
            "generate",
            "--owner-user",
            args.owner_user,
            "--project",
            args.project,
            "--env",
            "dev",
            "--allow",
            args.allow,
            "--config",
            str(config_path),
            "--write",
            "--token-out",
            str(token_path),
        ]
    )
    # Local/test-only capacity: do not inherit production-sized caller defaults.
    config_path.write_text(high_local_test_limits(config_path.read_text(encoding='utf-8')), encoding='utf-8')
    grant_json = json.loads(grant)
    token_name = Path(grant_json.get("token_file") or token_path.name).name
    if token_name != token_path.name:
        die("unexpected token_file in caller grant output")

    next_steps = out_dir / "NEXT_STEPS.txt"
    next_steps.write_text(
        "\n".join(
            [
                "Local/dev bootstrap complete. Keep this directory out of git.",
                "Fill OPENAI_API_KEY in env.json (empty placeholder only).",
                f"Start: go run ./cmd/metrum-ai-router --config {config_path}",
                f"Caller token file (mode 0600): {token_path}",
                "Do not paste the token into tickets, chat, or public docs.",
                "curl -fsS http://127.0.0.1:8080/readyz",
                'curl -fsS -H "Authorization: Bearer $(tr -d \'\\n\' < '
                + str(token_path)
                + ')" http://127.0.0.1:8080/v1/models',
                "",
            ]
        ),
        encoding="utf-8",
    )

    printed = {
        "schema": "metrum.ai/smartrouter-local-dev-bootstrap/v1",
        "out_dir": str(out_dir),
        "config": str(config_path),
        "env": str(env_path),
        "token_file": str(token_path),
        "caller_id": grant_json.get("caller_id"),
        "token_id": grant_json.get("token_id"),
        "activation": grant_json.get("activation"),
        "next_steps": str(next_steps),
    }
    for key, value in printed.items():
        if key in {"env", "config"}:
            continue
        text = str(value)
        if any(name in text for name in SECRET_BASENAMES) and key not in {"token_file", "next_steps", "out_dir"}:
            continue
    print(json.dumps(printed, indent=2))
    print(
        "Wrote local/dev files. Put OPENAI_API_KEY in env.json. "
        "The raw caller token is only in the mode-0600 token file.",
        file=sys.stderr,
    )


if __name__ == "__main__":
    main()
