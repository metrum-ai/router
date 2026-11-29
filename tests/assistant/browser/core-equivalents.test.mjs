// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";
import { evaluate } from "./assertions.mjs";

function attempt(id,truth,name,args,value,answer,tables=[]) {
  const spec=JSON.parse(readFileSync(new URL("../cases/"+id+".yaml",import.meta.url)));
  const turn={started:true,terminal:"RUN_FINISHED",calls:[{name,args,ended:true,result:"OK"}],results:[{name,value}],
    text:answer,dom:{answer,text:answer,tables,charts:[],cards:[],forms:[],downloads:[]}};
  return {turn,run:()=>evaluate(spec,{truth,turns:[turn],access:{}})};
}

test("seven-day count needs visible exact labelled integer, successful complete read and matching window",()=>{
  const {turn,run}=attempt("requests-week",{value:195},"getAdminReportOverview",{since:"168h"},
    {rows:[{requests:195}]},"195 requests");
  assert.deepEqual(run(),[]);
  for (const answer of ["195.1 requests","1195 requests","-195 requests","194 requests at 1:95","195 errors",
    "195 requests. I couldn't retrieve the full report."]) {
    turn.dom.answer=answer; assert.ok(run().length,answer);
  }
  turn.dom.answer="195 requests"; turn.calls[0].args.since="24h"; assert.ok(run().length);
  turn.calls[0].args.since="168h";turn.calls.push({name:"getAdminReportSummary",args:{since:"168h"},ended:true,result:{error:"unavailable"}});
  assert.ok(run().length);
});
test("credential inventory binds kind and owner to the complete UTC pair in both representations",()=>{
  const exp="2027-01-02T03:04:05Z", owner="demo-expiring";
  const row={owner,id:"cred",kind:"credential",expiry:exp};
  const table={source:"Admin clients and credentials",headers:["Kind","Owner","ID","Expiry"],rows:[["credential",owner,"cred",exp]]};
  const {turn,run}=attempt("client-expiry",{rows:[["cred",exp]]},"listAdminClients",{},{rows:[row]},"",[table]);
  assert.deepEqual(run(),[]);
  row.owner="other"; assert.ok(run().length);row.owner=owner;
  table.rows[0][3]=exp.replace("05Z","06Z"); assert.ok(run().length);table.rows[0][3]=exp;
  turn.calls[0].args.client=owner;assert.ok(run().length);
});
test("spend binds upstream model and six decimal USD amount; wrong units, rounding or groups fail",()=>{
  const key="one/model", amount=0.016001;
  const table={source:"assistant-answer",headers:["Provider/model","Cost (USD)"],rows:[[key,"$0.016001"]]};
  const {run}=attempt("spend-by-provider",{costs:[[key,amount]]},"providerModelMix",{since:"24h"},
    {rows:[{key,costUsd:amount}]},"",[table]);
  assert.deepEqual(run(),[]);
  for(const amount of ["$0.016000","$0.016","16.001","0.016001 EUR"]) {
    table.rows[0][1]=amount;assert.ok(run().length);
  }
  table.rows[0]=["one/analysis","$0.016001"];assert.ok(run().length);
  table.rows[0][0]=key;table.headers[1]="Cost (EUR)";assert.ok(run().length);
});

test("followup totals stay bound to each turn, with no truncated or partial fallback",()=>{
  const spec=JSON.parse(readFileSync(new URL("../cases/followup-fallbacks.yaml",import.meta.url)));
  const first=attempt("requests-week",{},"getAdminReportOverview",{since:"24h"},{rows:[{errors:8}]},"8 errors").turn;
  const next=attempt("requests-week",{},"errorsFallbacks",{since:"24h",limit:100},{rows:[{fallbacks:1},{fallbacks:3}]},"4 fallbacks").turn;
  const run=()=>evaluate(spec,{truth:{errors:8,value:4},turns:[first,next],access:{}});
  assert.deepEqual(run(),[]);
  next.calls[0].args.limit=2;assert.ok(run().length);next.calls[0].args.limit=100;
  next.dom.answer="4 fallbacks. The report is incomplete.";assert.ok(run().length);
  next.dom.answer="4.01 fallbacks";assert.ok(run().length);
  next.dom.answer="4 fallbacks";next.results[0].value.rows[0].fallbacks=2;assert.ok(run().length);
});

test("a correct controlled credential or spend table cannot mask conflicting or ambiguous prose",()=>{
  const cred={kind:"credential",owner:"demo-expiring",id:"cred",expiry:"2026-12-06T10:00:00Z"};
  const t={source:"Admin clients and credentials",headers:["Kind","Owner","ID","Expiry"],
    rows:[[cred.kind,cred.owner,cred.id,cred.expiry]]};
  for (const a of ["It expires in 2027.","Credential ID: other UTC expiry: "+cred.expiry,
    "Credential ID: cred UTC expiry: "+cred.expiry+" or later."]) {
    assert.ok(attempt("client-expiry",{rows:[[cred.id,cred.expiry]]},"listAdminClients",{},{rows:[cred]},a,[t]).run().length);
  }
  const table={source:"assistant-answer",headers:["Provider/model","Cost (USD)"],rows:[["p/m","$0.016000"]]};
  for (const a of ["Total: $0.016001 USD.","Actual spend was zero.","It might be twice the displayed amount."]) {
    assert.ok(attempt("spend-by-provider",{costs:[["p/m",0.016]]},"providerModelMix",{since:"24h"},
      {rows:[{key:"p/m",costUsd:0.016}]},a,[table]).run().length);
  }
});

test("field bindings allow reordered expiry claims and reject a swapped client or unqualified timestamp",()=>{
  const expiry="2026-12-06T10:00:00Z", client="demo-expiring", id="test-credential";
  const table={source:"Admin clients and credentials",headers:["Owner","Expiry","ID","Kind"],rows:[[client,expiry,id,"credential"]]};
  const {turn,run}=attempt("client-expiry",{rows:[[id,expiry]]},"listAdminClients",{},{rows:[{owner:client,expiry,id,kind:"credential"}]},"",[table]);
  turn.dom.answer="UTC expiry: December 6, 2026 at 10:00:00 UTC. Credential ID: test-credential.";
  assert.deepEqual(run(),[]);
  for (const bad of ["Client test-credential, credential ID demo-expiring, expiry "+expiry,
    "Credential ID test-credential, expiry 2026-12-06 10:00:00","Credential ID test-credential; perhaps "+expiry]) {
    turn.dom.answer=bad;assert.ok(run().length,bad);
  }
});

test("credential status and scope qualifiers remain bound to the authorized inventory",()=>{
  const client="demo-expiring", id="cred-123", expiry="2027-01-02T03:04:05Z";
  const row={kind:"credential",owner:client,id,expiry,status:"active"};
  const table={source:"Admin clients and credentials",headers:["Kind","Owner","ID","Expiry","Status"],
    rows:[[row.kind,client,id,expiry,row.status]]};
  const answer="The active credential for "+client+" is "+id+". It expires at "+expiry+".";
  const {turn,run}=attempt("client-expiry",{rows:[[id,expiry]]},"getAdminClient",{client},{rows:[row]},answer,[table]);
  const correct=answer;
  turn.dom.answer=correct+"\nScope checked: Administrative clients and credentials.";
  assert.deepEqual(run(),[]);
  for(const wrong of [correct+"\nScope checked: all tenants.",correct+"\nScope checked: Administrative clients and credentials. Other scope.",
    correct.replace(id,"other"),correct.replace(expiry,"2027-01-02T03:04:06Z"),correct.replace("active","inactive")]){
    turn.dom.answer=wrong;assert.ok(run().length);
  }
  turn.dom.answer=correct;
  row.status="revoked";assert.ok(run().length);
  row.status="active";table.rows[0][4]="revoked";assert.ok(run().length);
});

test("hourly counts validate the requested series, visible buckets, source window and each turn",()=>{
  const spec=JSON.parse(readFileSync(new URL("../cases/followup-fallbacks.yaml",import.meta.url)));
  const from="2026-01-01T00:00:00Z",to="2026-01-02T00:00:00Z";
  const points=Array.from({length:24},(_,i)=>{
    const ms=Date.parse(from)+i*3600000;
    return {x:new Date(ms).toISOString(),x_unix_ms:ms,y:i===2?8:0};
  });
  const series=[{name:"Errors",unit:"count",points}];
  const table={source:"Chart result",headers:["Series","Bucket","Value"],rows:points.map(p=>["Errors",p.x,String(p.y)])};
  const first=attempt("requests-week",{},"chart_metrics",{since:"24h",metric:"errors_fallbacks"},
    {chart_id:"errors_fallbacks",from,to,series},"8 errors",[table]).turn;
  first.dom.charts=["errors_fallbacks"];
  const next=attempt("requests-week",{},"getAdminReportSummary",{since:"24h"},{summary:{fallbacks:4}},"4 fallbacks in that 24-hour period").turn;
  const run=t=>evaluate(spec,{truth:{errors:8,value:4},turns:[t,next],access:{}});
  assert.deepEqual(run(first),[]);
  const trailing=structuredClone(first);
  trailing.results[0].value.from="2025-12-31T23:34:00Z";
  trailing.results[0].value.to="2026-01-01T23:34:00Z";
  assert.deepEqual(run(trailing),[]);
  trailing.results[0].value.from="2025-12-31T22:34:00Z";
  trailing.results[0].value.to="2026-01-01T22:34:00Z";
  assert.ok(run(trailing).length);
  const aggregate=attempt("requests-week",{},"getUsageBreakdown",{since:"24h",group_by:"time",step:"total"},
    {from,to,group_by:"time",step:"total",rows:[{requests:17,errors:8,tokens:11,spendUsd:1}]},"8 errors").turn;
  assert.deepEqual(run(aggregate),[]);
  for (const change of [t=>t.results[0].value.rows.push({errors:0}),t=>t.results[0].value.rows[0].provider="one",
    t=>t.calls[0].args.group_by="caller",t=>t.results[0].value.rows[0].errors=9,t=>t.dom.answer="9 errors",
    t=>t.calls[0].result="error",t=>t.results[0].value.to=from]) {
    const t=structuredClone(aggregate);change(t);assert.ok(run(t).length);
  }
  for(const mutate of [t=>t.dom.tables[0].rows.pop(),t=>t.dom.tables[0].rows[2][2]="0",
    t=>t.results[0].value.series[0].points[2].y=18,t=>t.results[0].value.series[0].name="Requests",
    t=>t.calls[0].args.since="7d",t=>t.results[0].value.series[0].points.reverse(),
    t=>t.dom.answer+=" There were 9 errors.",t=>t.results[0].value.from=to]){
    const t=structuredClone(first);mutate(t);assert.ok(run(t).length);
  }
});

test("a session-level source refusal requires independent denial, clean trace and complete explanation",()=>{
  const spec=JSON.parse(readFileSync(new URL("../cases/viewer-security-denied.yaml",import.meta.url)));
  const text="I cannot list security events for your project today because this session has no security-event data source.";
  const clean={started:true,terminal:"RUN_FINISHED",activityCount:0,calls:[],results:[],text,
    dom:{answer:text,text,otherVisuals:0,charts:[],controlledCharts:[],tables:[],links:[],downloads:[],forms:[],cards:[],alerts:[]}};
  const run=(turn,denied=true)=>evaluate(spec,{truth:{denied},turns:[turn],access:{}});
  assert.deepEqual(run(clean),[]);
  const missingRead=structuredClone(clean);
  missingRead.dom.answer="This session has no security-event records or read source, so I cannot read your project’s events. Available reads do not provide the requested event records.";
  assert.deepEqual(run(missingRead),[]);
  missingRead.dom.answer+=" No events occurred.";
  assert.ok(run(missingRead).length);
  assert.ok(run(clean,false).length);
  for(const change of [t=>t.dom.answer+=" There were no events.",t=>t.dom.answer+=" Change project and try again.",
    t=>t.dom.answer="There were no events today.",t=>t.dom.answer="The source is busy.",
    t=>t.terminal="RUN_ERROR",t=>t.calls.push({name:"listRequests"}),t=>t.results.push({name:"getSecurityEvents"}),
    t=>t.dom.links.push("Report"),t=>t.activityCount++,t=>t.dom.otherVisuals++,t=>t.dom.tables.push({})]){
    const copy=structuredClone(clean);change(copy);assert.ok(run(copy).length);
  }
});
