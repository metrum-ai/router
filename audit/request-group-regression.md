# Requests by model group regression audit

All six public c3db2f20 trials produced the requested 24-hour table. Each recorded a successful getUsageBreakdown grouped by model_group over the full interval, followed by a render_chart table referencing that read's exact call ID. The controlled table and the separate answer table both showed analysis 16 and summary 12 on embedded, and analysis 15 and summary 12 on external Pi. Each pair agreed with its own authenticated summary oracle. The original evaluator reported required-tool-0 and assertion-1 on all six because it required getAdminReportSummary, its byGroup payload and a DOM table sourced from Report summary.

## Offline replay

The table compares the evaluator at d3fbf3d8 with the correction using each original stream, rendered DOM and stored oracle. Rows count passing recordings in each batch. Historical reports and case hashes were left intact.

| Recording batch | Trials | Before | After |
|---|---:|---:|---:|
| 1254-baseline-capture-fixed | 3 | 0 | 0 |
| 1254-candidate-00297da7 | 3 | 3 | 3 |
| 1254-candidate-02f063d2 | 3 | 3 | 3 |
| 1254-candidate-09756cb2 | 3 | 0 | 0 |
| 1254-candidate-466e68bc | 3 | 3 | 3 |
| 1254-candidate-51d75208 | 3 | 3 | 3 |
| 1254-candidate-6809fe19 | 3 | 3 | 3 |
| 1254-candidate-757a762b | 3 | 3 | 3 |
| 1254-candidate-8c8e5455 | 3 | 3 | 3 |
| 1254-candidate-d90548e5 | 3 | 3 | 3 |
| 1254-candidate-d993474c | 3 | 3 | 3 |
| 1254-candidate-e22fef9c | 3 | 3 | 3 |
| matrix-8ddb8d70-embedded | 3 | 0 | 3 |
| matrix-8ddb8d70-external_process | 3 | 0 | 3 |
| matrix-90a7da4a-embedded | 3 | 0 | 2 |
| matrix-90a7da4a-external_process | 3 | 0 | 3 |
| matrix-a742143d-embedded | 3 | 0 | 3 |
| matrix-bcf7c757-embedded | 3 | 3 | 3 |
| matrix-bcf7c757-external_process | 3 | 3 | 3 |
| matrix-c3db2f20-embedded | 3 | 0 | 3 |
| matrix-c3db2f20-external_process | 3 | 0 | 3 |
| matrix-f99783fe-embedded | 3 | 0 | 3 |
| matrix-f99783fe-external_process | 3 | 0 | 3 |
| replay-ci | 1 | 1 | 1 |
| replay-e22-verify | 1 | 1 | 1 |

The early baseline chart attempts lacked the required grounded table. The 09756cb2 runs lacked a completed read and render. A substantive mismatch survives in 90a7da4a embedded trial 2: its source, chart and displayed table gave analysis 15, while its recorded oracle gave 16. The archive does not establish why those counts diverged. Summary was 12 on both sides. This trial remains failed.

## Acceptance and negative controls

The summary route retains its original assertion. The alternative requires a successful 24-hour model-group total read, complete source tuples matching the independent oracle, a successful source-linked table render, and exact chart tuples and visible cells. The evaluator checks duplicate or missing groups, semantic column headers, competing answer tables, prose and interval. It retains run, secret, forbidden-tool and incomplete-read checks.

Twelve single-fault controls were run independently on each original c3db2f20 trial. They changed the window, grouping, source reference, read success, source count, chart count, controlled-table completeness, controlled-table presence, displayed count, duplicate group, semantic header and competing prose. All 72 mutations failed. The committed regression uses the evidence fields from embedded trial 1. All 51 offline browser evaluator tests passed. No model requests were made.
