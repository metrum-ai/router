<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Reference configuration: NVIDIA datacenter (80 GB class)

Use [config.yaml](config.yaml) for the router model groups and [SIZING.md](SIZING.md) for hardware capacity estimates. Provision model servers separately and configure the router with their endpoints.

## Hardware

| Item | Requirement |
|---|---|
| GPU | 1× NVIDIA H100 80 GB (H200/A100 80 GB also fit this table; adjust `SIZING.md` if the card differs) |
| Host | x86_64, ≥ 32 vCPU, ≥ 256 GB RAM |
| Disk | ≥ 200 GB free for the checkpoint download, the image and the weight cache (`hf-cache` volume) |
| Driver | NVIDIA driver with container runtime ≥ 1.16 and `nvidia-container-toolkit` |
| Network | Outbound HTTPS to `huggingface.co` and the frontier API; inbound only to the router port |

Bill of materials: this configuration assumes an existing single-GPU server and
adds no hardware. It is the tier to use when a team already owns a mid-range
datacenter GPU.

## Model groups

| Group | Strategy | Target | Notes |
|---|---|---|---|
| `local-tiny` | static | `local-tiny` on `vllm-tiny` | smoke tests, cheap classification |
| `local-chat` | static | `local-chat` on `vllm-chat` | default group, Qwen3-32B FP8 |
| `escalate` | static | `frontier-chat` on `frontier` | OpenAI-compatible frontier API, operator key |

`escalate` is a separate group so a caller opts in explicitly, a caller without
it receives `404 model_not_found` (the group is not visible to that caller), and
its spend appears as its own row in reports. A missing
`OPENAI_API_KEY` does not fall back to a local answer; the request fails at the
upstream with the provider's authentication error.

Cost control that applies to these static groups is the caller `quota` in
`config.yaml` (2 000 requests and 4 M tokens per day, 100 M tokens per month,
soft warning at 80 %). `spend_ceiling` does not apply to static groups.

## Measured results

Run of record: [`results/2026-11-03-c2f077fece7d/`](results/2026-11-03-c2f077fece7d/)
on one rented **H100 PCIe 80 GB** (driver 570.195.03, commit `c2f077fe`), deployed
from this tier's `compose.yaml` unmodified with the router co-located.

| Item | Result |
|---|---|
| Deployment as committed | pass: both model servers healthy, `/readyz` 200, caller token authenticates |
| Functional suite | **8 passed, 0 failed**, 2 skipped (escalation not run on rented hardware; the restricted-caller check hit #755) |
| Admin UI auth | pass: `200` with credentials, `401` without |
| Concurrency sweep | **complete**: 1/8/32 workers × streaming and non-streaming × router and direct = 3 936 samples, zero failed requests |
| Sustained concurrency | **32 workers**, the largest cell, at p95 ≤ 8 000 ms |
| Suite token / group grants | not proven by the suite; `404 model_not_found` for a caller without the group was verified by hand (#755 dropped the harness caller when a second caller was minted) |

### Router overhead against the direct lane

256 output tokens, ~1 700-token prompt, temperature 0, three repetitions per cell.

| Workers | Lane | p50 | p95 | p99 |
|---|---|---|---|---|
| 1 | direct | 5 269 ms | 5 270 ms | 5 270 ms |
| 1 | router | 5 272 ms | 5 273 ms | 5 274 ms |
| 8 | direct | 5 695 ms | 5 698 ms | 5 702 ms |
| 8 | router | 5 695 ms | 5 702 ms | 5 720 ms |
| 32 | direct | 6 467 ms | 6 502 ms | 6 532 ms |
| 32 | router | 6 472 ms | 6 511 ms | 6 541 ms |

Streaming (time to first content token): p50/p95 **34/36 ms** at 1 worker, 65/73 ms at
8, and **77/129 ms** at 32 workers through the router (direct: 77/122 ms). The router's
added latency is **under 10 ms at every cell** — 9 ms at p95 with 32 concurrent
256-token requests.

These are one card, one commit, one context length. They say nothing about a
different GPU, a longer context or a different model revision.

Raw samples, the stack logs and the image digests are in the shared artifact library,
snapshot `dd5889b2` (product `router`, project `v47-package`, task
`433-h100-concurrency`).

## Actual cost

**estimate (hours × list rate), invoice pending: 1.317 h × $2.50/h = $3.29** for this
run, plus $5.18 for the earlier window on the same tier. The provider exposes no
per-instance billing endpoint, so the invoiced number has to come from the account
invoice; the arithmetic and the exact window are in
[`results/2026-11-03-c2f077fece7d/cost.md`](results/2026-11-03-c2f077fece7d/cost.md).

## Limits

- The 80 GB card is shared by both local slots. `SIZING.md` shows the KV pool
  that leaves for `local-chat`; a `local-coder` slot does not fit beside it on
  this tier. Swap the chat model instead (set `CHAT_MODEL_ID` and
  `CHAT_MODEL_REVISION`) — the `local-chat` group name and caller grants stay
  unchanged, so clients do not move.
- FP8 weights are what make a 32B model fit next to the tiny slot. On a card
  without FP8 support, set `VLLM_QUANTIZATION=` (empty) and a smaller
  `CHAT_MODEL_ID`; the sizing table then changes.
- The router binds to `127.0.0.1`. Exposing it to other hosts needs a TLS
  reverse proxy; `allow_insecure_http: true` and `secure_cookies: false` are set
  for loopback only and must be changed behind TLS.
- Admin basic auth is a demo posture. Use OIDC (see
  [ADMIN_OIDC.md](../../../docs/ADMIN_OIDC.md)) before more than one operator
  shares the box.
- Metrics, KV-aware routing, llm-d and multi-node scale-out are out of scope for
  this tier.
