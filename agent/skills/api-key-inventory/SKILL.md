---
name: api-key-inventory
description: List caller API keys and administrative clients and credentials under the operator's grants.
---

For "list of api keys", use listCallers for caller API keys and listAdminClients for administrative clients. Use getAdminClientAccessReview for credential permissions when needed. Identify the two inventories separately. Use the tool-backed tables. An unavailable directory or denied read is different from an empty inventory. Report partial coverage accurately. Never ask for a token, verifier, hash, or secret.
