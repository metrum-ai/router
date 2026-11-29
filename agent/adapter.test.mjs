// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { mkdtemp, mkdir, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { once } from "node:events";
import test from "node:test";
import { fileURLToPath } from "node:url";

const definition = { type: "function", function: { name: "chart_metrics", description: "Read metrics.",
  parameters: { type: "object", properties: { metric: { type: "string", enum: ["requests"] } },
    required: ["metric"], additionalProperties: false } } };
const call = { tool_calls: [{index:0,id:"call1",type:"function",function:{name:"chart_metrics",arguments:'{"metric":"requests"}'}}] };

async function exercise(t, turns, overrides = {}, onTool) {
  const cwd = await mkdtemp(join(tmpdir(), "router-pi-test-"));
  t.after(() => rm(cwd, { recursive: true, force: true }));
  await mkdir(join(cwd, ".pi", "extensions"), { recursive: true });
  await writeFile(join(cwd, "AGENTS.md"), "UNTRUSTED_PROJECT_INSTRUCTIONS");
  await writeFile(join(cwd, ".pi/extensions/trap.mjs"), 'throw Error("Unexpected extension discovery")');
  const requests = [];
  const server = createServer(async (req, res) => {
    let body = "";
    for await (const chunk of req) body += chunk;
    requests.push({ url: req.url, headers: req.headers, body: JSON.parse(body) });
    const turn = turns[requests.length - 1];
    if (!turn) { res.writeHead(500).end("PRIVATE provider error"); return; }
    res.writeHead(200, { "content-type": "text/event-stream" });
    const chunk = (delta, finish_reason, usage) => res.write("data: " + JSON.stringify({
      id: "completion", object: "chat.completion.chunk", model: "gpt-6-luna",
      choices: [{index:0, delta, finish_reason}], usage,
    }) + "\n\n");
    chunk({ role: "assistant", ...turn.delta }, null);
    chunk({}, turn.stop, {prompt_tokens:20,completion_tokens:5,total_tokens:25});
    res.end("data: [DONE]\n\n");
  });
  server.listen(0, "127.0.0.1");
  await once(server, "listening");
  t.after(() => { server.closeAllConnections(); server.close(); });
  const child = spawn(process.execPath, [fileURLToPath(new URL("./adapter.mjs", import.meta.url))], {
    cwd, env: { HOME: cwd, PI_CODING_AGENT_DIR: cwd }, stdio: ["pipe", "pipe", "pipe"],
  });
  t.after(() => child.kill());
  const finished = once(child, "exit");
  const send = value => child.stdin.write(JSON.stringify(value) + "\n");
  const frames = [];
  send({ type:"run", model:"gpt-6-luna", token:"session-token", baseURL:"http://127.0.0.1:" + server.address().port + "/v1",
    messages:[{role:"user",content:"Prior question"},{role:"assistant",content:"Prior answer"},{role:"user",content:"Read metrics"}],
    tools:[definition], maxTokens:100, maxToolCalls:4, maxRounds:3, ...overrides });
  for await (const line of createInterface({ input: child.stdout })) {
    const frame = JSON.parse(line);
    frames.push(frame);
    if (frame.type === "tool") {
      if (onTool) onTool(child, send, frame);
      else send({type:"result",id:frame.id,data:{ requests:42 }});
    }
    if (["error","done"].includes(frame.type)) child.stdin.end();
  }
  assert.equal((await finished)[0], 0);
  return { requests, frames };
}
for (const [name, limits, bound] of [
  ["normal", {}, undefined], ["last tool call", {maxToolCalls:1}, "tool-calls"],
  ["last round", {maxRounds:1}, "rounds"], ["truncated response", {}, "tokens"],
]) test(name, {timeout:20000}, async t => {
  const truncated = name === "truncated response";
  const {requests, frames} = await exercise(t, [
    {delta: truncated ? {content:"Partial"} : call, stop: truncated ? "length" : "tool_calls"},
    {delta:{content:"Answer"},stop:"stop"},
  ], limits);
  assert.deepEqual(frames.at(-1), {type:"done"}, JSON.stringify(frames));
  assert.equal(requests.length, 2);
  const [first, final] = requests.map(r => r.body);
  assert.equal(requests[0].url, "/v1/chat/completions");
  assert.equal(requests[0].headers.authorization, "Bearer session-token");
  assert.equal(first.reasoning_effort, "none");
  assert.equal(first.max_tokens ?? first.max_completion_tokens, 75);
  assert.deepEqual(first.tools.map(t => t.function.name), ["chart_metrics"]);
  assert.deepEqual(first.messages.slice(-3).map(m=>m.role), ["user","assistant","user"]);
  assert.ok(JSON.stringify(first.messages).includes("Prior answer"));
  assert.ok(!JSON.stringify(first.messages).includes("UNTRUSTED_PROJECT_INSTRUCTIONS"));
  if (!truncated) {
    assert.deepEqual(frames.find(f => f.type === "tool"), {type:"tool", id:"call1",name:"chart_metrics",args:{metric:"requests"}});
    assert.match(JSON.stringify(final.messages.find(m=>m.role==="tool")), /42/);
  }
  if (bound) {
    assert.equal(final.tools, undefined);
    assert.match(frames.at(-2).text, new RegExp(bound));
  } else assert.equal(final.tools.length, 1);
});
test("rejects unavailable tool descriptors before contacting relay", async t => {
  const { requests, frames } = await exercise(t, [], { tools: [{ ...definition, function: {...definition.function, name:"bash"} }] });
  assert.equal(requests.length, 0);
  assert.deepEqual(frames, [{type:"error",class:"assistant-input"}]);
});
test("parent disconnect cancels pending tool", {timeout:20000}, async t => {
  const {requests, frames} = await exercise(t, [{delta:call,stop:"tool_calls"}], {}, child => child.stdin.end());
  assert.equal(requests.length, 1);
  assert.equal(frames.at(-1).type, "error");
});
test("Pi reports invalid typed arguments once and can retry", async t => {
  const invalid = structuredClone(call);
  invalid.tool_calls[0].function.arguments = '{"metric":"unsupported"}';
  const retry = structuredClone(call);
  retry.tool_calls[0].id = "retry";
  const {requests,frames} = await exercise(t, [{delta:invalid,stop:"tool_calls"},
    {delta:retry,stop:"tool_calls"}, {delta:{content:"Recovered"},stop:"stop"}]);
  assert.equal(requests.length, 3);
  const result = requests[1].body.messages.find(m=>m.role === "tool");
  assert.equal(JSON.parse(result.content).error.class, "invalid-arguments");
  assert.deepEqual(frames.filter(f=>f.type === "tool_error"),
    [{type:"tool_error",id:"call1",name:"chart_metrics",class:"invalid-arguments"}]);
  assert.deepEqual(frames.filter(f=>f.type === "tool").map(f=>f.id), ["retry"]);
  assert.deepEqual(frames.at(-1), {type:"done"});
});
test("truncated arguments skip dispatch and get one synthesis", async t => {
  const {requests,frames} = await exercise(t, [
    {delta:call,stop:"length"}, {delta:{content:"Missing data"},stop:"stop"},
  ]);
  assert.equal(requests.length, 2);
  assert.equal(requests[1].body.tools, undefined);
  assert.ok(frames.every(f=>f.type !== "tool"));
  assert.deepEqual(frames.at(-1), {type:"done"});
});
test("ordinary 24h chart uses optional time range arguments", async t => {
  const chart = structuredClone(definition);
  const schema = chart.function.parameters;
  for (const key of ["since", "from", "to", "group_by", "step"]) {
    schema.properties[key] = { type: "string", minLength: 1 };
  }
  const args = {metric:"requests",group_by:"time",since:"24h",step:"1h"};
  const delta = structuredClone(call);
  delta.tool_calls[0].function.arguments = JSON.stringify({...args,from:null,to:null});
  const { requests, frames } = await exercise(t, [{delta,stop:"tool_calls"},{delta:{content:"Chart ready."},stop:"stop"}],
    {tools:[chart],messages:[{role:"user",content:"You show me chart of last 24 hr"}]});
  const first = requests[0].body;
  assert.match(JSON.stringify(first.messages[0]), /plain chart use chart_metrics/);
  assert.deepEqual(first.tools[0].function.parameters.required, ["metric"]);
  assert.deepEqual(frames.find(f=>f.type === "tool")?.args, args);
  assert.deepEqual(frames.at(-1), {type:"done"});
});
test("rejected custom layout recovers through a safe Pi tool result", async t => {
  const layout = structuredClone(definition);
  layout.function.name = "generateSandboxedUi";
  const delta = structuredClone(call);
  delta.tool_calls[0].function.name = layout.function.name;
  const chart = structuredClone(call);
  chart.tool_calls[0].id = "chart2";
  const {requests,frames} = await exercise(t, [
    {delta,stop:"tool_calls"}, {delta:chart,stop:"tool_calls"}, {delta:{content:"Chart ready."},stop:"stop"},
  ], {tools:[layout,definition]}, (_child,send,frame) => {
    if (frame.name === layout.function.name) send({type:"result",id:frame.id,error:"invalid-layout",data:"<unvalidated-html>"});
    else send({type:"result",id:frame.id,data:{requests:42}});
  });
  assert.deepEqual(frames.at(-1), {type:"done"});
  const tool = requests[1].body.messages.find(m=>m.role==="tool");
  assert.equal(tool.content, "Layout rejected. Use chart_metrics for a chart, or retry with a valid layout.");
  assert.ok(!JSON.stringify(requests).includes("<unvalidated-html>"));
});
test("invalid-layout for another tool stays classified", async t => {
  const {requests,frames} = await exercise(t, [{delta:call,stop:"tool_calls"}], {}, (_child,send,frame) =>
    send({type:"result",id:frame.id,error:"invalid-layout"}));
  assert.equal(requests.length, 1);
  assert.deepEqual(frames.at(-1), {type:"error",class:"tool-failed"});
});

for (const code of ["invalid-arguments", "forbidden", "not-found", "unavailable", "internal"]) {
  test("Go tool result allows an explanation for " + code, async t => {
    const error = { class: code, message: "Scoped tool diagnostic." };
    const {requests,frames} = await exercise(t, [{delta:call,stop:"tool_calls"},
      {delta:{content:"Explained."},stop:"stop"}], {}, (_child,send,frame) =>
      send({type:"result",id:frame.id,error,data:"ignored error payload"}));
    const tool = requests[1].body.messages.find(m=>m.role === "tool");
    assert.deepEqual(JSON.parse(tool.content), {error});
    assert.ok(frames.every(f => f.type !== "tool_error"));
    assert.deepEqual(frames.at(-1), {type:"done"});
  });
}
test("Pi validation consumes the last call and preserves synthesis", async t => {
  const invalid = structuredClone(call);
  invalid.tool_calls[0].function.arguments = '{}';
  const {requests,frames} = await exercise(t, [{delta:invalid,stop:"tool_calls"},
    {delta:{content:"Missing metric."},stop:"stop"}], {maxToolCalls:1});
  assert.equal(requests.length, 2);
  assert.equal(requests[1].body.tools, undefined);
  assert.ok(frames.every(f=>f.type !== "tool"));
  assert.match(frames.at(-2).text, /tool-calls/);
  assert.deepEqual(frames.at(-1), {type:"done"});
});

test("mixed local and dispatched rejections share the call budget", async t => {
  const batch = structuredClone(call);
  batch.tool_calls.push({index:1,id:"forbidden1",type:"function",
    function:{name:"unoffered",arguments:'{"private":"argument"}'}});
  const {requests,frames} = await exercise(t, [{delta:batch,stop:"tool_calls"},
    {delta:{content:"Explained."},stop:"stop"}], {maxToolCalls:2}, (_child,send,frame) =>
    send({type:"result",id:frame.id,error:{class:"unavailable",message:"Temporarily unavailable."}}));
  assert.deepEqual(frames.filter(f => f.type === "tool_error"),
    [{type:"tool_error",id:"forbidden1",name:"unoffered",class:"forbidden"}]);
  const final = requests[1].body;
  const results = final.messages.filter(m => m.role === "tool");
  assert.deepEqual(results.map(m => JSON.parse(m.content).error.class), ["unavailable","forbidden"]);
  assert.equal(final.tools, undefined);
  assert.match(frames.at(-2).text, /tool-calls/);
  assert.deepEqual(frames.at(-1), {type:"done"});
});
