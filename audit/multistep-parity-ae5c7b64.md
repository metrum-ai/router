# Multi-step tool parity at ae5c7b64

The original full-pair recordings preserve browser AG-UI events, visible results and oracles. The trial reports preserve provider request counts, transport and usage. They do not preserve the upstream HTTP bodies. The comparisons below use public cases from the full pair. The frozen verdicts stand.

| Original case | Eino evidence | Pi evidence |
|---|---|---|
| near-limit-config | All five used only the quota pivot on the visible tool stream and finished. The pivot supplied 100 daily and 800,000 monthly requests; the required individual lookup was missing in all five. | All five called getCallerQuota for the target after either the pivot or caller list. All passed. |
| analysis-group-weights | Trial 1 stopped after the inventory. Trials 2, 4 and 5 passed an upstream model reference as a routing-group identifier and received not-found. Trials 2 and 5 subsequently fetched the correct group. Trial 3 used the correct group and passed. | All five fetched the requested group and passed. Trial 2 needed only the inventory and detail reads. |
| requests-provider-days, trial 4 | The model recovered from an invalid relative range and obtained the correct provider/day source. Its stacked-bar call then set sort_by=x without sort. The generic invalid-arguments response gave no field-level correction and the requested chart was absent. | The provider/day read and stacked-bar call both succeeded without optional sorting. |
| errors-provider-hours, trial 1 | The read and chart succeeded. | The same missing sort direction initially rejected a heatmap. Pi retried the same source without optional sorting and rendered successfully. The original trial still failed its required-tool-failure check. |
| errors-provider-hours, trial 2 | The model selected a seven-day hourly range, encountered the row bound, and offered a shorter period. | The read used the configured window; the chart rendered successfully. |

Across the 42 public cases, every stream with at least two visible tool calls reached RUN_FINISHED (79 embedded, 86 external). This measures completion of those streams. Answer correctness, tool choice and omissions are separate. Internal skill reads and provider requests are not all visible as AG-UI calls.

## Changes and controls

A routing-group parameter now identifies its source column and distinguishes the upstream target column. Group lookup 404s give the same static guidance. An incomplete chart sort still fails validation, with the supported directions and a same-source retry instruction. Neither result echoes caller-supplied identifiers. Authorization, source binding, budgets, chart ordering defaults and evaluation assertions are unchanged.

The mounted registry test checks the lookup error, safe projection and successful authorized retrieval. The chart test rejects an incomplete sort and renders the corrected encoding using the original source. The loopback Responses parity test runs both production adapters, captures a correlated not-found result on the second model request and the corrected call result on the third. The transport scripts the retry; this checks information reaches the model and a continuation works. Existing table completion and length-limit controls run against both adapters. No historical trial was rerun or regraded, and these controls do not measure live score improvement.
