<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Reference configuration: NVIDIA GB10 edge

Use [config.yaml](config.yaml) for the router model groups and [SIZING.md](SIZING.md) for hardware capacity estimates. Provision model servers separately and configure the router with their endpoints.

## Hardware

| Item | Requirement |
|---|---|
| System | 1× NVIDIA GB10 system, 128 GB unified LPDDR5X, arm64 CPU |
| Disk | ≥ 150 GB free for the checkpoint download, the image and the weight cache (`hf-cache` volume) |
| Driver | NVIDIA driver and container runtime shipped with the system image, `nvidia-container-toolkit` installed |
| Network | Outbound HTTPS to `huggingface.co` and the escalation endpoint; inbound only to the router port |
| Power | Desktop power envelope; no datacenter cooling or PDU work |

Bill of materials: the GB10 system itself, one NVMe drive of ≥ 200 GB free, a
network drop. No datacenter hardware is added.

## Model groups

| Group | Strategy | Target | Notes |
|---|---|---|---|
| `local-tiny` | static | `local-tiny` on `vllm-tiny` | smoke tests, cheap classification |
| `local-chat` | static | `local-chat` on `vllm-primary` | default group, 30B-class sparse MoE |
| `escalate` | static | `frontier-chat` on `frontier` | OpenAI-compatible datacenter or frontier API, operator key |

The primary slot is named for its role, so swapping the weights is a model-server
configuration change and the `local-chat`
group, its grants and every client stay as they are. Use
`Qwen/Qwen3-Coder-30B-A3B-Instruct` for the coder variant.

Cost control on these static groups is the caller `quota` (1 000 requests and
2 M tokens per day, 40 M tokens per month, soft warning at 80 %).

## Measured results

Check of record: [`results/2026-11-03-24a6bbfe9c/`](results/2026-11-03-24a6bbfe9c/)
on a rented **GB10 container** (Vast). The pinned arm64 member of
`vllm/vllm-openai:v0.33.0` loaded on GB10, captured CUDA graphs, served
`local-tiny`, and the tier's group answered through the router.

| Item | Result |
|---|---|
| Pinned arm64 image on GB10 | pass: vLLM 0.33.0, FlashAttention 2, `/health` 200, exact token accounting |
| `local-tiny` group through the router | pass: functional suite 6 passed, 0 failed, 3 skipped |
| `local-chat` slot (Qwen3-30B-A3B) | **not proven**: one host initialised the engine but never came up within 15 min; another had no egress |
| Co-located compose deployment | **not possible on that provider**: Vast GPU instances are unprivileged containers |
| Concurrency and latency | **not measured**: the direct lane needs loopback |

So the "kernel support unverified" limit below is now resolved for the tiny slot on
GB10 and remains open for the 30B slot.

## Actual cost

**estimate (hours × list rate), invoice pending: about $0.25** across four short
Vast containers, all destroyed; windows and rates are in
[`results/2026-11-03-24a6bbfe9c/cost.md`](results/2026-11-03-24a6bbfe9c/cost.md).

## Limits

- Kernel support for this GPU compute capability is **verified for the
  `local-tiny` slot only** (see Measured results). The 30B `local-chat` slot did
  not finish starting on the rented GB10 container, so it stays unverified. That
  validation moved to v5.0.0 as
  [#763](https://github.com/metrum-ai/router/issues/763).
- Unified memory is shared with the CPU and the container runtime;
  `SIZING.md` assumes 85 % of the pool for the two slots.
- One 30B-class model fits beside the tiny slot. Two do not, so this tier has no
  `local-coder` group.
- The router binds to `127.0.0.1` with `allow_insecure_http: true` and
  `secure_cookies: false` for a loopback-only posture. Put a TLS proxy in front
  and flip both before other hosts reach it. Basic auth is a demo posture; use
  OIDC ([ADMIN_OIDC.md](../../../docs/ADMIN_OIDC.md)) for more than one operator.
- Anthropic Messages inbound to the local groups is not declared for these
  models (no `request_shape_support` evidence), so Claude-Code-style clients are
  out of scope until that is validated on this box.
