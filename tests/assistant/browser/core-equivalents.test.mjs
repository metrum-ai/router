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
    {period:{from:"2026-11-22T01:00:00Z",to:"2026-11-29T01:00:00Z"},rows:[{requests:195}]},"195 requests");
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
  const period={from:"2026-01-01T00:00:00.123456789Z",to:"2026-01-02T00:00:00.123456789Z"};
  const first=attempt("requests-week",{},"getAdminReportOverview",{since:"24h"},{period,rows:[{errors:8}]},"8 errors").turn;
  const next=attempt("requests-week",{},"errorsFallbacks",{...period,limit:100},{period,rows:[{fallbacks:1},{fallbacks:3}]},"4 fallbacks").turn;
  const run=()=>evaluate(spec,{truth:{interval:{period,errors:8,fallbacks:4}},turns:[first,next],access:{}});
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
  const next=attempt("requests-week",{},"getAdminReportSummary",{from,to},{period:{from,to},summary:{fallbacks:4}},"4 fallbacks in that 24-hour period").turn;
  const run=t=>evaluate(spec,{truth:{interval:{period:{from,to},errors:8,fallbacks:4}},turns:[t,next],access:{}});
  assert.deepEqual(run(first),[]);
  for(const mutate of [t=>t.dom.tables[0].rows.pop(),t=>t.dom.tables[0].rows[2][2]="0",
    t=>t.results[0].value.series[0].points[2].y=18,t=>t.results[0].value.series[0].name="Requests",
    t=>t.calls[0].args.since="7d",t=>t.results[0].value.series[0].points.reverse(),
    t=>t.dom.answer+=" There were 9 errors.",t=>t.results[0].value.from=to]){
    const t=structuredClone(first);mutate(t);assert.ok(run(t).length);
  }
});

test("same-period totals require the actual two bounds, exact independent oracle and unfiltered measure",()=>{
  const spec=JSON.parse(readFileSync(new URL("../cases/followup-fallbacks.yaml",import.meta.url)));
  const period={from:"2026-11-28T12:34:56.123456780Z",to:"2026-11-29T12:34:56.123456780Z"};
  const equivalent={from:"2026-11-28T13:34:56.12345678+01:00",to:"2026-11-29T11:34:56.123456780-01:00"};
  const drift={from:"2026-11-28T12:34:56.123456781Z",to:"2026-11-29T12:34:56.123456781Z"};
  const total={...period,group_by:"time",step:"total",scope:{kind:"global"},population:"all_requests",rows:[{requests:28,errors:8,fallbacks:4}]};
  const first=attempt("requests-week",{},"getUsageBreakdown",{since:"24h",group_by:"time",step:"total"},total,"8 errors").turn;
  const second=attempt("requests-week",{},"getAdminReportOverview",equivalent,{period,rows:[{fallbacks:4}]},"4 fallbacks").turn;
  const original={access:{},turns:[first,second],truth:{interval:{period,errors:8,fallbacks:4}}};
  assert.deepEqual(evaluate(spec,original),[]);
  const identicalRelative=structuredClone(original);
  identicalRelative.turns[1].calls[0].args={since:"24h"};
  assert.deepEqual(evaluate(spec,identicalRelative),[]);
  const explicitProse=structuredClone(original);
  explicitProse.turns[1].dom.answer="4 fallbacks from "+equivalent.from+" to "+equivalent.to;
  assert.deepEqual(evaluate(spec,explicitProse),[]);
  explicitProse.turns[1].dom.answer="4 fallbacks from "+drift.from+" to "+drift.to;
  assert.ok(evaluate(spec,explicitProse).includes("assertion-1"));
  const alternate=structuredClone(original);
  Object.assign(alternate.turns[1].calls[0],{name:"getUsageBreakdown",args:{...equivalent,group_by:"time",step:"total"}});
  alternate.turns[1].results=[{name:"getUsageBreakdown",value:total}];
  assert.deepEqual(evaluate(spec,alternate),[]);
  for(const mutate of [
    (a,b)=>{b.calls[0].args={since:"24h"};b.results[0].value.period=drift;},(a,b)=>b.calls[0].args=drift,
    (a,b)=>b.results[0].value.period=drift,(a,b)=>delete b.calls[0].args.to,
    (a,b)=>b.calls[0].args={...equivalent,since:"24h"},(a,b)=>b.results[0].value.period={from:period.to,to:period.from},
    (a,b)=>delete b.results[0].value.period,(a,b,e)=>e.truth.interval.period=drift,
    (a,b,e)=>e.truth.interval.fallbacks=8,(a,b)=>b.dom.answer="8 errors",
    a=>a.results[0].value.rows.push({errors:0}),a=>a.results[0].value.rows[0].provider="one",
    a=>a.results[0].value.scope={kind:"domain",project:"demo"},a=>a.results[0].value.population="requests_with_provider",
    a=>a.calls[0].args.group_by="provider",a=>a.results[0].value.step="1h",
    a=>a.calls[0].result={error:"unavailable"},a=>a.results[0].value.rows[0].errors=7,
    (a,b)=>b.calls[0].args.project="demo",(a,b)=>b.results[0].value.period={...period,to:"2026-02-31T12:00:00Z"}
  ]) {
    const e=structuredClone(original);mutate(...e.turns,e);
    assert.ok(evaluate(spec,e).includes("assertion-1"),String(mutate));
  }
});

test("weekly totals preserve the entire filtered population and UTC range across the year boundary",()=>{
  const v={from:"2026-12-27T19:10:00.000000001Z",to:"2027-01-03T19:10:00.000000001Z",
    group_by:"time",step:"total",scope:{kind:"global"},population:"all_requests",rows:[{requests:196}]};
  const args={since:"168h",group_by:"time",step:"total"};
  const answer="196 requests were recorded in the past seven days (raw usage, Dec 27, 2026–Jan 3, 2027 UTC).";
  const make=()=>attempt("requests-week",{value:196},"getUsageBreakdown",{...args},structuredClone(v),answer);
  assert.deepEqual(make().run(),[]);
  for (const change of [
    (t,w)=>{w.from=w.from.replace("001Z","002Z");},
    (t,w)=>{w.to=w.to.replace("19:10","00:00");},
    (t,w)=>{w.group_by="provider";},
    (t,w)=>{w.rows[0].provider="one";},
    (t,w)=>{w.rows.push({requests:0});},
    (t,w)=>{w.scope={kind:"domain",project:"x"};},
    (t,w)=>{w.population="requests_with_provider";},
    (t,w)=>{w.truncated=true;},
    (t,w)=>{w.rows[0].requests=195;},
    t=>{t.calls[0].args.limit=1;},
    t=>{t.calls[0].args.since="24h";},
    t=>{t.dom.answer=t.dom.answer.replace("Jan 3","Jan 4");},
    t=>{t.dom.answer=t.dom.answer.replace("2027 UTC","2026 UTC");},
    t=>{t.dom.answer+=" 195 requests.";},
    t=>{t.dom.charts=["requests"];},
  ]) {
    const {turn,run}=make();change(turn,turn.results[0].value);
    assert.ok(run().includes("assertion-1"),String(change));
  }
});

test("GFM credential cells and repeated prose expiry must independently agree",()=>{
  const client="demo-expiring", id="expiry-sample", expiry="2026-12-06T23:24:08Z";
  const controlled={source:"Admin clients and credentials",headers:["Kind","Owner","ID","Expiry"],
    rows:[["credential",client,id,expiry]]};
  const gfm={source:"assistant-answer",headers:["Credential ID","UTC expiry"],rows:[[id,expiry]]};
  const prose="The credential expires at 2026-12-06 23:24:08 UTC.";
  const answer=(p,t)=>p+"\n\n"+t.headers.join("\t").toUpperCase()+"\n"+t.rows.map(r=>r.join("\t")).join("\n");
  const check=(p,t,dom=[t,controlled])=>attempt("client-expiry",{rows:[[id,expiry]]},"getAdminClient",{client},
    {rows:[{id,kind:"credential",owner:client,expiry}]},answer(p,t),dom).run();
  assert.deepEqual(check(prose,gfm),[]);
  assert.deepEqual(check("It expires December 6, 2026 at 23:24:08 UTC.",{...gfm,headers:["UTC expiry","Credential ID"],rows:[[expiry,id]]}),[]);
  for(const p of [prose.replace("08","09"),prose.replace(" UTC",""),prose.replace("08","08.00001"),
    "It might expire at "+expiry,prose+" Credential ID: unrelated."]) assert.ok(check(p,gfm).length,p);
  for(const t of [{...gfm,rows:[["wrong",expiry]]},{...gfm,rows:[[id,expiry.replace("08","09")]]},
    {...gfm,rows:[...gfm.rows,...gfm.rows]},{...gfm,headers:["UTC expiry","Credential ID"]}])
    assert.ok(check(prose,t).length);
  assert.ok(check(prose,gfm,[controlled]).length);
  assert.ok(check(prose,gfm,[gfm]).length);
  assert.ok(check(prose,gfm,[{...gfm,rows:[[id,"different"]]},controlled]).length);
});
