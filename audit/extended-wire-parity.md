# Extended wire parity at a7039c86

The archived five-719a7e3c arms show a terminal-state split after successful reads. Each of the ten embedded trials below failed only the run-completion check and consumed the configured 2,048 output tokens. Pi finished all ten. The table gives the matched first trials. Payload sizes denote approximate serialized character counts.

| Public case | Successful calls in order on both backends | Embedded terminal | Pi terminal |
|---|---|---|---|
| model-prices | listModelCatalog (15.2k) | RUN_ERROR, tokens | RUN_FINISHED |
| upstream-reasoning | listProviders (30.3k), listModelCatalog (15.2k), listConfigGroups (614), getConfigStatus (120) | RUN_ERROR, tokens | RUN_FINISHED |

The first matched trials used empty arguments on each read. Pi model-prices trials 1 and 3 end inside a model identifier. The archived evidence consists of AG-UI recordings and report usage under `audit/matrix-five-719a7e3c-{embedded,external_process}`. Those files do not contain the provider SSE terminal. A historical Pi success alone cannot establish either provider completion or false success.

## Controlled provider-wire reproduction

The opt-in TestAssistantResponsesLengthParity sends each production backend to a loopback Responses server. After one successful read, the server emits visible text followed by response.incomplete with reason max_output_tokens. It does the same on any reserved final attempt. Both second requests contained the correlated function_call_output for scoped1. Captured requests used medium effort.

| Backend | Requested output caps | Last request tools | Charged total tokens | Before | After |
|---|---|---:|---:|---|---|
| Eino | 96, 95, 32 | 0 | 155 | tokens | tokens |
| Pi SDK 1.6.0 | 96, 95 | 2 | 114 | success | tokens |

The RPC prompt loop charged Pi's reported usage, then treated a settled assistant message with stopReason length as a success. It now returns the existing token-limit error when that is the final assistant stop reason. A later successful message can still settle a recovered attempt. Eino retains its bounded final recovery and identifies the interrupted draft without announcing a summary before one exists. These changes preserve operator budgets, model effort, scoped reads and historical verdicts. The reproduction establishes a general classification defect. It cannot measure its frequency in the historical arms or predict a score improvement.

Run the fixture with ROUTER_TEST_PI_CLI set to the installed Pi CLI entry and run `go test ./internal/router -run 'TestAssistantResponsesLengthParity|TestAssistantRPC|TestLibraryResponsesReservedFinal'`. All provider traffic in the parity fixture stays on loopback.

## Completing a table answer within the ordinary turn

On the matched upstream-reasoning read, both the provider inventory and the catalog contained 59 rows. A typical provider row repeated 20 column names. The model needs the actual cells to reason about requested prices, exceptions and capabilities. The console already presents the full table and the chart cache already holds its source. The shared tool layer now sends consecutive rows of identical shape as one ordered column header plus positional rows when that representation saves bytes on a table of at least 1 KiB. It preserves row order, exact numeric values, missing versus null cells, and the original truncation and coverage metadata. Browser and chart inputs retain the original projected objects.

Re-encoding the first recorded upstream-reasoning table envelopes as compact JSON gives the following byte counts, before model-only metadata and provider JSON escaping.

| Read | Original | Model table |
|---|---:|---:|
| listProviders | 30,324 | 14,686 |
| listModelCatalog | 15,155 | 7,651 |
| listConfigGroups | 614 | 614 |
| getConfigStatus | 120 | 120 |

The shared instructions ask for the finding and necessary values in one or two sentences when the table itself answers the request. Eino's reserved final instruction also refers to displayed tables. At 2,048 total output tokens the existing 512-token reserve leaves 1,536 available to a tool-enabled first request. Increasing the reserve would further reduce that first allowance. This change instead reduces repeated input and prose work on the normal path, without changing effort or budgets.

TestAssistantResponsesTableCompletionParity exercises the normal Eino and Pi SDK paths against a scripted Responses provider at the original 2,048 limit. Each second provider request contains the compact table including its last row and original tool-result correlation. Both backends deliver the scripted complete answer on that turn. This verifies transport and completion are achievable. It does not measure live model behavior or establish how many historical failures would now pass.
