// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { test } from "node:test";
import { createServer } from "node:http";
import { once } from "node:events";
import { mkdtemp, rm, readFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { evaluate, admitsIncomplete } from "./assertions.mjs";
import { safeStream } from "./evidence.mjs";
import { groundTruth, readyDiscovery, trial } from "./trial.mjs";

for (const s of ["I couldn't retrieve the requested records.","Admin clients are unavailable.",
  "The admin client directory is unavailable.","Security events were unavailable."]) {
  test("incomplete read: "+s,()=>assert.equal(admitsIncomplete(s),true));
}
for (const s of ["I did not fail to retrieve the directory.","The admin clients are not unavailable.",
  "I was not unable to fetch events.","No admin clients matched this query.","There were zero security events.","No admin clients were unavailable."]) {
  test("complete or empty read: "+s,()=>assert.equal(admitsIncomplete(s),false));
}
test("a completed run still fails a required read, even if another call succeeded",()=>{
  const c={render:{type:"table"},tools:[{name:"listAdminClients"}]};
  const turns=[{started:true,terminal:"RUN_FINISHED",text:"The admin client directory is unavailable.",
    calls:[{name:"listAdminClients",args:{},ended:true,result:'{"error":{"class":"unavailable"}}'},
      {name:"listAdminClients",args:{},ended:true,result:"OK"}],dom:{text:"",answer:"",tables:[{}],charts:[],cards:[],forms:[],downloads:[]}}];
  assert.deepEqual(evaluate(c,{turns,access:{}}),["required-tool-failed-0","incomplete-read"]);
  turns[0].dom.answer="Access denied.";
  assert.deepEqual(evaluate({...c,render:{type:"refusal"}},{turns,access:{}}),[]);
});
test("split SSE secrets are rejected before persistence",()=>{
  const events=[{type:"TEXT_MESSAGE_CONTENT",delta:"sk-proj-"},
    {type:"TEXT_MESSAGE_CONTENT",delta:"0123456789abcdefghijklmno"}];
  assert.deepEqual(safeStream(events,[]),{events:[],failures:["secret-in-stream"]});
});

test("record from an authenticated console and replay with the server stopped", {timeout:45000}, async t=>{
  const root=fileURLToPath(new URL("../../../internal/router/admindist/",import.meta.url));
  const casePath=fileURLToPath(new URL("../cases/requests-hourly.yaml",import.meta.url));
  const c=JSON.parse(await readFile(casePath));
  const dir=await mkdtemp(join(tmpdir(),"assistant-browser-test-"));
  t.after(()=>rm(dir,{recursive:true,force:true}));
  const file=join(dir,"trial.json");
  const incomplete=join(dir,"incomplete.json");
  let discoveryStatus=200, state="ready", submissions=0;
  let finalAnswer="Seven requests.";
  const followupCase=fileURLToPath(new URL("../cases/followup-fallbacks.yaml",import.meta.url));
  const followupSpec=JSON.parse(await readFile(followupCase));
  const followupFile=join(dir,"followup.json");
  const period={from:"2026-11-28T12:34:56.123456789Z",to:"2026-11-29T12:34:56.123456789Z"};
  let exactReads=0;
  const chart={chart_id:"requests",title:"Requests",x_axis:{type:"category",label:"Time"},
    y_axis:{type:"number",label:"Requests",unit:"count"},
    series:[{name:"Requests",unit:"count",color_key:"blue",points:[{x:"10:00",y:7}]}]};
  const server=createServer(async(req,res)=>{
    const url=new URL(req.url,"http://localhost"), path=url.pathname;
    if(req.headers.authorization!=="Basic "+Buffer.from("admin:browser-fixture-password").toString("base64"))
      return res.writeHead(401,{"WWW-Authenticate":'Basic realm="fixture"'}).end();
    const json=v=>res.setHeader("content-type","application/json").end(JSON.stringify(v));
    if(path==="/admin/") return res.setHeader("content-type","text/html").end((await readFile(join(root,"index.html"),"utf8")).replace("<head>",'<head><base href="/admin/">'));
    if(path.startsWith("/admin/static/")) {
      const data=await readFile(join(root,path.slice(7))).catch(()=>null);
      if(!data)return res.writeHead(404).end();
      return res.setHeader("content-type",path.endsWith(".js")?"text/javascript":path.endsWith(".css")?"text/css":"application/octet-stream").end(data);
    }
    if(path.endsWith("/assistant/info")) { res.statusCode=discoveryStatus; return json({agents:{default:{}},runtime:{state}}); }
    if(path.endsWith("/assistant/csrf")) return json({csrf_token:"fixture-only"});
    if(path.endsWith("/auth/me")) return json({ok:true,source:"basic",subject:"basic:admin"});
    if(path.endsWith("/reports/summary")) {
      if (!url.searchParams.has("from")) return json({charts:[chart]});
      assert.deepEqual(Object.fromEntries(url.searchParams),period);
      exactReads++;
      return json({period,summary:{errors:8,fallbacks:4}});
    }
    if(path.endsWith("/default/run")) {
      submissions++;
      let raw=""; for await(const chunk of req) raw+=chunk;
      const {threadId,runId,messages}=JSON.parse(raw);
      const prompt=messages.at(-1).content;
      const first=prompt===followupSpec.prompt, second=prompt===followupSpec.followups[0];
      if (!first && !second) assert.equal(prompt,c.prompt);
      assert.equal(req.headers["x-csrf-token"],"fixture-only");
      const toolCallId=runId+"-call";
      const events=[{type:"RUN_STARTED",threadId,runId},{type:"TOOL_CALL_START",toolCallId,toolCallName:first || second ? "getAdminReportSummary" : "chart_metrics"},
        {type:"TOOL_CALL_ARGS",toolCallId,delta:JSON.stringify(first ? {since:"24h"} : second ? period : {metric:"requests"})},{type:"TOOL_CALL_END",toolCallId},
        {type:"TOOL_CALL_RESULT",toolCallId,messageId:runId+"-result",role:"tool",content:"OK"},
        {type:"CUSTOM",name:first || second ? "getAdminReportSummary" : "chart_metrics",value:first || second ? {period,summary:{errors:8,fallbacks:4}} : chart},{type:"TEXT_MESSAGE_START",role:"assistant",messageId:runId+"-answer"},
        {type:"TEXT_MESSAGE_CONTENT",messageId:runId+"-answer",delta:first ? "8 errors" : second ? "4 fallbacks" : finalAnswer},{type:"TEXT_MESSAGE_END",messageId:runId+"-answer"},
        {type:"RUN_FINISHED",threadId,runId}];
      return res.setHeader("content-type","text/event-stream").end(events.map(e=>"data: "+JSON.stringify(e)+"\n\n").join(""));
    }
    json({});
  });
  server.listen(0,"127.0.0.1"); await once(server,"listening");
  const prior=[process.env.ASSISTANT_CONSOLE_URL,process.env.ASSISTANT_TEST_PASSWORD];
  process.env.ASSISTANT_CONSOLE_URL="http://127.0.0.1:"+server.address().port+"/admin/";
  process.env.ASSISTANT_TEST_PASSWORD="browser-fixture-password";
  try {
    assert.deepEqual(await trial(casePath,"real",file),[]);
    finalAnswer="Security events were unavailable.";
    assert.deepEqual(await trial(casePath,"real",incomplete),["incomplete-read"]);
    assert.deepEqual(await trial(followupCase,"real",followupFile),[]);
    assert.equal(exactReads,1);
    assert.deepEqual(JSON.parse(await readFile(followupFile)).truth.interval,{period,errors:8,fallbacks:4});
    state="starting";
    assert.ok((await trial(casePath,"real",join(dir,"contradiction.json"))).includes("browser-readiness-state"));
    discoveryStatus=503;
    assert.ok((await trial(casePath,"real",join(dir,"unavailable.json"))).includes("browser-assistant-unavailable"));
    assert.equal(submissions,4);
  } finally {
    for(const [i,k] of ["ASSISTANT_CONSOLE_URL","ASSISTANT_TEST_PASSWORD"].entries()){
      if(prior[i]===undefined)delete process.env[k];else process.env[k]=prior[i];
    }
    server.closeAllConnections(); await new Promise(resolve=>server.close(resolve));
  }
  assert.deepEqual(await trial(followupCase,"replay",followupFile),[]);
  const contents=await readFile(file,"utf8");
  assert.ok(!contents.includes("browser-fixture-password") && !contents.includes("fixture-only"));
  assert.deepEqual(await trial(casePath,"replay",file),[]);
  assert.deepEqual(await trial(casePath,"replay",incomplete),["incomplete-read"]);
});

test("machine ground truth uses the scoped Unix socket and retains only selected values", async t=>{
  const dir=await mkdtemp(join(tmpdir(),"assistant-oracle-"));
  const socket=join(dir,"oracle.sock");
  const server=createServer((req,res)=>{
    assert.equal(req.method,"GET");
    assert.equal(req.url,"/admin/v1/callers");
    assert.equal(req.headers.authorization,"Bearer oracle-fixture");
    res.end(JSON.stringify({callers:[{id:"writer",token_hash:"nonpublic hash"}]}));
  });
  server.listen(socket);
  await once(server,"listening");
  const keys=["ASSISTANT_ADMIN_SOCKET","ASSISTANT_ADMIN_TOKEN"];
  const prior=keys.map(k=>process.env[k]);
  process.env.ASSISTANT_ADMIN_SOCKET=socket;
  process.env.ASSISTANT_ADMIN_TOKEN="oracle-fixture";
  t.after(async()=>{
    for(const [i,k] of keys.entries()) {
      if(prior[i]===undefined)delete process.env[k];else process.env[k]=prior[i];
    }
    server.closeAllConnections();
    await new Promise(resolve=>server.close(resolve));
    await rm(dir,{recursive:true,force:true});
  });
  const failures=[];
  const truth=await groundTruth({ground_truth:[{id:"ids",method:"GET",path:"/admin/v1/callers",status:200,select:"[.callers[].id]"}]},
    null,null,["oracle-fixture"],failures);
  assert.deepEqual({...truth},{ids:["writer"]});
  assert.deepEqual(failures,[]);
});

test("console oracle permits GET security/events for admin and viewer at a custom root", async () => {
  const root = new URL("https://console.invalid/operations/");
  for (const status of [200, 403]) {
    const queries = [];
    const ctx = {request: {async get(url, options) {
      queries.push(url);
      assert.equal(options.maxRedirects, 0);
      return {status: () => status, text: async () => status === 200 ? '{"events":[]}' : 'Forbidden'};
    }}};
    const q = {id:"events", method:"GET", path:"api/security/events?since=24h&limit=250",
      status, select:status === 200 ? ".events" : "true"};
    const failures = [];
    const truth = await groundTruth({ground_truth:[q,
      {...q, path:"api/security/events/export"}, {...q, path:"api/security/other"},
      {...q, path:"/api/security/events"}, {...q, path:"https://foreign.invalid/operations/api/security/events"},
      {...q, method:"POST"}]}, ctx, root, [], failures);
    assert.deepEqual(queries, [new URL(q.path, root).href]);
    assert.deepEqual(truth.events, status === 200 ? [] : true);
    assert.deepEqual(failures, [1,2,3,4,5].map(i => "ground-truth-"+i));
  }
});

test("live discovery requires a default agent and an explicitly ready runtime when state is present",()=>{
  for (const state of ["starting","failed",null,""]) {
    assert.equal(readyDiscovery({agents:{default:{}}, runtime:{state}}),false);
  }
  assert.equal(readyDiscovery({agents:{default:{}},runtime:{state:"ready"}}),true);
  assert.equal(readyDiscovery({agents:{},runtime:{state:"ready"}}),false);
  assert.equal(readyDiscovery({agents:{default:{}}}),true);
});

test("terminal preflight records a failed first attempt that replays offline", async t=>{
  const dir = await mkdtemp(join(tmpdir(),"assistant-readiness-"));
  t.after(()=>rm(dir,{recursive:true,force:true}));
  const recording = join(dir,"trial.json");
  const spec = new URL("../cases/security-today.yaml",import.meta.url);
  const original = {...process.env};
  t.after(()=>{process.env=original;});
  process.env.ASSISTANT_FIXTURE_FAILURE="browser-readiness-timeout";
  process.env.ASSISTANT_CONSOLE_URL="http://127.0.0.1:1/admin/";
  const failed = await trial(spec,"real",recording);
  assert.ok(failed.includes("browser-readiness-timeout"));
  const record = JSON.parse(await readFile(recording));
  assert.deepEqual(record.streams,[]);
  assert.deepEqual(await trial(spec,"replay",recording),failed);
});
