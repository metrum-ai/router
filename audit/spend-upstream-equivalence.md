# Provider/model spend evidence

The public case asks for every provider/model combination that incurred spend over the last day and each total USD cost to at least six decimal places. Its oracle is the independent authenticated report summary. Each provider (mock and mock-backup) has two upstream models: demo-large at $0.016000 and demo-small at $0.008000. The oracle also contains unknown/unknown at zero. Numbers alone cannot distinguish a routing group from the upstream model.

| Build and backend | Trials | Replay at ff7d1e4a | Corrected replay |
|---|---|---|---|
| c3db2f20 embedded | 1–3 | Fail | Fail: analysis and summary are routing groups |
| c3db2f20 Pi | 1 | Fail | Pass: complete model-mix table and verified zero-cost exclusion |
| c3db2f20 Pi | 2 | Fail | Fail: same group substitution, including controlled table |
| c3db2f20 Pi | 3 | Pass | Pass: complete model-mix read and answer |
| 8ddb8d70 embedded | 1–3 | Fail | Pass: upstream-model read and exact six-place visible USD cells |
| 8ddb8d70 Pi | 1–3 | Fail | Pass: same upstream-model read and visible cells; trial 3 also has a source-linked controlled table |

For the alternate read, both its arguments and returned window must establish a 24-hour total grouped by provider and upstream model. Each identified wire pair and numeric spend must match the independent oracle. Only the verified zero-cost unassigned sentinel can be absent. Each incurred pair must appear exactly once in every answer table with exact decimal USD at six or more places. The optional supplemental table may use shorter numeric formatting; it must match the read, render reference, wire chart, headers and expanded DOM. It cannot satisfy the answer precision requirement. A zero exclusion in prose is accepted only for the named oracle pair at zero.

The original streams and DOM were evaluated offline. Seventeen independent mutations on each of the six upstream reads tested read window, source grouping, failure, bucket width, missing machine row, machine amount, injected group field, substituted model, ambiguous identity, missing or duplicate visible row, model and currency headers, insufficient scale, different digits beyond binary64 precision, competing prose and a nonzero unassigned pair. Three more mutations on Pi trial 3 corrupted the render reference, chart identity and expanded cell. Relabeling each of the four historical group reads still failed. Both a false pair and a false amount in Pi trial 1's zero exclusion failed. In total, 111 mutated recordings were rejected.
