---
name: api-key-inventory
description: Understand caller identities and administrative credentials.
---

The router has two API-key directories. A complete API-key inventory covers caller keys and administrative client credentials under the subject’s grants. Report which directories the session could inspect. Caller keys identify inference callers. Administrative clients identify machine principals and can have multiple credentials. An owner, client, caller key and credential are distinct identities. Use stable IDs to join records. Resolve descriptive references against visible inventory and ask for clarification if multiple entries match. A denied or unavailable directory leaves coverage incomplete.

For bulk credential or quota operations, direct the operator to **Structured files** in the console. Link to `./files` for a trusted upload or `./api/files/template?kind=CallerQuotas` for the quota template. Use CallerKeys, AdminCredentials or ProviderCredentials for the corresponding template. Ask the operator to preview the file and type the displayed confirmation on the file page. When the operator shares a reviewed summary, use its counts, IDs, actions and statuses. Report successful credential delivery from the status and keep the credential in the browser attachment. Never ask the operator to paste them into chat.
