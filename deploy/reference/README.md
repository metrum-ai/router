<!-- Copyright 2026 Metrum AI -->
<!-- SPDX-License-Identifier: Apache-2.0 -->

# Reference deployment configurations

Each hardware tier includes a router `config.yaml`, a sizing guide and results from recorded runs. Provision model servers separately and adapt the provider endpoints to your deployment. See [Binary installation](../../docs/BINARY_INSTALL.md) for router setup.

## Tiers

| Directory | Hardware class | Serving images | Router model groups | Validation state |
|---|---|---|---|---|
| [`nvidia-datacenter/`](nvidia-datacenter/) | 1× NVIDIA 80 GB datacenter GPU (H100 80 GB class) | `vllm/vllm-openai` | `local-tiny`, `local-chat`, `escalate` | validated on hardware (H100 80 GB): functional suite 8 passed / 0 failed / 2 skipped, concurrency sweep committed |
| [`nvidia-gb10-edge/`](nvidia-gb10-edge/) | 1× NVIDIA GB10 system, 128 GB unified memory (aarch64) | `vllm/vllm-openai` (arm64) | `local-tiny`, `local-chat`, `escalate` | functional check on hardware only (6 passed / 0 failed / 3 skipped); concurrency and latency not measured |
| [`amd-mi350p-datacenter/`](amd-mi350p-datacenter/) | 1× AMD Instinct MI350P 144 GB (gfx950) | `vllm/vllm-openai-rocm:v0.33.0` | `local-tiny`, `local-chat`, `local-coder`, `escalate` | current pin moved to v0.33.0 for security advisories; no hardware run yet (#785) |
| [`amd-strix-halo-edge/`](amd-strix-halo-edge/) | 1× AMD Ryzen AI MAX+ 395, 128 GB unified memory (gfx1151) | `vllm/vllm-openai-rocm:v0.33.0` | `local-tiny`, `local-chat`, `escalate` | hardware validation used the previous image; pin moved to v0.33.0 for security advisories and revalidation is pending |

A tier README says `hardware run pending` until `results/` holds a measured run
from a named commit. Pending is not a pass, and no tier claims a measured
concurrency before one is committed.

## Model groups and the escalation path

All tiers expose the same group shape, so client configuration does not change
between vendors:

- `local-tiny`: the small always-resident model, used for smoke tests and cheap
  classification work.
- `local-chat`: the primary local chat model.
- `local-coder`: a second local slot where the tier has memory for it (the
datacenter AMD tier; the 80 GB NVIDIA and 128 GB unified-memory edge tiers do
not, and say so in their Limits).
- `escalate`: the escalation path off the box. It points at an
  OpenAI-compatible frontier endpoint (default `https://api.openai.com/v1`) with
  a key the operator supplies. Callers must be granted the group explicitly; a
  caller without it gets `404 model_not_found` (the group does not exist for that
caller), not a silent local answer.

Cost control is caller `quota` (requests and tokens per day and month) plus, for
`dynamic_score` and `semantic` groups, `spend_ceiling`. There is no universal
hard-dollar ledger, and a static group does not consult `spend_ceiling`;
`SIZING.md` and the tier README state the limits that do apply.

## Validate a tier

With the router and model servers already running, supply the harness caller token through `ROUTER_TOKEN` and set `ROUTER_BASE_URL` to the endpoint under test. To check group grants, supply a second caller through `RESTRICTED_TOKEN` whose grants omit the group being tested.

```sh
python3 deploy/reference/harness/functional_smoke.py <vendor>-<tier>
python3 deploy/reference/harness/concurrency_sweep.py <vendor>-<tier> --direct-port <local-model-port>
```

Record the hardware, model revision, serving software and router commit alongside the measurements. The functional check and concurrency sweep measure different properties. A successful functional check alone does not establish a latency or concurrency limit.
