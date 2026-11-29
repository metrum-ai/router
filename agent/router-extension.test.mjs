// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { mkdtemp, rm, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { createInterface } from "node:readline";
import { fileURLToPath } from "node:url";
import test from "node:test";
import routerExtension from "./router-extension.mjs";

const fn = { name: "chart_metrics", description: "Read scoped metrics.",
  parameters: { type: "object", properties: { metric: { type: "string" } }, required: ["metric"], additionalProperties: false } };
const token = "ephemeral-test-token";

async function host(t, handler) {
  const dir = await mkdtemp(join(tmpdir(), "pi-rpc-"));
  const socket = join(dir, "tools.sock");
  const calls = [];
  const server = createServer(async (req, res) => {
    let raw = "";
    for await (const chunk of req) raw += chunk;
    const body = raw ? JSON.parse(raw) : undefined;
    calls.push({path:req.url,method:req.method,body,auth:req.headers.authorization});
    if (req.headers.authorization !== "Bearer " + token) return res.writeHead(401).end();
    if (req.url === "/tools") return res.end(JSON.stringify([{type:"function",function:fn}]));
    handler(req, res, body);
  });
  server.listen(socket);
  await once(server, "listening");
  t.after(async () => {
    server.closeAllConnections();
    await new Promise(resolve=>server.close(resolve));
    await rm(dir,{recursive:true,force:true});
  });
  return {dir,socket,calls};
}

test("private bridge checks active tools, returns classified results, and cancels pending calls", {timeout:5000}, async t => {
  const waiting = Promise.withResolvers();
  const disconnected = Promise.withResolvers();
  let hold = false;
  let readyStatus = 403;
  let reply = { data:{count:4} };
  const endpoint = await host(t,(req,res) => {
    if (req.url === "/ready") return res.writeHead(readyStatus).end();
    if (hold) {
      res.once("close", () => disconnected.resolve());
      waiting.resolve();
      return;
    }
    res.end(JSON.stringify(reply));
  });
  const original = [process.env.ROUTER_TOOL_SOCKET, process.env.ROUTER_TOOL_TOKEN];
  process.env.ROUTER_TOOL_SOCKET = endpoint.socket;
  process.env.ROUTER_TOOL_TOKEN = token;
  t.after(() => {
    for (const [i,key] of ["ROUTER_TOOL_SOCKET","ROUTER_TOOL_TOKEN"].entries()) {
      if (original[i] === undefined) delete process.env[key]; else process.env[key] = original[i];
    }
  });
  let tool, start;
  let active = ["chart_metrics","read"];
  await routerExtension({ registerTool(value){tool=value;}, on(name,handler){if (name==="session_start") start=handler;},
    getActiveTools(){return active;} });
  const invoke = () => tool.execute("call", {metric:"requests"});
  await assert.rejects(invoke, /unavailable/);
  await assert.rejects(start, /unavailable/);
  assert.deepEqual(endpoint.calls.at(-1).body,{tools:active});
  readyStatus = 204;
  await assert.rejects(start, /unavailable/);
  active = [fn.name];
  await start();
  assert.deepEqual(JSON.parse((await invoke()).content[0].text),reply);
  for (const code of ["invalid-arguments","forbidden","not-found","unavailable","internal"]) {
    reply = {error:{class:code,message:"Scoped diagnostic."},data:"unused payload"};
    assert.deepEqual(JSON.parse((await invoke()).content[0].text),{error:reply.error});
  }
  reply = {error:{class:"other",message:"private"}};
  await assert.rejects(invoke,/^Error: Router tool service unavailable\.$/);
  hold = true;
  const controller = new AbortController();
  const pending = tool.execute("pending",{metric:"requests"},controller.signal);
  await waiting.promise;
  controller.abort();
  await assert.rejects(pending,/unavailable/);
  await disconnected.promise;
  assert.ok(endpoint.calls.every(c=>c.auth==="Bearer "+token));
  assert.ok(endpoint.calls.filter(c=>c.path==="/call").every(c=>c.method==="POST" &&
    JSON.stringify(c.body)===JSON.stringify({name:fn.name,arguments:{metric:"requests"}})));
});

test("stateless Responses caps reserve final output and respect the operator cap", async t => {
  const endpoint = await host(t, (_req, res) => res.end());
  for (const [key, value] of Object.entries({
    ROUTER_TOOL_SOCKET: endpoint.socket, ROUTER_TOOL_TOKEN: token, ROUTER_OUTPUT_TOKENS: "16384",
  })) {
    const old = process.env[key];
    process.env[key] = value;
    t.after(() => { if (old === undefined) delete process.env[key]; else process.env[key] = old; });
  }
  const handlers = new Map();
  await routerExtension({registerTool(){}, on(name, fn){handlers.set(name, fn);}, setActiveTools(){}});
  const payload = {store:false, input:[], tools:[fn], max_output_tokens:32768};
  const project = (body, api="openai-responses") => handlers.get("before_provider_request")({payload:body}, {model:{api}});
  assert.equal(project(payload).max_output_tokens, 12288);
  assert.equal(project({...payload,max_output_tokens:16}).max_output_tokens, 16);
  assert.equal(project(payload, "anthropic-messages"), undefined);
  assert.equal(project({...payload,store:true}), undefined);
  assert.equal(project({...payload,previous_response_id:"resp_prior"}), undefined);
  const finish = () => handlers.get("turn_end")({message:{api:"openai-responses",usage:{output:1}}});
  finish();
  assert.equal(project(payload).max_output_tokens, 12287);
  finish();
  assert.equal(project({...payload,tools:[]}).max_output_tokens, 16382);
  assert.equal(payload.max_output_tokens, 32768);
});

for (const [rounds, calls] of [[1, 2], [2, 1], [2, 2]]) test(
  `pinned Pi continues after a tool call with round limit ${rounds} and call limit ${calls}`, {timeout:20000}, async t => {
  const ready = Promise.withResolvers();
  const endpoint = await host(t,(req,res,body) => {
    if (req.url === "/ready") {
      res.writeHead(204).end(); ready.resolve(body.tools);
    } else res.end(JSON.stringify({data:{count:42}}));
  });
  const requests = [];
  const model = createServer(async (req,res) => {
    let raw = ""; for await (const chunk of req) raw += chunk;
    requests.push(JSON.parse(raw));
    const first = requests.length === 1;
    const delta = first ? {tool_calls:[{index:0,id:"chart1",type:"function",
      function:{name:fn.name,arguments:'{"metric":"requests"}'}}]} : {content:"Count is 42."};
    const chunk = {id:"completion",model:"fixture",choices:[{index:0,delta:{role:"assistant",...delta},finish_reason:first?"tool_calls":"stop"}],
      usage:{prompt_tokens:10,completion_tokens:4,total_tokens:14}};
    res.writeHead(200,{"content-type":"text/event-stream"}).end("data: "+JSON.stringify(chunk)+"\n\ndata: [DONE]\n\n");
  });
  model.listen(0,"127.0.0.1"); await once(model,"listening");
  t.after(()=>{model.closeAllConnections();model.close();});
  await writeFile(join(endpoint.dir,"models.json"),JSON.stringify({providers:{relay:{
    api:"openai-completions",baseUrl:"http://127.0.0.1:"+model.address().port+"/v1",apiKey:"fixture",
    models:[{id:"fixture"}]}}}));
  const path = rel => fileURLToPath(new URL(rel,import.meta.url));
  const child = spawn(process.execPath,[path("./node_modules/@earendil-works/pi-coding-agent/dist/bundle/cli.js"),
    "--mode","rpc","--offline","--no-session","--no-extensions","-e",path("./router-extension.mjs"),
    "--no-mcp","--no-skills","--no-context-files","--no-prompt-templates","--no-themes",
    "--tools",fn.name,"--provider","relay","--model","fixture"],{cwd:endpoint.dir,
    env:{HOME:endpoint.dir,PI_CODING_AGENT_DIR:endpoint.dir,ROUTER_TOOL_SOCKET:endpoint.socket,ROUTER_TOOL_TOKEN:token,ROUTER_TOOL_ROUNDS:String(rounds),ROUTER_TOOL_CALLS:String(calls)},
    stdio:["pipe","pipe","pipe"]});
  const exited = once(child,"exit");
  const stop = () => child.kill("SIGKILL");
  t.signal.addEventListener("abort",stop,{once:true});
  try {
    const tools = await Promise.race([ready.promise,exited.then(()=>{throw Error("Pi exited before handshake");})]);
    assert.deepEqual(tools,[fn.name]);
    child.stdin.write(JSON.stringify({id:"request1",type:"prompt",message:"Count requests."})+"\n");
    let settled = false;
    for await (const line of createInterface({input:child.stdout})) {
      const event = JSON.parse(line);
      if (event.type === "agent_settled") { settled=true; break; }
    }
    assert.ok(settled);
    assert.deepEqual(endpoint.calls.map(c=>c.path), ["/tools","/ready","/call"]);
    assert.equal(requests.length,2);
    assert.deepEqual(requests[0].tools.map(t=>t.function.name),[fn.name]);
    assert.equal(requests[1].tools?.length ?? 0,rounds === 1 || calls === 1 ? 0 : 1);
    const result = requests[1].messages.find(m=>m.role==="tool");
    assert.equal(result.tool_call_id,"chart1");
    assert.deepEqual(JSON.parse(result.content),{data:{count:42}});
  } finally {
    t.signal.removeEventListener("abort",stop); stop(); await exited;
  }
});
