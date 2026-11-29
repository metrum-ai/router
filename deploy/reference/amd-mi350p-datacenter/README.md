<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Reference configuration: AMD MI350P datacenter

Use [config.yaml](config.yaml) for the router model groups and [SIZING.md](SIZING.md) for hardware capacity estimates. Provision model servers separately and configure the router with their endpoints.

## Hardware

| Item | Requirement |
|---|---|
| GPU | 1× AMD Instinct MI350P, 144 GB HBM3E, PCIe dual-slot (gfx950) |
| Host | x86_64, ≥ 32 vCPU, ≥ 256 GB RAM, PCIe 4.0 x16 slot with adequate airflow |
| Disk | ≥ 300 GB free for the checkpoint downloads, the images and the weight cache (`hf-cache` volume) |
| Driver | `amdgpu` kernel driver compatible with the container's ROCm runtime for gfx950; `/dev/kfd` and `/dev/dri` present |
| Network | Outbound HTTPS to `huggingface.co` and the escalation endpoint; inbound only to the router port |
| OS | Target: Ubuntu 24.04 LTS |

Bill of materials: the MI350P card, a host with a free dual-slot PCIe position
and the power/cooling budget for it, and one NVMe drive. This is a PCIe card, not
an OAM platform: there is no 8-GPU fabric assumption anywhere in this tier.

## Model groups

| Group | Strategy | Target | Notes |
|---|---|---|---|
| `local-tiny` | static | `local-tiny` on `vllm-tiny` | smoke tests, cheap classification |
| `local-chat` | static | `local-chat` on `vllm-chat` | default group, Qwen3-32B FP8 |
| `local-coder` | static | `local-coder` on `vllm-coder` | sparse MoE coder, FP8 |
| `escalate` | static | `frontier-chat` on `frontier` | OpenAI-compatible frontend API, operator key |

Cost control on these static groups is the caller `quota` (2 000 requests and
4 M tokens per day, 100 M tokens per month, soft warning at 80 %).

## Measured results

**Pending.** No hardware run is committed for this tier yet. The run records the
functional suite per group, the concurrency sweep (p95 latency and the
zero-failure worker count for the routed and direct lanes), the exact card, ROCm
and driver versions, image digest and model revisions, and raw output under
`results/`. `SIZING.md` holds the arithmetic the run is meant to check.

## Actual cost

**Pending.** This tier's run is on hardware that is arranged rather than rented,
so the cost line will carry the agreed hourly rate and the hours used, or
`estimate (hours × list rate), invoice pending` while the invoice is
outstanding. No cost is claimed before it is known.

## Limits

- **Not validated on MI350P hardware.** The configuration, image pins and sizing
  arithmetic are checked in CI; the container path has never run on this card, so no
  concurrency, latency or memory-plan number in this tier is measured. That validation
  moved to v5.0.0 as
  [#785](https://github.com/metrum-ai/router/issues/785) and this line stays until it
  lands.
- The AMD tier now uses the official upstream vLLM 0.33.0 image, moved for security advisories; hardware validation remains pending.
- FP8 weights make three slots fit on one card. `VLLM_QUANTIZATION=` (empty)
  switches to BF16 and no longer fits this memory plan.
- One card is one bandwidth budget: the per-slot concurrency estimates do not
  add up under mixed traffic.
- The router binds to `127.0.0.1` with `allow_insecure_http: true` and
  `secure_cookies: false` for a loopback-only posture. Put a TLS proxy in front
  and flip both before other hosts reach it; use OIDC
  ([ADMIN_OIDC.md](../../../docs/ADMIN_OIDC.md)) for more than one operator.
- Anthropic Messages inbound to the local groups is not declared for these models
  (no `request_shape_support` evidence), so Claude-Code-style clients are out of
  scope until that is validated on this card.
- Multi-card scale-out, MI350X/MI355X OAM platforms and llm-d are out of scope for
  this tier.
- The vLLM 0.33.0 image has not been validated on this card yet. The host needs an
  AMDGPU kernel driver compatible with the container's ROCm runtime.
