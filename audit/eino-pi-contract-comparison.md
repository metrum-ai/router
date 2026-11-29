# Model-visible contracts at bcf7c757

On 2026-11-29 a loopback HTTP provider captured six OpenAI Responses requests from the production embedded Eino and external Pi 1.6.0 entry points. Both received the same synthetic user message (“Hello”), model ID (`gpt-6-luna`), six repository skill directories, report-summary tool definition and medium reasoning effort. The host allowed two tool rounds, two calls and 128 output tokens. The Pi operator model advertised a maximum of 256 output tokens. No live provider or evaluation prompts were used.

The provider scripted a call, a second call after a recoverable error, then a text answer. The first response also included a synthetic encrypted reasoning item. Each provider response reported nine input tokens and one output token. Both runs completed with three requests, two callback executions and 30 total tokens. This tests the opportunity to recover and the fidelity of its evidence. The retry was scripted, so it does not establish that a model would choose to retry.

| Observed at the provider | Embedded Eino | External Pi |
|---|---|---|
| First input | One 3,226-character system string, then a user string | One 3,336-character developer string, then a user input_text array |
| Skill exposure | Shared Router instruction followed by all six full Markdown bodies | Same instruction and six Markdown bodies in an addendum, followed by a temporary working-directory block |
| Function schema | Flat Responses function declaration, explicit strict=false | Flat declaration, strict omitted |
| Tool identity and result format | Replays calls and outputs by call_id; output is a JSON string | Same call_id and byte-identical output strings; additionally replays provider function item IDs |
| Reasoning | Medium effort, encrypted-content include, store=false; replays opaque content before the call and drops provider item ID | Same effort/include/store and replay order; adds summary=auto and retains reasoning item ID |
| Output-token cap on requests 1 / 2 / 3 | 96 / 95 / 126 | 256 / 256 / 256 |
| Number of tools on requests 1 / 2 / 3 | 1 / 1 / 0 | 1 / 1 / 1 |

The third request preserved both tool results on both backends, in order. These are the actual common call IDs and decoded output strings from the capture:

```json
[
  {"call_id":"scoped1","output":"{\"error\":{\"class\":\"invalid-arguments\",\"message\":\"Check the tool schema and retry with valid arguments.\"}}"},
  {"call_id":"scoped2","output":"{\"data\":{\"count\":7341}}"}
]
```

## Correction on integration

Withdraw Pi's active tools when either the configured tool-round or tool-call allowance is exhausted. The captured third request still offered a tool that the host could no longer execute. A model choosing it could lose the final answer to a limit error. The extension now updates Pi's active tool set at the turn boundary, before the continuation is built. The transcript retains the preceding calls and results. The Go host continues enforcing the limits independently.

The pinned CLI regression captures real outgoing requests for three configurations. After one tool execution it verifies zero tools when either limit expires independently, and one tool when both limits still have capacity. All three check the preceding call ID and successful tool result.

The provider output-token cap remains a separate difference. Eino reserves part of the budget for its final answer. External Pi sends its operator model cap and the Go host checks reported output after each turn. This synthetic run did not exhaust the token budget. The comparison covers Responses with one sequential tool and one reasoning item. It makes no claim about other protocols, parallel calls, model quality or heldout performance.

## Captured request fields

Each line projects one captured HTTP body. The fixed external run repeated the same three-turn synthetic exchange on the integration branch.

```jsonl
{"run":"embedded","request":1,"model":"gpt-6-luna","max_output_tokens":96,"reasoning":{"effort":"medium"},"tool_names":["getAdminReportSummary"],"input":["system","user"],"result_ids":[]}
{"run":"embedded","request":2,"model":"gpt-6-luna","max_output_tokens":95,"reasoning":{"effort":"medium"},"tool_names":["getAdminReportSummary"],"input":["system","user","reasoning","function_call","function_call_output"],"result_ids":["scoped1"]}
{"run":"embedded","request":3,"model":"gpt-6-luna","max_output_tokens":126,"reasoning":{"effort":"medium"},"tool_names":[],"input":["system","user","reasoning","function_call","function_call_output","function_call","function_call_output"],"result_ids":["scoped1","scoped2"]}
{"run":"external","request":1,"model":"gpt-6-luna","max_output_tokens":256,"reasoning":{"effort":"medium","summary":"auto"},"tool_names":["getAdminReportSummary"],"input":["developer","user"],"result_ids":[]}
{"run":"external","request":2,"model":"gpt-6-luna","max_output_tokens":256,"reasoning":{"effort":"medium","summary":"auto"},"tool_names":["getAdminReportSummary"],"input":["developer","user","reasoning","function_call","function_call_output"],"result_ids":["scoped1"]}
{"run":"external","request":3,"model":"gpt-6-luna","max_output_tokens":256,"reasoning":{"effort":"medium","summary":"auto"},"tool_names":["getAdminReportSummary"],"input":["developer","user","reasoning","function_call","function_call_output","function_call","function_call_output"],"result_ids":["scoped1","scoped2"]}
{"run":"fixed-external","request":1,"model":"gpt-6-luna","max_output_tokens":256,"reasoning":{"effort":"medium","summary":"auto"},"tool_names":["getAdminReportSummary"],"input":["developer","user"],"result_ids":[]}
{"run":"fixed-external","request":2,"model":"gpt-6-luna","max_output_tokens":256,"reasoning":{"effort":"medium","summary":"auto"},"tool_names":["getAdminReportSummary"],"input":["developer","user","reasoning","function_call","function_call_output"],"result_ids":["scoped1"]}
{"run":"fixed-external","request":3,"model":"gpt-6-luna","max_output_tokens":256,"reasoning":{"effort":"medium","summary":"auto"},"tool_names":[],"input":["developer","user","reasoning","function_call","function_call_output","function_call","function_call_output"],"result_ids":["scoped1","scoped2"]}
```

## Embedded Responses follow-up

The embedded encoder now sends the trusted Router instruction as a developer message and user text as an input_text array. The relay carries provider item IDs on inline assistant messages, reasoning items and function calls. Reasoning still requires encrypted content, calls carry their arguments, and item references and previous_response_id remain rejected. Client history admits only user and assistant roles. Only visible assistant text enters the client text stream.

A repeat capture of three synthetic requests per backend showed the same developer role and structurally identical input arrays following the instruction on every round. The second request replayed reasoning item rs_fixture, function item fc_1 and its output correlated by scoped1. The third retained those items and added fc_2 and its output correlated by scoped2. Both offered tools on the first two requests and withdrew them on the third. Both requested medium reasoning. The instruction bodies, reasoning-summary preference and token-cap differences described above remain.

On 2026-11-29 the opt-in embedded conformance test against the official OpenAI Responses endpoint passed with gpt-6-luna, medium effort and store=false. It completed two requests, one synthetic tool call and a correct continuation, recording 1,798 aggregate tokens. The live probe retained no model content.

## External Responses output-cap follow-up

Pi 1.6.0 documents `before_provider_request` as receiving the serialized provider payload and permitting a replacement. For the OpenAI Responses adapter with inline input and `store=false`, the extension now lowers only `max_output_tokens`. Each tool-enabled turn reserves the smaller of 512 tokens or one quarter of the initial run budget (rounded up). Completed assistant turns debit reported output. The answer-only turn can use the remainder. An existing smaller positive operator cap always wins. Go independently meters usage and enforces output, round and tool-call limits.

| Captured provider requests | First tool round | Retry tool round | Final answer |
|---|---:|---:|---:|
| Eino, run budget 128 | 96 | 95 | 126 |
| Pi 1.6.0, run budget 128, operator cap 256 | 96 | 95 | 126 |
| Pi 1.6.0, run budget 128, operator cap 16 | 16 | 16 | 16 |

Each run used the same synthetic loopback Responses exchange, with one output token reported per turn. The extension leaves other adapters and stateful payloads alone. This closes the previously measured stateless Responses cap difference.
