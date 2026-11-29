---
name: quotas
description: Interpret effective caller limits and their origins.
---

Limits have a unit and period. A policy can combine request and token limits over different periods and a lifetime token ceiling. Report a limit with its effective origin and scope. Each dimension can inherit from a different level. An explicitly unlimited policy differs from a policy without a limit for one dimension. Remaining allowance, configured cap and usage are separate values. Compare usage with a cap only when units, period and subject match.

Use **Structured files** in the console for a bulk CallerQuotas upload. The operator reviews the rows and confirms the change on that page. When a reviewed summary accompanies the request, report the supplied counts, IDs and statuses. A pending row is a preview. A successful per-record HTTP status indicates that the router applied that row.
