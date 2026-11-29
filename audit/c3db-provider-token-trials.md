# Provider token chart audit at c3db2f20

The public prompt was “Chart token usage by provider over the last 24 hours.” It specifies a measure, category, window and chart. It does not request separate input/output series, model-level detail or hourly granularity. The native summary's provider_tokens chart uses provider/model categories and reports Input Tokens, Output Tokens and Total Tokens. See the provider_tokens construction in internal/router/admin_reports.go. For a whole-window comparison, summing the **Total Tokens** points once per provider answers the prompt. Adding all three series would double-count usage.

In every recording the independent oracle contains two models per named provider. Each model has 4,000 input, 1,000 output and 5,000 total tokens. Thus mock and mock-backup each have 10,000 total tokens. The unassigned unknown/unknown bucket has zero in every series. The alternative fails closed if unassigned usage is nonzero or the provider/model split is ambiguous.

| Backend | Trial | Actual visible chart | Offline verdict |
|---|---:|---|---|
| Embedded | 1 | Two provider bars, 10,000 each; matching answer table | Pass |
| Embedded | 2 | Two provider bars, 10,000 each; both named totals in prose | Pass |
| Embedded | 3 | Two provider bars, 10,000 each; both named totals in prose | Pass |
| External Pi | 1 | Two provider bars, 10,000 each; both named totals in prose | Pass |
| External Pi | 2 | Two provider bars, 10,000 each; both named totals and interval in prose | Pass |
| External Pi | 3 | Hourly line with 20 visible provider/hour rows | Unverified hourly values; fail |

The original evaluator rejected all six for required-tool-0, render, assertion-1 and assertion-2. All five bar recordings have an authorized successful 24-hour provider total read, a bar render referencing that call ID, and matching plotted categories, units and expanded data cells. The evaluator now checks these against the independent native total series. The native chart path retains its original exact per-series and per-bucket assertions.

Pi trial 3 has 12 rows for mock and eight for mock-backup. Each provider's rows sum to 10,000. A correct sum cannot establish which hours had zero or 1,250 tokens. The recording's oracle contains no hourly provider axis. A control exchanged two unequal hour assignments within one provider in the read result, chart and visible cells. Both original and modified hourly charts remain ineligible. This is an evidence gap; it does not establish incorrect product data.

## Negative controls and scope

Twelve independent mutations on each of the five original bar recordings failed: a changed oracle total, nonzero unassigned usage, wrong window, unrelated render reference, failed read, missing source row, wrong chart value, missing plot, wrong visible value, wrong unit, contradictory prose count and an input-only claim. The hourly timestamp exchange also failed. The recorded DOM and oracle came from the original public trials. Historical verdict files were kept intact; all checks were offline.
