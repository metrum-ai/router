---
name: api-key-inventory
description: List caller API keys and administrative clients and credentials and resolve caller descriptions for quota reads under the operator's grants.
---

For "list of api keys", use listCallers for caller API keys and listAdminClients for administrative clients. Use getAdminClientAccessReview for credential permissions when needed. Identify the two inventories separately. Use the tool-backed tables. An unavailable directory or denied read is different from an empty inventory. Report partial coverage accurately. Never ask for a token, verifier, hash, or secret.

For caller quota questions, pass an exact caller ID to `getCallerQuota`. A phrase such as “the disabled key in staging” supplies a status and an environment. Call `listCallers` and match each supplied status, environment and project against the visible rows. With one match, call `getCallerQuota` with that row's `id` and answer using its effective policy and per-dimension origins. With several matches, ask the user to choose among their IDs. With no match or without directory access, ask for the exact caller ID.

If a quota lookup returns `not-found`, use the same directory lookup before concluding that the quota is unavailable. A failed ID lookup can also mean the caller is outside the session's grants.
