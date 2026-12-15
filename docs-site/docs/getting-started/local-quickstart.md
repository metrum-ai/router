---
title: Local Quickstart
doc_type: tutorial
---

# Local Quickstart

Run Metrum AI Router on a laptop or workstation in about ten minutes. This
path is for local development: one OpenAI Chat upstream, one `static` model
group named `local`, and SQLite with `auto-safe` migrations. Packaged
production installs use [Installation](../installation/) and
`config.example.yaml`.

The software is Apache-2.0.

```mermaid
sequenceDiagram
  participant Op as Operator
  participant Boot as local_dev_bootstrap
  participant Router as Router
  participant Up as OpenAI Chat
  Op->>Boot: copy templates generate caller
  Op->>Router: go run --config tmp/local-dev/config.yaml
  Op->>Router: GET /readyz
  Op->>Router: GET /v1/models
  Op->>Router: POST /v1/chat/completions
  Router->>Up: inject server-side provider key
  Up-->>Router: completion
  Router-->>Op: caller-shaped response plus request ID
```

## Prerequisites

- Go as declared in `go.mod`
- Python 3 for the bootstrap script
- An OpenAI API key for one Chat completion (or change the starter provider later)

## Bootstrap

From a clone of
[metrum-ai/router](https://github.com/metrum-ai/router):

```bash
python3 scripts/local_dev_bootstrap.py --out-dir tmp/local-dev
```

The script copies `config.minimal.example.yaml` and
`env.minimal.example.json` and
merges one hashed caller with
`metrum-ai-routerctl callers generate --write`. It does not print the raw
caller token. The token is in `tmp/local-dev/router.token` (mode `0600`).

Fill the provider key. `env.json` next to the config is loaded automatically:

```bash
# edit tmp/local-dev/env.json and set OPENAI_API_KEY
```

Keep `tmp/local-dev/` out of git. `tmp/` is gitignored.

## Start And Smoke

```bash
go run ./cmd/metrum-ai-router --config tmp/local-dev/config.yaml
```

In another terminal:

```bash
export ROUTER_BASE_URL="http://127.0.0.1:8080"
export ROUTER_TOKEN="$(tr -d '\n' < tmp/local-dev/router.token)"

curl -fsS "$ROUTER_BASE_URL/readyz"
curl -fsS -H "Authorization: Bearer $ROUTER_TOKEN" \
  "$ROUTER_BASE_URL/v1/models"
curl -fsS -H "Authorization: Bearer $ROUTER_TOKEN" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "local",
    "messages": [{"role": "user", "content": "Reply with exactly: router ok"}],
    "max_tokens": 16
  }' \
  "$ROUTER_BASE_URL/v1/chat/completions"
```

`/v1/models` is the source of truth for the `model` value. The starter group is
`local`. Do not echo `$ROUTER_TOKEN` into tickets or chat.

## Local coding-agent instance

For a weighted local coding group (`big-coder` only: Fireworks
`accounts/fireworks/models/deepseek-v4p1-flash-1017` 70 / OpenAI `gpt-6-luna` 30) on
`0.0.0.0:18081`, with upstream keys from repo `env.json` and a reusable
caller token stored as `METRUM_API_KEY`:

```bash
# Requires: Go, uv, and FIREWORKS_API_KEY / OPENAI_API_KEY in env.json
make local-router
```

That target runs `scripts/local_pi_instance.py` via `uv` (not system Python),
writes gitignored files under `tmp/local-pi/`, and starts the router in the
foreground. Point clients at `http://127.0.0.1:18081/v1` with:

```bash
export METRUM_API_KEY="$(tr -d '\n' < tmp/local-pi/METRUM_API_KEY)"
```

Local setup writes a random admin password to the mode-0600 file named in
the generated README. Only the bcrypt verifier goes in the instance's
`env.json`. Supply `LOCAL_PI_ADMIN_PASSWORD_HASH` to use your own login. For an existing instance, set
your own verifier, regenerate the configuration with `--force`, and restart.
The username is `admin`. Restrict network access to the listener.

The generated config sets `server.responses.model_identity: requested_group`,
so every response from this instance reports `"model": "big-coder"`, whichever
upstream served it. To see which upstream served a request, use the admin
reports or `request_usage.target_model` in `tmp/local-pi/usage.sqlite`. Restart
the router after regenerating the config.
The 70/30 weights apply to Chat requests eligible for both targets. Responses
requests use Luna; the Fireworks target has no configured Responses bridge.

To prove a tool-using continuation against a running instance, run
`make local-router-pi-smoke`. It needs the `pi` CLI on `PATH`, uses a temporary
`PI_CODING_AGENT_DIR` (never `~/.pi`), has pi write and read back a file, and
checks that each response `model` and each new usage row matches the configured
model identity.

Optional Make helpers:

```bash
make local-router-setup          # write files only
make local-router-configure-pi   # also point ~/.pi/agent at this instance
```

Equivalent direct invocation:

```bash
uv run --with pyyaml python scripts/local_pi_instance.py
./tmp/local-pi/start.sh
```

Client-only examples against an **already running** deployment:
[API Quickstart](./hosted-quickstart). Codex and Claude Code:
[Codex CLI](./codex-cli) and [Claude Code CLI](./claude-code-cli).

## Hybrid And Production Next Steps

The same governance model (caller tokens, model groups, server-side keys,
usage rows) applies on-prem, in a cloud VPC, or hybrid: private vLLM/SGLang
plus commercial APIs. See the [overview](../overview) hybrid diagram and
[Self-Hosted Upstreams](../configuration/self-hosted-upstreams). For
learned cheapest-sufficient routing, see
[Train And Serve Learned Routing Policy](../routing/lrp-train-and-serve).
