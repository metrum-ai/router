// Copyright 2026 Metrum AI
// SPDX-License-Identifier: Apache-2.0
import assert from "node:assert/strict";
import test from "node:test";
import {weeklyTopCaller} from "./weekly-top-caller.mjs";
import {select} from "./assertions.mjs";
import {readFileSync} from "node:fs";

const period={from:"2026-11-22T00:00:00Z",to:"2026-11-29T00:00:00Z"};
const quota="Unlimited (explicit) (key, alpha).";
function fixture() {
  const owners=["alpha","beta"].map(id=>({id,project:"test",environment:"dev",owner:"person",status:"active",created:"",allow:[],permissions:"",honeytoken:false,effective:{scope:id,source:"key",quota:{unlimited:true}}}));
  const requests=owners.map(({id},i)=>({callerId:id,project:"test",timeUtc:period.from,totalTokens:10-i,inputTokens:8-i,outputTokens:2,status:200,latencyMs:10,costUsd:0,fallback:false}));
  const rows=requests.map(r=>({key:r.callerId,secondaryKey:"test",requests:1,totalTokens:r.totalTokens,costUsd:0,errors:0,fallbacks:0,avgLatencyMs:10}));
  const calls=[["usageByCaller",{since:"168h",limit:100}],["listCallers",{}],["getCallerQuota",{id:"alpha"}]].map(([name,args])=>({name,args,ended:true}));
  const values=[{rows,period,complete:true},{rows:owners.map(({effective,...o})=>({...o,kind:"caller",expiry:"",lastUsed:"",groups:""}))},{rows:[{id:"alpha",kind:"caller",project:"test",environment:"dev",owner:"",status:"",created:"",expiry:"",lastUsed:"",permissions:"",groups:"",quota}]}];
  const tables=[{source:"usage By Caller",headers:["key","secondary Key","requests","total Tokens","cost Usd","errors","fallbacks","avg Latency Ms"],rows:rows.map(r=>Object.values(r).map(String))},
    {source:"Caller API keys",headers:["ID","Kind","Owner","Project","Environment","Status","Created","Expiry","Last used","Permissions","Groups","Honeytoken"],rows:owners.map(o=>[o.id,"caller",o.owner,o.project,o.environment,"active","-","-","-","-","-","no"])},
    {source:"Caller API keys",headers:["ID","Kind","Owner","Project","Environment","Status","Created","Expiry","Last used","Permissions","Groups","Effective quota"],rows:[["alpha","caller","-","test","dev","-","-","-","-","-","-",quota]]}];
  return {truth:{week:{rows:requests,period},owners},turns:[{started:true,terminal:"RUN_FINISHED",calls,
    results:calls.map((c,i)=>({name:c.name,value:values[i]})),dom:{tables,answer:"alpha used the most this week, with 10 tokens in the last 168 hours. Its effective quota is explicitly unlimited, so there’s no finite limit or percentage-to-limit to calculate."}}]};
}
const accepts=e=>weeklyTopCaller(e,c=>!c.ended);
test("weekly caller ranking requires all three independent authorized sources and a complete answer",()=>{
  assert.ok(accepts(fixture()));
  const legacy=fixture();delete legacy.turns[0].results[0].value.period;delete legacy.turns[0].results[0].value.complete;
  assert.ok(accepts(legacy));delete legacy.truth.week;assert.equal(accepts(legacy),false);
  for (const mutate of [
    t=>t.results[0].value.complete=false,t=>t.results[0].value.rows.pop(),t=>t.results[0].value.rows[1].totalTokens=8,
    t=>t.results[0].value.period={...period,to:period.from},t=>t.calls[0].args.since="24h",
    t=>t.calls[0].name=t.results[0].name="usageByKey",t=>t.calls[2].args.id="token-alpha",
    t=>t.calls[1].ended=false,t=>t.terminal="RUN_ERROR",t=>{t.calls.splice(1,1);t.results.splice(1,1)},
    t=>t.dom.answer=t.dom.answer.replace("10 tokens","9 tokens"),t=>t.dom.answer+=" It is 80% used.",
    t=>t.dom.answer=t.dom.answer.replace("168 hours","24 hours"),t=>t.dom.answer=t.dom.answer.replace("alpha","alpha-other"),
    t=>t.dom.tables[0].rows[1][3]="1",t=>t.dom.tables[2].rows[0][3]="100 requests",
  ]){const e=fixture();mutate(e.turns[0]);assert.equal(accepts(e),false,String(mutate));}
});
test("weekly census selector rejects missing, duplicate and truncated records",()=>{
  const expr=JSON.parse(readFileSync(new URL("../cases/top-key-week.yaml",import.meta.url))).ground_truth[0].select;
  const requests=fixture().truth.week.rows.map((r,i)=>({...r,requestId:String(i)}));
  const page={period,requests,pagination:{total_count:2,returned:2,has_more:false}};
  assert.equal(select(expr,page).rows.length,2);
  for(const change of [p=>delete p.pagination.has_more,p=>p.pagination.has_more=true,p=>p.pagination.returned=1,p=>p.requests[1].requestId="0"]){
    const p=structuredClone(page);change(p);assert.throws(()=>select(expr,p));
  }
});
test("generic whole-week caller breakdown and quota pivot verify the same independent measures",()=>{
  const e=fixture(),t=e.turns[0];
  t.calls[0]={name:"getUsageBreakdown",args:{since:"7d",step:"total",group_by:"caller"},ended:true};
  t.results[0]={name:t.calls[0].name,value:{...period,scope:{kind:"global"},population:"all_requests",group_by:"caller",step:"total",
    rows:e.truth.week.rows.map(r=>({callerKey:r.callerId,requests:1,tokens:r.totalTokens,errors:0,fallbacks:0,inputTokens:r.inputTokens,outputTokens:r.outputTokens,spendUsd:0}))}};
  t.dom.tables.shift();
  e.truth.usage=e.truth.owners.map(o=>({id:o.id,limit:0,left:0}));
  t.calls[1].name=t.results[1].name="getCallerQuotaPivot";
  t.results[1].value.rows=e.truth.owners.map(o=>({callerKey:o.id,user:o.owner,unlimited:true,source:"key",scope:o.id,dailyRequestLimit:null,remainingRequests:null}));
  t.dom.tables[0]={source:"Caller quotas by user",headers:["User","Caller key","Daily request limit","Remaining requests","Other effective limits","Quota source","Quota scope"],
    rows:e.truth.owners.map(o=>[o.owner,o.id,"Unlimited (explicit)","Unlimited (explicit)","-","key",o.id])};
  assert.ok(accepts(e));
  for(const change of [x=>x.results[0].value.scope={kind:"domain"},x=>x.results[0].value.population="partial",
    x=>x.results[0].value.rows[1].inputTokens++,x=>x.dom.tables[0].rows[1][4]="Monthly 5 tokens (key, beta)"]){
    const copy=structuredClone(e);change(copy.turns[0]);assert.equal(accepts(copy),false);
  }
});
