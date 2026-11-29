<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Reference configuration: AMD Strix Halo edge

Use [config.yaml](config.yaml) for the router model groups and [SIZING.md](SIZING.md) for hardware capacity estimates. Provision model servers separately and configure the router with their endpoints.

## Hardware

| Item | Requirement |
|---|---|
| System | 1× AMD Ryzen AI MAX+ 395 (Strix Halo, gfx1151, RDNA 3.5) with 128 GB unified LPDDR5X |
| GPU memory window | `amdgpu` GTT window large enough for ~110 GB (see `SIZING.md`); BIOS/firmware with a small VRAM carve-out and the rest reachable through GTT |
| Disk | ≥ 150 GB free for the checkpoint download, the image and the weight cache (`hf-cache` volume) |
| Driver | `amdgpu` kernel driver compatible with the container's ROCm runtime for gfx1151; `/dev/kfd` and `/dev/dri` present |
| Network | Outbound HTTPS to `huggingface.co` and the escalation endpoint; inbound only to the router port |
| OS | Target: Ubuntu 24.04 LTS; the container supplies its ROCm userspace |
| Power | Mini-workstation envelope; no datacenter cooling or PDU work |

Bill of materials: the Strix Halo mini-workstation (128 GB configuration — the
64 GB variant does not fit the 30B-class slot), one NVMe drive, a network drop.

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

**One hardware run so far, at commit `dd1d5aad` (before the edge bundle's container-listen
fix, which this tier does not use).** That run used image v0.25.0. The checked-in pin moved
to v0.33.0 for security advisories; hardware revalidation on v0.33.0 is pending. The
functional suite passed 8/0/2 (8 pass, 0 fail, 2 skipped) on the Strix Halo box. The
concurrency sweep did **not** reach the 8 s target on
this profile: the default `local-chat` sweep sustained **0 workers at the 8 s target**, and
a single worker measured **p95 9 494 ms through the router against 9 492 ms direct** — a
2 ms difference, so the miss is the model-server profile and the hardware, not routing
overhead. The 8 s target in `SIZING.md` is unchanged: it is the bar this tier is meant to
clear, and on this box the measured profile does not clear it at 1 worker. A profile that
does, or a documented decision to ship the slower one, is still pending; this paragraph
exists so nobody reads the target as a measurement.

**Diagnostic only, no claim: the `local-tiny` slot.** A separate sweep of the tiny slot on
the same box produced partial numbers instead of a summary, so treat them as a diagnostic
of that slot and not as a router or tier result. At 1 worker, p95 was about **6.8 s**
(direct 6 771.7 ms, through the router 6 779.8 ms); at 8 workers about **10.3 s** (direct
10 347.4 / routed 10 301.9); direct and routed agreed within **1%** in both cells, so the
latency is the model server's, not the router's. At 32 workers - above that slot's
configured `max-num-seqs` - the sweep aborted with a broken pipe on the direct lane and
committed no samples, so nothing is claimed for that point. The slot is a smoke and
classification slot: do not plan chat concurrency on these numbers.

Raw output for the run is held with the run records, not in this directory. The run records the
functional suite per group, the concurrency sweep (p95 latency and the
zero-failure worker count for the routed and direct lanes), the exact board,
BIOS/GTT setting, ROCm and kernel versions, image digest and model revisions, and
raw output under `results/`. `SIZING.md` holds the arithmetic the run is meant to
check.

## Actual cost

**Pending.** This tier's run is on hardware that is arranged rather than rented,
so the cost line will carry the agreed hourly rate and the hours used, or
`estimate (hours × list rate), invoice pending` while the invoice is
outstanding. No cost is claimed before it is known.

## Limits

- The vLLM 0.33.0 image pin moved for security advisories. Hardware revalidation on this image is pending.
- BF16 only: gfx1151 does not have the FP8 path this configuration would need for
  a second 30B-class slot, so there is no `local-coder` group.
- Unified memory is shared with the desktop and the CPU. A box also used for
  other work sustains fewer agents; the run must be measured on an idle box and
  say so.
- The measured 1-worker p95 is ~9.5 s, above the 8 s target in `SIZING.md` (see
  "Measured results"). Plan for agents that tolerate that latency, or size a
  different profile, until a faster one is measured here.
- The router binds to `127.0.0.1` with `allow_insecure_http: true` and
  `secure_cookies: false` for a loopback-only posture. Put a TLS proxy in front
  and flip both before other hosts reach it; use OIDC
  ([ADMIN_OIDC.md](../../../docs/ADMIN_OIDC.md)) for more than one operator.
- Anthropic Messages inbound to the local groups is not declared for these models
  (no `request_shape_support` evidence), so Claude-Code-style clients are out of
  scope until that is validated on this box.
- The vLLM 0.33.0 image has not been revalidated on this box yet.
